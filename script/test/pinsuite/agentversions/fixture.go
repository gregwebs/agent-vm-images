package agentversions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	defaultCodex        = `{"tag_name":"rust-v0.30.0"}`
	defaultOpencode     = "2.2.3"
	defaultClaude       = "1.0.100"
	defaultCopilot      = "0.1.30"
	fixtureOldCodex     = "rust-v0.29.9"
	defaultCodexRelease = "rust-v0.30.0"
	fixtureOldOpencode  = "v2.2.2"
	fixtureOldClaude    = "1.0.99"
	fixtureOldCopilot   = "0.1.29"
	fixtureOldAgy       = "1.4.10"
	defaultAgyRelease   = "1.4.11"
)

var (
	repoRoot     string
	suiteRoot    string
	stubsBinary  string
	stubsDir     string
	jqDir        string
	goDir        string
	goModCache   string
	claudeSigner string
)

type fixtureCacheEntry struct {
	dir string
	err error
}

var (
	cacheMutex sync.Mutex
	cache      = map[string]fixtureCacheEntry{}
)

func runAvmTest(t *testing.T, key, dirName string, arguments func(dir string) []string) string {
	t.Helper()
	cacheMutex.Lock()
	defer cacheMutex.Unlock()
	if entry, present := cache[key]; present {
		if entry.err != nil {
			t.Fatal(entry.err)
		}
		return entry.dir
	}
	dir := filepath.Join(suiteRoot, "fixtures", dirName)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"/bin/bash", filepath.Join(repoRoot, "script", "dev", "avm-test.sh")}, arguments(dir)...)
	result := harness.Run(t, harness.Spec{Argv: argv, Dir: repoRoot})
	if result.Status != 0 {
		cache[key] = fixtureCacheEntry{err: fmt.Errorf("cannot build fixture %s: %s", key, result.Report())}
		t.Fatal(cache[key].err)
	}
	cache[key] = fixtureCacheEntry{dir: dir}
	return dir
}

func agyFixture(t *testing.T, version string) string {
	t.Helper()
	return runAvmTest(t, "agy\x00"+version, "agy-"+version, func(dir string) []string {
		return []string{"write-fixture", "--tool", "agy", "--dir", dir, "--version", version}
	})
}

func claudeFixture(t *testing.T, version string) string {
	t.Helper()
	return runAvmTest(t, "claude\x00"+version, "claude-"+version, func(dir string) []string {
		return []string{"write-fixture", "--tool", "claude", "--dir", dir, "--version", version, "--signer", claudeSigner}
	})
}

func codexNativeBody(release string) []byte {
	version := strings.TrimPrefix(release, "rust-v")
	return []byte(fmt.Sprintf("printf \"codex-cli %s\\n\"\n", version))
}

