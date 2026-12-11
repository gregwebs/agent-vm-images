// Package dshupgrade is the black-box suite for the dsh upgrade workflow (#213
// slice 7), ported from the deleted `script/test/dsh-upgrade.py` and its fake
// `script/test/fixtures/dsh/upgrade-tools.py`.
//
// The subject is the shipped entry point `images/tools/dsh/upgrade-dsh.sh`, which
// `exec`s the image's pin writer; this suite supplies the writer on PATH and
// drives the entry point as a child. The fixture is one multi-call binary
// (`upgradetools`): the package manager, npm, git, go, cp, rm, the writer and
// adapter recorders, and docker and python3, which hand over to the consumers'
// self-test's own fakes. Every call it answers is recorded; a call it refuses is
// a violation event, and a run that carries one fails whatever its status.
//
// The fixture, the case path, the run and its outcome, and the evidence readers live in
// `dshupgrade/fixture`. This package is the rows: the roster, the floor, the census, one
// `Test*` per case, and one-line calls into the fixture's controls. The boundary and its
// residue are stated once, in that package's doc.
//
// Two whole-run rules are stated here because both are easy to get wrong in a way
// that looks green. The case floor compares *executed* cases and nothing else: a
// case counts when its body returns normally, never when it is registered, so a
// skip cannot pay for a case. A filter is not a gate: `-run`, `-skip` and `-list`
// are detected and fail unless AGENT_VM_DSHUPGRADE_ALLOW_PARTIAL_RUN
// acknowledges the run is not a gate, because a filtered run cannot report the
// floor and must not look like one that did; and a run that grades no rotation
// fails outright, which closes every filter shape this suite does not detect.
//
// What two harnesses used to catch, and no longer do. Before #267 the Python suite was
// the only harness for this workflow. During the port, this suite and that one ran as
// two independently written harnesses against the same entry point, and the Python one
// was a second opinion about the fixture: a manager graph edit, an npm reply, a git
// `ls-files` resolution, a seed byte, an environment variable or a seam spelled
// differently in one of them showed up as one suite red and the other green. For one
// commit the parity harness made that comparison exact -- every one of the Python
// suite's 88 invocations, inputs and outputs, against this suite's, byte for byte after
// a stated normalisation -- and then the Python suite and the instrument were deleted
// together. Nothing compares this fixture with an independent one now: every
// expectation below is a committed claim about the Go program, checked by this suite
// alone, and a fixture defect that agrees with a product defect is no longer caught by
// a second fixture.
//
// What the no-child rows rest on, since #288: the rows that claim a refused run started
// nothing run under an OS exec boundary that Setup proves once (harness.ProbeConfinement),
// the claim helpers in the fixture refuse an outcome that was not confined, and the census
// reports the mechanism and the cases that ran confined. A host without a working mechanism
// fails the suite rather than weakening the claim, and what this suite deliberately leaves
// narrower than that boundary is data in the fixture -- declaredLimits for a claim read over
// a narrower boundary, unrecordedAllowances for the interpreter the boundary must permit and
// no event records, unconfinedInvisibilities for a child an unconfined run cannot record at
// all -- witnessed from both sides by TestConfinementControl.
package dshupgrade

