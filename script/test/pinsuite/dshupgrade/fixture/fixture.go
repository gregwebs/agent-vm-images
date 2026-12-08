// Package fixture is the dsh upgrade suite's fixture: the case's own checkout, the case
// path and its filesystem operations, the run and its validated outcome, the evidence
// readers, the fake docker state and the controls that need any of them.
//
// It is a package of its own because #296's five review rounds each found the same defect
// one layer higher: a literal in the same package could build a case path, a case fixture or
// a suite root, so every fix was a correct guard and a new place for the same bypass. The
// three expressions the rows wrote -- `caseFixture{root: …}`, `casePath{relative: …}` and
// `suite.root = …` -- must not compile here, and `testdata/bypasses` holds them exactly as a
// row wrote them, compiled into the row package's own namespace by a test that requires the
// failure; `testdata/rows` is the equivalent correct row the same machinery must build, so
// the control cannot pass over a build that never ran.
//
// What the boundary buys, each checked by a row rather than asserted:
//
//   - no field is exported on the case, its outcome or the report it returns, and no
//     function or method returns a path, a record's bytes or a process. A row names a case
//     file by a case-relative name (Write, Append, Read, Remove, Mkdir, Absent, Present,
//     Mode) and a place in an argv word, an environment value or a working directory with
//     Name or Marker, which carry a token and are resolved at use; it never holds a root.
//   - every name is resolved at use against a root that is EvalSymlinks-resolved,
//     prefix-checked, and refuses an empty, absolute, `..` or link component. The rule is the
//     one `casepath.go` states: a case-relative name never climbs, so a climbing component is
//     refused by name and not by resolving it and inspecting where it landed.
//   - the constructor refuses a case name that is not one directory directly under the suite
//     root -- empty, absolute, containing a separator, "." or "..", one of the suite's own
//     directories, or a name the suite root already holds as a link -- before it removes or
//     stages anything. The name is the one row-supplied value that exists before a validated
//     value does, and an earlier version joined it and deleted the result first.
//   - the event log, the capture, the fake docker state and every marker live in a record
//     tree outside the case root, under names no case-relative operation resolves, and are
//     read only through the accessors in evidence.go. A marker is named for a child with
//     Marker and read with ManagerPid, ReadPid, ReadPids or MarkerPresent.
//   - every environment name the fixture composes is reserved: Case.Env, Case.SetEnv,
//     Case.UnsetEnv and a Call's own Env/Unset refuse it when they are called, and spec checks
//     the list again where the environment is composed, so a row cannot point the recorder, the
//     capture, the fake's state, the PATH, a sealed proxy or the fake's mode somewhere the
//     validator does not read. A row that needs CI's real manager instead of the fixture's
//     calls UseHostManager.
//
// The residue, stated here because it is a property of the shape and not a defect to be
// found later: a row is trusted Go in the same process. It can compose an absolute path of
// its own, enumerate the temporary tree, call os.ReadFile, or reach the pid a marker names,
// and the evidence the rows compare -- the owner's retained directory, the copy log, the
// destinations a publication reported -- is deliberately path-shaped, because every case is
// about where the product wrote. What the boundary makes impossible is the accident: a row
// cannot construct a case, a case path or a suite root, cannot name a case directory the
// constructor has not accepted, cannot name a record destination as a case file, and cannot
// redirect one through the environment. A row that decides to go around that is a review
// finding, not a compile error. The seam controls in controls.go still build a forged case, a
// casePath literal and a bad case name on purpose -- from inside this package, where that is
// the only way to put the refusal to the function a row calls -- and each of them proves the
// outside target untouched.
//
// Every path handed to a program is absolute and the suite root is resolved before anything
// is staged in it, because the programs chdir and print the paths they retained. A case
// directory sits directly under the suite root, so the paths a program prints normalise
// alike. The fake binary is one multi-call program (upgradetools): the package manager, npm,
// git, go, cp, rm, the writer and adapter recorders, and docker and python3, which hand over
// to the consumers' self-test's own fakes. A call it refuses is a violation event, and a run
// that carries one fails whatever its status.
package fixture

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// DSH and Pnpm are the selection and the base pin the committed tiny-dsh fixture carries.
const (
	DSH  = "0.1.5-rc.2"
	Pnpm = "11.11.0"
)

