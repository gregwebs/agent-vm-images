package agentversions

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/census"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	partialRunAcknowledgement = "AGENT_VM_AGENTVERSIONS_ALLOW_PARTIAL_RUN"
	caseFloor                 = 86
)

var caseNames = []string{
	"help",
	"no-args",
	"unknown-arg",
	"unknown-after-write",
	"repo-root-without-write",
	"missing-repo-root-dir",
	"github-actions",
	"happy",
	"token-not-printed",
	"already-current",
	"codex-cooldown",
	"copilot-cooldown",
	"cooldown-no-eligible-release",
	"codex-null",
	"codex-empty-string",
	"codex-html",
	"codex-multiline",
	"codex-metachar",
	"codex-no-prefix",
	"codex-bad-semver",
	"opencode-null",
	"opencode-empty",
	"opencode-no-prefix",
	"claude-empty",
	"claude-null",
	"claude-html",
	"claude-whitespace",
	"claude-leading-zero",
	"claude-bare-major-minor",
	"copilot-empty",
	"copilot-garbage",
	"copilot-metachar",
	"claude-prerelease-leading-zero",
	"claude-prerelease-empty-id",
	"claude-prerelease-trailing-dot",
	"claude-build-not-supported",
	"copilot-build-empty-id",
	"copilot-build-leading-dot",
	"opencode-prerelease-leading-zero",
	"codex-prerelease-leading-zero",
	"codex-unsupported-prerelease",
	"canonical-prerelease-build-accepted",
	"curl-fail",
	"npm-fail",
	"agy-manifest-is-the-feed",
	"agy-manifests-disagree",
	"agy-manifest-garbage",
	"agy-manifest-null",
	"agy-manifest-empty",
	"agy-manifest-multiline",
	"agy-manifest-v-prefix",
	"agy-manifest-prerelease",
	"duplicate-arg",
	"missing-arg",
	"missing-dockerfile",
	"second-arch-fails-no-writes",
	"signature-fails-no-writes",
	"same-version-evidence-checked",
	"agy-published-then-codex-staging-fails",
	"agy-writer-failure-writes-nothing",
	"claude-writer-fails-after-agy",
	"check-refuses-mutated-claude-evidence",
	"check-offline",
	"check-refuses-mutated-agy-evidence",
	"check-refuses-mutated-evidence",
	"check-rejects-cosign",
	"write-rejects-missing-cosign",
	"write-rejects-relative-cosign",
	"write-rejects-other-version-before-discovery",
	"symlink-evidence-dir",
	"signal-status-keeps-scratch",
	"retained-agy-status-three",
	"retained-claude-material",
	"retained-codex-staging-material",
	"retained-codex-publication-material",
	"failure-status-discards-scratch",
	"opencode-bad-1_2_3",
	"opencode-bad-3_0_0",
	"opencode-bad-2_2",
	"opencode-bad-_2_2_3",
	"opencode-bad-2_2_3_",
	"opencode-bad-2_2_3_2_2_4",
}

