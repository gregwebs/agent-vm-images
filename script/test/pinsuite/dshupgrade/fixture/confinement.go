package fixture

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// Confinement: what a refused run may exec, and the claims this suite deliberately reads
// over a narrower boundary.
//
// The boundary is harness.ProbeConfinement's, proved once in Setup. A row asks for it with
// Call.Confined(); a fixture that could not prove it failed before any case ran. There is
// no unconfined fallback, because a run that can exec by absolute path cannot support a
// no-child claim whatever the event log says (#288).

// entryInterpreter is the program the kernel execs to run the entry point. Every confined
// allowance names it, and it is the one executable there that no event can record: a
// child started by this path is the same file the run itself needed, so by absolute path
// the boundary must permit it and the log cannot hold it (unrecordedAllowances). By name,
// `bash` is a persona and its call is an event (#333).
const entryInterpreter = "/bin/bash"

// confinedRuns counts the runs this process started confined and finished. A case counts
// as confined in the census when this number rose during its body, so the report is about
// runs that happened and not about calls that asked; the count is what makes a rotation
// with no confined run a failure rather than a report green over nothing.
var confinedRuns int64

// ConfinedRuns is how many confined runs have completed in this process.
func ConfinedRuns() int { return int(atomic.LoadInt64(&confinedRuns)) }

// ConfinementMechanism is the mechanism Setup proved on this host, for the census line.
// It returns no path: the fixture boundary holds, and a report only needs the facility.
func ConfinementMechanism() harness.Mechanism { return suite.confinement.Mechanism() }

// recordedConfinement counts one confined run, once its child has finished.
func recordedConfinement(call *Call) {
	if call.confined {
		atomic.AddInt64(&confinedRuns, 1)
	}
}

// refusedRunAllowance is what a confined refused run may exec, derived from values rather
// than listed: the interpreter the call is started with, the fixture binary that answers
// the writer's name (and, since #333, `bash`), and the writer itself. The case root and
// its records are writable because the product writes there; the working directory is
// present as an empty directory on Linux, so the child has the directory it was started
// in without seeing the checkout at that path.
//
// The witness stub's interpreter is added only when the stub is active, so the stub sweep
// stays a measurement: without it every confined case would redden on "cannot exec the
// writer" instead of on what it asserts.
func (f *Case) refusedRunAllowance(argv []string, dir string) harness.Allowance {
	f.t.Helper()
	var executables []harness.Executable
	add := func(path string) {
		executable, err := harness.ResolveExecutable(path)
		if err != nil {
			f.t.Fatalf("the confined run cannot allow %s: %v", path, err)
		}
		executables = append(executables, executable)
	}
	add(argv[0])
	add(filepath.Join(f.tools, "upgrade-tools"))
	add(suite.writer)
	if os.Getenv(witnessStubVariable) != "" {
		add(stubInterpreter(f.t))
	}
	return harness.Allowance{
		Executables: executables,
		Writable:    []string{f.root, f.records},
		Present:     []string{dir},
	}
}

// stubInterpreter is the program the witness stub's own `#!` line names: the kernel execs
// it to run the stub, so the allowance has to name it too.
func stubInterpreter(t *testing.T) string {
	t.Helper()
	body := harness.ReadFile(t, suite.writer)
	first, _, _ := strings.Cut(string(body), "\n")
	if !strings.HasPrefix(first, "#!") {
		t.Fatalf("the witness stub %s carries no interpreter line", suite.writer)
	}
	return strings.TrimSpace(strings.TrimPrefix(first, "#!"))
}

// declaredLimit is one claim this suite deliberately reads over a narrower boundary than
// the OS confinement, as data rather than as prose.
//
// TestConfinementControl witnesses every entry from both sides: the mutant writes its
// witness where the claim is read and the claim stays green (the limit is real), and the
// same mutant's witness is absent beyond that boundary while the claim still cannot be
// read there. An entry that stops being true reddens that control rather than leaving a
// sentence standing: a strengthened claim, or a mechanism that starts observing what this
// says it cannot, is a declaration to delete.
type declaredLimit struct {
	// claim is the Require* helper whose reading is limited, by the name a row calls.
	claim string
	// confined is the boundary the limit is declared for: true when the limit exists on a
	// confined run, false when the claim is only read over an unconfined one.
	confined bool
	// mutant is the line injected before the entry point's `exec`, naming its witness
	// with Marker so the control resolves it through the case's record rule.
	mutant string
	// witness is the record-relative file the mutant's own child writes.
	witness string
	// claimHolds is the declared direction: over the live mutant at `confined`, the claim
	// still passes.
	claimHolds bool
	// reason is why the claim cannot be stronger at that boundary.
	reason string
}

var declaredLimits = []declaredLimit{
	{
		claim:      "RequireNoDockerChild",
		confined:   false,
		mutant:     "/usr/bin/touch " + Marker("escaped-unconfined"),
		witness:    "escaped-unconfined",
		claimHolds: true,
		reason: "these runs legitimately start python3, node and the positive path's host " +
			"tools; an allowlist would be the host, so a child the fixture does not answer " +
			"is invisible here (#288)",
	},
	{
		claim:      "RequireOnlyEntryPointEvents",
		confined:   true,
		mutant:     "/usr/bin/touch " + Marker("escaped-swallowed") + " || :",
		witness:    "escaped-swallowed",
		claimHolds: true,
		reason: "confinement prevents the child but does not observe the attempt: a subject " +
			"that discards the denial stays green (measured M4/M5)",
	},
}

