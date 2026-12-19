// Package agentversions is the developer write tool that resolves the current
// upstream release of each single-slot installer block, stages the reviewed exact
// default in its Dockerfile, and delegates the agy, Claude and Codex closures to
// their owning writers. It replaces script/build/agent-versions.sh behind the
// `avm-pin agent-versions` verb.
package agentversions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const Usage = `Usage: script/build/agent-versions.sh --write [--cosign /abs/cosign] [--repo-root DIR]
       script/build/agent-versions.sh --check [--repo-root DIR]
       script/build/agent-versions.sh --help

--write   resolve the current upstream release of each single-slot installer
          block and stage the reviewed exact default in the owning Dockerfile.
          Codex, opencode, claude and copilot adopt the newest release that has
          been published for at least AGENT_VM_RELEASE_COOLDOWN_DAYS (7); agy is
          exempt and follows its updater manifest, which names only the current
          release. For codex this additionally resolves, verifies and preflights both
          maintained Linux payloads and publishes the pin, its evidence and the
          Codex ARG as one transaction; for agy it requires Google's updater
          manifest to name that release and both channels to corroborate the
          bytes, then publishes the pin, its three evidence files and the agy ARG
          as its own transaction; for claude it fetches the signed manifest from
          downloads.claude.ai, verifies it with the committed release key and
          publishes the pin, both evidence files and the Claude ARG as its own
          transaction. The three run agy, then claude, then Codex. Developer write
          tool: no commit, build or push, and it refuses to run under GitHub
          Actions.
--check   validate the committed agy, claude and Codex closures offline (pin
          schema, evidence, both Codex bundles' structure, the Claude signature
          and signer policy, package policy and each single ARG/label). No
          network, no payload archive, no cosign, no writes. It does NOT
          re-verify Codex signatures and does not cover the other tools' ARG
          defaults.

--cosign  the reviewed cosign (v2.4.1) used to verify both legacy .sigstore
          bundles. Required for --write; never downloaded or substituted.
`

const cooldownDays = 7

var (
	numeric     = `(0|[1-9][0-9]*)`
	preID       = `(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)`
	buildID     = `[0-9A-Za-z-]+`
	semverCore  = numeric + `\.` + numeric + `\.` + numeric
	semverPre   = `(-` + preID + `(\.` + preID + `)*)?`
	semverBuild = `(\+` + buildID + `(\.` + buildID + `)*)?`
	claudeRe    = regexp.MustCompile(`^` + semverCore + semverPre + `$`)
	opencodeRe  = regexp.MustCompile(`^` + semverCore + semverPre + semverBuild + `$`)
	copilotRe   = regexp.MustCompile(`^` + semverCore + semverPre + semverBuild + `$`)
	codexRe     = regexp.MustCompile(`^` + semverCore + `(-alpha(\.` + numeric + `){0,2}|-beta(\.` + numeric + `)?)?$`)
	agyRe       = regexp.MustCompile(`^` + semverCore + `$`)
)

// Options are one invocation's parsed arguments.
type Options struct {
	DefaultRoot string
	Arguments   []string
	Stdout      io.Writer
	Stderr      io.Writer
	LookPath    func(string) (string, error)
	Run         func(argv []string, capture bool, dir string) (int, string, error)
	Now         func() time.Time
}

