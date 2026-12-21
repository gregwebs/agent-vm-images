// Package layerbuild is the black-box pin suite replacing the retired shell
// runner's self-test (#384). It drives avm-ci layer-build and the layer scripts
// as child processes over pinsuite/harness and imports nothing under internal.
package layerbuild

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// partialRunAcknowledgement is the only way to run a subset: the floor is a
// whole-suite property and a filtered run would otherwise look like a gate.
const partialRunAcknowledgement = "AGENT_VM_LAYERBUILD_ALLOW_PARTIAL_RUN"

// The Phase 0 oracle printed 27 sections (M) and 226 checks (N). The budget
// invariants section (8 checks) lives in internal/layerbuild.TestBudgetInvariants,
// so the pin-suite floors are literal constants:
//
//	caseFloor  = M - 1 = 27 - 1 = 26
//	checkFloor = N - 8 = 226 - 8 = 218
const (
	caseFloor  = 26
	checkFloor = 218
)

var suite struct {
	root             string
	repoRoot         string
	avmCI            string
	fixtureAVMCI     string
	testtools        string
	rustDevLabels    string
	hostPlatform     string
	realGit          string
	realEgressRunner string
	census           census
	partial          bool
}

type census struct {
	mutex        sync.Mutex
	registered   map[string]bool
	completed    []string
	checks       int
	gradedChecks int
	executed     int
	rotations    int
	failures     []error
}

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

func (c *census) complete(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.completed = append(c.completed, name)
}

func (c *census) recordCheck() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.checks++
}

func (c *census) gradeLocked() {
	c.rotations++
	c.executed = len(c.completed)
	c.gradedChecks = c.checks
	if c.executed < caseFloor {
		c.failures = append(c.failures, fmt.Errorf("executed %d cases (floor %d): a case stopped running",
			c.executed, caseFloor))
	}
	if c.checks < checkFloor {
		c.failures = append(c.failures, fmt.Errorf("executed %d checks (floor %d): a check stopped running",
			c.checks, checkFloor))
	}
	c.registered = map[string]bool{}
	c.completed = nil
	c.checks = 0
}

func (c *census) finish() (int, int, int, []error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if len(c.registered) > 0 {
		c.gradeLocked()
	}
	return c.executed, c.gradedChecks, c.rotations, c.failures
}

