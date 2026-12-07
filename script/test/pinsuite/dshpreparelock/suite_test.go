// Package dshpreparelock is the black-box owning suite for the dsh layer's preparation and
// owning-install hooks (#213 slice 6), ported from the deleted script/test/dsh-prepare-lock.sh.
//
// The cases live here: the roster, the per-rotation census and its floor, and one row per
// behaviour the two shipped entry points promise. Everything a case stages and every piece of
// evidence it asserts on belongs to the suite's own `fixture` package: the record, a record path and
// the fake manager's process are not values this package can obtain, so the ordinary way to reach
// evidence is an accessor, and every accessor validates first (#284). That is a guarantee about the
// fixture's API, not about a row that composes an absolute path of its own -- the fixture package's
// doc states that residue. The fixture's compile control keeps the guarantee, and it runs under
// `go test ./script/test/pinsuite/dshpreparelock/...`.
//
// Two census rules are stated here because both are whole-run properties and both are easy to get
// wrong in a way that looks green. The case floor compares *executed* cases and nothing else: a
// case counts when its body returns normally, never when it is registered, so a skip cannot pay
// for a case. A filter is not a gate: `-run`, `-skip` and `-list` are detected and fail unless
// AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN acknowledges the run is not a gate, because a filtered
// run cannot report the floor and must not look like one that did; and a run that grades no
// rotation fails outright, which is what closes every filter shape this suite does not detect.
package dshpreparelock

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshpreparelock/fixture"
)

// partialRunAcknowledgement is the only way to run a subset of this suite.
const partialRunAcknowledgement = "AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN"

// caseFloor is the number of cases one rotation of this package grades. The shell suite
// printed only its web rows and no count at all for the rest, so a deleted case of any
// other kind left no trace.
//
// It is stated twice on purpose: as a floor here and as the roster below. A number alone
// lets a renamed case pass, and a set alone would be a set that defines its own pass if it
// quietly shrank, so a rotation must complete exactly the roster *and* reach this number.
// The shell suite's 54 cases are ported one to one except one duplicate it carried
// (refresh-noop, whose argv and assertions are equal); #226's option-looking prefix is the 54th.
// The roster below is the authority on the count: 58 product rows and six harness controls -- the
// package's no-skip scan, the control over that scan, the control over manager-record binding, the
// store-recording control, the recovery-validation control and the containment control.
//
// The floor counts this package's cases. The fixture's own compile control is not one of them: it
// builds the two expressions #284 reproduced, which is not a case a row runs, and it is graded by
// `go test ./script/test/pinsuite/dshpreparelock/...` beside the rotation.
const caseFloor = 64