import (
	"fmt"
	"sort"
	"sync"
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// partialRunAcknowledgement is the only way to run a subset of this suite.
const partialRunAcknowledgement = "AGENT_VM_DSHUPGRADE_ALLOW_PARTIAL_RUN"

// caseFloor is the number of cases one rotation of this package grades: the
// Python suite's 80 case directories, one Go case each (it printed 49 PASS lines
// because several directories shared one line), six harness controls -- the
// skip scan, its control, the event-log control, the owner-lines control, the
// offline scan and the confinement control -- and one row that ported nothing because
// no row reached its subject (#347's TestAbandonRemovesNothing): 87, and #351's
// retained-preparation row: 88. Stated twice, as here and as the roster: a rotation must
// complete exactly the roster *and* reach this number.
//
// A control that moved into the fixture package did not move this number: it is
// still one case, invoked from the row that keeps its name.
const caseFloor = 88

// matrixCells is the inclusive rollback matrix: a forward failure at each of the
// five destinations and a restore failure at each destination up to and including
// it. Counted by TestRollbackMatrix from the cells that completed, once per
// invocation (so per rotation).
const matrixCells = 20

// roster is every case this package runs, alphabetical.
var roster = []string{
	"TestAbandonRemovesNothing",
	"TestConfinementControl",
	"TestCordis/duplicate-map",
	"TestCordis/extra",
	"TestCordis/family-drift",
	"TestCordis/final-drift",
	"TestCordis/missing-map",
	"TestCordis/proposal",
	"TestCordis/range",
	"TestCordis/repin",
	"TestCordis/reviewed-ambiguity",
	"TestCordis/reviewed-not-a-candidate",
	"TestCordis/stale",
	"TestDockerClientConfig/docker-config",
	"TestDockerClientConfig/docker-config-absent",
	"TestDockerClientConfig/docker-config-explicit",
	"TestEventLogControl",
	"TestFixtureToolsAreOffline",
	"TestGateOrdering/oracle-failure",
	"TestGateOrdering/runtime-failure",
	"TestHostCheckout/host-checkout",
	"TestNoSkipCalls",
	"TestOwnerLinesControl",
	"TestPrePublicationSignals/adoption-race",
	"TestPrePublicationSignals/nested-manager-escalation",
	"TestPrePublicationSignals/pre-publication-signal",
	"TestPrePublicationSignals/pre-publication-signal-term-error",
	"TestPrePublicationSignals/signal-leaves-descendant",
	"TestPublicationWindows/P1-mid-copy-signal",
	"TestPublicationWindows/P2-backup-phase-signal",
	"TestPublicationWindows/P3-restore-refused-signal",
	"TestPublicationWindows/P4-copied-undecided-signal",
	"TestPublicationWindows/P5-decided-unreported-signal",
	"TestPublicationWindows/P6-scratch-removal-failure",
	"TestRefresh/changed-selection-reviewed-map",
	"TestRefresh/refresh-drops-changed-metadata",
	"TestRefresh/refresh-orphan",
	"TestRefresh/refresh-retains-changed-metadata",
	"TestRefresh/reviewed-map-retains-changed-metadata",
	"TestRetainedRecovery/preparation-retained",
	"TestRefusals/ambiguous",
	"TestRefusals/duplicate",
	"TestRefusals/effective-peer",
	"TestRefusals/integrity",
	"TestRefusals/manager12",
	"TestRefusals/map-change",
	"TestRefusals/missing",
	"TestRefusals/peer-conflict",
	"TestRefusals/pnpm-tag",
	"TestRefusals/pnpm12",
	"TestRefusals/query-failure",
	"TestRefusals/sandbox",
	"TestRefusals/unknown",
	"TestRefusals/unpublished",
	"TestRollbackMatrix/publish-0-restore-0",
	"TestRollbackMatrix/publish-0-restore-none",
	"TestRollbackMatrix/publish-1-restore-0",
	"TestRollbackMatrix/publish-1-restore-1",
	"TestRollbackMatrix/publish-1-restore-none",
	"TestRollbackMatrix/publish-2-restore-0",
	"TestRollbackMatrix/publish-2-restore-1",
	"TestRollbackMatrix/publish-2-restore-2",
	"TestRollbackMatrix/publish-2-restore-none",
	"TestRollbackMatrix/publish-3-restore-0",
	"TestRollbackMatrix/publish-3-restore-1",
	"TestRollbackMatrix/publish-3-restore-2",
	"TestRollbackMatrix/publish-3-restore-3",
	"TestRollbackMatrix/publish-3-restore-none",
	"TestRollbackMatrix/publish-4-restore-0",
	"TestRollbackMatrix/publish-4-restore-1",
	"TestRollbackMatrix/publish-4-restore-2",
	"TestRollbackMatrix/publish-4-restore-3",
	"TestRollbackMatrix/publish-4-restore-4",
	"TestRollbackMatrix/publish-4-restore-none",
	"TestRules/ci-refusal",
	"TestRules/ci-refusal-scoped",
	"TestRules/duplicate-label",
	"TestRules/lock-installed-tree",
	"TestRules/package-manager-mismatch",
	"TestRules/pnpm-empty",
	"TestRules/relative-cordis",
	"TestRules/runtime-injection",
	"TestRules/unsupported-base",
	"TestSkipScan",
	"TestSuccess/base",
	"TestSuccess/default",
	"TestSuccess/exact",
	"TestSuccess/tag",
}

// confinedRoster is the cases one rotation must run at least one confined run of: the ones
// whose claim is that the run started no child, plus the control that witnesses the
// boundary itself. It is compared exactly, both ways, because a case that quietly stopped
// confining would leave its claim unmeasured and a case that started confining is a claim
// that moved.
var confinedRoster = []string{
	"TestConfinementControl",
	"TestHostCheckout/host-checkout",
	"TestRefusals/duplicate",
	"TestRefusals/missing",
	"TestRefusals/pnpm-tag",
	"TestRefusals/pnpm12",
	"TestRefusals/unknown",
	"TestRules/ci-refusal",
	"TestRules/runtime-injection",
	"TestRules/unsupported-base",
}

// caseCensus counts the cases that ran, one rotation at a time.
//
// A rotation is one iteration of the whole package. `-count=2` runs every case
// twice in one process, and a single cumulative count would let the second
// iteration pay for a case the first one lost, so a name registered twice closes
// the rotation that just ended and grades it before the next one starts.
type census struct {
	mutex      sync.Mutex
	registered map[string]bool
	completed  []string
	// confined lists the completed cases whose body ran a confined child, and confinedCount
	// is how many that was in the rotation just graded. The count comes from the same
	// grading as the roster, so the report cannot print a number the grading did not see.
	confined      []string
	confinedCount int
	graded        int
	rotations     int
	failures      []error
}

// caseCensus is the one census of this process. It stays in this package because the floor
// is a property of the rows' rotations, not of the fixture the cases stage inside.
var caseCensus census

// register opens a case. A name seen twice in one process means the previous
// rotation finished: it is graded here, so each iteration answers for itself.
func (c *census) register(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.registered == nil {
		c.registered = map[string]bool{}
	}
	if c.registered[name] {
		c.gradeLocked()
	}
	c.registered[name] = true
}

// complete records a case whose body returned normally. Completion is the only
// thing that counts: test state cannot answer it, because a parent does not
// inherit a skipped subtest's skip, and a registration is not a case.
func (c *census) complete(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.completed = append(c.completed, name)
}

// ranConfined records a completed case that ran a confined child.
func (c *census) ranConfined(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.confined = append(c.confined, name)
}

// gradeLocked grades the rotation that just ended and starts the next one.
func (c *census) gradeLocked() {
	c.rotations++
	c.graded = len(c.completed)
	if c.graded < caseFloor {
		c.failures = append(c.failures, fmt.Errorf("executed %d %s (floor %d): a case stopped running",
			c.graded, caseWord(c.graded), caseFloor))
	}
	if missing, unexpected := diff(roster, c.completed); len(missing) > 0 || len(unexpected) > 0 {
		c.failures = append(c.failures, fmt.Errorf("the cases that ran were not the roster: missing %v, unexpected %v",
			missing, unexpected))
	}
	c.confinedCount = len(c.confined)
	if c.confinedCount == 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"no case ran a confined child, so the confined roster (%d) was not measured", len(confinedRoster)))
	}
	if missing, unexpected := diff(confinedRoster, c.confined); len(missing) > 0 || len(unexpected) > 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"the cases that ran confined were not the confined roster: missing %v, unexpected %v", missing, unexpected))
	}
	c.registered = map[string]bool{}
	c.completed = nil
	c.confined = nil
}