func TestMain(m *testing.M) {
	for _, tool := range []string{"bash", "python3", "git", "go", "tee"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			fmt.Fprintf(os.Stderr, "layerbuild: %s is required by this suite\n", tool)
			os.Exit(1)
		}
		if tool == "git" {
			suite.realGit = path
		}
	}
	root, err := os.MkdirTemp("", "layerbuild-suite.")
	if err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: cannot create the suite root: %v\n", err)
		os.Exit(1)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: cannot resolve %s: %v\n", root, err)
		os.Exit(1)
	}
	if err := os.Chmod(resolved, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: cannot open up %s: %v\n", resolved, err)
		os.Exit(1)
	}
	suite.root = resolved
	suite.repoRoot, err = findRepositoryRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: %v\n", err)
		os.Exit(1)
	}
	suite.realEgressRunner = filepath.Join(suite.repoRoot, "script/test/network-requests-egress.sh")
	suite.hostPlatform = nativeHostPlatform()
	if suite.hostPlatform == "unknown" {
		fmt.Fprintf(os.Stderr, "layerbuild: unsupported host architecture\n")
		os.Exit(1)
	}
	suite.rustDevLabels = sourceLabelsFor("rust-dev")
	fixtureParent := filepath.Join(suite.repoRoot, "target", "pin-suite")
	if err := os.MkdirAll(fixtureParent, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: cannot create the fixture build directory: %v\n", err)
		os.Exit(1)
	}
	fixtureDir, err := os.MkdirTemp(fixtureParent, "layerbuild-fixture-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: cannot create a private fixture build directory: %v\n", err)
		os.Exit(1)
	}
	fixtureBinary := filepath.Join(fixtureDir, "avm-ci")
	if err := harness.Command(func(r harness.Reporter) {
		suite.avmCI = harness.Compile(r, "layerbuild-avm-ci", "./cmd/avm-ci")
		suite.testtools = harness.Compile(r, "layerbuild-testtools", "./script/test/pinsuite/layerbuild/testtools")
		result := harness.Run(r, harness.Spec{
			Argv: []string{"go", "build", "-tags", "layerbuild_fixture", "-o", fixtureBinary, "./cmd/avm-ci"},
			Dir:  suite.repoRoot,
		})
		if result.Status != 0 {
			r.Fatalf("cannot build the layerbuild_fixture binary:\n%s", result.Report())
		}
	}); err != nil {
		fmt.Fprintf(os.Stderr, "layerbuild: %v\n", err)
		os.Exit(1)
	}
	suite.fixtureAVMCI = fixtureBinary

	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		value := selected.Value.String()
		filtered = value != "" && value != ".*"
	}
	if skip := flag.Lookup("test.skip"); skip != nil && skip.Value.String() != "" {
		filtered = true
	}
	if list := flag.Lookup("test.list"); list != nil && list.Value.String() != "" {
		filtered = true
	}
	suite.partial = filtered
	status := m.Run()
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"layerbuild: -run/-skip/-list selected a subset, so the case floor was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			partialRunAcknowledgement)
		status = 1
	case filtered:
		fmt.Printf("layerbuild: -run selected a subset, so the case floor was not measured\n")
	default:
		executed, checks, rotations, failures := suite.census.finish()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "layerbuild: %v\n", failure)
			status = 1
		}
		fmt.Printf("layerbuild: executed %d cases (floor %d) in %d rotations\n", executed, caseFloor, rotations)
		fmt.Printf("layerbuild: executed %d checks (floor %d)\n", checks, checkFloor)
	}
	_ = os.RemoveAll(root)
	os.Exit(status)
}

func findRepositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot read working directory: %v", err)
	}
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above %s", dir)
		}
		dir = parent
	}
}

func nativeHostPlatform() string {
	output, err := exec.Command("uname", "-m").Output()
	if err != nil {
		return "unknown"
	}
	machine := strings.TrimRight(string(output), "\r\n")
	switch machine {
	case "x86_64", "amd64":
		return "linux/amd64"
	case "arm64", "aarch64":
		return "linux/arm64"
	default:
		return "unknown"
	}
}

func sourceLabelsFor(layer string) string {
	command := exec.Command("python3", "script/test/network_requests.py", "source-labels",
		filepath.ToSlash(filepath.Join("examples/layers", layer, "Dockerfile")))
	command.Dir = suite.repoRoot
	output, err := command.Output()
	if err != nil {
		message := ""
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			message = string(exitError.Stderr)
		}
		fmt.Fprintf(os.Stderr, "layerbuild: cannot compute source labels for %s: %v %s\n", layer, err, message)
		os.Exit(1)
	}
	return string(output)
}

func sanitizeName(value string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		character := value[index]
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || character == '-' || character == '_' {
			builder.WriteByte(character)
		} else {
			builder.WriteByte('_')
		}
	}
	return builder.String()
}

// section counts one old self-test section when it completes and passes. The
// literal floors grade the whole rotation, never a computed roster length.
func section(t *testing.T, heading string, body func(*testing.T)) {
	t.Helper()
	t.Run(heading, func(t *testing.T) {
		suite.census.register(heading)
		body(t)
		if !t.Failed() {
			suite.census.complete(heading)
		}
	})
}

// check logs one oracle check name and counts it for the rotation. Every call
// corresponds to an old selftest_expect/selftest_grep/selftest_refused call.
func check(t *testing.T, name string, condition bool, detail string) {
	t.Helper()
	if !condition {
		t.Fatalf("case %s: layerbuild check %q failed: %s", t.Name(), name, detail)
	}
	fmt.Printf("layerbuild: ok %s\n", name)
	suite.census.recordCheck()
}

func require(t *testing.T, condition bool, format string, values ...any) {
	t.Helper()
	if !condition {
		t.Fatalf(format, values...)
	}
}
