package agentversions

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func TestAgentVersionsCases(t *testing.T) {
	for _, name := range caseNames {
		name := name
		t.Run(name, func(t *testing.T) {
			runLeaf(t, func(t *testing.T) {
				runAgentVersionsCase(t, name)
			})
		})
	}
}

func refusalWithEnv(t *testing.T, name, key, value, fragment string, allUnchanged bool) {
	t.Helper()
	c := newCase(t, name)
	c.env[key] = value
	c.run()
	c.assertStatusFail()
	if fragment != "" {
		c.assertContains(c.combined, fragment)
	}
	if allUnchanged {
		c.assertAllArgsUnchanged()
	}
}

func runAgentVersionsCase(t *testing.T, name string) {
	t.Helper()
	switch name {
	case "help":
		c := newCase(t, "help")
		c.args = []string{"--help"}
		if status := c.run(); status != 0 {
			t.Fatalf("--help status %d: %s", status, c.stderr)
		}
		c.assertContains(c.stdout, "Usage:")
		c.assertLogEmpty()
		c.assertDockerfileHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	case "no-args":
		c := newCase(t, "no-args")
		c.args = nil
		if status := c.run(); status != 2 {
			t.Fatalf("no args status %d, want 2", status)
		}
		c.assertContains(c.stderr, "Usage:")
		c.assertLogEmpty()
	case "unknown-arg":
		c := newCase(t, "unknown-arg")
		c.args = []string{"--bogus"}
		if status := c.run(); status != 2 {
			t.Fatalf("unknown arg status %d, want 2", status)
		}
		c.assertContains(c.stderr, "unknown argument: --bogus")
		c.assertLogEmpty()
	case "unknown-after-write":
		c := newCase(t, "unknown-after-write")
		c.args = []string{"--write", "--bogus"}
		if status := c.run(); status != 2 {
			t.Fatalf("unknown after write status %d, want 2", status)
		}
		c.assertContains(c.stderr, "unknown argument: --bogus")
		c.assertLogEmpty()
	case "repo-root-without-write":
		c := newCase(t, "repo-root-without-write")
		c.args = []string{"--repo-root", c.repo}
		if status := c.run(); status != 2 {
			t.Fatalf("repo-root without write status %d, want 2", status)
		}
		c.assertContains(c.stderr, "Usage:")
		c.assertLogEmpty()
	case "missing-repo-root-dir":
		c := newCase(t, "missing-repo-root-dir")
		c.args = []string{"--write", "--repo-root", filepath.Join(c.root, "nope")}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "not a directory")
		c.assertLogEmpty()
	case "github-actions":
		c := newCase(t, "github-actions")
		c.env["GITHUB_ACTIONS"] = "true"
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "refusing to run under GitHub Actions")
		c.assertLogEmpty()
		c.assertDockerfileHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	case "happy":
		runHappy(t)
	case "token-not-printed":
		c := newCase(t, "token-not-printed")
		c.env["GH_TOKEN"] = "secret-token"
		if status := c.run(); status != 0 {
			t.Fatalf("authenticated path status %d: %s", status, c.stderr)
		}
		c.assertNotContains(c.combined, "secret-token")
		c.assertContains(string(harness.ReadFile(t, filepath.Join(c.root, "log"))), "Authorization: Bearer secret-token")
	case "already-current":
		runAlreadyCurrent(t)
	case "codex-cooldown":
		c := newCase(t, "codex-cooldown")
		c.env["STUB_CODEX_TIME"] = fmt.Sprintf(`{"0.29.9": %q, "0.30.0": %q}`, isoAgo(20, 0), isoAgo(0, 1))
		c.writeCodexAssets(fixtureOldCodex, nil)
		if status := c.run(); status != 0 {
			t.Fatalf("cooled run status %d: %s", status, c.stderr)
		}
		c.assertNotContains(c.stdout, "rust-v0.30.0")
		c.assertDockerfileHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	case "copilot-cooldown":
		c := newCase(t, "copilot-cooldown")
		c.env["STUB_COPILOT"] = "1.0.2"
		c.env["STUB_COPILOT_TIME"] = fmt.Sprintf(`{"1.0.1": %q, "1.0.2": %q}`, isoAgo(20, 0), isoAgo(0, 1))
		if status := c.run(); status != 0 {
			t.Fatalf("cooled run status %d: %s", status, c.stderr)
		}
		c.assertContains(c.stdout, "copilot 0.1.29 -> 1.0.1")
		c.assertNotContains(c.stdout, "copilot 0.1.29 -> 1.0.2")
		c.assertArgRewritten("copilot", "1.0.1")
	case "cooldown-no-eligible-release":
		c := newCase(t, "cooldown-no-eligible-release")
		c.env["STUB_OPENCODE_TIME"] = fmt.Sprintf(`{"2.2.3": %q}`, isoAgo(0, 1))
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "no @opencode/cli release at or below 2.2.3 is at least 7 days old")
		c.assertAllArgsUnchanged()
	case "codex-null":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":null}`, "codex version empty/null", false)
	case "codex-empty-string":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":""}`, "codex version empty/null", false)
	case "codex-html":
		refusalWithEnv(t, name, "STUB_CODEX", `<html><body>error</body></html>`, "codex version lookup failed", false)
	case "codex-multiline":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":"rust-v1.0.0\nrust-v1.0.1"}`, "codex version has unexpected characters", false)
	case "codex-metachar":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":"v1.2.3; rm -rf /"}`, "codex version has unexpected characters", false)
	case "codex-no-prefix":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":"1.2.3"}`, "codex tag is not rust-v<semver>: '1.2.3'", false)
	case "codex-bad-semver":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":"rust-v1.2"}`, "codex version is not exact semver: 'rust-v1.2'", false)
	case "opencode-null":
		refusalWithEnv(t, name, "STUB_OPENCODE", "null", "opencode version empty/null", false)
	case "opencode-empty":
		refusalWithEnv(t, name, "STUB_OPENCODE", "", "opencode version empty/null", false)
	case "opencode-no-prefix":
		refusalWithEnv(t, name, "STUB_OPENCODE", "v2.2.3", "opencode version is not exact semver", false)
	case "opencode-bad-1_2_3":
		refusalWithEnv(t, name, "STUB_OPENCODE", "1.2.3", "", true)
	case "opencode-bad-3_0_0":
		refusalWithEnv(t, name, "STUB_OPENCODE", "3.0.0", "", true)
	case "opencode-bad-2_2":
		refusalWithEnv(t, name, "STUB_OPENCODE", "2.2", "", true)
	case "opencode-bad-_2_2_3":
		refusalWithEnv(t, name, "STUB_OPENCODE", "^2.2.3", "", true)
	case "opencode-bad-2_2_3_":
		refusalWithEnv(t, name, "STUB_OPENCODE", "2.2.3 ", "", true)
	case "opencode-bad-2_2_3_2_2_4":
		refusalWithEnv(t, name, "STUB_OPENCODE", "2.2.3\n2.2.4", "", true)
	case "claude-empty":
		refusalWithEnv(t, name, "STUB_CLAUDE", "", "claude version empty/null", false)
	case "claude-null":
		refusalWithEnv(t, name, "STUB_CLAUDE", "null", "claude version empty/null", false)
	case "claude-html":
		refusalWithEnv(t, name, "STUB_CLAUDE", "<html>", "claude version has unexpected characters", false)
	case "claude-whitespace":
		refusalWithEnv(t, name, "STUB_CLAUDE", "1.2.3 ", "claude version has unexpected characters", false)
	case "claude-leading-zero":
		refusalWithEnv(t, name, "STUB_CLAUDE", "01.2.3", "claude version is not exact semver: '01.2.3'", false)
	case "claude-bare-major-minor":
		refusalWithEnv(t, name, "STUB_CLAUDE", "1.2", "claude version is not exact semver: '1.2'", false)
	case "copilot-empty":
		refusalWithEnv(t, name, "STUB_COPILOT", "", "copilot version empty/null", false)
	case "copilot-garbage":
		refusalWithEnv(t, name, "STUB_COPILOT", "not-a-version", "copilot version is not exact semver: 'not-a-version'", false)
	case "copilot-metachar":
		refusalWithEnv(t, name, "STUB_COPILOT", "1.2.3$(reboot)", "copilot version has unexpected characters", false)
	case "claude-prerelease-leading-zero":
		refusalWithEnv(t, name, "STUB_CLAUDE", "1.2.3-01", "claude version is not exact semver: '1.2.3-01'", true)
	case "claude-prerelease-empty-id":
		refusalWithEnv(t, name, "STUB_CLAUDE", "1.2.3-a..b", "claude version is not exact semver: '1.2.3-a..b'", true)
	case "claude-prerelease-trailing-dot":
		refusalWithEnv(t, name, "STUB_CLAUDE", "1.2.3-a.", "claude version is not exact semver: '1.2.3-a.'", true)
	case "claude-build-not-supported":
		refusalWithEnv(t, name, "STUB_CLAUDE", "1.2.3+..", "claude version is not exact semver: '1.2.3+..'", true)
	case "copilot-build-empty-id":
		refusalWithEnv(t, name, "STUB_COPILOT", "1.2.3+..", "copilot version is not exact semver: '1.2.3+..'", true)
	case "copilot-build-leading-dot":
		refusalWithEnv(t, name, "STUB_COPILOT", "1.2.3+.b", "copilot version is not exact semver: '1.2.3+.b'", true)
	case "opencode-prerelease-leading-zero":
		refusalWithEnv(t, name, "STUB_OPENCODE", "2.2.3-01", "opencode version is not exact semver: '2.2.3-01'", true)
	case "codex-prerelease-leading-zero":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":"rust-v1.2.3-alpha.01"}`, "codex version is not exact semver: 'rust-v1.2.3-alpha.01'", true)
	case "codex-unsupported-prerelease":
		refusalWithEnv(t, name, "STUB_CODEX", `{"tag_name":"rust-v1.2.3-rc.1"}`, "codex version is not exact semver: 'rust-v1.2.3-rc.1'", true)
	case "canonical-prerelease-build-accepted":
		c := newCase(t, name)
		c.env["STUB_CODEX"] = `{"tag_name":"rust-v1.2.3-alpha.1.2"}`
		c.env["STUB_OPENCODE"] = "2.2.3-rc.1+build.01"
		c.env["STUB_CLAUDE"] = "1.2.3-rc.1"
		c.env["STUB_COPILOT"] = "1.2.3+build.01"
		c.writeCodexAssets("rust-v1.2.3-alpha.1.2", nil)
		c.serveClaude("1.2.3-rc.1")
		if status := c.run(); status != 0 {
			t.Fatalf("canonical version ids status %d: %s", status, c.stderr)
		}
		c.assertArgRewritten("codex", "rust-v1.2.3-alpha.1.2")
		c.assertArgRewritten("opencode", "v2.2.3-rc.1+build.01")
		c.assertArgRewritten("claude", "1.2.3-rc.1")
		c.assertArgRewritten("copilot", "1.2.3+build.01")
	case "curl-fail":
		c := newCase(t, name)
		c.env["STUB_CURL_FAIL"] = "1"
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "codex version lookup failed")
		c.assertDockerfileHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	case "npm-fail":
		c := newCase(t, name)
		c.env["STUB_NPM_FAIL"] = "1"
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "opencode version lookup failed")
	case "agy-manifest-is-the-feed":
		c := newCase(t, name)
		c.writeAgyAssets(defaultAgyRelease)
		if status := c.run(); status != 0 {
			t.Fatalf("agy happy path status %d: %s", status, c.stderr)
		}
		logText := string(harness.ReadFile(t, filepath.Join(c.root, "log")))
		c.assertContains(logText, "/manifests/linux_amd64.json")
		c.assertContains(logText, "/manifests/linux_arm64.json")
		c.assertContains(logText, "/releases/latest")
	case "agy-manifests-disagree":
		c := newCase(t, name)
		c.env["STUB_AGY_ARM64"] = `{"version":"1.4.11"}`
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "agy manifests disagree: amd64 names '1.4.10', arm64 names '1.4.11'")
		c.assertAllArgsUnchanged()
	case "agy-manifest-garbage":
		agyManifestBoth(t, name, `<html><body>error</body></html>`, "agy version lookup failed")
	case "agy-manifest-null":
		agyManifestBoth(t, name, `{"version":null}`, "agy version empty/null")
	case "agy-manifest-empty":
		c := newCase(t, name)
		c.env["STUB_AGY_AMD64"] = ""
		c.env["STUB_AGY_ARM64"] = ""
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "agy version empty/null")
		c.assertAllArgsUnchanged()
	case "agy-manifest-multiline":
		agyManifestBoth(t, name, "{\"version\":\"1.4.11\"}\n{\"version\":\"1.4.12\"}", "agy version has unexpected characters")
	case "agy-manifest-v-prefix":
		agyManifestBoth(t, name, `{"version":"v1.4.11"}`, "agy version is not exact semver: 'v1.4.11'")
	case "agy-manifest-prerelease":
		agyManifestBoth(t, name, `{"version":"1.4.11-rc.1"}`, "agy version is not exact semver: '1.4.11-rc.1'")
	case "duplicate-arg":
		c := newCase(t, name)
		c.writeDockerfile("codex", "ARG AGENT_VERSION_CODEX="+fixtureOldCodex, "ARG AGENT_VERSION_CODEX=rust-v0.1.0")
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "exactly one `ARG AGENT_VERSION_CODEX=`")
		c.assertContains(c.combined, "found 2")
	case "missing-arg":
		c := newCase(t, name)
		c.writeDockerfile("codex", "LABEL org.example=1")
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "exactly one `ARG AGENT_VERSION_CODEX=`")
		c.assertContains(c.combined, "found 0")
	case "missing-dockerfile":
		c := newCase(t, name)
		if err := os.Remove(filepath.Join(c.repo, "images", "standard", "Dockerfile")); err != nil {
			t.Fatal(err)
		}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "missing Dockerfile")
	case "second-arch-fails-no-writes":
		c := newCase(t, name)
		c.codexSnapshot(filepath.Join(c.root, "snapshot"))
		missing := filepath.Join(c.root, "codex-upstream", "github.com", "openai", "codex", "releases", "download", c.servedCodexRelease, "codex-package-aarch64-unknown-linux-musl.tar.gz")
		if err := os.Remove(missing); err != nil {
			t.Fatal(err)
		}
		c.run()
		c.assertStatusFail()
		c.codexCompareSnapshot(filepath.Join(c.root, "snapshot"), "second architecture failure")
		c.assertNotContains(c.stdout, "Staged version bumps:")
	case "signature-fails-no-writes":
		c := newCase(t, name)
		c.codexSnapshot(filepath.Join(c.root, "snapshot"))
		cosign := filepath.Join(c.root, "cosign-refusing")
		c.writeRefusingCosign(cosign)
		c.args = []string{"--write", "--repo-root", c.repo, "--cosign", cosign}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "cosign refused")
		c.codexCompareSnapshot(filepath.Join(c.root, "snapshot"), "signature failure")
		c.assertNotContains(c.stdout, "Staged version bumps:")
	case "same-version-evidence-checked":
		c := newCase(t, name)
		c.codexSnapshot(filepath.Join(c.root, "snapshot"))
		c.env["STUB_CODEX"] = `{"tag_name":"` + fixtureOldCodex + `"}`
		c.writeCodexAssets(fixtureOldCodex, []byte("\n# rewritten upstream\n"))
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "changed for the already-pinned")
		c.codexCompareSnapshot(filepath.Join(c.root, "snapshot"), "same-release rewrite")
	case "agy-published-then-codex-staging-fails":
		c := newCase(t, name)
		c.writeAgyAssets(defaultAgyRelease)
		c.agySnapshot(filepath.Join(c.root, "agy-snapshot"))
		cosign := filepath.Join(c.root, "cosign-refusing")
		c.writeRefusingCosign(cosign)
		c.args = []string{"--write", "--repo-root", c.repo, "--cosign", cosign}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.stderr, "cosign refused")
		c.assertContains(c.stderr, "agy 1.4.10 -> 1.4.11 was already published (its own transaction); codex was not")
		c.assertContains(c.stderr, "selections.tsv")
		c.assertAgyPublished(defaultAgyRelease)
		c.assertCodexUnchanged()
	case "agy-writer-failure-writes-nothing":
		c := newCase(t, name)
		c.writeAgyAssets(defaultAgyRelease)
		c.agySnapshot(filepath.Join(c.root, "agy-snapshot"))
		stage := filepath.Join(c.root, "codex-staged-dockerfile")
		c.env["FIXTURE_CODEX_STAGE_SNAPSHOT"] = stage
		missing := filepath.Join(c.root, "agy-upstream", "api.github.com", "repos", "google-antigravity", "antigravity-cli", "releases", "tags", c.servedAgyRelease)
		if err := os.Remove(missing); err != nil {
			t.Fatal(err)
		}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "cannot fetch")
		c.assertNotContains(c.stdout, "Staged version bumps:")
		if _, err := os.Stat(stage); err == nil {
			t.Fatal("Codex was staged after an agy refusal")
		}
		c.agyCompareSnapshot(filepath.Join(c.root, "agy-snapshot"), "agy fetch failure")
		c.assertCodexUnchanged()
	case "claude-writer-fails-after-agy":
		c := newCase(t, name)
		c.writeAgyAssets(defaultAgyRelease)
		c.agySnapshot(filepath.Join(c.root, "agy-snapshot"))
		c.claudeSnapshot(filepath.Join(c.root, "claude-snapshot"))
		c.env["STUB_CLAUDE"] = defaultClaude
		c.serveClaude(defaultClaude)
		missingURL := "https://downloads.claude.ai/claude-code-releases/" + defaultClaude + "/linux-arm64/claude"
		missing := filepath.Join(c.root, "claude-upstream", "downloads.claude.ai", "claude-code-releases", defaultClaude, "linux-arm64", "claude")
		if err := os.Remove(missing); err != nil {
			t.Fatal(err)
		}
		stage := filepath.Join(c.root, "codex-staged-dockerfile")
		c.env["FIXTURE_CODEX_STAGE_SNAPSHOT"] = stage
		if status := c.run(); status != 1 {
			t.Fatalf("a failed claude publication status %d, want 1: %s", status, c.stderr)
		}
		c.assertContains(c.stderr, missingURL)
		c.assertContains(c.stderr, "agy 1.4.10 -> 1.4.11 was already published (its own transaction); claude was not")
		c.assertContains(c.stderr, "Next: set agy 1.4.11")
		c.assertNotContains(c.stdout, "Staged version bumps:")
		if _, err := os.Stat(stage); err == nil {
			t.Fatal("the Codex transaction started after a claude refusal")
		}
		c.assertAgyPublished(defaultAgyRelease)
		c.claudeCompareSnapshot(filepath.Join(c.root, "claude-snapshot"), "claude failure")
		c.assertCodexUnchanged()
	case "check-refuses-mutated-claude-evidence":
		c := newCase(t, name)
		path := filepath.Join(c.repo, "images", "tools", "claude", "evidence", "manifest.json")
		harness.WriteFile(t, path, append(harness.ReadFile(t, path), []byte("tampered\n")...))
		c.args = []string{"--check", "--repo-root", c.repo}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "does not match the pin digest")
		c.assertLogEmpty()
	case "check-offline":
		c := newCase(t, name)
		c.args = []string{"--check", "--repo-root", c.repo}
		harness.WriteFile(t, filepath.Join(c.root, "log"), nil)
		if status := c.run(); status != 0 {
			t.Fatalf("--check status %d: %s", status, c.stderr)
		}
		c.assertContains(c.stdout, "agy, claude and Codex scope only")
		c.assertContains(c.stdout, "offline committed-input check")
		c.assertContains(c.stdout, "not a fresh corroboration")
		c.assertContains(c.stdout, "not a signature check")
		c.assertLogEmpty()
		if !bytes.Equal(harness.ReadFile(t, filepath.Join(c.repo, "images", "standard", "Dockerfile")), harness.ReadFile(t, filepath.Join(c.root, "original"))) {
			t.Fatal("--check wrote the Dockerfile")
		}
	case "check-refuses-mutated-agy-evidence":
		c := newCase(t, name)
		harness.WriteFile(t, filepath.Join(c.repo, "images", "tools", "agy", "evidence", "manifest-linux-arm64.json"), []byte("{\n"))
		c.args = []string{"--check", "--repo-root", c.repo}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "manifest-linux-arm64.json is ")
		c.assertContains(c.combined, "the pin says")
		c.assertNotContains(c.combined, "signature check")
		c.assertLogEmpty()
	case "check-refuses-mutated-evidence":
		c := newCase(t, name)
		harness.WriteFile(t, filepath.Join(c.repo, "images", "tools", "codex", "evidence", "codex-package_SHA256SUMS"), []byte("{\n"))
		c.args = []string{"--check", "--repo-root", c.repo}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "does not match the pin digest")
		c.assertLogEmpty()
	case "check-rejects-cosign":
		c := newCase(t, name)
		c.args = []string{"--check", "--repo-root", c.repo, "--cosign", filepath.Join(stubsDir, "cosign")}
		if status := c.run(); status == 0 {
			t.Fatal("--check must reject --cosign")
		}
		c.assertContains(c.combined, "belongs to --write")
		c.assertLogEmpty()
	case "write-rejects-missing-cosign":
		c := newCase(t, name)
		c.codexSnapshot(filepath.Join(c.root, "snapshot"))
		c.args = []string{"--write", "--repo-root", c.repo, "--cosign", filepath.Join(c.root, "no-such-cosign")}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "is not an executable file")
		c.assertLogEmpty()
		c.codexCompareSnapshot(filepath.Join(c.root, "snapshot"), "missing cosign")
	case "write-rejects-relative-cosign":
		c := newCase(t, name)
		c.args = []string{"--write", "--repo-root", c.repo, "--cosign", "relative/cosign"}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "must be an absolute path")
		c.assertLogEmpty()
	case "write-rejects-other-version-before-discovery":
		c := newCase(t, name)
		c.codexSnapshot(filepath.Join(c.root, "snapshot"))
		other := filepath.Join(c.root, "other-cosign", "cosign")
		c.writeOtherCosign(other, "v2.2.0")
		c.args = []string{"--write", "--repo-root", c.repo, "--cosign", other}
		c.run()
		c.assertStatusFail()
		c.assertContains(c.combined, "reviewed verifier is v2.4.1")
		c.assertLogEmpty()
		c.codexCompareSnapshot(filepath.Join(c.root, "snapshot"), "incompatible cosign")
	case "symlink-evidence-dir":
		c := newCase(t, name)
		c.codexSnapshot(filepath.Join(c.root, "snapshot"))
		evidence := filepath.Join(c.repo, "images", "tools", "codex", "evidence")
		moved := filepath.Join(c.root, "evidence-moved")
		if err := os.Rename(evidence, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, evidence); err != nil {
			t.Fatal(err)
		}
		if status := c.run(); status != 1 {
			t.Fatalf("a symlinked evidence directory status %d, want 1: %s", status, c.combined)
		}
		c.assertContains(c.combined, "symlink")
		if info, err := os.Stat(filepath.Join(moved, "release.json.rewritten")); err == nil && info.Size() > 0 {
			t.Fatal("symlink was written through")
		}
		_ = os.Remove(evidence)
		if err := os.Rename(moved, evidence); err != nil {
			t.Fatal(err)
		}
	case "signal-status-keeps-scratch":
		c := newCase(t, name)
		c.stubWriter("agy", "130")
		if status := c.run(); status != 130 {
			t.Fatalf("a signalled writer status %d, want 130: %s", status, c.stderr)
		}
		c.assertContains(c.stderr, "agy publication retains material (130); owner scratch retained at ")
		retained := c.retainedScratch()
		if retained == "" {
			t.Fatal("the bumper named no retained scratch")
		}
		if info, err := os.Stat(retained); err != nil || !info.IsDir() {
			t.Fatalf("the bumper deleted the scratch the publisher retained: %s", retained)
		}
	case "retained-agy-status-three":
		c := newCase(t, name)
		c.stubWriter("agy", "3")
		if status := c.run(); status != 3 {
			t.Fatalf("status-3 writer status %d, want 3: %s", status, c.stderr)
		}
		c.assertContains(c.stderr, "agy publication retains material (3); owner scratch retained at ")
		retained := c.retainedScratch()
		if info, err := os.Stat(retained); err != nil || !info.IsDir() {
			t.Fatalf("the agy branch deleted the scratch it named: %s", retained)
		}
	case "retained-claude-material":
		c := newCase(t, name)
		c.stubWriter("agy", "0")
		c.stubWriter("claude", "3")
		if status := c.run(); status != 3 {
			t.Fatalf("status-3 claude writer status %d, want 3: %s", status, c.stderr)
		}
		c.assertContains(c.stderr, "claude publication retains material (3); owner scratch retained at ")
		retained := c.retainedScratch()
		if info, err := os.Stat(retained); err != nil || !info.IsDir() {
			t.Fatalf("the claude branch deleted the scratch it named: %s", retained)
		}
	case "retained-codex-staging-material":
		c := newCase(t, name)
		c.stubWriter("agy", "0")
		c.stubWriter("claude", "0")
		c.stubCodexStep("--stage-dir", "3")
		if status := c.run(); status != 3 {
			t.Fatalf("status-3 codex staging status %d, want 3: %s", status, c.stderr)
		}
		c.assertContains(c.stderr, "codex staging retains material (3); owner scratch retained at ")
		retained := c.retainedScratch()
		if info, err := os.Stat(retained); err != nil || !info.IsDir() {
			t.Fatalf("the codex staging branch deleted the scratch it named: %s", retained)
		}
	case "retained-codex-publication-material":
		c := newCase(t, name)
		c.stubWriter("agy", "0")
		c.stubWriter("claude", "0")
		c.stubCodexStep("--publish-stage", "3")
		if status := c.run(); status != 3 {
			t.Fatalf("status-3 codex publication status %d, want 3: %s", status, c.stderr)
		}
		c.assertContains(c.stderr, "recovery material retained; owner scratch retained at ")
		retained := c.retainedScratch()
		if info, err := os.Stat(retained); err != nil || !info.IsDir() {
			t.Fatalf("the codex publication branch deleted the scratch it named: %s", retained)
		}
	case "failure-status-discards-scratch":
		c := newCase(t, name)
		c.stubCodexStep("--publish-stage", "1")
		if status := c.run(); status != 1 {
			t.Fatalf("a failed writer status %d, want 1: %s", status, c.stderr)
		}
		c.assertNotContains(c.stderr, "retains material")
		scratch := c.bumperScratch()
		if scratch == "" {
			t.Fatal("a decided failure never named the bumper scratch")
		}
		if _, err := os.Stat(scratch); err == nil {
			t.Fatalf("a decided failure left the bumper scratch behind: %s", scratch)
		}
	default:
		t.Fatalf("unknown agent-versions case %q", name)
	}
}