// Run parses the legacy argv grammar and runs the requested mode.
func Run(options Options) int {
	if options.Stdout == nil {
		options.Stdout = os.Stdout
	}
	if options.Stderr == nil {
		options.Stderr = os.Stderr
	}
	if options.LookPath == nil {
		options.LookPath = exec.LookPath
	}
	if options.Run == nil {
		options.Run = externalRun
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	write, check, cosign, repoRoot, help, status, message := parse(options.Arguments, options.DefaultRoot)
	if help {
		_, _ = fmt.Fprint(options.Stdout, Usage)
		return 0
	}
	if status >= 0 {
		if status == 2 {
			_, _ = fmt.Fprintln(options.Stderr, message)
			_, _ = fmt.Fprint(options.Stderr, Usage)
			return 2
		}
		_, _ = fmt.Fprintf(options.Stderr, "error: %s\n", message)
		return status
	}
	if write && check {
		return fail(options, "--write and --check are exclusive")
	}
	if !write && !check {
		_, _ = fmt.Fprint(options.Stderr, Usage)
		return 2
	}
	if check && cosign != "" {
		return fail(options, "--cosign belongs to --write; --check is offline")
	}
	if repoRoot == "" {
		repoRoot = options.DefaultRoot
	}
	if repoRoot == "" {
		working, err := os.Getwd()
		if err != nil {
			return fail(options, err.Error())
		}
		repoRoot = working
	}
	info, err := os.Stat(repoRoot)
	if err != nil || !info.IsDir() {
		return fail(options, "--repo-root is not a directory: "+repoRoot)
	}
	absolute, err := filepath.Abs(repoRoot)
	if err != nil {
		return fail(options, err.Error())
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		absolute = resolved
	}
	repoRoot = absolute
	codexWriter := filepath.Join(repoRoot, "script", "dev", "pin-codex.sh")
	agyWriter := filepath.Join(repoRoot, "script", "dev", "pin-agy.sh")
	claudeWriter := filepath.Join(repoRoot, "script", "dev", "pin-claude.sh")
	for _, writer := range []string{codexWriter, agyWriter, claudeWriter} {
		if info, err := os.Stat(writer); err != nil || info.IsDir() {
			return fail(options, "missing "+writer)
		}
	}
	if check {
		_, _ = fmt.Fprintln(options.Stdout, "agy, claude and Codex scope only: committed pins, evidence, bundles, the Claude signature and the single ARG/label each.")
		if status := runInherited(options, "bash", agyWriter, "--check", "--root", repoRoot); status != 0 {
			return status
		}
		if status := runInherited(options, "bash", claudeWriter, "--check", "--root", repoRoot); status != 0 {
			return status
		}
		return runInherited(options, "bash", codexWriter, "--check", "--root", repoRoot)
	}
	return writeMode(options, repoRoot, cosign, agyWriter, claudeWriter, codexWriter)
}

func parse(arguments []string, defaultRoot string) (write, check bool, cosign, repoRoot string, help bool, status int, message string) {
	repoRoot = defaultRoot
	for index := 0; index < len(arguments); index++ {
		switch arguments[index] {
		case "--write":
			write = true
		case "--check":
			check = true
		case "--cosign":
			if index+1 >= len(arguments) {
				return false, false, "", "", false, 1, "--cosign requires an absolute path"
			}
			index++
			cosign = arguments[index]
		case "--repo-root":
			if index+1 >= len(arguments) {
				return false, false, "", "", false, 1, "--repo-root requires a directory"
			}
			index++
			repoRoot = arguments[index]
		case "--help", "-h":
			return false, false, "", "", true, -1, ""
		default:
			return false, false, "", "", false, 2, "error: unknown argument: " + arguments[index]
		}
	}
	return write, check, cosign, repoRoot, false, -1, ""
}

func fail(options Options, message string) int {
	_, _ = fmt.Fprintf(options.Stderr, "error: %s\n", message)
	return 1
}

func runInherited(options Options, argv ...string) int {
	command := exec.Command(argv[0], argv[1:]...)
	command.Stdout = options.Stdout
	command.Stderr = options.Stderr
	command.Stdin = os.Stdin
	err := command.Run()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	_, _ = fmt.Fprintf(options.Stderr, "error: %v\n", err)
	return 1
}

func externalRun(argv []string, capture bool, dir string) (int, string, error) {
	command := exec.Command(argv[0], argv[1:]...)
	if dir != "" {
		command.Dir = dir
	}
	command.Stdin = os.Stdin
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	if capture {
		command.Stdout = &stdout
		command.Stderr = &stderr
	} else {
		command.Stdout = os.Stdout
		command.Stderr = os.Stderr
	}
	err := command.Run()
	status := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status = exit.ExitCode()
		} else {
			status = 1
		}
	}
	return status, stdout.String(), errors.Join(err, stderrError(stderr.String()))
}