func codexInstallerFixture(t *testing.T, release string, body []byte) string {
	t.Helper()
	sum := sha256Bytes(body)
	key := "codex\x00" + release + "\x00" + sum
	cacheMutex.Lock()
	if entry, present := cache[key]; present {
		cacheMutex.Unlock()
		if entry.err != nil {
			t.Fatal(entry.err)
		}
		return entry.dir
	}
	cacheMutex.Unlock()
	nativeDir := filepath.Join(suiteRoot, "native")
	if err := os.MkdirAll(nativeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nativePath := filepath.Join(nativeDir, sum[:16]+".sh")
	harness.WriteFileMode(t, nativePath, body, 0o755)
	return runAvmTest(t, key, "codex-"+release+"-"+sum[:8], func(dir string) []string {
		return []string{"write-installer-fixture", "--tool", "codex", "--dir", dir,
			"--release", release, "--target", "x86_64-unknown-linux-musl", "--native-script", nativePath}
	})
}

func sha256Bytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func shQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

type Case struct {
	t                   *testing.T
	root                string
	repo                string
	home                string
	args                []string
	env                 map[string]string
	servedCodexRelease  string
	servedAgyRelease    string
	servedClaudeRelease string
	agyCommitted        string
	runStartDay         string
	runEndDay           string
	status              int
	stdout              string
	stderr              string
	combined            string
}

func newCase(t *testing.T, name string) *Case {
	t.Helper()
	root := harness.TempDir(t, name+".")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Case{
		t:    t,
		root: root,
		home: home,
		env: map[string]string{
			"STUB_CODEX":                   defaultCodex,
			"STUB_OPENCODE":                defaultOpencode,
			"STUB_CLAUDE":                  fixtureOldClaude,
			"STUB_COPILOT":                 defaultCopilot,
			"STUB_CODEX_TIME":              "",
			"STUB_OPENCODE_TIME":           "",
			"STUB_CLAUDE_TIME":             "",
			"STUB_COPILOT_TIME":            "",
			"STUB_AGY_AMD64":               "",
			"STUB_AGY_ARM64":               "",
			"STUB_CURL_FAIL":               "",
			"STUB_NPM_FAIL":                "",
			"GH_TOKEN":                     "",
			"GITHUB_ACTIONS":               "",
			"GITHUB_OUTPUT":                "",
			"FIXTURE_CODEX_STAGE_SNAPSHOT": "",
		},
	}
	harness.WriteFile(c.t, filepath.Join(root, "log"), nil)
	harness.WriteFile(c.t, filepath.Join(root, "violations"), nil)
	c.servedCodexRelease = defaultCodexRelease
	c.servedAgyRelease = fixtureOldAgy
	c.servedClaudeRelease = fixtureOldClaude
	c.resetFixture()
	c.writeCodexAssets(c.servedCodexRelease, nil)
	c.writeAgyAssets(c.servedAgyRelease)
	c.serveClaude(c.servedClaudeRelease)
	c.args = []string{"--write", "--repo-root", c.repo, "--cosign", filepath.Join(stubsDir, "cosign")}
	return c
}

func (c *Case) writeDockerfile(tool string, lines ...string) {
	c.t.Helper()
	dir := filepath.Join(c.repo, "images", "standard")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.t.Fatal(err)
	}
	path := filepath.Join(dir, "Dockerfile")
	argument := "AGENT_VERSION_" + strings.ToUpper(tool)
	var existing []string
	if raw, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "ARG "+argument+"=") {
				continue
			}
			existing = append(existing, line)
		}
	}
	existing = append(existing, lines...)
	body := strings.Join(existing, "\n") + "\n"
	harness.WriteFile(c.t, path, []byte(body))
}

