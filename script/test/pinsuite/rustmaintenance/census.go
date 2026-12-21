package rustmaintenance

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/census"
)

const (
	partialRunAcknowledgement = "AGENT_VM_RUSTMAINTENANCE_ALLOW_PARTIAL_RUN"
	caseFloor                 = 17
	verifiedOn                = "2026-11-25"
	expectedChecks            = 88
)

var roster = []string{
	"TestBootstrapExceptionRenewal",
	"TestCheckOfflineAndCISafe",
	"TestFirstAdoption",
	"TestFirstAdoptionPublicationFailure",
	"TestIdempotentRepeat",
	"TestIncompleteBackup",
	"TestNoSkipCalls",
	"TestNonDirectoryClosure",
	"TestPartialPinnedState",
	"TestPublicationRollback",
	"TestPublicationSignalWindows",
	"TestReadOnlyCheckWritesNothing",
	"TestRefusals",
	"TestRestorationFailure",
	"TestSignalDuringStaging",
	"TestSkipScan",
	"TestStagingFailures",
}

var testCensus = census.New("rustmaintenance", partialRunAcknowledgement, caseFloor, roster, map[string]int{"checks": expectedChecks})

type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "rustmaintenance: "+format+"\n", args...)
	os.Exit(1)
}

func finalizeRustMain(m *testing.M) int {
	flag.Parse()
	filtered := census.SelectedSubset()
	status := m.Run()
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"rustmaintenance: %s selected a subset, so the roster and counters were not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			census.FilteredBy(), partialRunAcknowledgement)
		return 1
	case filtered:
		fmt.Printf("rustmaintenance: %s selected a subset, so the roster and counters were not measured\n", census.FilteredBy())
		return status
	}
	_, _, failures := testCensus.Finish()
	for _, failure := range failures {
		fmt.Fprintf(os.Stderr, "rustmaintenance: %v\n", failure)
		status = 1
	}
	if status != 0 || len(failures) != 0 {
		return status
	}
	fmt.Printf("rust-toolchain maintenance suite passed (%d checks, frozen %s)\n", expectedChecks, verifiedOn)
	return 0
}