type silentError string

func (s silentError) Error() string { return string(s) }

func stderrError(text string) error {
	if text == "" {
		return nil
	}
	return silentError(text)
}

func (options Options) execute(argv ...string) (int, string) {
	status, stdout, err := options.Run(argv, true, "")
	if err != nil {
		var silent silentError
		if errors.As(err, &silent) && status != 0 {
			_, _ = fmt.Fprint(options.Stderr, string(silent))
		}
	}
	return status, trimTrailingNewlines(stdout)
}

func trimTrailingNewlines(text string) string {
	return strings.TrimRight(text, "\n")
}

func writeMode(options Options, repoRoot, cosign, agyWriter, claudeWriter, codexWriter string) int {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return fail(options, "refusing to run under GitHub Actions: version bumps are an explicit developer step")
	}
	for _, tool := range []string{"curl", "jq", "npm", "gpg", "gpgconf"} {
		if _, err := options.LookPath(tool); err != nil {
			return fail(options, tool+" is required")
		}
	}
	if cosign != "" {
		if !strings.HasPrefix(cosign, "/") {
			return fail(options, "--cosign must be an absolute path: "+cosign)
		}
		info, err := os.Stat(cosign)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return fail(options, "--cosign is not an executable file: "+cosign)
		}
	} else {
		found, err := options.LookPath("cosign")
		if err != nil || found == "" {
			return fail(options, "the reviewed cosign (v2.4.1) is required: install it or pass --cosign /absolute/path")
		}
		cosign = found
	}
	if status := runInherited(options, "bash", codexWriter, "--probe-cosign", cosign, "--root", repoRoot); status != 0 {
		return status
	}
	rawCodex, ok := githubLatestTag(options, "openai/codex")
	if !ok {
		return fail(options, "codex version lookup failed (openai/codex releases/latest)")
	}
	rawOpencode, ok := npmLatest(options, "@opencode/cli")
	if !ok {
		return fail(options, "opencode version lookup failed (npm @opencode/cli)")
	}
	rawClaude, ok := curlText(options, "https://downloads.claude.ai/claude-code-releases/latest")
	if !ok {
		return fail(options, "claude version lookup failed (downloads.claude.ai/claude-code-releases/latest)")
	}
	rawCopilot, ok := npmLatest(options, "@github/copilot")
	if !ok {
		return fail(options, "copilot version lookup failed (npm @github/copilot)")
	}
	const agyManifest = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	rawAgyAmd64, ok := curlJSONField(options, agyManifest+"/linux_amd64.json", "version")
	if !ok {
		return fail(options, "agy version lookup failed ("+agyManifest+"/linux_amd64.json)")
	}
	rawAgyArm64, ok := curlJSONField(options, agyManifest+"/linux_arm64.json", "version")
	if !ok {
		return fail(options, "agy version lookup failed ("+agyManifest+"/linux_arm64.json)")
	}
	if rawAgyAmd64 != rawAgyArm64 {
		return fail(options, fmt.Sprintf("agy manifests disagree: amd64 names '%s', arm64 names '%s'", rawAgyAmd64, rawAgyArm64))
	}
	codexCeiling, err := canonicalize("codex", rawCodex)
	if err != nil {
		return fail(options, err.Error())
	}
	opencodeCeiling, err := canonicalize("opencode", rawOpencode)
	if err != nil {
		return fail(options, err.Error())
	}
	claudeCeiling, err := canonicalize("claude", rawClaude)
	if err != nil {
		return fail(options, err.Error())
	}
	copilotCeiling, err := canonicalize("copilot", rawCopilot)
	if err != nil {
		return fail(options, err.Error())
	}
	agy, err := canonicalize("agy", rawAgyAmd64)
	if err != nil {
		return fail(options, err.Error())
	}
	codexCooled, err := cooldownVersion(options, "@openai/codex", strings.TrimPrefix(codexCeiling, "rust-v"))
	if err != nil {
		_, _ = fmt.Fprintf(options.Stderr, "error: %s\n", err)
		return fail(options, "codex cooldown selection failed")
	}
	opencodeCooled, err := cooldownVersion(options, "@opencode/cli", strings.TrimPrefix(opencodeCeiling, "v"))
	if err != nil {
		_, _ = fmt.Fprintf(options.Stderr, "error: %s\n", err)
		return fail(options, "opencode cooldown selection failed")
	}
	claudeCooled, err := cooldownVersion(options, "@anthropic-ai/claude-code", claudeCeiling)
	if err != nil {
		_, _ = fmt.Fprintf(options.Stderr, "error: %s\n", err)
		return fail(options, "claude cooldown selection failed")
	}
	copilotCooled, err := cooldownVersion(options, "@github/copilot", copilotCeiling)
	if err != nil {
		_, _ = fmt.Fprintf(options.Stderr, "error: %s\n", err)
		return fail(options, "copilot cooldown selection failed")
	}
	codex, err := canonicalize("codex", "rust-v"+codexCooled)
	if err != nil {
		return fail(options, err.Error())
	}
	opencode, err := canonicalize("opencode", opencodeCooled)
	if err != nil {
		return fail(options, err.Error())
	}
	claude, err := canonicalize("claude", claudeCooled)
	if err != nil {
		return fail(options, err.Error())
	}
	copilot, err := canonicalize("copilot", copilotCooled)
	if err != nil {
		return fail(options, err.Error())
	}
	dockerfile := filepath.Join(repoRoot, "images", "standard", "Dockerfile")
	original, err := os.ReadFile(dockerfile)
	if err != nil {
		return fail(options, "missing Dockerfile: "+dockerfile)
	}
	temporary, err := os.MkdirTemp(os.Getenv("TMPDIR"), "agent-versions.")
	if err != nil {
		return fail(options, err.Error())
	}
	if resolved, err := filepath.EvalSymlinks(temporary); err == nil {
		temporary = resolved
	}
	if absolute, err := filepath.Abs(temporary); err == nil {
		temporary = absolute
	}
	work := temporary
	keepRecovery := false
	cleanup := func() {
		if !keepRecovery {
			_ = os.RemoveAll(work)
		}
	}
	defer cleanup()
	staged := append([]byte{}, original...)
	oldValues := []string{}
	publishedValues := []string{}
	changed := false
	codexCommitted := argValue(original, "AGENT_VERSION_CODEX")
	agyCommitted := argValue(original, "AGENT_VERSION_AGY")
	claudeCommitted := argValue(original, "AGENT_VERSION_CLAUDE")
	argNames := map[string]string{
		"codex": "AGENT_VERSION_CODEX", "opencode": "AGENT_VERSION_OPENCODE",
		"copilot": "AGENT_VERSION_COPILOT",
	}
	stageOne := func(tool, value, previous string) error {
		argument := argNames[tool]
		count := 0
		for _, line := range strings.Split(string(staged), "\n") {
			if strings.HasPrefix(line, "ARG "+argument+"=") {
				count++
			}
		}
		if count != 1 {
			return fmt.Errorf("expected exactly one `ARG %s=` in images/standard/Dockerfile, found %d", argument, count)
		}
		current := argValue(staged, argument)
		if previous == "" {
			previous = current
		}
		oldValues = append(oldValues, fmt.Sprintf("%s %s -> %s", tool, previous, value))
		if current != value {
			lines := strings.Split(string(staged), "\n")
			for index, line := range lines {
				if strings.HasPrefix(line, "ARG "+argument+"=") {
					lines[index] = "ARG " + argument + "=" + value
				}
			}
			staged = []byte(strings.Join(lines, "\n"))
			changed = true
		}
		return nil
	}
	publisherRetained := func(status int) bool { return status == 3 || status > 128 }
	reportAlreadyPublished := func(pending string, status int) {
		if len(publishedValues) == 0 {
			return
		}
		summary := strings.Join(publishedValues, "; ")
		if status == 3 {
			_, _ = fmt.Fprintf(options.Stderr, "error: %s was already published (its own transaction); %s is undecided — stop and recover before further edits, builds or commits\n", summary, pending)
		} else {
			_, _ = fmt.Fprintf(options.Stderr, "error: %s was already published (its own transaction); %s was not\n", summary, pending)
		}
		for _, entry := range publishedValues {
			if strings.HasPrefix(entry, "agy ") {
				_, _ = fmt.Fprintf(options.Stderr, "Next: set agy %s in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile).\n", agy)
			}
			if strings.HasPrefix(entry, "claude ") {
				_, _ = fmt.Fprintf(options.Stderr, "Next: set claude %s in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile).\n", claude)
			}
		}
	}
	agyStatus := runInherited(options, "bash", agyWriter, "--version", agy, "--root", repoRoot)
	if agyStatus != 0 {
		if publisherRetained(agyStatus) {
			keepRecovery = true
			_, _ = fmt.Fprintf(options.Stderr, "error: agy publication retains material (%d); owner scratch retained at %s\n", agyStatus, work)
		}
		return agyStatus
	}
	if agyCommitted != agy {
		publishedValues = append(publishedValues, fmt.Sprintf("agy %s -> %s", agyCommitted, agy))
	}
	claudeStatus := runInherited(options, "bash", claudeWriter, "--version", claude, "--root", repoRoot)
	if claudeStatus != 0 {
		if publisherRetained(claudeStatus) {
			keepRecovery = true
			_, _ = fmt.Fprintf(options.Stderr, "error: claude publication retains material (%d); owner scratch retained at %s\n", claudeStatus, work)
		}
		reportAlreadyPublished("claude", claudeStatus)
		return claudeStatus
	}
	if claudeCommitted != claude {
		publishedValues = append(publishedValues, fmt.Sprintf("claude %s -> %s", claudeCommitted, claude))
	}
	codexStatus := runInherited(options, "bash", codexWriter, "--version", codex, "--stage-dir", work, "--root", repoRoot, "--cosign", cosign)
	if codexStatus != 0 {
		if publisherRetained(codexStatus) {
			keepRecovery = true
			_, _ = fmt.Fprintf(options.Stderr, "error: codex staging retains material (%d); owner scratch retained at %s\n", codexStatus, work)
		}
		reportAlreadyPublished("codex", codexStatus)
		return codexStatus
	}
	staged, err = os.ReadFile(filepath.Join(work, "Dockerfile"))
	if err != nil {
		return fail(options, err.Error())
	}
	for _, entry := range []struct{ tool, value, previous string }{
		{"codex", codex, codexCommitted}, {"opencode", opencode, ""}, {"copilot", copilot, ""},
	} {
		if err := stageOne(entry.tool, entry.value, entry.previous); err != nil {
			return fail(options, err.Error())
		}
	}
	if err := os.WriteFile(filepath.Join(work, "Dockerfile"), staged, 0o644); err != nil {
		return fail(options, err.Error())
	}
	_, _ = fmt.Fprintf(options.Stderr, "pin-codex: owner scratch: %s (retained if the publication is undecided)\n", work)
	publishStatus := runInherited(options, "bash", codexWriter, "--publish-stage", work, "--root", repoRoot)
	if publishStatus != 0 {
		if publisherRetained(publishStatus) {
			keepRecovery = true
			_, _ = fmt.Fprintf(options.Stderr, "error: recovery material retained; owner scratch retained at %s\n", work)
		}
		reportAlreadyPublished("codex", publishStatus)
		return publishStatus
	}
	_, _ = fmt.Fprintln(options.Stdout, "Staged version bumps:")
	for _, entry := range oldValues {
		_, _ = fmt.Fprintf(options.Stdout, "  %s\n", entry)
	}
	if len(publishedValues) > 0 {
		_, _ = fmt.Fprintln(options.Stdout, "Published closures (each its own transaction, already written to the tree):")
		for _, entry := range publishedValues {
			_, _ = fmt.Fprintf(options.Stdout, "  %s\n", entry)
		}
	}
	changedFiles := "images/standard/Dockerfile, images/tools/codex/pin.json and images/tools/codex/evidence/"
	if len(publishedValues) > 0 {
		changedFiles += ", images/tools/agy/"
	}
	if claudeCommitted != claude {
		changedFiles += ", images/tools/claude/"
	}
	_, _ = fmt.Fprintf(options.Stdout, "Changed files: %s\n", changedFiles)
	if !changed {
		_, _ = fmt.Fprintln(options.Stdout, "The codex/opencode/copilot ARG defaults were already current; all three closures were still verified.")
	}
	if agyCommitted != agy {
		_, _ = fmt.Fprintf(options.Stdout, "Next: set agy %s in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile).\n", agy)
	}
	if claudeCommitted != claude {
		_, _ = fmt.Fprintf(options.Stdout, "Next: set claude %s in script/test/fixtures/installer-egress/selections.tsv (a human edit; the strict-egress audit compares it to the Dockerfile).\n", claude)
	}
	_, _ = fmt.Fprintln(options.Stdout, "Next: review 'git diff', run the installer tests / standard-image audit, then commit.")
	return 0
}

