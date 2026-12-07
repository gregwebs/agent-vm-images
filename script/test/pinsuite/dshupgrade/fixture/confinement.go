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

// entryHostTools are the host programs images/tools/dsh/upgrade-dsh.sh and
// script/build/avm-pin.sh run before the hand-over to the writer: bash runs both scripts,
// and dirname resolves the entry point's own directory. It is the minimal set this suite
// measured; ClosedPathControl refuses a name here that hostTools does not also declare, so
// the allowance cannot quietly expose a program the closed PATH never had.
var entryHostTools = []string{"bash", "dirname"}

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
// than listed: the interpreter the call is started with, the link targets of
// entryHostTools in the case's bin, the fixture binary that answers the writer's name, and
// the writer itself. The case root and its records are writable because the product writes
// there; the working directory is present as an empty directory on Linux, so the child has
// the directory it was started in without seeing the checkout at that path.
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
	for _, tool := range entryHostTools {
		add(filepath.Join(f.tools, tool))
	}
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
