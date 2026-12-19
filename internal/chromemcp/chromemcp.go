// Package chromemcp is the maintainer-host updater for the Chrome example's pinned
// chrome-devtools-mcp selection (#41). It replaces
// script/dev/upgrade-chrome-devtools-mcp.sh behind `avm-pin chrome-mcp-upgrade`.
package chromemcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/gregwebs/agent-vm-images/internal/document"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

const (
	Prefix              = "error: "
	LauncherArgvVersion = "1.0.1"
	ExampleRelative     = "examples/layers/chrome-devtools"
	InputsRelative      = ExampleRelative + "/data/chrome-devtools-mcp"
	BundleRelative      = ExampleRelative + "/data/chrome-devtools-mcp.sigstore.json"
	HelperRelative      = ExampleRelative + "/chrome-devtools-mcp.sh"
	ProvenanceRelative  = "script/build/chrome-mcp-provenance.sh"
)

var (
	exactVersion     = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	latestVersion    = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	parentPattern    = regexp.MustCompile(`^ghcr\.io/gregwebs/agent-vm-standard@sha256:[0-9a-f]{64}$`)
	integrityPattern = regexp.MustCompile(`integrity: sha512-([A-Za-z0-9+/=]*)`)
)

type identity struct {
	Repo, Workflow, Issuer, SLSA, Registry string
}

type runner struct {
	stdout, stderr io.Writer
	stderrFile     *os.File
	root           string
	work           string
	cid            string
	signals        chan os.Signal
}

// Options are one invocation's process seams.
type Options struct {
	Root       string
	Stdout     io.Writer
	Stderr     io.Writer
	StderrFile *os.File
	Publish    func(publication.Request) int
	Now        func() time.Time
}

// Run executes one invocation after argv validation.
func Run(options Options, arguments []string) int {
	if options.Stdout == nil {
		options.Stdout = os.Stdout
	}
	if options.Stderr == nil {
		options.Stderr = os.Stderr
	}
	if options.StderrFile == nil {
		options.StderrFile = os.Stderr
	}
	r := &runner{stdout: options.Stdout, stderr: options.Stderr, stderrFile: options.StderrFile, root: options.Root}
	return r.run(options, arguments)
}

func (r *runner) fail(format string, args ...any) int {
	_, _ = fmt.Fprintf(r.stderr, Prefix+format+"\n", args...)
	return 1
}

