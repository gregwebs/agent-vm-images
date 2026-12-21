package baseinputs

import "github.com/gregwebs/agent-vm-images/script/test/pinsuite/census"

const (
	partialRunAcknowledgement = "AGENT_VM_BASEINPUTS_ALLOW_PARTIAL_RUN"
	caseFloor                 = 10
)

var roster = []string{
	"TestB1GeneratesOrderedManifestAndDefault",
	"TestB2ReportsAndRepairsDrift",
	"TestB3ModeFlipsAreNotIdentity",
	"TestB4OnlyTrackedRegularFilesSelectable",
	"TestB5VerifierRefusesMalformedManifest",
	"TestB6MissingMalformedMismatchedStamps",
	"TestB7PublicationTransaction",
	"TestB8StageFromOverlay",
	"TestNoSkipCalls",
	"TestSkipScan",
}

var expectedCounters = map[string]int{"refusals": 18, "runs": 42}

var testCensus = census.New("baseinputs", partialRunAcknowledgement, caseFloor, roster, expectedCounters)