func agyManifestBoth(t *testing.T, name, document, fragment string) {
	t.Helper()
	c := newCase(t, name)
	c.env["STUB_AGY_AMD64"] = document
	c.env["STUB_AGY_ARM64"] = document
	c.run()
	c.assertStatusFail()
	c.assertContains(c.combined, fragment)
	c.assertAllArgsUnchanged()
}

func runHappy(t *testing.T) {
	t.Helper()
	c := newCase(t, "happy")
	githubOutput := filepath.Join(c.root, "github_output")
	c.env["GITHUB_OUTPUT"] = githubOutput
	c.writeAgyAssets(defaultAgyRelease)
	c.env["STUB_CLAUDE"] = defaultClaude
	c.serveClaude(defaultClaude)
	stageSnapshot := filepath.Join(c.root, "codex-staged-dockerfile")
	c.env["FIXTURE_CODEX_STAGE_SNAPSHOT"] = stageSnapshot
	if status := c.run(); status != 0 {
		t.Fatalf("the happy path status %d: %s", status, c.stderr)
	}
	for _, fragment := range []string{
		"agy 1.4.10 -> 1.4.11",
		"codex rust-v0.29.9 -> rust-v0.30.0",
		"opencode v2.2.2 -> v2.2.3",
		"claude 1.0.99 -> 1.0.100",
		"copilot 0.1.29 -> 0.1.30",
		"images/standard/Dockerfile",
		"images/tools/agy/",
		"Published closures",
		"selections.tsv",
		"images/tools/claude/",
		"Next: set claude 1.0.100 in script/test/fixtures/installer-egress/selections.tsv",
	} {
		c.assertContains(c.stdout, fragment)
	}
	c.assertDockerfileHasLine("ARG AGENT_VERSION_CLAUDE=" + defaultClaude)
	if !strings.Contains(string(harness.ReadFile(t, stageSnapshot)), "ARG AGENT_VERSION_CLAUDE="+defaultClaude+"\n") {
		t.Fatalf("the Codex staging step read a Dockerfile without the published claude ARG: %s", harness.ReadFile(t, stageSnapshot))
	}
	c.assertNotContains(c.stdout, "codex=")
	c.assertNotContains(c.stdout, "opencode=")
	if _, err := os.Stat(githubOutput); err == nil {
		t.Fatalf("GITHUB_OUTPUT must not be written: %s", harness.ReadFile(t, githubOutput))
	}
	c.assertArgRewritten("codex", "rust-v0.30.0")
	pinExpected := codexPinDigests(t, filepath.Join(c.root, "codex-assets", "source", "pin.json"))
	pinPublished := codexPinDigests(t, filepath.Join(c.repo, "images", "tools", "codex", "pin.json"))
	if pinExpected != pinPublished {
		t.Fatal("the published codex pin does not carry the staged identities")
	}
	for _, evidence := range []string{
		"release.json", "codex-package_SHA256SUMS",
		"codex-package-x86_64-unknown-linux-musl.tar.gz.sigstore",
		"codex-package-aarch64-unknown-linux-musl.tar.gz.sigstore",
	} {
		if !bytes.Equal(
			harness.ReadFile(t, filepath.Join(c.root, "codex-assets", "source", "evidence", evidence)),
			harness.ReadFile(t, filepath.Join(c.repo, "images", "tools", "codex", "evidence", evidence))) {
			t.Fatalf("the codex evidence %s was not published", evidence)
		}
	}
	c.assertArgRewritten("opencode", "v2.2.3")
	c.assertArgRewritten("claude", "1.0.100")
	c.assertArgRewritten("copilot", "0.1.30")
	c.assertArgRewritten("agy", defaultAgyRelease)
	c.assertDockerfileNotHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	c.assertAgyPublished(defaultAgyRelease)
	stageText := string(harness.ReadFile(t, stageSnapshot))
	if !strings.Contains(stageText, "ARG AGENT_VERSION_AGY="+defaultAgyRelease+"\n") {
		t.Fatalf("the Dockerfile Codex staged did not carry the released agy ARG: %s", stageText)
	}
	c.assertContains(string(harness.ReadFile(t, filepath.Join(c.root, "original"))), "ARG AGENT_VERSION_AGY="+fixtureOldAgy)
	scratch := c.bumperScratch()
	if scratch == "" {
		t.Fatal("the bumper named no scratch on its successful path")
	}
	if _, err := os.Stat(scratch); err == nil {
		t.Fatalf("a decided bump left the bumper scratch behind: %s", scratch)
	}
}

