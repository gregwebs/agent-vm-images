package dshpreparelock

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestMain builds the one fixture tree every case stages inside, and then reports the
// case census.
//
// The tree is created here because it outlives a case: two fixture roots (the supported
// base pin and one this layer refuses), the fake manager they share, a copy of the
// composed helper in each, the PATH sentinels and the caller-supplied `outside` tree the
// escape rows need. The shell suite authorized exactly these once, and a case that
// re-authorized them per invocation would pay a copy and a pin check for something no
// case is about.
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "dsh-prepare-lock-test.")
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: cannot create the suite root: %v\n", err)
		os.Exit(1)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: cannot resolve %s: %v\n", root, err)
		os.Exit(1)
	}
	// The gate audits nothing here, but a 0700 root would make the publication cases fail
	// for a reason no case is about once a payload is published a+rX.
	if err := os.Chmod(resolved, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: cannot open up %s: %v\n", resolved, err)
		os.Exit(1)
	}
	suite.root = resolved
	suite.bin = filepath.Join(resolved, "bin")
	suite.cases = filepath.Join(resolved, "cases")
	suite.tools = filepath.Join(resolved, "tools")
	suite.tmp = filepath.Join(resolved, "tmp")
	suite.fixtureRoot = filepath.Join(resolved, "root")
	suite.foreignRoot = filepath.Join(resolved, "foreign-root")
	suite.outside = filepath.Join(resolved, "outside")
	for _, directory := range []string{
		suite.bin, suite.cases, suite.tools, suite.tmp, suite.fixtureRoot, suite.foreignRoot, suite.outside,
		filepath.Join(suite.fixtureRoot, "pnpm"),
		filepath.Join(suite.foreignRoot, "pnpm"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "dshpreparelock: cannot create %s: %v\n", directory, err)
			os.Exit(1)
		}
	}
	// Only the tools a real run needs, under this run's own names: nothing else the host
	// happens to have installed may satisfy a lookup.
	for _, name := range []string{"jq", "sha256sum", "node", "python3", "timeout"} {
		path, err := exec.LookPath(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dshpreparelock: %s is required by this suite\n", name)
			os.Exit(1)
		}
		if err := os.Symlink(path, filepath.Join(suite.tools, name)); err != nil {
			fmt.Fprintf(os.Stderr, "dshpreparelock: cannot expose %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	// A PATH-selected manager is a defect: the reviewed capability is the absolute path
	// the fixture authorizes, and a fallback to npm must never satisfy it.
	for _, name := range []string{"npm", "pnpm", "npx"} {
		writeExecutable(filepath.Join(suite.bin, name), sentinel)
	}
	writeExecutable(filepath.Join(suite.fixtureRoot, "pnpm-fake"), fakeManager)
	writeFile(filepath.Join(suite.fixtureRoot, "pnpm", "pin.json"), fmt.Sprintf("{\"version\":\"%s\"}\n", fixturePnpm))
	writeFile(filepath.Join(suite.foreignRoot, "pnpm", "pin.json"), fmt.Sprintf("{\"version\":\"%s\"}\n", foreignPnpm))
	// A file the payload must never reach through a symlink the fake manager planted.
	writeFile(filepath.Join(suite.outside, "sentinel"), "outside the payload\n")

	helper, err := contractHelper()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: %v\n", err)
		os.Exit(1)
	}
	for _, fixtureRoot := range []string{suite.fixtureRoot, suite.foreignRoot} {
		harness.CopyTree(mainReporter{}, filepath.Join(helper, "out"), filepath.Join(fixtureRoot, "recipe-contract"))
	}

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
	_ = os.RemoveAll(suite.root)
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

// contractHelper is the composed helper every case executes. It is built once by the
// shipped recipe and copied into both fixture roots by the caller.
//
// The witness stub replaces it, and only it: a program that exits 0 without doing
// anything is the strongest statement a case can be asked to pass through, so a case that
// still passes under the stub has no witness at all. Every production path a case measures
// -- the driver, the publication, the manager envelope -- is behind this program.
func contractHelper() (string, error) {
	if os.Getenv(witnessStubVariable) == "" {
		var path string
		err := harness.Command(func(reporter harness.Reporter) {
			var buildErr error
			path, buildErr = buildHelper(reporter)
			if buildErr != nil {
				reporter.Fatalf("%v", buildErr)
			}
		})
		return path, err
	}
	stub := filepath.Join(suite.root, "witness-stub")
	if err := os.MkdirAll(filepath.Join(stub, "out"), 0o755); err != nil {
		return "", fmt.Errorf("cannot create the witness stub: %v", err)
	}
	writeExecutable(filepath.Join(stub, "out", "recipe-contract"), "#!/bin/sh\nexit 0\n")
	return stub, nil
}

// mainReporter reports a fixture failure before any test exists by ending the process.
// The harness's own Command is the reporter for a builder; a copy is not a builder, so
// this narrow adapter is what keeps the copy's failure fatal without a *testing.T.
type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "dshpreparelock: "+format+"\n", args...)
	os.Exit(1)
}

// writeFile writes one fixture file.
func writeFile(path, body string) {
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: cannot write %s: %v\n", path, err)
		os.Exit(1)
	}
}

// writeExecutable writes one fixture program.
func writeExecutable(path, body string) {
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: cannot write %s: %v\n", path, err)
		os.Exit(1)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "dshpreparelock: cannot make %s executable: %v\n", path, err)
		os.Exit(1)
	}
}

// sentinel is what a PATH manager lookup finds. It records the invocation in the case's
// manager log and fails, so a case that expects zero manager calls and a case that
// expects the authorized fake both see the defect.
const sentinel = `#!/usr/bin/env bash
printf 'forbidden PATH manager: %s %s\n' "${0##*/}" "$*" >>"${STUB_LOG:-/dev/null}"
echo "sentinel: PATH manager invoked: ${0##*/}" >&2
exit 9
`
