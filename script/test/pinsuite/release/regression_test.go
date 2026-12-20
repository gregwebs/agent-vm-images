package release

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/release/fixture"
)

func TestCleanCommittedEntrypointNeedsNoBytecodeEnvironment(t *testing.T) {
	startCase(t)
	parent := harness.TempDir(t, "clean-parent.")
	checkout := filepath.Join(parent, "checkout")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatalf("cannot create checkout: %v", err)
	}
	repoRoot := harness.Repository(t)
	fixture.CopyReleaseCheckout(t, repoRoot, checkout)
	fixture.InstallFixtureBinary(t, checkout)
	sha := fixture.CommitFixture(t, checkout)
	binaryDir := filepath.Join(parent, "checkout-bin")
	if err := os.MkdirAll(binaryDir, 0o755); err != nil {
		t.Fatalf("cannot create fake binary directory: %v", err)
	}
	docker := filepath.Join(binaryDir, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\necho clean-source-gate-passed >&2\nexit 17\n"), 0o755); err != nil {
		t.Fatalf("cannot write fake docker: %v", err)
	}
	env := map[string]string{
		"PATH":               binaryDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GITHUB_REPOSITORY":  repoSlug,
		"GITHUB_REF":         "refs/heads/main",
		"GITHUB_SHA":         sha,
		"GITHUB_RUN_ID":      "264",
		"GITHUB_RUN_ATTEMPT": "1",
	}
	releaseBin := filepath.Join(checkout, "target", "avm-release-bin", "avm-release")
	arguments := []struct {
		args []string
		want int
	}{
		{[]string{"--help"}, 0},
		{[]string{"check-evidence", "--help"}, 0},
		{[]string{"check-evidence", "--release", filepath.Join(checkout, "missing.json"), "--evidence-dir", checkout}, 1},
	}
	for _, row := range arguments {
		argv := append([]string{releaseBin, "content"}, row.args...)
		result := runHarness(t, harness.Spec{Argv: argv, Dir: repoRoot, Env: env, Unset: []string{"PYTHONDONTWRITEBYTECODE"}})
		requireStatus(t, result, row.want)
		requireNoCrash(t, result)
		assertCleanCheckout(t, checkout)
		requireNoPythonBytecode(t, checkout)
	}
	output := filepath.Join(parent, "checkout-output")
	scratch := filepath.Join(parent, "checkout-scratch")
	result := runHarness(t, harness.Spec{
		Argv: []string{"bash", filepath.Join(checkout, "script", "release", "build-standard.sh"),
			"--arch", archName(t), "--version", "0.1.0", "--out", output, "--scratch-root", scratch},
		Dir:   repoRoot,
		Env:   env,
		Unset: []string{"PYTHONDONTWRITEBYTECODE"},
	})
	requireNotContains(t, result.Stderr, "release requires clean committed sources")
	requireContains(t, result.Stderr, "docker")
	assertCleanCheckout(t, checkout)
	requireNoPythonBytecode(t, checkout)
	for _, suffix := range []string{"-output", "-scratch", "-bin"} {
		if err := os.RemoveAll(filepath.Join(parent, "checkout"+suffix)); err != nil {
			t.Fatalf("cannot clean sibling %s: %v", suffix, err)
		}
	}
}