func argValue(raw []byte, name string) string {
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "ARG "+name+"=") {
			return strings.TrimPrefix(line, "ARG "+name+"=")
		}
	}
	return ""
}

func githubLatestTag(options Options, repository string) (string, bool) {
	argv := []string{"curl", "-fsSL"}
	if token := os.Getenv("GH_TOKEN"); token != "" {
		argv = append(argv, "-H", "Authorization: Bearer "+token)
	}
	argv = append(argv, "-H", "Accept: application/vnd.github+json", "https://api.github.com/repos/"+repository+"/releases/latest")
	status, output := options.execute(argv...)
	if status != 0 {
		return "", false
	}
	value, ok := jsonField(output, "tag_name")
	if !ok {
		return "", false
	}
	return value, true
}

func npmLatest(options Options, pkg string) (string, bool) {
	status, output := options.execute("npm", "view", pkg, "dist-tags.latest")
	if status != 0 {
		return "", false
	}
	return output, true
}

func curlText(options Options, url string) (string, bool) {
	status, output := options.execute("curl", "-fsSL", url)
	if status != 0 {
		return "", false
	}
	return output, true
}

func curlJSONField(options Options, url, field string) (string, bool) {
	status, output := options.execute("curl", "-fsSL", url)
	if status != 0 {
		return "", false
	}
	value, ok := jsonField(output, field)
	if !ok {
		return "", false
	}
	return value, true
}

