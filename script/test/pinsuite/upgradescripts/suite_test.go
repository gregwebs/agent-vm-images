package upgradescripts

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
	partialRunAcknowledgement = "AGENT_VM_UPGRADESCRIPTS_ALLOW_PARTIAL_RUN"
	caseFloor                 = 25
)

var roster = []string{
	"TestAbsentInputRefused/bridge",
	"TestAbsentInputRefused/pi",
	"TestBridgeUpgradePublicationRows/publishes-four-inputs",
	"TestBridgeUpgradePublicationRows/restored-failure",
	"TestBridgeUpgradePublicationRows/rollback-incomplete",
	"TestBridgeUpgradePublicationRows/signal-during-publish",
	"TestBridgeUpgradePublicationRows/signal-during-backup",
	"TestBridgeUpgradeRefusesNpmModel",
	"TestBridgeUpgradeRuntimeInjection",
	"TestDockerfileLabelHelper",
	"TestNPMStubRefusesUnexpectedInvocation",
	"TestNoSkipCalls",
	"TestPiUpgradeCIRefusal",
	"TestPiUpgradePartialPublishRestores",
	"TestPiUpgradePublicationRows/publishes-four-inputs",
	"TestPiUpgradePublicationRows/restored-failure",
	"TestPiUpgradePublicationRows/rollback-incomplete",
	"TestPiUpgradePublicationRows/signal-during-publish",
	"TestPiUpgradePublicationRows/signal-during-backup",
	"TestPiUpgradeRefusesNpmModel",
	"TestPiUpgradeRemovalIsVerified",
	"TestPiUpgradeRuntimeInjection",
	"TestResolveNpmVersion",
	"TestSkipScan",
	"TestUpgradeHelperTable",
}

var testCensus = census.New("upgradescripts", partialRunAcknowledgement, caseFloor, roster, map[string]int{"publication_rows": 13})

type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "upgradescripts: "+format+"\n", args...)
	os.Exit(1)
}

func TestMain(m *testing.M) {
	if status := runMain(m); status != 0 {
		os.Exit(status)
	}
	os.Exit(0)
}

func runMain(m *testing.M) int {
	reporter := mainReporter{}
	harness.MustHaveTools(reporter, "bash", "jq", "node", "go", "git", "sha256sum", "stat", "cmp")
	repoRoot = harness.Repository(reporter)
	jqDir = toolDir(reporter, "jq")
	nodeDir = toolDir(reporter, "node")
	piPin = readPin(reporter, "images/tools/pi/package.json", "dependencies", "@earendil-works/pi-coding-agent")
	bridgePin = readPin(reporter, "images/tools/pi/bridge/package.json", "dependencies", "pi-claude-bridge")
	pnpmPin = readPin(reporter, "images/pnpm/pin.json", "version")
	avmPinFixture = harness.BuildAVMPinFixture(reporter)
	stubsBinary = harness.Compile(reporter, "upgradescripts-npm", "./script/test/pinsuite/upgradescripts/npmstub")
	root, err := os.MkdirTemp("", "upgradescripts-suite.")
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
		reporter.Fatalf("cannot create the fixture bin directory: %v", err)
	}
	harness.CopyFile(reporter, avmPinFixture, filepath.Join(stubsDir, "avm-pin"))
	if err := os.Chmod(filepath.Join(stubsDir, "avm-pin"), 0o755); err != nil {
		reporter.Fatalf("cannot make avm-pin executable: %v", err)
	}
	if err := os.Symlink(stubsBinary, filepath.Join(stubsDir, "npm")); err != nil {
		reporter.Fatalf("cannot link the npm stub: %v", err)
	}
	context := os.Getenv("RECIPE_CONTRACT_CONTEXT")
	if context == "" {
		private := harness.PrivateContext(reporter, "upgradescripts")
		result := harness.Run(reporter, harness.Spec{
			Argv: []string{"bash", filepath.Join(repoRoot, "script", "build", "recipe-contract.sh"), "--native", "--copy-to", private},
			Dir:  repoRoot,
		})
		if result.Status != 0 {
			reporter.Fatalf("cannot build the composed recipe-contract helper: %s", result.Report())
		}
		context = strings.TrimSpace(result.Stdout)
	}
	composedContract = filepath.Join(context, "out", "recipe-contract")
	if info, err := os.Stat(composedContract); err != nil || !info.Mode().IsRegular() {
		reporter.Fatalf("no composed recipe-contract helper at %s", composedContract)
	}
	return testCensus.RunMain(m)
}

func deltaMap(pairs ...any) map[string]int {
	result := map[string]int{}
	for index := 0; index+1 < len(pairs); index += 2 {
		name, _ := pairs[index].(string)
		value, _ := pairs[index+1].(int)
		result[name] = value
	}
	return result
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

var _ = exec.LookPath