func (r *runner) run(options Options, arguments []string) int {
	for _, argument := range arguments {
		if argument == "-h" || argument == "--help" {
			_, _ = fmt.Fprint(r.stderr, "usage: upgrade-chrome-devtools-mcp.sh [VERSION]\nResolve, pin, verify and publish the Chrome example's chrome-devtools-mcp\nselection on this host. VERSION defaults to the registry's `latest`; the pinned\nrelease-age and trust policy are enforced by the resolve step.\n")
			return 2
		}
	}
	if len(arguments) > 1 {
		_, _ = fmt.Fprint(r.stderr, "usage: upgrade-chrome-devtools-mcp.sh [VERSION]\n")
		return 2
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return r.fail("refusing GitHub Actions: this is maintainer-host maintenance only")
	}
	for _, tool := range []string{"docker", "jq", "gh", "curl", "sha256sum", "sha512sum", "base64", "od", "awk", "timeout", "cmp"} {
		if _, err := exec.LookPath(tool); err != nil {
			return r.fail("%s is required", tool)
		}
	}
	if out, err := exec.Command("timeout", "--version").CombinedOutput(); err != nil || !strings.Contains(string(out), "GNU coreutils") {
		return r.fail("GNU timeout (coreutils) is required")
	}
	root, err := resolveRoot(r.root)
	if err != nil {
		return r.fail("%v", err)
	}
	r.root = root
	example := filepath.Join(root, ExampleRelative)
	dir := filepath.Join(root, InputsRelative)
	helper := filepath.Join(root, HelperRelative)
	bundlePath := filepath.Join(root, BundleRelative)
	if info, err := os.Stat(helper); err != nil || info.IsDir() {
		return r.fail("missing helper: %s", helper)
	}
	parent, err := baseImage(example)
	if err != nil {
		return r.fail("%v", err)
	}
	if !parentPattern.MatchString(parent) {
		return r.fail("Dockerfile line 1 must be ARG BASE_IMAGE=ghcr.io/gregwebs/agent-vm-standard@sha256:<64 hex>")
	}
	archOut, _, archStatus := runCapture("", 30*time.Second, "docker", "version", "-f", "{{.Server.Arch}}")
	if archStatus != 0 {
		return r.fail("cannot determine the Docker server architecture")
	}
	arch := strings.TrimSpace(archOut)
	if arch == "" {
		return r.fail("cannot determine the Docker server architecture")
	}
	lock := filepath.Join(dir, "pnpm-lock.yaml")
	pins := filepath.Join(dir, "pnpm-inputs.sha256")
	present := 0
	for _, path := range []string{lock, pins, bundlePath} {
		if _, err := os.Lstat(path); err == nil {
			present++
		}
	}
	firstAdoption := false
	switch present {
	case 0:
		firstAdoption = true
	case 3:
	default:
		return r.fail("partial pinned state; restore the committed files first")
	}
	if !firstAdoption {
		if status := runSilentCheck(helper, dir); status != 0 {
			return r.fail("committed inputs do not pass check; restore them first")
		}
	}
	provenance, err := loadProvenance(filepath.Join(root, ProvenanceRelative))
	if err != nil {
		return r.fail("%v", err)
	}
	version := ""
	if len(arguments) == 1 {
		version = arguments[0]
		if !exactVersion.MatchString(version) {
			return r.fail("VERSION must be one canonical exact version")
		}
	} else {
		out, stderr, status := runCapture("", 60*time.Second, "curl", "-fsS", "--max-time", "60", provenance.Registry+"/chrome-devtools-mcp")
		_ = stderr
		if status != 0 {
			return r.fail("cannot read dist-tags.latest")
		}
		latest, ok := distTagsLatest(out)
		if !ok {
			return r.fail("cannot read dist-tags.latest")
		}
		version = latest
		if !latestVersion.MatchString(version) {
			return r.fail("registry latest is not a canonical version")
		}
	}
	work, err := os.MkdirTemp(os.Getenv("TMPDIR"), "chrome-mcp-upgrade.")
	if err != nil {
		return r.fail("%v", err)
	}
	if resolved, err := filepath.EvalSymlinks(work); err == nil {
		work = resolved
	}
	if absolute, err := filepath.Abs(work); err == nil {
		work = absolute
	}
	r.work = work
	r.signals = make(chan os.Signal, 1)
	signal.Notify(r.signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(r.signals)
	preCleanup := true
	defer func() { _ = preCleanup }()
	finish := func(status int) int {
		if r.cid != "" {
			if removeErr := removeContainer(r.cid); removeErr != nil {
				_, _ = fmt.Fprintf(r.stderr, "error: could not remove resolve container %s\n", r.cid)
				if status == 0 {
					status = 1
				}
			}
			r.cid = ""
		}
		if preCleanup {
			_ = os.RemoveAll(r.work)
		}
		return status
	}
	if status := r.checkSignal(); status != 0 {
		return finish(status)
	}
	stage := filepath.Join(work, "stage")
	if err := os.Mkdir(stage, 0o755); err != nil {
		return finish(r.fail("%v", err))
	}
	manifestRaw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return finish(r.fail("%v", err))
	}
	manifest, err := document.ParsePlainJSON(manifestRaw)
	if err != nil {
		return finish(r.fail("%v", err))
	}
	dependencies := manifest.Get("dependencies")
	if dependencies.Kind() != document.Mapping {
		return finish(r.fail("manifest dependencies are not an object"))
	}
	manifest = manifest.With("dependencies", dependencies.With("chrome-devtools-mcp", document.NewString(version)))
	stagedManifest := append(manifest.AppendJSIndent(nil, "  "), '\n')
	if err := os.WriteFile(filepath.Join(stage, "package.json"), stagedManifest, 0o644); err != nil {
		return finish(r.fail("%v", err))
	}
	workspace, err := os.ReadFile(filepath.Join(dir, "pnpm-workspace.yaml"))
	if err != nil {
		return finish(r.fail("%v", err))
	}
	if err := os.WriteFile(filepath.Join(stage, "pnpm-workspace.yaml"), workspace, 0o644); err != nil {
		return finish(r.fail("%v", err))
	}
	ctxDir := filepath.Join(work, "ctx")
	if err := os.Mkdir(ctxDir, 0o755); err != nil {
		return finish(r.fail("%v", err))
	}
	if err := copyTree(filepath.Join(stage), filepath.Join(ctxDir, "project")); err != nil {
		return finish(r.fail("%v", err))
	}
	helperRaw, err := os.ReadFile(helper)
	if err != nil {
		return finish(r.fail("%v", err))
	}
	if err := os.WriteFile(filepath.Join(ctxDir, "chrome-devtools-mcp.sh"), helperRaw, 0o755); err != nil {
		return finish(r.fail("%v", err))
	}
	createOut, _, createStatus := runCapture("", 900*time.Second, "docker", "create", "--platform", "linux/"+arch, parent, "sh", "/work/chrome-devtools-mcp.sh", "resolve", "/work/project")
	if createStatus != 0 || strings.TrimSpace(createOut) == "" {
		return finish(r.fail("cannot create the resolve container from %s", parent))
	}
	r.cid = strings.TrimSpace(createOut)
	if status := r.checkSignal(); status != 0 {
		return finish(status)
	}
	if _, _, status := runCapture("", 60*time.Second, "docker", "cp", ctxDir, r.cid+":/work"); status != 0 {
		return finish(r.fail("cannot copy the resolve context into %s", r.cid))
	}
	resolveLog := filepath.Join(work, "resolve.log")
	resolveStatus, signaled := r.runResolve(r.cid, resolveLog)
	if signaled != 0 {
		return finish(128 + signaled)
	}
	inspectOut, _, inspectStatus := runCapture("", 60*time.Second, "docker", "inspect", "-f", "{{.State.ExitCode}}", r.cid)
	containerStatus := strings.TrimSpace(inspectOut)
	if inspectStatus != 0 || containerStatus == "" {
		containerStatus = "unknown"
	}
	if resolveStatus != 0 || containerStatus != "0" {
		_, _ = fmt.Fprintf(r.stderr, "error: resolve failed in %s (status %d, container %s); log follows\n", parent, resolveStatus, containerStatus)
		if logRaw, err := os.ReadFile(resolveLog); err == nil {
			for _, line := range strings.Split(strings.TrimSuffix(string(logRaw), "\n"), "\n") {
				_, _ = fmt.Fprintf(r.stderr, "  %s\n", line)
			}
		}
		return finish(1)
	}
	if _, _, status := runCapture("", 60*time.Second, "docker", "cp", r.cid+":/work/project/pnpm-lock.yaml", filepath.Join(stage, "pnpm-lock.yaml")); status != 0 {
		return finish(r.fail("cannot copy the resolved lock"))
	}
	if removeErr := removeContainer(r.cid); removeErr != nil {
		return finish(r.fail("could not remove resolve container %s", r.cid))
	}
	r.cid = ""
	if status := r.checkSignal(); status != 0 {
		return finish(status)
	}
	pinBytes, err := renderPins(stage)
	if err != nil {
		return finish(r.fail("%v", err))
	}
	if err := os.WriteFile(filepath.Join(stage, "pnpm-inputs.sha256"), pinBytes, 0o644); err != nil {
		return finish(r.fail("%v", err))
	}
	checkedOut, _, checkedStatus := runWithEnvCaptureFile("", 120*time.Second, nil, nil, r.stderr,
		"sh", helper, "check", stage)
	if checkedStatus != 0 {
		return finish(r.fail("the resolved proposal does not pass check"))
	}
	checked := strings.TrimSpace(checkedOut)
	if checked != version {
		return finish(r.fail("resolved selection is %s, expected %s", checked, version))
	}
	hexDigest, err := lockIntegrityHex(filepath.Join(stage, "pnpm-lock.yaml"))
	if err != nil {
		return finish(r.fail("%v", err))
	}
	tarball := filepath.Join(work, "pkg.tgz")
	if _, _, status := runCapture("", 120*time.Second, "curl", "-fsS", "--max-time", "120", "-o", tarball,
		provenance.Registry+"/chrome-devtools-mcp/-/chrome-devtools-mcp-"+version+".tgz"); status != 0 {
		return finish(r.fail("cannot download chrome-devtools-mcp@%s", version))
	}
	tarballRaw, err := os.ReadFile(tarball)
	if err != nil {
		return finish(r.fail("%v", err))
	}
	tarballHash := sha512.Sum512(tarballRaw)
	got := hex.EncodeToString(tarballHash[:])
	if got != hexDigest {
		return finish(r.fail("chrome-devtools-mcp@%s tarball sha512 %s does not match the lock (%s)", version, got, hexDigest))
	}
	attestationOut, _, attestationStatus := runCapture("", 120*time.Second, "curl", "-fsS", "--max-time", "120",
		provenance.Registry+"/-/npm/v1/attestations/chrome-devtools-mcp@"+version)
	if attestationStatus != 0 {
		return finish(r.fail("no SLSA provenance for chrome-devtools-mcp@%s; a hash-only exception needs a reviewed change to script/build/chrome-mcp-provenance.sh", version))
	}
	bundle, err := extractBundle([]byte(attestationOut), provenance.SLSA, version)
	if err != nil {
		return finish(r.fail("%v", err))
	}
	bundleFile := filepath.Join(work, "sigstore.json")
	if err := os.WriteFile(bundleFile, bundle, 0o644); err != nil {
		return finish(r.fail("%v", err))
	}
	ghDirectory := filepath.Join(work, "gh")
	if err := os.Mkdir(ghDirectory, 0o755); err != nil {
		return finish(r.fail("%v", err))
	}
	verifyJSON := filepath.Join(work, "verify.json")
	if status := r.verifyAttestation(provenance, version, hexDigest, work, ghDirectory, tarball, bundleFile, verifyJSON); status != 0 {
		return finish(status)
	}
	if status := r.checkSignal(); status != 0 {
		return finish(status)
	}
	destinationDir := dir
	sources := []string{
		filepath.Join(stage, "package.json"), filepath.Join(stage, "pnpm-lock.yaml"),
		filepath.Join(stage, "pnpm-workspace.yaml"), filepath.Join(stage, "pnpm-inputs.sha256"),
		bundleFile,
	}
	destinations := []string{
		filepath.Join(destinationDir, "package.json"), lock,
		filepath.Join(destinationDir, "pnpm-workspace.yaml"), pins, bundlePath,
	}
	if !firstAdoption {
		unchanged := true
		for index := range sources {
			left, errLeft := os.ReadFile(sources[index])
			right, errRight := os.ReadFile(destinations[index])
			if errLeft != nil || errRight != nil || !bytes.Equal(left, right) {
				unchanged = false
			}
		}
		if unchanged {
			if status := finish(0); status != 0 {
				return status
			}
			_, _ = fmt.Fprintf(r.stdout, "chrome-devtools-mcp@%s: unchanged (re-resolved and re-verified; nothing published)\n", version)
			return 0
		}
	}
	files := make([]publication.Staged, 0, len(sources))
	for index := range sources {
		raw, err := os.ReadFile(sources[index])
		if err != nil {
			return finish(r.fail("%v", err))
		}
		relative, err := filepath.Rel(root, destinations[index])
		if err != nil {
			return finish(r.fail("%v", err))
		}
		files = append(files, publication.Staged{Path: relative, Raw: raw})
	}
	reportLines := []string{
		fmt.Sprintf("chrome-devtools-mcp@%s: published %s inputs and %s", version, InputsRelative, BundleRelative),
		"",
		"Review before committing:",
		"  git diff -- examples/layers/chrome-devtools",
		"  bash script/test/contracts.sh",
		"  bash script/test/chrome-example.sh",
	}
	if version != LauncherArgvVersion {
		reportLines = append(reportLines,
			fmt.Sprintf("warning: the wrapper will refuse agent-vm's npx -y chrome-devtools-mcp@%s until", LauncherArgvVersion),
			"agent-vm changes its argv; coordinate before merging.")
	}
	// The publication owns every window from here; this program's pre-publication
	// signal channel must not answer a publication-phase signal.
	signal.Stop(r.signals)
	preCleanup = false
	request := publication.Request{
		Root:       root,
		TempRoot:   os.Getenv("TMPDIR"),
		TempPrefix: "chrome-mcp-upgrade.",
		Stderr:     r.stderrFile,
		Report:     publication.Report{To: r.stdout, Lines: reportLines},
		Owner:      work,
		Files:      files,
	}
	publish := options.Publish
	if publish == nil {
		publish = publication.Publish
	}
	return publish(request)
}

