package parentpins

import "github.com/gregwebs/agent-vm-images/script/test/pinsuite/census"

const (
	partialRunAcknowledgement = "AGENT_VM_PARENTPINS_ALLOW_PARTIAL_RUN"
	caseFloor                 = 22
)

var roster = []string{
	"TestT0aRetriesPassingAttemptAcrossUTCRollover",
	"TestT0bRaisesStableFailureOnce",
	"TestT0cFailsAfterTwoUTCRollovers",
	"TestT0dDiscountsRolledOverCounts",
	"TestT3bRefusesRecipeOnDiskNotInInventory",
	"TestT6BootstrapsAllPinsAndReportsUnchanged",
	"TestT7RefusesAllResolutionMutations",
	"TestT8SelectionAndAdoptionStates",
	"TestT9RefusesDirtyInputsAndDestinations",
	"TestT10RefusesDestinationAncestorProblems",
	"TestT11RefusesMidRunChanges",
	"TestT12RestoresEveryDestinationAfterFailedCopy",
	"TestT13RefreshesChangedDebianDigestWithStableUTCDate",
	"TestT14RefreshesReleasedStandardVersion",
	"TestT15RetainsRecoveryRecordAfterFailedRestore",
	"TestT15bSignalWindows",
	"TestT16RefusesHostileStagerOutput",
	"TestT17KeepsClosedAptGapRecord",
	"TestT18CoPublishesBaseManifestAndExtensionDefault",
	"TestNoSkipCalls",
	"TestSkipScan",
	"TestParentPinsToolsRefuseUnexpectedInvocation",
}

var expectedCounters = map[string]int{"refusals": 19, "unchanged": 83}

var testCensus = census.New("parentpins", partialRunAcknowledgement, caseFloor, roster, expectedCounters)