func (c *Case) resetFixture() {
	c.t.Helper()
	repo := filepath.Join(c.root, "repo")
	if err := os.RemoveAll(repo); err != nil {
		c.t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		c.t.Fatal(err)
	}
	c.repo = repo
	c.writeDockerfile("codex", "ARG AGENT_VERSION_CODEX="+fixtureOldCodex)
	c.writeDockerfile("opencode", "ARG AGENT_VERSION_OPENCODE="+fixtureOldOpencode)
	c.writeDockerfile("claude", "ARG AGENT_VERSION_CLAUDE="+fixtureOldClaude)
	c.writeDockerfile("copilot", "ARG AGENT_VERSION_COPILOT="+fixtureOldCopilot)
	c.writeDockerfile("agy", "ARG AGENT_VERSION_AGY="+fixtureOldAgy)
	dockerfile := filepath.Join(repo, "images", "standard", "Dockerfile")
	handle, err := os.OpenFile(dockerfile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		c.t.Fatal(err)
	}
	_, _ = handle.WriteString("LABEL org.agent-vm.version.pi=\"${AGENT_VERSION_PI:-0.87.1}\"\n")
	_ = handle.Close()
	harness.CopyFile(c.t, filepath.Join(repoRoot, "images", "pnpm", "pin.json"), filepath.Join(repo, "images", "pnpm", "pin.json"))
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"} {
		harness.CopyFile(c.t, filepath.Join(repoRoot, "images", "tools", "dsh", name), filepath.Join(repo, "images", "tools", "dsh", name))
	}
	if err := os.MkdirAll(filepath.Join(repo, "images", "tools", "codex"), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "script", "dev"), 0o755); err != nil {
		c.t.Fatal(err)
	}
	codexCommitted := codexInstallerFixture(c.t, fixtureOldCodex, codexNativeBody(fixtureOldCodex))
	harness.CopyTree(c.t, filepath.Join(codexCommitted, "source"), filepath.Join(c.root, "codex-committed", "source"))
	harness.CopyFile(c.t, filepath.Join(codexCommitted, "source", "pin.json"), filepath.Join(repo, "images", "tools", "codex", "pin.json"))
	harness.CopyTree(c.t, filepath.Join(codexCommitted, "source", "evidence"), filepath.Join(repo, "images", "tools", "codex", "evidence"))
	c.writeCodexWriter()
	agyCommitted := filepath.Join(agyFixture(c.t, fixtureOldAgy), "source", "images", "tools", "agy")
	c.agyCommitted = agyCommitted
	if err := os.MkdirAll(filepath.Join(repo, "images", "tools", "agy"), 0o755); err != nil {
		c.t.Fatal(err)
	}
	harness.CopyFile(c.t, filepath.Join(agyCommitted, "pin.json"), filepath.Join(repo, "images", "tools", "agy", "pin.json"))
	harness.CopyTree(c.t, filepath.Join(agyCommitted, "evidence"), filepath.Join(repo, "images", "tools", "agy", "evidence"))
	c.writeAgyWriter()
	claudeCommitted := filepath.Join(claudeFixture(c.t, fixtureOldClaude), "closure")
	if err := os.MkdirAll(filepath.Join(repo, "images", "tools", "claude"), 0o755); err != nil {
		c.t.Fatal(err)
	}
	harness.CopyFile(c.t, filepath.Join(claudeCommitted, "pin.json"), filepath.Join(repo, "images", "tools", "claude", "pin.json"))
	harness.CopyFile(c.t, filepath.Join(claudeCommitted, "claude-code-release-key.asc"), filepath.Join(repo, "images", "tools", "claude", "claude-code-release-key.asc"))
	harness.CopyTree(c.t, filepath.Join(claudeCommitted, "evidence"), filepath.Join(repo, "images", "tools", "claude", "evidence"))
	if err := os.RemoveAll(filepath.Join(c.root, "claude-committed")); err != nil {
		c.t.Fatal(err)
	}
	harness.CopyTree(c.t, claudeCommitted, filepath.Join(c.root, "claude-committed"))
	c.writeClaudeWriter()
	harness.CopyFile(c.t, dockerfile, filepath.Join(c.root, "original"))
	handle, err = os.OpenFile(dockerfile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		c.t.Fatal(err)
	}
	_, _ = handle.WriteString("LABEL org.agent-vm.version.codex=\"${AGENT_VERSION_CODEX}\"\n")
	_, _ = handle.WriteString("LABEL org.agent-vm.version.agy=\"${AGENT_VERSION_AGY}\"\n")
	_, _ = handle.WriteString("LABEL org.agent-vm.version.claude=\"${AGENT_VERSION_CLAUDE}\"\n")
	_ = handle.Close()
	harness.CopyFile(c.t, dockerfile, filepath.Join(c.root, "original"))
}

func (c *Case) writeCodexWriter() {
	c.t.Helper()
	script := "#!/usr/bin/env bash\n" +
		"set -u\n" +
		"stage=\n" +
		"previous=\n" +
		"for argument in \"$@\"; do\n" +
		"    if [ \"$previous\" = --stage-dir ]; then stage=$argument; fi\n" +
		"    previous=$argument\n" +
		"done\n" +
		"status=0\n" +
		"bash " + shQuote(filepath.Join(repoRoot, "script", "dev", "pin-codex.sh")) +
		" --fixture-upstream " + shQuote(filepath.Join(c.root, "codex-upstream")) + " \"$@\" || status=$?\n" +
		"if [ -n \"${FIXTURE_CODEX_STAGE_SNAPSHOT:-}\" ] && [ -n \"$stage\" ] && [ -f \"$stage/Dockerfile\" ]; then\n" +
		"    cp \"$stage/Dockerfile\" \"$FIXTURE_CODEX_STAGE_SNAPSHOT\"\n" +
		"fi\n" +
		"exit \"$status\"\n"
	harness.WriteFileMode(c.t, filepath.Join(c.repo, "script", "dev", "pin-codex.sh"), []byte(script), 0o755)
}

func (c *Case) writeAgyWriter() {
	c.t.Helper()
	script := "#!/usr/bin/env bash\nexec bash " + shQuote(filepath.Join(repoRoot, "script", "dev", "pin-agy.sh")) +
		" --fixture-upstream " + shQuote(filepath.Join(c.root, "agy-upstream")) + " \"$@\"\n"
	harness.WriteFileMode(c.t, filepath.Join(c.repo, "script", "dev", "pin-agy.sh"), []byte(script), 0o755)
}