func resolveRoot(root string) (string, error) {
	if root == "" {
		working, err := os.Getwd()
		if err != nil {
			return "", err
		}
		root = working
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	if info, err := os.Stat(absolute); err != nil || !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", root)
	}
	return absolute, nil
}

type messageError string

func (m messageError) Error() string { return string(m) }

func baseImage(example string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(example, "Dockerfile"))
	if err != nil {
		return "", err
	}
	line := strings.SplitN(string(raw), "\n", 2)[0]
	if !strings.HasPrefix(line, "ARG BASE_IMAGE=") {
		return "", messageError("Dockerfile line 1 must be ARG BASE_IMAGE=ghcr.io/gregwebs/agent-vm-standard@sha256:<64 hex>")
	}
	return strings.TrimPrefix(line, "ARG BASE_IMAGE="), nil
}

func loadProvenance(path string) (identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return identity{}, err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "CHROME_MCP_") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if found {
			values[name] = strings.TrimSpace(value)
		}
	}
	result := identity{
		Repo: values["CHROME_MCP_TRUSTED_REPO"], Workflow: values["CHROME_MCP_TRUSTED_WORKFLOW"],
		Issuer: values["CHROME_MCP_TRUSTED_ISSUER"], SLSA: values["CHROME_MCP_SLSA"],
		Registry: values["CHROME_MCP_REGISTRY"],
	}
	if result.Repo == "" || result.Workflow == "" || result.Issuer == "" || result.SLSA == "" || result.Registry == "" {
		return identity{}, errors.New("chrome-mcp-provenance.sh is missing a trusted identity constant")
	}
	return result, nil
}

