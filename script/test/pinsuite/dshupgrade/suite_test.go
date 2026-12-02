package dshupgrade

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestMain builds the one fixture every case stages inside, and then reports the
// case census.
//
// What is built here outlives a case, because a case that rebuilt it would pay
// for something no case is about: the fake binary, the fixture writer the entry
// point finds on PATH, and the composed helper every case's staged project is
// authorized against. The two home directories the docker-client cases name are
// created once as well, because the Python suite created them once and one of the
// claims is that a run never invents a `.docker` under a bare home.
func TestMain(m *testing.M) {
	if status := runMain(m); status != 0 {
		os.Exit(status)
	}
	os.Exit(0)
}

func runMain(m *testing.M) int {
	root, err := os.MkdirTemp("", "dsh-upgrade-test.")
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: cannot create the suite root: %v\n", err)
		return 1
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: cannot resolve %s: %v\n", root, err)
		return 1
	}
	if err := os.Chmod(resolved, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: cannot open up %s: %v\n", resolved, err)
		return 1
	}
	// A case directory sits directly under the suite root, as in the Python suite,
	// so the paths a program prints normalise alike. The suite's own scaffolding is
	// the one name a case directory cannot take.
	suite.root = resolved
	suite.harness = filepath.Join(resolved, ".harness")
	suite.operatorHome = filepath.Join(resolved, "operator-home")
	suite.bareHome = filepath.Join(resolved, "bare-home")
	for _, directory := range []string{suite.harness, filepath.Join(suite.operatorHome, ".docker"), suite.bareHome} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "dshupgrade: cannot create %s: %v\n", directory, err)
			return 1
		}
	}
	if err := os.WriteFile(filepath.Join(suite.operatorHome, ".docker", "config.json"), []byte(
		`{"auths": {}, "currentContext": "colima", "cliPluginsExtraDirs": ["/opt/homebrew/lib/docker/cli-plugins"]}`), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: cannot write the operator's docker configuration: %v\n", err)
		return 1
	}

	reporter := mainReporter{}
	// The prerequisites are named, not hoped for: a missing one exits 1 here rather
	// than failing a case for a reason the case is not about.
	for _, name := range []string{"bash", "python3", "node", "jq", "timeout", "ps", "sleep"} {
		if _, err := exec.LookPath(name); err != nil {
			fmt.Fprintf(os.Stderr, "dshupgrade: %s is required by this suite\n", name)
			return 1
		}
	}
	repository := harness.Repository(reporter)
	python, err := exec.LookPath("python3")
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: cannot resolve python3: %v\n", err)
		return 1
	}
	suite.python = python
	selfTest := filepath.Join(repository, "script/test/standard-node-consumers-self-test.py")
	if _, err := os.Lstat(selfTest); err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: the consumers' self-test is required by this suite: %v\n", err)
		return 1
	}
	suite.tools = harness.Compile(reporter, "dsh-upgrade-tools", "./script/test/pinsuite/dshupgrade/upgradetools")
	writer, err := fixtureWriter(repository)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: %v\n", err)
		return 1
	}
	suite.writer = writer
	helper, err := buildHelper(reporter)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: %v\n", err)
		return 1
	}
	suite.helper = helper

	// The floor is a property of the whole suite, so a filtered run cannot report
	// it. It says so and fails unless this run acknowledged that it is not a gate.
	//
	// The detected filter forms are named rather than guessed: `-run`, `-skip` and
	// `-list` can each empty or narrow the run, and `-skip '.*'` empties it
	// completely while leaving `-run` empty. Everything else fails closed through
	// the census: a run that grades no rotation is a failure, so a filter shape
	// this block does not know is red rather than green.
	flag.Parse()
	filtered := selectedSubset()
	status := m.Run()
	if err := recordTrailer(); err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade: cannot close the record: %v\n", err)
		status = 1
	}
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"dshupgrade: %s selected a subset, so the case floor was not measured; a filtered run is not a gate,"+
				" set %s=1 to run one anyway\n", filteredBy(), partialRunAcknowledgement)
		status = 1
	case filtered:
		fmt.Printf("dshupgrade: %s selected a subset, so the case floor was not measured\n", filteredBy())
	default:
		executed, rotations, failures := suite.census.finish()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "dshupgrade: %v\n", failure)
			status = 1
		}
		fmt.Printf("dshupgrade: executed %d %s (floor %d) in %d %s\n",
			executed, caseWord(executed), caseFloor, rotations, rotationWord(rotations))
	}
	_ = os.RemoveAll(suite.root)
	return status
}

// fixtureWriter is the writer the entry point finds on PATH: the fixture build, or
// the witness stub when this run asked for one.
//
// The stub exits with a status and does nothing else. A case that still passes
// under it has no witness, because nothing it asserted was a measurement of the
// program: the sweep is run for 0, 1, 2, 3 and 143.
func fixtureWriter(repository string) (string, error) {
	if stub := os.Getenv(witnessStubVariable); stub != "" {
		path := filepath.Join(suite.harness, "witness-stub")
		body := "#!/bin/sh\nexit " + stub + "\n"
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			return "", fmt.Errorf("cannot write the witness stub: %v", err)
		}
		return path, nil
	}
	command := exec.Command("bash", filepath.Join(repository, "script", "build", "avm-pin.sh"), "--fixture")
	command.Dir = repository
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("cannot build the fixture avm-pin writer: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	absolute, err := filepath.Abs(path)
	if err != nil || !filepath.IsAbs(absolute) {
		return "", fmt.Errorf("the writer build printed %q, which is not an absolute path", path)
	}
	if _, err := os.Lstat(absolute); err != nil {
		return "", fmt.Errorf("the writer build wrote no binary: %v", err)
	}
	return absolute, nil
}

// buildHelper is the composed helper every case executes, built once by the
// shipped recipe into a private context.
func buildHelper(reporter harness.Reporter) (string, error) {
	root := harness.Repository(reporter)
	command := exec.Command("bash", filepath.Join(root, "script", "build", "recipe-contract.sh"), "--native",
		"--copy-to", harness.PrivateContext(reporter, "dshupgrade"))
	command.Dir = root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("cannot build the native recipe-contract helper: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("the helper build printed %q, which is not an absolute directory", path)
	}
	if _, err := os.Lstat(filepath.Join(path, "out", "recipe-contract")); err != nil {
		return "", fmt.Errorf("the helper build wrote no composed helper: %v", err)
	}
	return path, nil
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

// narrowedFlag reports whether one flag was given a value that selects less than
// everything. `-run=.*` is the whole set spelled out, so it is not a filter.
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

// subsetFlags are the flag names, in the order the message prefers, that can
// narrow or empty the run.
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

// mainReporter reports a fixture failure before any test exists by ending the
// process.
type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                     {}
func (mainReporter) Skipf(string, ...any)               {}
func (mainReporter) Errorf(format string, args ...any)  { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "dshupgrade: "+format+"\n", args...)
	os.Exit(1)
}