// jsonField mirrors `jq -r .field`: null prints "null", a missing field fails,
// and invalid JSON fails.
func jsonField(text, field string) (string, bool) {
	if strings.TrimSpace(text) == "" {
		return "", true
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	values := []string{}
	for {
		var decoded any
		err := decoder.Decode(&decoded)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", false
		}
		if decoded == nil {
			values = append(values, "null")
			continue
		}
		document, ok := decoded.(map[string]any)
		if !ok {
			return "", false
		}
		value, present := document[field]
		if !present || value == nil {
			values = append(values, "null")
			continue
		}
		switch typed := value.(type) {
		case string:
			values = append(values, typed)
		case json.Number:
			values = append(values, typed.String())
		case bool:
			values = append(values, strconv.FormatBool(typed))
		default:
			return "", false
		}
	}
	return strings.Join(values, "\n"), true
}

func canonicalize(tool, raw string) (string, error) {
	if raw == "" || raw == "null" {
		return "", fmt.Errorf("%s version empty/null", tool)
	}
	for _, character := range raw {
		if (character >= '0' && character <= '9') || (character >= 'A' && character <= 'Z') ||
			(character >= 'a' && character <= 'z') || strings.ContainsRune(".+-", character) {
			continue
		}
		return "", fmt.Errorf("%s version has unexpected characters: '%s'", tool, raw)
	}
	switch tool {
	case "codex":
		body := ""
		switch {
		case strings.HasPrefix(raw, "rust-v"):
			body = strings.TrimPrefix(raw, "rust-v")
		case strings.HasPrefix(raw, "v"):
			body = strings.TrimPrefix(raw, "v")
		default:
			return "", fmt.Errorf("codex tag is not rust-v<semver>: '%s'", raw)
		}
		if !codexRe.MatchString(body) {
			return "", fmt.Errorf("codex version is not exact semver: '%s'", raw)
		}
		return "rust-v" + body, nil
	case "opencode":
		if !opencodeRe.MatchString(raw) {
			return "", fmt.Errorf("opencode version is not exact semver: '%s'", raw)
		}
		if !strings.HasPrefix(raw, "2.") {
			return "", fmt.Errorf("opencode requires reviewed major 2: '%s'", raw)
		}
		return "v" + raw, nil
	case "claude":
		if !claudeRe.MatchString(raw) {
			return "", fmt.Errorf("claude version is not exact semver: '%s'", raw)
		}
		return raw, nil
	case "copilot":
		if !copilotRe.MatchString(raw) {
			return "", fmt.Errorf("copilot version is not exact semver: '%s'", raw)
		}
		return raw, nil
	case "agy":
		if !agyRe.MatchString(raw) {
			return "", fmt.Errorf("agy version is not exact semver: '%s'", raw)
		}
		return raw, nil
	default:
		return "", fmt.Errorf("unknown tool: %s", tool)
	}
}