func distTagsLatest(raw string) (string, bool) {
	var document map[string]any
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		return "", false
	}
	tags, ok := document["dist-tags"].(map[string]any)
	if !ok {
		return "", false
	}
	latest, ok := tags["latest"].(string)
	if !ok || latest == "" {
		return "", false
	}
	return latest, true
}

func renderPins(stage string) ([]byte, error) {
	var out bytes.Buffer
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"} {
		raw, err := os.ReadFile(filepath.Join(stage, name))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		_, _ = fmt.Fprintf(&out, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	return out.Bytes(), nil
}

func lockIntegrityHex(lock string) (string, error) {
	raw, err := os.ReadFile(lock)
	if err != nil {
		return "", err
	}
	matches := integrityPattern.FindAllSubmatch(raw, -1)
	if len(matches) == 0 {
		return "", fmt.Errorf("no sha512 integrity in %s", lock)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("more than one sha512 integrity in %s", lock)
	}
	decoded, err := base64.StdEncoding.DecodeString(string(matches[0][1]))
	if err != nil {
		return "", fmt.Errorf("invalid sha512 integrity in %s", lock)
	}
	return hex.EncodeToString(decoded), nil
}

func extractBundle(raw []byte, slsa, version string) ([]byte, error) {
	parsed, err := document.ParsePlainJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("expected exactly one SLSA provenance attestation for chrome-devtools-mcp@%s, found 0", version)
	}
	attestations := parsed.Get("attestations")
	if attestations.Kind() != document.Sequence {
		return nil, fmt.Errorf("expected exactly one SLSA provenance attestation for chrome-devtools-mcp@%s, found 0", version)
	}
	matches := []document.Value{}
	for _, item := range attestations.Items() {
		predicate, ok := item.Get("predicateType").Text()
		if !ok {
			continue
		}
		text, ok := predicate.UTF8()
		if !ok || text != slsa {
			continue
		}
		matches = append(matches, item)
	}
	if len(matches) != 1 {
		return nil, fmt.Errorf("expected exactly one SLSA provenance attestation for chrome-devtools-mcp@%s, found %d", version, len(matches))
	}
	bundle := matches[0].Get("bundle")
	if bundle.Kind() == document.Undefined {
		return nil, fmt.Errorf("expected exactly one SLSA provenance attestation for chrome-devtools-mcp@%s, found %d", version, len(matches))
	}
	return append(bundle.AppendJS(nil), '\n'), nil
}