func TestPreflightSigtermAuthScratchIsOutsideArtifactRoot(t *testing.T) {
	startCase(t)
	root := harness.TempDir(t, "preflight.")
	artifact := filepath.Join(root, "artifact")
	marker := filepath.Join(root, "private-path")
	binaryDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binaryDir, 0o755); err != nil {
		t.Fatalf("cannot create fake binary directory: %v", err)
	}
	holdConfig := filepath.Join(root, "hold-config.json")
	fixture.WriteJSONAtomic(t, holdConfig, struct {
		Marker string `json:"marker"`
	}{Marker: marker})
	binary := fixture.FakeToolsBinary(t)
	launcher := "#!/bin/sh\nexec " + shellQuoteArgument(binary) + " hold curl " + shellQuoteArgument(holdConfig) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(binaryDir, "curl"), []byte(launcher), 0o755); err != nil {
		t.Fatalf("cannot write fake curl: %v", err)
	}
	env := map[string]string{
		"PATH":                         binaryDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GITHUB_REPOSITORY":            repoSlug,
		"GITHUB_REF":                   "refs/heads/main",
		"GITHUB_SHA":                   strings.Repeat("a", 40),
		"GITHUB_RUN_ID":                "264",
		"GITHUB_RUN_ATTEMPT":           "1",
		"GITHUB_TOKEN":                 "synthetic-secret",
		"GHCR_PACKAGE_INVENTORY_TOKEN": "synthetic-secret",
		"GITHUB_ACTOR":                 "fixture",
	}
	process := harness.Start(t, harness.Spec{
		Argv: []string{fixture.BuildFixtureRelease(t), "preflight", "--version", "0.1.0",
			"--source-sha", strings.Repeat("a", 40), "--run-id", "264", "--run-attempt", "1",
			"--out", artifact},
		Dir: harness.Repository(t),
		Env: env,
	})
	deadline := time.Now().Add(4 * time.Second)
	markerPresent := false
	for {
		if _, err := os.Stat(marker); err == nil {
			markerPresent = true
			break
		}
		if !process.Running() {
			t.Fatalf("preflight exited before writing the auth scratch marker (running=%v)", process.Running())
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !markerPresent {
		t.Fatalf("preflight did not write the auth scratch marker within 4s")
	}
	if err := syscall.Kill(-process.Pid(), syscall.SIGTERM); err != nil {
		t.Fatalf("cannot signal preflight process group: %v", err)
	}
	exitDeadline := time.Now().Add(10 * time.Second)
	for process.Running() {
		if time.Now().After(exitDeadline) {
			_ = syscall.Kill(-process.Pid(), syscall.SIGKILL)
			_ = process.Wait(t)
			t.Fatalf("preflight did not exit within 10s of SIGTERM")
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = process.Wait(t)
	markerBody, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("cannot read auth scratch marker: %v", err)
	}
	private := strings.TrimSpace(string(markerBody))
	t.Cleanup(func() {
		if private != "" {
			_ = os.RemoveAll(private)
		}
	})
	if rel, err := filepath.Rel(artifact, private); err == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		t.Fatalf("private auth scratch %s is inside artifact root %s", private, artifact)
	}
	if !treeAbsentOrEmpty(t, artifact) {
		t.Fatalf("artifact root %s is not absent or empty after SIGTERM", artifact)
	}
	curlConfig, err := os.ReadFile(filepath.Join(private, "1.curl"))
	if err != nil {
		t.Fatalf("cannot read retained curl config: %v", err)
	}
	requireContains(t, string(curlConfig), "synthetic-secret")
	if err := os.RemoveAll(private); err != nil {
		t.Fatalf("cannot remove private auth scratch: %v", err)
	}
}

func TestVerifyShellSignatureFailureHasNoBuildOrSuccessRecord(t *testing.T) {
	startCase(t)
	root := harness.TempDir(t, "verify-shell.")
	binary := filepath.Join(root, "bin")
	if err := os.MkdirAll(binary, 0o755); err != nil {
		t.Fatalf("cannot create fake binary directory: %v", err)
	}
	log := filepath.Join(root, "calls.log")
	for _, name := range []string{"gh", "docker", "skopeo", "msb"} {
		script := fmt.Sprintf("#!/bin/sh\necho \"%s $*\" >> %s\nexit 17\n", name, shellQuoteArgument(log))
		if err := os.WriteFile(filepath.Join(binary, name), []byte(script), 0o755); err != nil {
			t.Fatalf("cannot write fake %s: %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "release.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("cannot write release fixture: %v", err)
	}
	rootRepo := harness.Repository(t)
	result := runHarness(t, harness.Spec{
		Argv: []string{"bash", filepath.Join(rootRepo, "script", "release", "verify-release.sh"),
			"--version", "0.1.0", "--arch", archName(t), "--assets-dir", root,
			"--msb-bin", filepath.Join(binary, "msb"), "--boot"},
		Dir: rootRepo,
		Env: map[string]string{"PATH": binary + string(os.PathListSeparator) + os.Getenv("PATH")},
	})
	requireStatus(t, result, 1)
	logBody, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("cannot read fake tool log: %v", err)
	}
	requireNoBuildSubstringLog(t, string(logBody))
	if !strings.HasPrefix(string(logBody), "gh attestation verify") {
		t.Fatalf("fake tool log does not start with gh attestation verify:\n%s", logBody)
	}
	if records := findFiles(t, root, "verification-*.json"); len(records) != 0 {
		t.Fatalf("verification record written despite failure: %v", records)
	}
	if entries := findEntries(t, root, "public-assets"); len(entries) != 0 {
		t.Fatalf("public-assets written despite failure: %v", entries)
	}
	requireNoCrash(t, result)
}