// finish grades the last rotation and returns what this process executed, how
// many rotations it saw, and every failure.
//
// A process that graded no rotation at all is a failure, not an empty pass:
// `-skip '.*'`, a renamed test function and any other way to empty the run leave
// the floor unmeasured, and a run that reports `executed 0 cases (floor 85) in 0
// rotations` has to be red. The floor is only ever a property of a whole
// rotation, so there is no "nothing to check".
func (c *census) finish() (int, int, []error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if len(c.registered) > 0 {
		c.gradeLocked()
	}
	if c.rotations == 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"no rotation ran: nothing graded %d %s, so the floor was never measured", caseFloor, caseWord(caseFloor)))
	}
	return c.graded, c.rotations, c.failures
}

// confinedCases is how many cases ran a confined child in the rotation just graded. It is
// the same number gradeLocked compared with confinedRoster, so the report line cannot state
// a count the grading did not see.
func (c *census) confinedCases() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.confinedCount
}

// diff is one roster against what happened, both sorted: the rule both rosters use, in one
// place, so "missing" and "unexpected" cannot mean different things for the two.
func diff(want, got []string) (missing, unexpected []string) {
	happened := map[string]bool{}
	for _, name := range got {
		happened[name] = true
	}
	required := map[string]bool{}
	for _, name := range want {
		required[name] = true
		if !happened[name] {
			missing = append(missing, name)
		}
	}
	for name := range happened {
		if !required[name] {
			unexpected = append(unexpected, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	return missing, unexpected
}

// caseWord keeps the report's grammar from claiming "1 cases".
func caseWord(count int) string {
	if count == 1 {
		return "case"
	}
	return "cases"
}

// rotationWord is caseWord for iterations of the whole package.
func rotationWord(count int) string {
	if count == 1 {
		return "rotation"
	}
	return "rotations"
}

// run is t.Run with this suite's census: the body is one case, and it counts when
// the body returns normally.
// It returns whether the case's body returned true, which is how the rollback
// matrix counts the cells that completed.
func run(t *testing.T, name string, body func(*testing.T)) bool {
	return t.Run(name, func(t *testing.T) {
		caseCensus.register(t.Name())
		confinedRuns := fx.ConfinedRuns()
		body(t)
		if fx.ConfinedRuns() > confinedRuns {
			caseCensus.ranConfined(t.Name())
		}
		caseCensus.complete(t.Name())
	})
}

// runCase is run for a case that is a whole test.
func runCase(t *testing.T, body func(*testing.T)) {
	caseCensus.register(t.Name())
	confinedRuns := fx.ConfinedRuns()
	body(t)
	if fx.ConfinedRuns() > confinedRuns {
		caseCensus.ranConfined(t.Name())
	}
	caseCensus.complete(t.Name())
}