func (r *runner) verifyAttestation(provenance identity, version, digestHex, work, ghDirectory, tarball, bundle, verifyJSON string) int {
	env := []string{}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST",
			"GH_CONFIG_DIR", "GH_PROMPT_DISABLED", "GH_NO_UPDATE_NOTIFIER":
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "GH_CONFIG_DIR="+ghDirectory, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	argv := []string{"gh", "attestation", "verify", tarball, "--bundle", bundle, "--digest-alg", "sha512",
		"--repo", provenance.Repo, "--signer-workflow", provenance.Workflow,
		"--source-ref", "refs/tags/chrome-devtools-mcp-v" + version,
		"--cert-oidc-issuer", provenance.Issuer, "--deny-self-hosted-runners", "--format", "json"}
	file, err := os.Create(verifyJSON)
	if err != nil {
		return r.fail("%v", err)
	}
	_, _, status := runWithEnvCaptureFile("", 180*time.Second, env, file, r.stderr, argv...)
	if closeErr := file.Close(); closeErr != nil && status == 0 {
		status = 1
	}
	if status != 0 {
		return r.fail("chrome-devtools-mcp@%s: provenance does not verify under the trusted identity", version)
	}
	raw, err := os.ReadFile(verifyJSON)
	if err != nil {
		return r.fail("%v", err)
	}
	var statements []struct {
		VerificationResult struct {
			Statement struct {
				PredicateType string `json:"predicateType"`
				Subject       []struct {
					Name   string            `json:"name"`
					Digest map[string]string `json:"digest"`
				} `json:"subject"`
			} `json:"statement"`
		} `json:"verificationResult"`
	}
	if err := json.Unmarshal(raw, &statements); err != nil || len(statements) != 1 {
		return r.fail("chrome-devtools-mcp@%s: verified statement does not name the locked tarball", version)
	}
	statement := statements[0].VerificationResult.Statement
	expectedName := "pkg:npm/chrome-devtools-mcp@" + version
	if statement.PredicateType != provenance.SLSA || len(statement.Subject) != 1 ||
		statement.Subject[0].Name != expectedName ||
		statement.Subject[0].Digest["sha512"] != digestHex {
		return r.fail("chrome-devtools-mcp@%s: verified statement does not name the locked tarball", version)
	}
	return 0
}