func cooldownVersion(options Options, pkg, ceiling string) (string, error) {
	status, output := options.execute("npm", "view", pkg, "versions", "time", "--json")
	if status != 0 {
		return "", fmt.Errorf("npm could not query %s (registry unreachable?)", pkg)
	}
	versions, times, err := parseRegistryDocument([]byte(output))
	if err != nil {
		return "", fmt.Errorf("cannot select a %s release at or below %s older than %d days", pkg, ceiling, cooldownDays)
	}
	index := -1
	for position, version := range versions {
		if version == ceiling {
			index = position
			break
		}
	}
	if index < 0 {
		return "", fmt.Errorf("%s: %s is not a published version", pkg, ceiling)
	}
	stable := !strings.Contains(ceiling, "-")
	cutoff := options.Now().UTC().Unix() - cooldownDays*86400
	for position := index; position >= 0; position-- {
		version := versions[position]
		if stable && strings.Contains(version, "-") {
			continue
		}
		stamp, ok := times[version]
		if !ok || stamp == "" {
			continue
		}
		normalized := regexp.MustCompile(`\.[0-9]+Z$`).ReplaceAllString(stamp, "Z")
		parsed, err := time.Parse("2006-01-02T15:04:05Z", normalized)
		if err != nil {
			continue
		}
		if parsed.Unix() <= cutoff {
			return version, nil
		}
	}
	return "", fmt.Errorf("no %s release at or below %s is at least %d days old", pkg, ceiling, cooldownDays)
}

func parseRegistryDocument(raw []byte) ([]string, map[string]string, error) {
	var document map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return nil, nil, err
	}
	versions := []string{}
	switch value := document["versions"].(type) {
	case []any:
		for _, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, nil, fmt.Errorf("non-string version")
			}
			versions = append(versions, text)
		}
	case string:
		versions = append(versions, value)
	default:
		return nil, nil, fmt.Errorf("missing versions")
	}
	times := map[string]string{}
	switch value := document["time"].(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if text, ok := value[key].(string); ok {
				times[key] = text
			}
		}
	}
	return versions, times, nil
}
