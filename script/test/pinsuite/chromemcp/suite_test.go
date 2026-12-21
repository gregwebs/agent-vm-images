package chromemcp

import (
	"fmt"
	"os"
	"sort"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/census"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	partialRunAcknowledgement = "AGENT_VM_CHROMEMCP_ALLOW_PARTIAL_RUN"
	caseFloor                 = 34
)

var roster = []string{
	"TestChromeToolsRefuseUnexpectedInvocation",
	"TestNoSkipCalls",
	"TestS1SignalDuringBackup",
	"TestS2SignalDuringPublication/1",
	"TestS2SignalDuringPublication/4",
	"TestS2SignalDuringPublication/first-adoption-4",
	"TestS2SignalNumber/HUP",
	"TestS2SignalNumber/INT",
	"TestS3SignalAfterEveryCopyReturned",
	"TestS4SignalOverIncompleteRollback",
	"TestS5SignalAfterDecision",
	"TestS6SignalDuringResolve",
	"TestSkipScan",
	"TestT10TarballNotLockedRefused",
	"TestT11Attestations/none",
	"TestT11Attestations/two",
	"TestT11Attestations/zero",
	"TestT12GHVerification/fail",
	"TestT12GHVerification/wrong-subject",
	"TestT13GitHubActionsRefusedWithoutDockerCall",
	"TestT14PublicationFailureRestores/0",
	"TestT14PublicationFailureRestores/2",
	"TestT14PublicationFailureRestores/4",
	"TestT14PublicationFailureRestores/first-adoption-3",
	"TestT15IncompleteRecoveryRetainsBackups",
	"TestT1PublishesResolvedProposalAndStagedPins",
	"TestT2FirstAdoptionCreatesLockPinsBundle",
	"TestT3NoArgumentFollowsDistTagsLatest",
	"TestT4UnchangedSelectionPublishesNothing",
	"TestT5PartialPinnedStateRefused",
	"TestT6VersionRangeRefusedBeforeContainerWork",
	"TestT7ResolveExitOneLeavesSourcesUnchangedAndRemovesContainer",
	"TestT8ResolveKilledLeavesSourcesUnchangedAndRemovesContainer",
	"TestT9TwoPackageClosureRefused",
}

var testCensus = census.New("chromemcp", partialRunAcknowledgement, caseFloor, roster, map[string]int{})

type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "chromemcp: "+format+"\n", args...)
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
	harness.MustHaveTools(reporter, "go", "bash", "jq", "sha256sum", "sha512sum", "base64", "od", "awk", "timeout", "cmp")
	repoRoot = harness.Repository(reporter)
	assertLockTemplate(reporter)
	avmPinFixture = harness.BuildAVMPinFixture(reporter)
	toolsBinary = harness.Compile(reporter, "chromemcp-tools", "./script/test/pinsuite/chromemcp/tools")
	root, err := os.MkdirTemp("", "chromemcp-suite.")
	if err != nil {
		reporter.Fatalf("cannot create the suite root: %v", err)
	}
	resolved, err := evalSymlinks(root)
	if err != nil {
		reporter.Fatalf("cannot resolve the suite root: %v", err)
	}
	suiteRoot = resolved
	defer func() { _ = os.RemoveAll(suiteRoot) }()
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