func (c *Case) writeClaudeWriter() {
	c.t.Helper()
	fingerprint := strings.TrimSpace(string(harness.ReadFile(c.t, filepath.Join(claudeSigner, "fingerprint"))))
	script := "#!/usr/bin/env bash\nexec bash " + shQuote(filepath.Join(repoRoot, "script", "dev", "pin-claude.sh")) +
		" --fixture-upstream " + shQuote(filepath.Join(c.root, "claude-upstream")) +
		" --signer " + shQuote(fingerprint) + " \"$@\"\n"
	harness.WriteFileMode(c.t, filepath.Join(c.repo, "script", "dev", "pin-claude.sh"), []byte(script), 0o755)
}

func (c *Case) writeCodexAssets(release string, body []byte) {
	c.t.Helper()
	if body == nil {
		body = codexNativeBody(release)
		harness.WriteFile(c.t, filepath.Join(c.root, "codex-native.sh"), body)
	}
	c.servedCodexRelease = release
	source := codexInstallerFixture(c.t, release, body)
	assets := filepath.Join(c.root, "codex-assets")
	if err := os.RemoveAll(assets); err != nil {
		c.t.Fatal(err)
	}
	harness.CopyTree(c.t, source, assets)
	upstream := filepath.Join(c.root, "codex-upstream")
	if err := os.RemoveAll(upstream); err != nil {
		c.t.Fatal(err)
	}
	harness.CopyTree(c.t, filepath.Join(assets, "upstream"), upstream)
}

func (c *Case) writeAgyAssets(version string) {
	c.t.Helper()
	c.servedAgyRelease = version
	fixture := agyFixture(c.t, version)
	upstream := filepath.Join(c.root, "agy-upstream")
	if err := os.RemoveAll(upstream); err != nil {
		c.t.Fatal(err)
	}
	manifests := filepath.Join(upstream, "antigravity-cli-auto-updater-974169037036.us-central1.run.app", "manifests")
	releaseTags := filepath.Join(upstream, "api.github.com", "repos", "google-antigravity", "antigravity-cli", "releases", "tags")
	download := filepath.Join(upstream, "github.com", "google-antigravity", "antigravity-cli", "releases", "download", version)
	for _, dir := range []string{manifests, releaseTags, download} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			c.t.Fatal(err)
		}
	}
	for _, name := range []string{"linux_amd64.json", "linux_arm64.json"} {
		harness.CopyFile(c.t, filepath.Join(fixture, "assets", name), filepath.Join(manifests, name))
	}
	harness.CopyFile(c.t, filepath.Join(fixture, "assets", "release.json"), filepath.Join(releaseTags, version))
	for _, name := range []string{"agy_cli_linux_x64.tar.gz", "agy_cli_linux_arm64.tar.gz"} {
		harness.CopyFile(c.t, filepath.Join(fixture, "assets", name), filepath.Join(download, name))
	}
	c.env["STUB_AGY_AMD64"] = string(harness.ReadFile(c.t, filepath.Join(fixture, "assets", "linux_amd64.json")))
	c.env["STUB_AGY_ARM64"] = string(harness.ReadFile(c.t, filepath.Join(fixture, "assets", "linux_arm64.json")))
}

func (c *Case) serveClaude(version string) {
	c.t.Helper()
	c.servedClaudeRelease = version
	fixture := claudeFixture(c.t, version)
	upstream := filepath.Join(c.root, "claude-upstream")
	if err := os.RemoveAll(upstream); err != nil {
		c.t.Fatal(err)
	}
	harness.CopyTree(c.t, filepath.Join(fixture, "upstream"), upstream)
}