// CaseToken is how a row names a place in an argv word, an environment value or a working
// directory: the token stands for the case's own root and the rest of the word is a
// case-relative name, resolved when the child is built by the same rule every case file
// passes. It is a token, not a path -- a row that holds it holds no root.
const CaseToken = "{case}"

// Name is a case-relative name with CaseToken in front, for an argv word, an environment
// value or a working directory. `Name(".")` is the case root itself.
func Name(relative string) string { return CaseToken + "/" + relative }

// RecordToken is how a row names a file a child writes for the fixture -- a manager's ready
// marker, a descendant list. It resolves inside the case's record directory, which no
// case-relative name reaches, so a row can hand a child a destination without being able to
// read the fixture's own records.
const RecordToken = "{record}"

// Marker is a record-relative name with RecordToken in front, for an environment value the
// child writes its marker to. RunUntilMarker, ManagerPid, ReadPid, ReadPids and MarkerPresent
// take the same record-relative name.
func Marker(name string) string { return RecordToken + "/" + name }

// witnessStubVariable replaces the fixture writer with a program that only exits
// with a given status. It exists for one claim: every product case can fail. A
// case that still passes under the stub has no witness, because nothing it
// asserted was a measurement of the program.
//
// It is a knob rather than a case because the claim is about the whole roster at
// once, in a process where every case it covers must be red; a case that made the
// others red would have to re-execute the package, and the case it produced would
// be a filter the floor cannot grade.
const witnessStubVariable = "AGENT_VM_DSHUPGRADE_WITNESS_STUB"

// suite is the shared fixture tree. It is built once in Setup because it outlives every
// case: the built fake, the fixture writer, the composed helper and the two home
// directories are made once, as the Python suite built them once.
//
// Every field is this package's. The case census is not here: it is a property of the row
// package's rotations, and a fixture that counted cases would be a second place the floor
// could be wrong.
var suite struct {
	root         string
	harness      string
	operatorHome string
	bareHome     string
	records      string
	tools        string
	writer       string
	helper       string
	python       string
	// bash is the host shell the `bash` persona becomes: the one the suite's own PATH
	// would resolve, so the persona hands over to the same program a bare link did.
	bash string
	// confinement is the OS exec boundary every refused run's no-child claim is read
	// over, proved once here. A zero value is not a boundary, and Setup fails rather than
	// hand out one.
	confinement harness.Confinement
}