// roster is every case this package runs, alphabetical. A rotation -- one iteration of
// the whole package -- must complete exactly this set, which is what makes a case that
// stops running red even when -count=2 leaves a cumulative count that looks full.
var roster = []string{
	"TestInstallFailures/install-failure",
	"TestInstallFailures/install-preparation-rollback",
	"TestInstallFailures/install-soft-0",
	"TestInstallFailures/install-soft-1",
	"TestInstallFailures/install-version-mismatch",
	"TestInstallHappyPath/install",
	"TestInstallHappyPath/install-changed",
	"TestInstallLayouts/install-badmap",
	"TestInstallLayouts/install-bin-private",
	"TestInstallLayouts/install-escape",
	"TestInstallLayouts/install-missing",
	"TestInstallLayouts/install-no-package",
	"TestInstallLayouts/install-private",
	"TestInstallSignals/install-signal",
	"TestInstallSlots/install-env-before-helper",
	"TestInstallSlots/install-missing-contract",
	"TestInstallSlots/install-no-source",
	"TestInstallSlots/install-pnpm-mismatch",
	"TestNoSkipCalls",
	"TestPrepareAuthorization/no-fixture-root",
	"TestPrepareAuthorization/prefix-escape",
	"TestPrepareBaseOwnership/base-pin-missing",
	"TestPrepareBaseOwnership/manager12",
	"TestPrepareBaseOwnership/manifest-manager",
	"TestPrepareBaseOwnership/pnpm-mismatch",
	"TestPrepareCallerConfiguration/caller-config",
	"TestPrepareCallerWords/argv-contract",
	"TestPrepareCallerWords/argv-help",
	"TestPrepareCallerWords/argv-refresh-lock",
	"TestPrepareCallerWords/argv-source",
	"TestPrepareCallerWords/option-looking-prefix",
	"TestPrepareChangedSelection/changed",
	"TestPrepareChangedSelection/changed-moves-retained-snapshot",
	"TestPrepareCommittedBytes/equal-broken-pin",
	"TestPrepareCommittedBytes/equal-missing-pin",
	"TestPrepareCommittedBytes/tampered-workspace",
	"TestPrepareHostCheckout/host-checkout",
	"TestPrepareHostileEnvironment/env-before-argv",
	"TestPrepareHostileEnvironment/hostile-env",
	"TestPrepareManagerFailures/manager-failure",
	"TestPrepareManagerFailures/manager-version-mismatch",
	"TestPreparePublication/publication-restored",
	"TestPreparePublication/publication-rollback",
	"TestPrepareRefresh/refresh",
	"TestPrepareRefresh/refresh-changed-selection",
	"TestPrepareRefresh/refresh-drops-changed-metadata",
	"TestPrepareRefresh/refresh-orphan",
	"TestPrepareRefresh/refresh-retains-changed-metadata",
	"TestPrepareRejections/reject-bad-sri",
	"TestPrepareRejections/reject-no-sandbox",
	"TestPrepareRejections/reject-orphan",
	"TestPrepareRejections/reject-peer-wrong",
	"TestPrepareRejections/reject-private-pnpm",
	"TestPrepareReuse/equal",
	"TestPrepareReuse/equal-explicit",
	"TestPrepareSignals/prepare-signal",
	"TestPrepareUsage/argv-version-slot",
	"TestPrepareUsage/bad-version",
	"TestPrepareUsage/usage",
	"TestFactBinding",
	"TestFixtureContainment",
	"TestRecoveryValidation",
	"TestSkipScan",
	"TestStoreRecording",
}

// census counts the cases that ran, one rotation at a time.
//
// A rotation is one iteration of the whole package. `-count=2` runs every case twice in
// one process, and a single cumulative count would let the second iteration pay for a case
// the first one lost, so a name registered twice closes the rotation that just ended and
// grades it before the next one starts.
type census struct {
	mutex      sync.Mutex
	registered map[string]bool
	completed  []string
	graded     int
	rotations  int
	failures   []error
}

// register opens a case. A name seen twice in one process means the previous rotation
// finished: it is graded here, so each iteration answers for itself.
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

// complete records a case whose body returned normally. Completion is the only thing that
// counts: test state cannot answer it, because a parent does not inherit a skipped
// subtest's skip, and a registration is not a case.
func (c *census) complete(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.completed = append(c.completed, name)
}

// gradeLocked grades the rotation that just ended and starts the next one.
func (c *census) gradeLocked() {
	c.rotations++
	c.graded = len(c.completed)
	if c.graded < caseFloor {
		c.failures = append(c.failures, fmt.Errorf("executed %d %s (floor %d): a case stopped running",
			c.graded, caseWord(c.graded), caseFloor))
	}
	if missing, unexpected := rosterDiff(c.completed); len(missing) > 0 || len(unexpected) > 0 {
		c.failures = append(c.failures, fmt.Errorf("the cases that ran were not the roster: missing %v, unexpected %v",
			missing, unexpected))
	}
	c.registered = map[string]bool{}
	c.completed = nil
}

// finish grades the last rotation and returns what this process executed, how many
// rotations it saw, and every failure.
//
// A process that graded no rotation at all is a failure, not an empty pass: `-skip '.*'`,
// a renamed test function and any other way to empty the run leave the floor unmeasured,
// and a run that reports `executed 0 cases (floor 55) in 0 rotations` has to be red. The
// floor is only ever a property of a whole rotation, so there is no "nothing to check".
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