func (c *Case) run() int {
	c.t.Helper()
	env := map[string]string{
		"PATH":                         stubsDir + ":" + jqDir + ":" + goDir + ":/usr/bin:/bin",
		"HOME":                         c.home,
		"TMPDIR":                       c.root,
		"GOCACHE":                      filepath.Join(suiteRoot, "gocache"),
		"GOMODCACHE":                   goModCache,
		"STUB_LOG":                     filepath.Join(c.root, "log"),
		"STUB_VIOLATIONS":              filepath.Join(c.root, "violations"),
		"STUB_AGY_AMD64":               c.env["STUB_AGY_AMD64"],
		"STUB_AGY_ARM64":               c.env["STUB_AGY_ARM64"],
		"FIXTURE_CODEX_STAGE_SNAPSHOT": c.env["FIXTURE_CODEX_STAGE_SNAPSHOT"],
	}
	for _, key := range []string{
		"STUB_CODEX", "STUB_OPENCODE", "STUB_CLAUDE", "STUB_COPILOT",
		"STUB_CODEX_TIME", "STUB_OPENCODE_TIME", "STUB_CLAUDE_TIME", "STUB_COPILOT_TIME",
		"STUB_CURL_FAIL", "STUB_NPM_FAIL", "GH_TOKEN", "GITHUB_ACTIONS", "GITHUB_OUTPUT",
	} {
		env[key] = c.env[key]
	}
	harness.WriteFile(c.t, filepath.Join(c.root, "violations"), nil)
	argv := append([]string{"/bin/bash", filepath.Join(repoRoot, "script", "build", "agent-versions.sh")}, c.args...)
	c.runStartDay = time.Now().UTC().Format("2006-01-02")
	result := harness.Run(c.t, harness.Spec{
		Clean:    true,
		Combined: false,
		Dir:      repoRoot,
		Env:      env,
		Argv:     argv,
	})
	c.runEndDay = time.Now().UTC().Format("2006-01-02")
	c.status = result.Status
	c.stdout = result.Stdout
	c.stderr = result.Stderr
	c.combined = c.stdout + "\n" + c.stderr
	harness.WriteFile(c.t, filepath.Join(c.root, "stderr"), []byte(c.stderr))
	for _, relative := range []string{
		"images/pnpm/pin.json",
		"images/tools/dsh/package.json",
		"images/tools/dsh/pnpm-lock.yaml",
		"images/tools/dsh/pnpm-workspace.yaml",
		"images/tools/dsh/pnpm-inputs.sha256",
	} {
		if !bytes.Equal(harness.ReadFile(c.t, filepath.Join(repoRoot, relative)), harness.ReadFile(c.t, filepath.Join(c.repo, relative))) {
			c.t.Fatalf("agent bump changed %s", relative)
		}
	}
	if err := stubViolationError(filepath.Join(c.root, "violations")); err != nil {
		c.t.Fatalf("stub violation: %v\n%s", err, c.combined)
	}
	return c.status
}

func stubViolationError(path string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *Case) assertContains(output, needle string) {
	c.t.Helper()
	if !strings.Contains(output, needle) {
		c.t.Fatalf("expected output to contain: %s (got: %s)", needle, output)
	}
}

func (c *Case) assertNotContains(output, needle string) {
	c.t.Helper()
	if strings.Contains(output, needle) {
		c.t.Fatalf("expected output NOT to contain: %s (got: %s)", needle, output)
	}
}

func (c *Case) assertStatusFail() {
	c.t.Helper()
	if c.status == 0 {
		c.t.Fatalf("expected failure, got success: %s", c.combined)
	}
}

func (c *Case) assertLogEmpty() {
	c.t.Helper()
	body := harness.ReadFile(c.t, filepath.Join(c.root, "log"))
	if len(body) != 0 {
		c.t.Fatalf("expected no network query, got: %s", body)
	}
}

func (c *Case) assertArgRewritten(tool, value string) {
	c.t.Helper()
	file := filepath.Join(c.repo, "images", "standard", "Dockerfile")
	wanted := "ARG AGENT_VERSION_" + strings.ToUpper(tool) + "=" + value
	raw := string(harness.ReadFile(c.t, file))
	count := 0
	for _, line := range strings.Split(strings.TrimRight(raw, "\n"), "\n") {
		if line == wanted {
			count++
		}
	}
	if count != 1 {
		c.t.Fatalf("%s: expected exactly one exact ARG line, found %d in %s", tool, count, raw)
	}
}

func (c *Case) assertDockerfileHasLine(line string) {
	c.t.Helper()
	raw := string(harness.ReadFile(c.t, filepath.Join(c.repo, "images", "standard", "Dockerfile")))
	for _, candidate := range strings.Split(strings.TrimRight(raw, "\n"), "\n") {
		if candidate == line {
			return
		}
	}
	c.t.Fatalf("Dockerfile does not contain line %q:\n%s", line, raw)
}