// reporter is the failure surface the require helpers write to: *testing.T in a case,
// and a recorder in the control that drives them with a bad state on purpose.
type reporter interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Setup builds the one fixture tree every case stages inside: the fake binary, the fixture
// writer the entry point finds on PATH, the composed helper, and the two home directories
// the docker-client cases name (created once, because the Python suite created them once and
// one of the claims is that a run never invents a `.docker` under a bare home). It is called
// once, from the suite's TestMain; Close removes the root.
//
// A failure is fatal through the reporter: there is no case to fail yet, and a fixture that
// could not be built must not look like a run that had nothing to check.
func Setup(reporter harness.Reporter) {
	reporter.Helper()
	root, err := os.MkdirTemp("", "dsh-upgrade-test.")
	if err != nil {
		reporter.Fatalf("cannot create the suite root: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		reporter.Fatalf("cannot resolve %s: %v", root, err)
	}
	if err := os.Chmod(resolved, 0o755); err != nil {
		reporter.Fatalf("cannot open up %s: %v", resolved, err)
	}
	// A case directory sits directly under the suite root, as in the Python suite,
	// so the paths a program prints normalise alike. The suite's own scaffolding is
	// the one name a case directory cannot take.
	suite.root = resolved
	suite.harness = filepath.Join(resolved, ".harness")
	suite.operatorHome = filepath.Join(resolved, "operator-home")
	suite.bareHome = filepath.Join(resolved, "bare-home")
	suite.records = filepath.Join(resolved, "records")
	for _, directory := range []string{suite.harness, filepath.Join(suite.operatorHome, ".docker"), suite.bareHome, suite.records} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			reporter.Fatalf("cannot create %s: %v", directory, err)
		}
	}
	if err := os.WriteFile(filepath.Join(suite.operatorHome, ".docker", "config.json"), []byte(
		`{"auths": {}, "currentContext": "colima", "cliPluginsExtraDirs": ["/opt/homebrew/lib/docker/cli-plugins"]}`), 0o644); err != nil {
		reporter.Fatalf("cannot write the operator's docker configuration: %v", err)
	}

	// The prerequisites are named, not hoped for: a missing one exits 1 here rather
	// than failing a case for a reason the case is not about.
	for _, name := range []string{"bash", "python3", "node", "jq", "timeout", "ps", "sleep"} {
		if _, err := exec.LookPath(name); err != nil {
			reporter.Fatalf("%s is required by this suite", name)
		}
	}
	// The boundary a refused run's no-child claim is read over. It is proved once, before
	// any case exists, and a host without a working mechanism fails here: the claim is
	// never made unconfined (#288).
	confinement, err := harness.ProbeConfinement(suite.harness)
	if err != nil {
		reporter.Fatalf("%v", err)
	}
	suite.confinement = confinement
	repository := harness.Repository(reporter)
	python, err := exec.LookPath("python3")
	if err != nil {
		reporter.Fatalf("cannot resolve python3: %v", err)
	}
	suite.python = python
	bash, err := exec.LookPath("bash")
	if err != nil {
		reporter.Fatalf("cannot resolve bash: %v", err)
	}
	suite.bash = bash
	selfTest := filepath.Join(repository, "script/test/standard-node-consumers-self-test.py")
	if _, err := os.Lstat(selfTest); err != nil {
		reporter.Fatalf("the consumers' self-test is required by this suite: %v", err)
	}
	suite.tools = harness.Compile(reporter, "dsh-upgrade-tools", "./script/test/pinsuite/dshupgrade/upgradetools")
	writer, err := fixtureWriter(repository)
	if err != nil {
		reporter.Fatalf("%v", err)
	}
	suite.writer = writer
	helper, err := buildHelper(reporter)
	if err != nil {
		reporter.Fatalf("%v", err)
	}
	suite.helper = helper
}

// Close removes the fixture tree. It is the suite's last act, after the census has been
// reported: a tree removed first would make a failing cleanup message name a directory that
// is gone.
func Close() {
	if suite.root == "" {
		return
	}
	_ = os.RemoveAll(suite.root)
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
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("cannot build the fixture avm-pin writer: %v\n%s", err, output)
	}
	lines := splitLines(string(output))
	path := lines[len(lines)-1]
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
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("cannot build the native recipe-contract helper: %v\n%s", err, output)
	}
	lines := splitLines(string(output))
	path := lines[len(lines)-1]
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("the helper build printed %q, which is not an absolute directory", path)
	}
	if _, err := os.Lstat(filepath.Join(path, "out", "recipe-contract")); err != nil {
		return "", fmt.Errorf("the helper build wrote no composed helper: %v", err)
	}
	return path, nil
}

// splitLines is a build command's printed lines, without blank ones: the last line is the
// path the build printed, which is the only thing these two callers want.
func splitLines(output string) []string {
	lines := []string{}
	for _, line := range strings.Split(output, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// NewMainReporter is the reporter a suite's TestMain passes to Setup: a failure before any
// test exists ends the process.
type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "dshupgrade: "+format+"\n", args...)
	os.Exit(1)
}

// MainReporter returns the reporter Setup needs when it runs before any test exists.
func MainReporter() harness.Reporter { return mainReporter{} }
