package dshverify

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// partialRunAcknowledgement is the only way to run a subset of this suite: the floor is a
// whole-suite property, and a selection that silently skipped it would look like a gate.
const partialRunAcknowledgement = "AGENT_VM_DSH_VERIFY_ALLOW_PARTIAL_RUN"

// TestMain builds the one temporary root the cases stage inside, the prerequisites PATH
// the gate is allowed to see, and then reports the case census.
//
// The root is created here because it outlives a case: it is resolved through
// EvalSymlinks before anything is staged in it, and its work directory is the gate's
// TMPDIR so a case's scratch never lands in the developer's /tmp.
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "dsh-verify-test.")
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshverify: cannot create the suite root: %v\n", err)
		os.Exit(1)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshverify: cannot resolve %s: %v\n", root, err)
		os.Exit(1)
	}
	// The gate audits the whole payload for arbitrary-uid access, and its walk reaches
	// this root: a 0700 suite root would fail every happy path for a reason no case is
	// about.
	if err := os.Chmod(resolved, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "dshverify: cannot open up %s: %v\n", resolved, err)
		os.Exit(1)
	}
	suite.root = resolved
	suite.prerequisites = filepath.Join(resolved, "prerequisites")
	suite.tmp = filepath.Join(resolved, "tmp")
	for _, directory := range []string{suite.prerequisites, suite.tmp} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "dshverify: cannot create %s: %v\n", directory, err)
			os.Exit(1)
		}
	}
	// Do not expose unrelated host-installed agents through the gate's PATH: only the
	// four tools a real run needs, under this run's own names.
	for _, name := range []string{"jq", "timeout", "python3", "node"} {
		path, err := exec.LookPath(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dshverify: %s is required by this suite\n", name)
			os.Exit(1)
		}
		if err := os.Symlink(path, filepath.Join(suite.prerequisites, name)); err != nil {
			fmt.Fprintf(os.Stderr, "dshverify: cannot expose %s: %v\n", name, err)
			os.Exit(1)
		}
	}
	// The probe's ownership proof must fail closed when procfs cannot be read, and that
	// is a unit property of the driver rather than a fixture black box, so it is checked
	// before any case runs -- first, where the shell suite ran it.
	helper, err := buildHelper(repositoryRoot())
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshverify: %v\n", err)
		os.Exit(1)
	}
	selfTest := exec.Command(filepath.Join(helper, "out", "recipe-contract"), "dsh-probe", "--self-test")
	selfTest.Env = []string{"PATH=" + suite.prerequisites + ":/usr/bin:/bin"}
	output, err := selfTest.CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshverify: dsh-probe --self-test failed: %v\n%s", err, output)
		os.Exit(1)
	}
	fmt.Print(string(output))

	// The floor is a property of the whole suite, so a filtered run cannot report it. It
	// says so and fails unless this run acknowledged that it is not a gate: a filtered run
	// that exited 0 would be indistinguishable from one that measured every case.
	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		filtered = selected.Value.String() != "" && selected.Value.String() != ".*"
	}
	status := m.Run()
	// The counter is executed cases and nothing else: a skip must not pay for a missing
	// case, which is why no case in this suite skips at all.
	executed := suite.census.count()
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) == "":
		fmt.Fprintf(os.Stderr,
			"dshverify: -run selected a subset, so the case floor was not measured; a filtered run is not a gate,"+
				" set %s=1 to run one anyway\n", partialRunAcknowledgement)
		status = 1
	case filtered:
		fmt.Printf("dshverify: executed %d %s (floor %d not measured: -run selected a subset)\n", executed, caseWord(executed), caseFloor)
	case executed < caseFloor:
		fmt.Fprintf(os.Stderr, "dshverify: executed %d %s (floor %d): a case stopped running\n", executed, caseWord(executed), caseFloor)
		status = 1
	default:
		// The web-row set is a whole-run property too, so the report checks it here
		// rather than in the rows' parent, which would fail every single-row `-run`.
		if err := checkWebRowSet(); err != nil {
			fmt.Fprintf(os.Stderr, "dshverify: %v\n", err)
			status = 1
		}
		fmt.Printf("dshverify: executed %d %s (floor %d)\n", executed, caseWord(executed), caseFloor)
	}
	_ = os.RemoveAll(root)
	os.Exit(status)
}

// caseWord keeps the report's grammar from claiming "1 cases".
func caseWord(count int) string {
	if count == 1 {
		return "case"
	}
	return "cases"
}

// repositoryRoot finds the checkout without a testing.T: TestMain runs before any case
// exists to report a failure to.
func repositoryRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshverify: cannot read the working directory: %v\n", err)
		os.Exit(1)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			fmt.Fprintf(os.Stderr, "dshverify: no go.mod above %s\n", dir)
			os.Exit(1)
		}
		dir = parent
	}
}