func (c *Case) assertDockerfileNotHasLine(line string) {
	c.t.Helper()
	raw := string(harness.ReadFile(c.t, filepath.Join(c.repo, "images", "standard", "Dockerfile")))
	for _, candidate := range strings.Split(strings.TrimRight(raw, "\n"), "\n") {
		if candidate == line {
			c.t.Fatalf("Dockerfile contains line %q:\n%s", line, raw)
		}
	}
}

func (c *Case) assertCodexUnchanged() {
	c.t.Helper()
	for _, relative := range []string{
		"pin.json",
		"evidence/release.json",
		"evidence/codex-package_SHA256SUMS",
		"evidence/codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore",
		"evidence/codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore",
	} {
		if !bytes.Equal(
			harness.ReadFile(c.t, filepath.Join(c.root, "codex-committed", "source", relative)),
			harness.ReadFile(c.t, filepath.Join(c.repo, "images", "tools", "codex", relative))) {
			c.t.Fatalf("a refused run changed images/tools/codex/%s", relative)
		}
	}
}

func (c *Case) assertClaudeUnchanged() {
	c.t.Helper()
	for _, relative := range []string{"pin.json", "evidence/manifest.json", "evidence/manifest.json.sig", "claude-code-release-key.asc"} {
		if !bytes.Equal(
			harness.ReadFile(c.t, filepath.Join(c.root, "claude-committed", relative)),
			harness.ReadFile(c.t, filepath.Join(c.repo, "images", "tools", "claude", relative))) {
			c.t.Fatalf("a refused run changed images/tools/claude/%s", relative)
		}
	}
	c.assertDockerfileHasLine("ARG AGENT_VERSION_CLAUDE=" + fixtureOldClaude)
}

func (c *Case) assertAgyUnchanged() {
	c.t.Helper()
	for _, relative := range []string{"pin.json", "evidence/release.json", "evidence/manifest-linux-amd64.json", "evidence/manifest-linux-arm64.json"} {
		if !bytes.Equal(
			harness.ReadFile(c.t, filepath.Join(c.agyCommitted, relative)),
			harness.ReadFile(c.t, filepath.Join(c.repo, "images", "tools", "agy", relative))) {
			c.t.Fatalf("a refused run changed images/tools/agy/%s", relative)
		}
	}
	c.assertDockerfileHasLine("ARG AGENT_VERSION_AGY=" + fixtureOldAgy)
}

func (c *Case) assertAgyPublished(version string) {
	c.t.Helper()
	fixture := filepath.Join(agyFixture(c.t, version), "source", "images", "tools", "agy")
	for _, relative := range []string{"pin.json", "evidence/release.json", "evidence/manifest-linux-amd64.json", "evidence/manifest-linux-arm64.json"} {
		expected := harness.ReadFile(c.t, filepath.Join(fixture, relative))
		published := harness.ReadFile(c.t, filepath.Join(c.repo, "images", "tools", "agy", relative))
		if relative == "pin.json" {
			_, expected = normalizePinDate(c.t, expected, "the reviewed "+version+" agy pin")
			var stamped string
			stamped, published = normalizePinDate(c.t, published, "the published "+version+" agy pin")
			if !bytes.Equal(expected, published) {
				c.t.Fatalf("the published agy closure differs from the reviewed %s bytes: %s", version, relative)
			}
			if stamped != c.runStartDay && stamped != c.runEndDay {
				c.t.Fatalf("the published agy pin is stamped %s, not the UTC date of the run (%s..%s)",
					stamped, c.runStartDay, c.runEndDay)
			}
			continue
		}
		if !bytes.Equal(expected, published) {
			c.t.Fatalf("the published agy closure differs from the reviewed %s bytes: %s", version, relative)
		}
	}
}

