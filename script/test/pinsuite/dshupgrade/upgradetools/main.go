// Command upgradetools is the dsh upgrade fixture: one multi-call binary that
// answers every persona the shipped entry point starts through the case PATH.
//
// A persona is selected by the name it was invoked under (`filepath.Base(os.Args[0])`),
// which is how the fixture installs itself: each case symlinks the names it needs
// to one copy of this program, so `npm` is this binary, `docker` is this binary,
// and the manager seam is a second, regular-file copy (the seam refuses symlink
// executables).
//
// Two things follow from being the fixture rather than a set of shell scripts.
// First, every call is recorded in one event log, written before the persona
// behaves, so a call that is killed mid-flight still has its line. Second, a call
// the fixture cannot answer is a violation event and a non-zero exit: the Python
// fixture asserted, and an assertion's exit 1 could be absorbed by a refusal row
// that expected 1. A violation cannot -- the suite fails any run whose log holds
// one, whatever its status.
//
// It was ported from `script/test/fixtures/dsh/upgrade-tools.py`, deleted with it; the
// paragraphs above are the design as it now stands, not a claim of parity with that file.
//
// The personas are the package manager (`pnpm-fixture`), npm, go, git, cp, rm,
// the `avm-pin` and `recipe-build` recorders, docker and python3, which hand
// over to the consumers' self-test's own fakes so the focused gate's daemon and
// interpreter have one model in this repository rather than two, and the host shell
// (`bash`), which hands over to the interpreter the environment names.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixturenames"
)

// The self-test that owns the fake docker client and the fake python3. The
// docker and python3 personas exec it, so the focused gate's daemon and
// interpreter are modelled once in this repository.
const consumersSelfTest = "script/test/standard-node-consumers-self-test.py"

func main() {
	for _, problem := range registryProblems() {
		fmt.Fprintf(os.Stderr, "upgrade-tools: %s\n", problem)
		os.Exit(1)
	}
	name := filepath.Base(os.Args[0])
	arguments := os.Args[1:]
	status, err := dispatch(name, arguments)
	if err != nil {
		violate(name, err)
	}
	os.Exit(status)
}

// handlers is the per-persona behaviour, keyed by the registry's names. It is a map
// rather than a switch so that the registry and the behaviour can be compared: a
// persona with no handler, or a handler for a name the registry does not declare, is
// refused at startup instead of falling through to "unexpected fake tool" at run time.
var handlers = map[string]func([]string) (int, error){
	"pnpm-fixture": manager,
	"npm":          npm,
	"go":           goTool,
	"git":          gitTool,
	"cp":           copyTool,
	"rm":           removeTool,
	"docker":       dockerTool,
	"python3":      pythonTool,
	"avm-pin":      avmPin,
	"recipe-build": recipeBuild,
	"bash":         bashTool,
}

// registryProblems is the registry and the handlers against each other, both ways.
func registryProblems() []string {
	var problems []string
	declared := map[string]bool{}
	for _, name := range fixturenames.Personas {
		declared[name] = true
		if _, handled := handlers[name]; !handled {
			problems = append(problems, fmt.Sprintf("the registry declares the persona %q and this binary has no handler for it", name))
		}
	}
	for name := range handlers {
		if !declared[name] {
			problems = append(problems, fmt.Sprintf("this binary handles %q, which the registry does not declare as a persona", name))
		}
	}
	for _, name := range fixturenames.Sentinels {
		if declared[name] {
			problems = append(problems, fmt.Sprintf("%q is both a persona and a sentinel", name))
		}
		if _, handled := handlers[name]; handled {
			problems = append(problems, fmt.Sprintf("%q is a sentinel and this binary also handles it as a persona", name))
		}
	}
	return problems
}

// dispatch runs one persona. The selection is the registry's: a sentinel is a
// violation, a persona is its handler, and any other name is the unexpected-tool
// refusal -- there is no second list of names to keep in step.
func dispatch(name string, arguments []string) (int, error) {
	for _, sentinel := range fixturenames.Sentinels {
		if name == sentinel {
			// A PATH manager is never the reviewed one. The sentinel records the defect
			// and exits 9, so a case that expects zero manager calls and a case that
			// expects the authorized fake both see it.
			message := fmt.Sprintf("a PATH %s is never the reviewed manager (%s)", name, strings.Join(arguments, " "))
			if err := eventlog.Violate(logPath(), eventlog.KindViolation, message); err != nil {
				return 0, err
			}
			fmt.Fprintf(os.Stderr, "upgrade-tools: %s\n", message)
			return 9, nil
		}
	}
	handler, known := handlers[name]
	if !known {
		return 0, fmt.Errorf("unexpected fake tool %q: not a persona or a sentinel in dshupgrade/fixturenames", name)
	}
	return handler(arguments)
}

// violate records the call the fixture refused and exits 1. The event is written
// first: a violation that could not be recorded is still a failure, but a
// recorded one is what the suite can point at.
func violate(name string, err error) {
	message := fmt.Sprintf("%s: %v", name, err)
	if recordErr := eventlog.Violate(logPath(), kindOf(name), message); recordErr != nil {
		fmt.Fprintf(os.Stderr, "upgrade-tools: cannot record the violation: %v\n", recordErr)
	}
	fmt.Fprintf(os.Stderr, "upgrade-tools: %s\n", message)
	os.Exit(1)
}

// kindOf is the persona's event kind. An unknown name cannot be violated against
// a kind this grammar does not define, so it is a violation event.
func kindOf(name string) eventlog.Kind {
	if name == "pnpm-fixture" {
		return eventlog.KindPNPM
	}
	kind := eventlog.Kind(name)
	if eventlog.Known(kind) {
		return kind
	}
	return eventlog.KindViolation
}

// logPath is the case's event log. A persona without one cannot run: the log is
// the suite's only evidence of the call.
func logPath() string { return os.Getenv("DSH_TEST_LOG") }

// record appends one event, in the case's log, before the persona behaves.
func record(kind eventlog.Kind, role eventlog.Role, value any) error {
	path := logPath()
	if path == "" {
		return fmt.Errorf("DSH_TEST_LOG is unset: a call the fixture cannot record is a call the suite cannot see")
	}
	return eventlog.Append(path, kind, role, value)
}

// execReplacing replaces this process, as `syscall.Exec` and the reference
// implementations do: the caller's process id, its process group and its parent
// are unchanged, which is what the signal rows require of the children they kill.
func execReplacing(program string, arguments []string) error {
	if err := syscall.Exec(program, arguments, os.Environ()); err != nil {
		return fmt.Errorf("cannot exec %s: %v", program, err)
	}
	return nil
}

// requireVariable is a persona's prerequisite: a variable that names the absolute
// program it hands over to.
func requireVariable(name string) (string, error) {
	value := os.Getenv(name)
	if value == "" {
		return "", fmt.Errorf("%s is unset: this persona hands over to the program it names", name)
	}
	return value, nil
}

// repository is the checkout the fixture was built in, as the suite names it.
func repository() string { return os.Getenv("DSH_TEST_REPO") }