// unrecordedAllowance is one entry in a confined run's allowance that no fixture event
// records: the interpreter the boundary must permit, and nothing the named claim can see
// when a child is started through it.
//
// It is the opposite shape to declaredLimit, and it is a second kind rather than an entry
// there because the witness runs the other way. A declaredLimit says "prevented here,
// witness absent past that boundary, and the claim cannot be read there"; this one says
// "permitted here, witness written, and the claim stays green while it happens". Folding it
// into declaredLimit would invert that type's witness expectation and turn its claimHolds
// into the wrong question: this is not a limit that pretends prevention.
//
// TestConfinementControl witnesses it from both sides: unconfined, the mutant is live and
// the claim cannot be read there; confined, the mutant's witness is *written* and the claim
// still reports nothing. The confined witness is the direction that can stop being true: a
// shrunken allowance prevents the program, so that leg reddens saying the allowance changed
// rather than passing over a stale declaration. #333 narrowed this from the two host tools
// the entry point used to start (`bash`, `dirname`) to the interpreter alone: the product
// starts nothing by name before its hand-over, and `bash` by name is a recorded persona.
type unrecordedAllowance struct {
	// claim is the Require* helper that cannot see a child started through these programs,
	// by the name a row calls.
	claim string
	// confined is the boundary the declaration is about: the allowance exists only over a
	// confined run, which is what permits the program. Declared over an unconfined run it
	// would witness nothing, because an unconfined run permits every program.
	confined bool
	// tools are the absolute paths the allowance permits and no event can record. They are
	// what refusedRunAllowance adds beyond the fixture's own answers, not a second copy of
	// it: a path the allowance starts exposing is in this declaration the moment it is
	// exposed.
	tools []string
	// mutant is the line injected before the entry point's `exec`, starting a child through
	// one of `tools` and naming its witness with Marker so the control resolves it through
	// the case's record rule.
	mutant string
	// witness is the record-relative file that child writes.
	witness string
	// reason is why the claim cannot see the child, and it stays here: the places that
	// state this limit -- entryInterpreter's comment and RequireOnlyEntryPointEvents' --
	// refer to this declaration rather than repeating it.
	reason string
}

var unrecordedAllowances = []unrecordedAllowance{
	{
		claim:    "RequireOnlyEntryPointEvents",
		confined: true,
		tools:    []string{entryInterpreter},
		mutant:   entryInterpreter + " -c 'printf x > " + Marker("escaped-interpreter") + "'",
		witness:  "escaped-interpreter",
		reason: "the kernel execs this interpreter to run the entry point, so the allowance names it, " +
			"and a child started by its absolute path (or $BASH) is that same file: an exec " +
			"allowlist cannot permit the first exec and refuse the next, and the fixture answers " +
			"names, not paths. By name, bash is a persona and its call is an event (#333)",
	},
}

// unconfinedInvisibility is one claim this suite reads over an *unconfined* run, and the
// child it cannot see there: a host program started by absolute path records no event,
// because the fixture's log holds the calls it answered, not the programs the OS started.
//
// It is a third kind because neither of the other two fits, and the difference is the
// boundary the claim is read over rather than a matter of wording. A declaredLimit is
// either a claim the opposite boundary refuses (its confined:false entries are read only
// unconfined, and a confined outcome reddens them with "the declaration is over") or a
// prevention the claim cannot observe; the prefix claim is read over *both* boundaries --
// TestHostCheckout's confined leg asserts it -- and there is nothing to prevent on the
// side this declaration is about. An unrecordedAllowance is a tool the *allowance* permits
// inside confinement, and its control refuses an entry declared over the unconfined run;
// this one exists because the run is unconfined.
//
// TestConfinementControl witnesses it from both sides: unconfined, the mutant's witness is
// written while the claim reports nothing (the blind spot is real, and it is the absence of
// a boundary); confined, the same mutant's witness is absent while the claim still reports
// nothing (so the absence above is the boundary's and not a dead mutant). A claim that
// starts reporting the mutant reddens saying the blind spot closed, which is a declaration
// to delete rather than to weaken.
type unconfinedInvisibility struct {
	// claim is the Require* helper whose reading is blind on an unconfined run, by the name
	// a row calls.
	claim string
	// mutant is the line injected before the entry point's `exec`, naming its witness with
	// Marker so the control resolves it through the case's record rule.
	mutant string
	// witness is the record-relative file the mutant's own child writes.
	witness string
	// reason is why the claim cannot see the child, and it stays here: the places that state
	// this limit -- RequireFirstEventIsEntryPoint's doc and this slice's comment -- refer to
	// this declaration rather than repeating it.
	reason string
}

var unconfinedInvisibilities = []unconfinedInvisibility{
	{
		claim: "RequireFirstEventIsEntryPoint",
		// `|| :` because the measuring run has to reach the hand-over in both legs: without
		// it, the confined leg's denial ends the entry point's script under `set -e`, and the
		// run whose claim is then unreadable is not the run this declaration is about.
		mutant:  "/usr/bin/touch " + Marker("before-entry-absolute") + " || :",
		witness: "before-entry-absolute",
		reason: "the prefix claim reads the fixture's event log, and the log holds the calls the " +
			"fixture answered: a host program the entry point's own script starts by absolute " +
			"path before its `exec` writes no event, so the claim is about fixture-answered " +
			"children (#292). The entry interpreter's absolute path is the same blind spot " +
			"inside the boundary (unrecordedAllowances)",
	},
}