var roster = []string{
	"TestAgentVersionsCases/agy-manifest-empty",
	"TestAgentVersionsCases/agy-manifest-garbage",
	"TestAgentVersionsCases/agy-manifest-is-the-feed",
	"TestAgentVersionsCases/agy-manifest-multiline",
	"TestAgentVersionsCases/agy-manifest-null",
	"TestAgentVersionsCases/agy-manifest-prerelease",
	"TestAgentVersionsCases/agy-manifest-v-prefix",
	"TestAgentVersionsCases/agy-manifests-disagree",
	"TestAgentVersionsCases/agy-published-then-codex-staging-fails",
	"TestAgentVersionsCases/agy-writer-failure-writes-nothing",
	"TestAgentVersionsCases/already-current",
	"TestAgentVersionsCases/canonical-prerelease-build-accepted",
	"TestAgentVersionsCases/check-offline",
	"TestAgentVersionsCases/check-refuses-mutated-agy-evidence",
	"TestAgentVersionsCases/check-refuses-mutated-claude-evidence",
	"TestAgentVersionsCases/check-refuses-mutated-evidence",
	"TestAgentVersionsCases/check-rejects-cosign",
	"TestAgentVersionsCases/claude-bare-major-minor",
	"TestAgentVersionsCases/claude-build-not-supported",
	"TestAgentVersionsCases/claude-empty",
	"TestAgentVersionsCases/claude-html",
	"TestAgentVersionsCases/claude-leading-zero",
	"TestAgentVersionsCases/claude-null",
	"TestAgentVersionsCases/claude-prerelease-empty-id",
	"TestAgentVersionsCases/claude-prerelease-leading-zero",
	"TestAgentVersionsCases/claude-prerelease-trailing-dot",
	"TestAgentVersionsCases/claude-whitespace",
	"TestAgentVersionsCases/claude-writer-fails-after-agy",
	"TestAgentVersionsCases/codex-bad-semver",
	"TestAgentVersionsCases/codex-cooldown",
	"TestAgentVersionsCases/codex-empty-string",
	"TestAgentVersionsCases/codex-html",
	"TestAgentVersionsCases/codex-metachar",
	"TestAgentVersionsCases/codex-multiline",
	"TestAgentVersionsCases/codex-no-prefix",
	"TestAgentVersionsCases/codex-null",
	"TestAgentVersionsCases/codex-prerelease-leading-zero",
	"TestAgentVersionsCases/codex-unsupported-prerelease",
	"TestAgentVersionsCases/cooldown-no-eligible-release",
	"TestAgentVersionsCases/copilot-build-empty-id",
	"TestAgentVersionsCases/copilot-build-leading-dot",
	"TestAgentVersionsCases/copilot-cooldown",
	"TestAgentVersionsCases/copilot-empty",
	"TestAgentVersionsCases/copilot-garbage",
	"TestAgentVersionsCases/copilot-metachar",
	"TestAgentVersionsCases/curl-fail",
	"TestAgentVersionsCases/duplicate-arg",
	"TestAgentVersionsCases/failure-status-discards-scratch",
	"TestAgentVersionsCases/github-actions",
	"TestAgentVersionsCases/happy",
	"TestAgentVersionsCases/help",
	"TestAgentVersionsCases/missing-arg",
	"TestAgentVersionsCases/missing-dockerfile",
	"TestAgentVersionsCases/missing-repo-root-dir",
	"TestAgentVersionsCases/no-args",
	"TestAgentVersionsCases/npm-fail",
	"TestAgentVersionsCases/opencode-bad-1_2_3",
	"TestAgentVersionsCases/opencode-bad-2_2",
	"TestAgentVersionsCases/opencode-bad-2_2_3_",
	"TestAgentVersionsCases/opencode-bad-2_2_3_2_2_4",
	"TestAgentVersionsCases/opencode-bad-3_0_0",
	"TestAgentVersionsCases/opencode-bad-_2_2_3",
	"TestAgentVersionsCases/opencode-empty",
	"TestAgentVersionsCases/opencode-no-prefix",
	"TestAgentVersionsCases/opencode-null",
	"TestAgentVersionsCases/opencode-prerelease-leading-zero",
	"TestAgentVersionsCases/repo-root-without-write",
	"TestAgentVersionsCases/retained-agy-status-three",
	"TestAgentVersionsCases/retained-claude-material",
	"TestAgentVersionsCases/retained-codex-publication-material",
	"TestAgentVersionsCases/retained-codex-staging-material",
	"TestAgentVersionsCases/same-version-evidence-checked",
	"TestAgentVersionsCases/second-arch-fails-no-writes",
	"TestAgentVersionsCases/signal-status-keeps-scratch",
	"TestAgentVersionsCases/signature-fails-no-writes",
	"TestAgentVersionsCases/symlink-evidence-dir",
	"TestAgentVersionsCases/token-not-printed",
	"TestAgentVersionsCases/unknown-after-write",
	"TestAgentVersionsCases/unknown-arg",
	"TestAgentVersionsCases/write-rejects-missing-cosign",
	"TestAgentVersionsCases/write-rejects-other-version-before-discovery",
	"TestAgentVersionsCases/write-rejects-relative-cosign",
	"TestNoSkipCalls",
	"TestRequireSameModeControl",
	"TestSkipScan",
	"TestStubsRefuseUnexpectedInvocation",
}