func runAlreadyCurrent(t *testing.T) {
	t.Helper()
	c := newCase(t, "already-current")
	c.env["STUB_CODEX"] = `{"tag_name":"rust-v0.29.9"}`
	c.env["STUB_OPENCODE"] = "2.2.2"
	c.env["STUB_CLAUDE"] = "1.0.99"
	c.env["STUB_COPILOT"] = "0.1.29"
	c.writeCodexAssets(fixtureOldCodex, nil)
	c.serveClaude(fixtureOldClaude)
	if status := c.run(); status != 0 {
		t.Fatalf("a no-op run status %d: %s", status, c.stderr)
	}
	c.assertContains(c.stdout, "already current")
	c.assertContains(c.stdout, "all three closures were still verified")
	for _, fragment := range []string{
		"agy 1.4.10 ->", "claude 1.0.99 ->", "Published closures", "images/tools/agy/",
		"images/tools/claude/", "selections.tsv",
	} {
		c.assertNotContains(c.stdout, fragment)
	}
	c.assertDockerfileHasLine("ARG AGENT_VERSION_CODEX=" + fixtureOldCodex)
	c.assertAgyUnchanged()
}

func TestRequireSameModeControl(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		dir := t.TempDir()
		err := requireSameMode(filepath.Join(dir, "absent-a"), filepath.Join(dir, "absent-b"), "unreadable")
		if err == nil || !strings.Contains(err.Error(), "cannot read the mode of") {
			t.Fatalf("requireSameMode accepted two unreadable paths: %v", err)
		}
		if !strings.Contains(err.Error(), "absent-a") {
			t.Fatalf("requireSameMode did not name the path it could not read: %v", err)
		}
	})
}