// suite is this package's case census. The fixture tree it used to hold is the fixture package's:
// the roots, the fake manager and the record paths are not this package's to name.
var suite = struct {
	census census
}{}

// rosterDiff is the completed set against the roster, both sorted.
func rosterDiff(completed []string) (missing, unexpected []string) {
	ran := map[string]bool{}
	for _, name := range completed {
		ran[name] = true
	}
	want := map[string]bool{}
	for _, name := range roster {
		want[name] = true
		if !ran[name] {
			missing = append(missing, name)
		}
	}
	for name := range ran {
		if !want[name] {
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

// run is t.Run with this suite's census: the body is one case, and it counts when the
// body returns normally.
func run(t *testing.T, name string, body func(*testing.T)) {
	t.Run(name, func(t *testing.T) {
		suite.census.register(t.Name())
		body(t)
		suite.census.complete(t.Name())
	})
}

// runCase is run for a case that is a whole test.
func runCase(t *testing.T, body func(*testing.T)) {
	suite.census.register(t.Name())
	body(t)
	suite.census.complete(t.Name())
}

// TestMain builds the one fixture tree every case stages inside, and then reports the
// case census.
//
// The tree is the fixture package's, because it outlives a case and because its roots, the fake
// manager and its records are the evidence the rows may not name: two fixture roots (the
// supported base pin and one this layer refuses), the fake manager they share, a copy of the
// composed helper in each, the PATH sentinels and the caller-supplied `outside` tree the escape
// rows need. The shell suite authorized exactly these once, and a case that re-authorized them
// per invocation would pay a copy and a pin check for something no case is about.
func TestMain(m *testing.M) {
	fixture.Setup(mainReporter{})

	// The floor is a property of the whole suite, so a filtered run cannot report it. It
	// says so and fails unless this run acknowledged that it is not a gate.
	//
	// The detected filter forms are named rather than guessed: `-run`, `-skip` and `-list`
	// can each empty or narrow the run, and `-skip '.*'` empties it completely while leaving
	// `-run` empty. Everything else fails closed through the census: a run that grades no
	// rotation is a failure, so a filter shape this block does not know is red rather than
	// green.
	flag.Parse()
	filtered := selectedSubset()
	status := m.Run()
	// The report grades every rotation of this process: -count=2 runs the whole package
	// twice, and each iteration answers for the cases it ran.
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"dshpreparelock: %s selected a subset, so the case floor was not measured; a filtered run is not a gate,"+
				" set %s=1 to run one anyway\n", filteredBy(), partialRunAcknowledgement)
		status = 1
	case filtered:
		fmt.Printf("dshpreparelock: %s selected a subset, so the case floor was not measured\n", filteredBy())
	default:
		executed, rotations, failures := suite.census.finish()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "dshpreparelock: %v\n", failure)
			status = 1
		}
		fmt.Printf("dshpreparelock: executed %d %s (floor %d) in %d %s\n",
			executed, caseWord(executed), caseFloor, rotations, rotationWord(rotations))
	}
	fixture.Close()
	os.Exit(status)
}

// selectedSubset reports whether this run narrowed or emptied the case set.
func selectedSubset() bool {
	for _, name := range subsetFlags {
		if narrowedFlag(name) {
			return true
		}
	}
	return false
}

// narrowedFlag reports whether one flag was given a value that selects less than everything.
// `-run=.*` is the whole set spelled out, so it is not a filter.
func narrowedFlag(name string) bool {
	selected := flag.Lookup("test." + name)
	if selected == nil {
		return false
	}
	value := selected.Value.String()
	if value == "" {
		return false
	}
	return name != "run" || value != ".*"
}

// subsetFlags are the flag names, in the order the message prefers, that can narrow or
// empty the run.
var subsetFlags = []string{"run", "skip", "list"}

// filteredBy names the flag that narrowed this run, so the message says which one.
func filteredBy() string {
	for _, name := range subsetFlags {
		if narrowedFlag(name) {
			return "-" + name
		}
	}
	return "a filter"
}

// mainReporter reports a fixture failure before any test exists by ending the process.
type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "dshpreparelock: "+format+"\n", args...)
	os.Exit(1)
}