// normalizePinDate blanks the volatile verified_on date so two pins can be compared
// byte for byte across a UTC midnight rollover. The published date is returned for
// the caller to check against the run's own UTC dates.
func normalizePinDate(t *testing.T, raw []byte, what string) (string, []byte) {
	t.Helper()
	var pin struct {
		Authentication struct {
			VerifiedOn string `json:"verified_on"`
		} `json:"authentication"`
	}
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatalf("%s is not JSON: %v", what, err)
	}
	if pin.Authentication.VerifiedOn == "" {
		t.Fatalf("%s carries no authentication.verified_on date", what)
	}
	field := []byte(fmt.Sprintf(`"verified_on": %q`, pin.Authentication.VerifiedOn))
	if count := bytes.Count(raw, field); count != 1 {
		t.Fatalf("%s carries %d %q fields", what, count, field)
	}
	return pin.Authentication.VerifiedOn, bytes.Replace(raw, field, []byte(`"verified_on": "<date>"`), 1)
}

func (c *Case) assertAllArgsUnchanged() {
	c.t.Helper()
	c.assertDockerfileHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	c.assertDockerfileHasLine("ARG AGENT_VERSION_OPENCODE=" + fixtureOldOpencode)
	c.assertDockerfileHasLine("ARG AGENT_VERSION_CLAUDE=" + fixtureOldClaude)
	c.assertDockerfileHasLine("ARG AGENT_VERSION_COPILOT=" + fixtureOldCopilot)
	c.assertAgyUnchanged()
	c.assertClaudeUnchanged()
}

func (c *Case) copyFileMode(source, destination string) {
	c.t.Helper()
	info, err := os.Stat(source)
	if err != nil {
		c.t.Fatalf("cannot read the mode of %s", source)
	}
	body := harness.ReadFile(c.t, source)
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(destination, body, info.Mode().Perm()); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Chmod(destination, info.Mode().Perm()); err != nil {
		c.t.Fatal(err)
	}
}

func requireSameMode(left, right, what string) error {
	leftInfo, err := os.Stat(left)
	if err != nil {
		return fmt.Errorf("cannot read the mode of %s", left)
	}
	rightInfo, err := os.Stat(right)
	if err != nil {
		return fmt.Errorf("cannot read the mode of %s", right)
	}
	if leftInfo.Mode().Perm() != rightInfo.Mode().Perm() {
		return fmt.Errorf("%s (%s vs %s)", what,
			strconv.FormatUint(uint64(leftInfo.Mode().Perm()), 8),
			strconv.FormatUint(uint64(rightInfo.Mode().Perm()), 8))
	}
	return nil
}

func (c *Case) requireSameMode(left, right, what string) {
	c.t.Helper()
	if err := requireSameMode(left, right, what); err != nil {
		c.t.Fatal(err)
	}
}

var codexTracked = []string{
	"images/standard/Dockerfile",
	"images/tools/codex/pin.json",
	"images/tools/codex/evidence/release.json",
	"images/tools/codex/evidence/codex-package_SHA256SUMS",
	"images/tools/codex/evidence/codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore",
	"images/tools/codex/evidence/codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore",
}

var agyDestinations = []string{
	"images/tools/agy/pin.json",
	"images/standard/Dockerfile",
	"images/tools/agy/evidence/release.json",
	"images/tools/agy/evidence/manifest-linux-amd64.json",
	"images/tools/agy/evidence/manifest-linux-arm64.json",
}

var claudeTracked = []string{
	"images/tools/claude/pin.json",
	"images/tools/claude/evidence/manifest.json",
	"images/tools/claude/evidence/manifest.json.sig",
	"images/tools/claude/claude-code-release-key.asc",
}

func flatName(relative string) string {
	return strings.ReplaceAll(relative, "/", "_")
}

func (c *Case) snapshotPaths(directory string, paths []string) {
	c.t.Helper()
	if err := os.MkdirAll(directory, 0o755); err != nil {
		c.t.Fatal(err)
	}
	for _, relative := range paths {
		c.copyFileMode(filepath.Join(c.repo, relative), filepath.Join(directory, flatName(relative)))
	}
}

func (c *Case) comparePaths(directory string, paths []string, label string) {
	c.t.Helper()
	for _, relative := range paths {
		snapshot := filepath.Join(directory, flatName(relative))
		current := filepath.Join(c.repo, relative)
		if !bytes.Equal(harness.ReadFile(c.t, snapshot), harness.ReadFile(c.t, current)) {
			c.t.Fatalf("%s: %s does not match the pre-publication snapshot", label, relative)
		}
		c.requireSameMode(snapshot, current, label+": "+relative+" mode changed")
	}
}