func removeContainer(cid string) error {
	if cid == "" {
		return nil
	}
	command := exec.Command("docker", "rm", "-f", cid)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	return command.Run()
}

func copyTree(source, destination string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(destination, entry.Name()), raw, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func runSilentCheck(helper, dir string) int {
	command := exec.Command("sh", helper, "check", dir)
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return 1
	}
	return 0
}

func runCapture(dir string, timeout time.Duration, argv ...string) (string, string, int) {
	return runWithEnvCaptureFile(dir, timeout, nil, nil, nil, argv...)
}

func runWithEnvCaptureFile(dir string, timeout time.Duration, env []string, stdoutFile *os.File, stderrWriter io.Writer, argv ...string) (string, string, int) {
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Dir = dir
	if env != nil {
		command.Env = env
	}
	var stdout, stderr bytes.Buffer
	if stdoutFile != nil {
		command.Stdout = stdoutFile
	} else {
		command.Stdout = &stdout
	}
	if stderrWriter != nil {
		command.Stderr = stderrWriter
	} else {
		command.Stderr = &stderr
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
	if ctx.Err() == context.DeadlineExceeded {
		status = 124
	}
	return stdout.String(), stderr.String(), status
}

func (r *runner) checkSignal() int {
	select {
	case received := <-r.signals:
		return 128 + signalNumber(received)
	default:
		return 0
	}
}

func signalNumber(received os.Signal) int {
	if number, ok := received.(syscall.Signal); ok {
		return int(number)
	}
	return int(syscall.SIGINT)
}

// runResolve runs `docker start -a` bounded by 900 seconds with the signal
// channel live: a signal ends the child group and reports the signal number so
// the caller can remove the resolve container before exiting 128+N.
func (r *runner) runResolve(cid, logPath string) (int, int) {
	file, err := os.Create(logPath)
	if err != nil {
		return 1, 0
	}
	defer func() { _ = file.Close() }()
	command := exec.Command("docker", "start", "-a", cid)
	command.Stdout = file
	command.Stderr = file
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		return 1, 0
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	timer := time.NewTimer(900 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil {
			return 0, 0
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), 0
		}
		return 1, 0
	case received := <-r.signals:
		number := signalNumber(received)
		if command.Process != nil {
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGTERM)
			time.Sleep(100 * time.Millisecond)
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return 0, number
	case <-timer.C:
		if command.Process != nil {
			_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return 124, 0
	}
}