var testCensus = census.New("agentversions", partialRunAcknowledgement, caseFloor, roster, map[string]int{})

type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "agentversions: "+format+"\n", args...)
	os.Exit(1)
}

func TestMain(m *testing.M) {
	if status := runMain(m); status != 0 {
		os.Exit(status)
	}
	os.Exit(0)
}

func toolDir(reporter harness.Reporter, name string) string {
	reporter.Helper()
	found, err := exec.LookPath(name)
	if err != nil {
		reporter.Fatalf("missing prerequisite: %s", name)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(found))
	if err != nil {
		reporter.Fatalf("cannot resolve %s: %v", found, err)
	}
	return resolved
}

func runMain(m *testing.M) int {
	reporter := mainReporter{}
	harness.MustHaveTools(reporter, "gpg", "gpgconf", "go", "jq")
	repoRoot = harness.Repository(reporter)
	jqDir = toolDir(reporter, "jq")
	goDir = toolDir(reporter, "go")
	result := harness.Run(reporter, harness.Spec{Argv: []string{"go", "env", "GOMODCACHE"}, Dir: repoRoot})
	if result.Status != 0 {
		reporter.Fatalf("cannot read GOMODCACHE: %s", result.Report())
	}
	goModCache = strings.TrimSpace(result.Stdout)
	stubsBinary = harness.Compile(reporter, "agentversions-stubs", "./script/test/pinsuite/agentversions/stubs")
	root, err := os.MkdirTemp("", "agentversions-suite.")
	if err != nil {
		reporter.Fatalf("cannot create the suite root: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		reporter.Fatalf("cannot resolve the suite root: %v", err)
	}
	suiteRoot = resolved
	defer func() { _ = os.RemoveAll(suiteRoot) }()
	stubsDir = filepath.Join(suiteRoot, "bin")
	if err := os.MkdirAll(stubsDir, 0o755); err != nil {
		reporter.Fatalf("cannot create the stubs directory: %v", err)
	}
	for _, name := range []string{"curl", "npm", "cosign"} {
		if err := os.Symlink(stubsBinary, filepath.Join(stubsDir, name)); err != nil {
			reporter.Fatalf("cannot link the %s stub: %v", name, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(suiteRoot, "gocache"), 0o755); err != nil {
		reporter.Fatalf("cannot create the Go build cache: %v", err)
	}
	claudeSigner = filepath.Join(suiteRoot, "claude-signer")
	return testCensus.RunMain(m)
}

func runRow(t *testing.T, name string, expected map[string]int, body func()) {
	t.Helper()
	testCensus.Register(name)
	before := testCensus.Counters()
	body()
	after := testCensus.Counters()
	if err := matchDelta(before, after, expected); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	testCensus.Complete(name)
}

func runLeaf(t *testing.T, body func(*testing.T)) {
	t.Helper()
	name := t.Name()
	testCensus.Register(name)
	body(t)
	testCensus.Complete(name)
}

func matchDelta(before, after, expected map[string]int) error {
	actual := map[string]int{}
	for key, value := range after {
		if value != before[key] {
			actual[key] = value - before[key]
		}
	}
	for key, wanted := range expected {
		if wanted != 0 {
			if got := actual[key]; got != wanted {
				return fmt.Errorf("counter %s delta %d, want %d", key, got, wanted)
			}
		}
		delete(actual, key)
	}
	if len(actual) != 0 {
		keys := make([]string, 0, len(actual))
		for key := range actual {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		return fmt.Errorf("unexpected counter increments: %v", actual)
	}
	return nil
}