func (c *Case) codexSnapshot(directory string) { c.snapshotPaths(directory, codexTracked) }
func (c *Case) codexCompareSnapshot(directory, label string) {
	c.comparePaths(directory, codexTracked, label)
}
func (c *Case) agySnapshot(directory string) { c.snapshotPaths(directory, agyDestinations) }
func (c *Case) agyCompareSnapshot(directory, label string) {
	c.comparePaths(directory, agyDestinations, label)
}
func (c *Case) claudeSnapshot(directory string) { c.snapshotPaths(directory, claudeTracked) }
func (c *Case) claudeCompareSnapshot(directory, label string) {
	c.comparePaths(directory, claudeTracked, label)
}

func (c *Case) stubWriter(tool, status string) {
	c.t.Helper()
	body := "#!/usr/bin/env bash\nexit " + status + "\n"
	harness.WriteFileMode(c.t, filepath.Join(c.repo, "script", "dev", "pin-"+tool+".sh"), []byte(body), 0o755)
}

func (c *Case) stubCodexStep(flag, status string) {
	c.t.Helper()
	script := "#!/usr/bin/env bash\n" +
		"set -u\n" +
		"for argument in \"$@\"; do\n" +
		"    if [ \"$argument\" = " + shQuote(flag) + " ]; then exit " + status + "; fi\n" +
		"done\n" +
		"exec bash " + shQuote(filepath.Join(repoRoot, "script", "dev", "pin-codex.sh")) +
		" --fixture-upstream " + shQuote(filepath.Join(c.root, "codex-upstream")) + " \"$@\"\n"
	harness.WriteFileMode(c.t, filepath.Join(c.repo, "script", "dev", "pin-codex.sh"), []byte(script), 0o755)
}

func (c *Case) writeRefusingCosign(path string) {
	c.t.Helper()
	body := "#!/bin/sh\n" +
		"if [ \"${1:-}\" = version ]; then printf '{\"gitVersion\":\"v2.4.1\"}\\n'; exit 0; fi\n" +
		"echo 'a forged signature' >&2\n" +
		"exit 1\n"
	harness.WriteFileMode(c.t, path, []byte(body), 0o755)
}

func (c *Case) writeOtherCosign(path, version string) {
	c.t.Helper()
	body := "#!/bin/sh\n" +
		"if [ \"${1:-}\" = version ]; then printf '{\"gitVersion\":\"" + version + "\"}\\n'; exit 0; fi\n" +
		"exit 0\n"
	harness.WriteFileMode(c.t, path, []byte(body), 0o755)
}

func (c *Case) bumperScratch() string {
	c.t.Helper()
	const prefix = "pin-codex: owner scratch: "
	const suffix = " (retained if the publication is undecided)"
	last := ""
	for _, line := range strings.Split(c.stderr, "\n") {
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, suffix) {
			last = strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix)
		}
	}
	return last
}

func (c *Case) retainedScratch() string {
	const phrase = "owner scratch retained at "
	last := ""
	for _, line := range strings.Split(c.stderr, "\n") {
		if index := strings.Index(line, phrase); index >= 0 {
			last = strings.TrimSpace(line[index+len(phrase):])
		}
	}
	return last
}

func isoAgo(days, hours int) string {
	seconds := days*86400 + hours*3600
	return time.Now().UTC().Add(-time.Duration(seconds) * time.Second).Format("2006-01-02T15:04:05Z")
}

func codexPinDigests(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pin map[string]any
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatal(err)
	}
	release, ok := pin["release"].(string)
	if !ok || !strings.HasPrefix(release, "rust-v") {
		t.Fatalf("%s: no exact rust-v release", path)
	}
	var builder strings.Builder
	builder.WriteString(release + "\n")
	platforms, ok := pin["platforms"].(map[string]any)
	if !ok {
		t.Fatalf("%s: no platforms", path)
	}
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry, _ := platforms[name].(map[string]any)
		digest, ok := entry["sha256"].(string)
		if !ok {
			t.Fatalf("%s: %s has no digest", path, name)
		}
		builder.WriteString(name + "\t" + digest + "\n")
	}
	return builder.String()
}
