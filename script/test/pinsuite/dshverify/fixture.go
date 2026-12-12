// Package dshverify is the black-box gate for the dsh layer's installed payload
// (#213 slice 5), ported from the deleted script/test/dsh-verify.sh.
//
// Two shipped entry points are driven and neither is imported: the standard recipe's
// gate `images/tools/dsh/verify-dsh.sh`, which resolves the composed helper through the
// shared project module and execs `recipe-contract dsh-verify`, and the composed
// `recipe-contract` binary itself (`dsh-probe`, plus the helper's own usage answers).
// No Docker, no npm, no real dsh: the target is a fixture prefix that mirrors the
// physical pnpm isolated layout with stub packages, the command is the committed Node
// fixture, and the web server is the native fixture in this directory. That controls
// the gate's control flow only -- it never claims the real harness works.
//
// Every fixture input the probe or the gate needs reaches it as a flag
// (`--fixture-child-env NAME=VALUE`), which is the contract #264 established: both
// programs read no fixture variable of their own, and one case proves it by putting a
// fixture variable in the gate's environment and asserting the child never saw it. So
// this suite starts its children with a clean environment (harness.Spec.Clean), as the
// shell's `env -i` did, instead of hiding the developer's shell with an unset list.
//
// Paths handed to a program are absolute and symlink-resolved, and the suite's own
// temporary root is resolved before anything is staged inside it: the gate's writer
// chdirs to the repository root and a macOS /var symlink would otherwise make an
// absolute path the program prints differ from the one this file compares against.
//
// Two census rules are stated here because both are whole-run properties and both are
// easy to get wrong in a way that looks green. The case floor compares *executed* cases
// and nothing else; no case in this suite skips, and the counter has no bucket a skip
// could hide in. A `-run` selection is not a gate: it fails unless
// AGENT_VM_DSH_VERIFY_ALLOW_PARTIAL_RUN is set, because a filtered run cannot report the
// floor and must not look like one that did.
package dshverify

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// caseFloor is the number of cases one rotation of this package grades, and every one of
// them is named in the disposition table the pull request carries. The shell suite printed a
// count that only covered its web rows, so a dropped case of any other kind left no trace.
//
// It is stated twice on purpose: as a floor here and as the roster below. A number alone
// lets a renamed case pass, and a set alone would be a set that defines its own pass if it
// quietly shrank, so a rotation must complete exactly the roster *and* reach this number.
// The shell suite's 77 cases are ported one to one, the entry-point source assertions it ran
// as bare greps outside any case are the 78th, the harness's own failure-path control is the
// 79th, the package's no-skip scan is the 80th, and #282's runtime-override precedence row is
// the 81st.
const caseFloor = 81

// roster is every case this package runs, alphabetical. A rotation -- one iteration of the
// whole package -- must complete exactly this set, which is what makes a case that stops
// running red even when -count=2 leaves a cumulative count that looks full. The pull
// request's disposition table names the same 81 cases.
var roster = []string{
	"TestAdapterRefusesUnusableSeam/adapter-occurrence---fixture-child-env=",
	"TestAdapterRefusesUnusableSeam/adapter-occurrence--fixture-child-env",
	"TestAdapterRefusesUnusableSeam/adapter-occurrence--fixture-child-env=",
	"TestAdapterRefusesUnusableSeam/adapter-occurrence-fixture-child-env=",
	"TestAdapterRefusesUnusableSeam/adapter-value",
	"TestAdapterRefusesUnusableSeam/adapter-valueNOT_AN_ASSIGNMENT",
	"TestAdapterRefusesUnusableSeam/adapter-value_value",
	"TestEntryPointPrecedence/entry-point-precedence",
	"TestEntryPointRefusesHelp/entry-point-double-dash-help",
	"TestEntryPointRefusesHelp/entry-point-help-with-seam",
	"TestEntryPointRefusesHelp/entry-point-word--help",
	"TestEntryPointRefusesHelp/entry-point-word--version",
	"TestEntryPointRefusesHelp/entry-point-word-h",
	"TestEntryPointSourceShape",
	"TestGateContractDirectory/contract-decoy",
	"TestGateContractDirectory/contract-source-only",
	"TestGateContractDirectory/contract-unset",
	"TestGateHappyPath/happy",
	"TestGateHappyPath/idempotent",
	"TestGateIdentityAudit/dsh-shadow",
	"TestGateIdentityAudit/raw-same-version-shadow",
	"TestGateIdentityAudit/samefile-symlink",
	"TestGatePackagingInvariants/escaping-sandbox",
	"TestGatePackagingInvariants/private-pnpm",
	"TestGatePackagingInvariants/wrong-bin-mapping",
	"TestGateRefusesMissingCommands/missing-dsh",
	"TestGateRefusesMissingCommands/missing-dsh-soft",
	"TestGateRefusesMissingCommands/missing-pnpm",
	"TestGateRuntimeOverridePrecedence/runtime-override-precedence",
	"TestGateSoftMode/soft-0",
	"TestGateSoftMode/soft-1",
	"TestGateSoftMode/soft-unset",
	"TestGateStaleRecord/stale-installed",
	"TestGateSuppliedSlots/package-manager-mismatch",
	"TestGateSuppliedSlots/supplied-mismatch",
	"TestGateSuppliedSlots/supplied-pnpm-mismatch",
	"TestGateVersionReports/empty-version",
	"TestGateVersionReports/empty-version-soft",
	"TestGateVersionReports/extra-line",
	"TestGateVersionReports/nonzero-after-print",
	"TestGateVersionReports/wrong-dsh",
	"TestGateVersionReports/wrong-pnpm",
	"TestMarkerWaitLeavesNoDriver",
	"TestNoSkipCalls",
	"TestProbeRows/probe-bare-200",
	"TestProbeRows/probe-changed-origin",
	"TestProbeRows/probe-delayed-valid",
	"TestProbeRows/probe-descendant",
	"TestProbeRows/probe-double-redirect",
	"TestProbeRows/probe-early-exit",
	"TestProbeRows/probe-escaping-descendant",
	"TestProbeRows/probe-exec-temp",
	"TestProbeRows/probe-hang",
	"TestProbeRows/probe-hmr-error",
	"TestProbeRows/probe-ignore-term",
	"TestProbeRows/probe-interrupt",
	"TestProbeRows/probe-interrupt-teardown",
	"TestProbeRows/probe-sandbox-error",
	"TestProbeRows/probe-temp-escape",
	"TestProbeRows/probe-valid",
	"TestProbeRows/probe-wrong-body",
	"TestProbeRows/probe-wrong-status",
	"TestRuntimeProbeRows/probe-genai-missing",
	"TestRuntimeProbeRows/probe-genai-wrong-export",
	"TestRuntimeProbeRows/probe-koffi-wrong-pid",
	"TestRuntimeProbeRows/probe-missing-koffi",
	"TestRuntimeProbeRows/probe-missing-node-pty",
	"TestRuntimeProbeRows/probe-missing-pi-ai",
	"TestRuntimeProbeRows/probe-missing-sandbox",
	"TestRuntimeProbeRows/probe-protobuf-bad-roundtrip",
	"TestRuntimeProbeRows/probe-pty-exit-nonzero",
	"TestRuntimeProbeRows/probe-pty-no-marker",
	"TestRuntimeProbeRows/probe-subprocess-empty-output",
	"TestRuntimeProbeRows/probe-subprocess-nonzero",
	"TestRuntimeProbeRows/probe-subprocess-wrong-cordis",
	"TestWebEnvironmentIsAFlag/web-absent-fixture-environment",
	"TestWebStartupFailures/web-bare-200",
	"TestWebStartupFailures/web-early-exit",
	"TestWebStartupFailures/web-hmr-error",
	"TestWebStartupFailures/web-sandbox-error",
	"TestWebStartupFailures/web-wrong-body",
}

// suite is the shared temporary root, the prerequisites PATH, and the case census. It
// is built in TestMain because it outlives every case.
var suite = struct {
	root          string
	prerequisites string
	tmp           string
	census        census
	// partial is set by TestMain when -run selected a subset: a row that collects its own
	// siblings must not hold a filtered selection to the full set.
	partial bool
}{}

// census counts the cases that ran, one rotation at a time.
//
// A rotation is one iteration of the whole package. `-count=2` runs every case twice in one
// process, and a single cumulative count would let the second iteration pay for a case the
// first one lost, so a name registered twice closes the rotation that just ended and grades
// it before the next one starts.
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

// caseWord keeps the report's grammar from claiming "1 cases".
//
// It lives here, not with the tests, because gradeLocked calls it: a helper in a
// _test.go file is invisible to `go build`, which is how this package stopped
// compiling without a gate noticing (#341).
func caseWord(count int) string {
	if count == 1 {
		return "case"
	}
	return "cases"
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
func (c *census) finish() (int, int, []error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if len(c.registered) > 0 {
		c.gradeLocked()
	}
	return c.graded, c.rotations, c.failures
}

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

// run is t.Run with this suite's census: the body is one case, and it counts when the body
// returns normally.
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

// caseFixture is one case's own scratch checkout: the prefix it stages, the pnpm
// fixture beside it, the copied checkout that owns its contract directory, and the
// knobs the current gate or probe invocation needs.
type caseFixture struct {
	root       string
	repo       string
	contract   string
	sourceDir  string
	statusDir  string
	run        gateRun
	fixtureBin string
}

// gateRun is the per-invocation state the shell suite kept in globals: the caller words
// ahead of this suite's fixture flags, whether the row drives the entry point with
// exactly its caller words, the web case the row names, the stray fixture variable the
// absence row sets, and the environment overrides one case needs.
type gateRun struct {
	callerWords   []string
	bare          bool
	webCase       string
	strayWebCase  string
	contractUnset bool
	pathPrefix    string
	env           map[string]string
}

// newCase creates a fresh case directory and registers its cleanup. The layout is the
// shell's new_case: bin, status, a private HOME with a scratch root, the caller's HOME
// with a marker, and the exec temp parent the probe rows hand their driver.
func newCase(t *testing.T, name string) *caseFixture {
	t.Helper()
	repository := harness.Repository(t)
	root := filepath.Join(suite.root, name)
	// A repeated run in one process (-count=2) reuses the name, so the case starts from an
	// empty directory rather than the previous iteration's leftovers.
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("cannot clear %s: %v", root, err)
	}
	for _, directory := range []string{
		root,
		filepath.Join(root, "bin"),
		filepath.Join(root, "status"),
		filepath.Join(root, "home", "scratch"),
		filepath.Join(root, "caller-home"),
		filepath.Join(root, "exec-temp"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("cannot create %s: %v", directory, err)
		}
		if err := os.Chmod(directory, 0o755); err != nil {
			t.Fatalf("cannot set the mode of %s: %v", directory, err)
		}
	}
	harness.WriteFile(t, filepath.Join(root, "caller-home", "marker"), []byte("caller marker\n"))
	c := &caseFixture{
		root: root, repo: repository,
		sourceDir:  filepath.Join(repository, "images", "tools", "dsh"),
		statusDir:  filepath.Join(root, "status"),
		run:        gateRun{webCase: "valid"},
		fixtureBin: webFixtureBinary(t),
	}
	t.Cleanup(func() {
		// The escaping-descendant row deliberately leaves a process outside the probe's
		// group; it records its pid so the suite can still leave nothing behind.
		killLeaked(filepath.Join(root, "leak.pid"))
		_ = os.RemoveAll(root)
	})
	return c
}

// killLeaked ends the process a fixture pidfile names, and only that process: a
// pidfile the case never created is not an error.
func killLeaked(pidfile string) {
	body, err := os.ReadFile(pidfile)
	if err != nil {
		return
	}
	pid := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(string(body)), "%d", &pid); err != nil || pid <= 1 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// webFixturePackage is the native web server this suite compiles once for the whole run.
const webFixturePackage = "./script/test/pinsuite/dshverify/webfixture"

// webFixtureBinary compiles the web fixture once and returns where it was built.
func webFixtureBinary(t *testing.T) string {
	t.Helper()
	return harness.Compile(t, "dsh-web-fixture", webFixturePackage)
}

// fixtureDSHReader is the committed Node fixture command. It stays JavaScript: the
// oracle, the bin and the override stripper are shared with the image build.
func (c *caseFixture) commandBody(t *testing.T) string {
	t.Helper()
	return string(harness.ReadFile(t, filepath.Join(c.repo, "script", "test", "fixtures", "dsh", "bin.js")))
}

// stagePrefix writes the payload and links the command the image would link.
func (c *caseFixture) stagePrefix(t *testing.T, mode string) {
	t.Helper()
	prefix := filepath.Join(c.root, "prefix")
	writePayload(t, prefix, fixtureDSH, mode, fixturePnpm, c.commandBody(t))
	if err := os.Symlink(filepath.Join(prefix, "node_modules", "@deepseek-ai", "dsh", "lib", "bin.js"),
		filepath.Join(c.root, "bin", "dsh")); err != nil {
		t.Fatalf("cannot link the fixture command: %v", err)
	}
	// project.py only needs a confined base-pin record; the gate cases replace this
	// with the authenticated verifier fixture pin below.
	writePayloadFile(t, filepath.Join(c.root, "pnpm", "pin.json"),
		fmt.Sprintf("{\"version\":\"%s\"}\n", fixturePnpm), 0o644)
}

// stagePnpm stages the reviewed pnpm launcher through the shared verifier fixture. That
// fixture belongs to the pnpm suite, not this one, so it is called rather than copied.
func (c *caseFixture) stagePnpm(t *testing.T) {
	t.Helper()
	launcher := filepath.Join(c.root, "bin", "pnpm")
	writePayloadFile(t, launcher, "#!/bin/sh\necho \"${PNPM_FIXTURE_VERSION}\"\n", 0o755)
	fixture := filepath.Join(c.root, "fixture")
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatalf("cannot create the pnpm fixture root: %v", err)
	}
	result := harness.Run(t, harness.Spec{
		Argv: []string{"python3", filepath.Join(c.repo, "script", "test", "fixtures", "pnpm", "verifier-fixture.py"),
			fixture, fixturePnpm, launcher},
		Dir: c.repo,
	})
	result.RequireStatus(t, 0)
	for _, alias := range []string{"pnx", "pnpx"} {
		if err := os.Symlink("pnpm", filepath.Join(c.root, "bin", alias)); err != nil {
			t.Fatalf("cannot link the %s alias: %v", alias, err)
		}
	}
	harness.CopyFile(t, filepath.Join(fixture, "opt", "agent-vm", "pnpm", "pin.json"),
		filepath.Join(c.root, "pnpm", "pin.json"))
}

// stageCheckout copies the tools directory and the composed helper into the case, so the
// gate's own module derives a contract directory this case owns.
func (c *caseFixture) stageCheckout(t *testing.T) {
	t.Helper()
	checkout := filepath.Join(c.root, "checkout")
	for _, directory := range []string{checkout, filepath.Join(checkout, "tools")} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("cannot create %s: %v", directory, err)
		}
		if err := os.Chmod(directory, 0o755); err != nil {
			t.Fatalf("cannot set the mode of %s: %v", directory, err)
		}
	}
	harness.CopyTree(t, filepath.Join(c.repo, "images", "tools", "dsh"), filepath.Join(checkout, "tools", "dsh"))
	// dsh's project.py is an adapter over the shared module beside it, so the checkout
	// carries both and the adapter's relative load resolves here too.
	harness.CopyFile(t, filepath.Join(c.repo, "images", "tools", "pnpm-project.py"),
		filepath.Join(checkout, "tools", "pnpm-project.py"))
	harness.CopyTree(t, filepath.Join(contractContext(t), "out"), filepath.Join(checkout, "recipe-contract"))
	makeReadable(t, checkout)
	c.sourceDir = filepath.Join(checkout, "tools", "dsh")
	c.contract = filepath.Join(checkout, "recipe-contract")
}

// stage is the shell's stage: the payload, the pnpm fixture and the owned checkout.
func (c *caseFixture) stage(t *testing.T, mode string) {
	t.Helper()
	c.stagePrefix(t, mode)
	c.stagePnpm(t)
	c.stageCheckout(t)
}

// makeReadable applies the access the gate audits for, so a fixture written under a
// restrictive umask fails for the reason its case is about or not at all.
func makeReadable(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if entry.IsDir() || info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatalf("cannot set the modes below %s: %v", root, err)
	}
}

// baseEnv is the environment every case starts from, exactly as `env -i` named it. The
// fixture values a case needs are added by that case: the gate reads none of them.
func (c *caseFixture) baseEnv() map[string]string {
	path := []string{}
	if c.run.pathPrefix != "" {
		path = append(path, c.run.pathPrefix)
	}
	path = append(path, filepath.Join(c.root, "bin"), suite.prerequisites, "/usr/bin", "/bin")
	env := map[string]string{
		"PATH":                        strings.Join(path, ":"),
		"HOME":                        filepath.Join(c.root, "caller-home"),
		"TMPDIR":                      suite.tmp,
		"AGENT_VM_FIXTURE_ROOT":       c.root,
		"AGENT_VM_DSH_PREFIX":         filepath.Join(c.root, "prefix"),
		"AGENT_VM_DSH_SOURCE_DIR":     c.sourceDir,
		"AGENT_VM_DSH_COMMAND":        filepath.Join(c.root, "bin", "dsh"),
		"AGENT_VM_CONTRACT_DIR":       c.contract,
		"AGENT_VM_INSTALL_STATUS_DIR": c.statusDir,
		"PNPM_FIXTURE_DESTINATION":    filepath.Join(c.root, "fixture"),
		"PNPM_SOURCE_DIR":             filepath.Join(c.root, "fixture", "pnpm-source"),
		"PNPM_FIXTURE_VERSION":        fixturePnpm,
		"AGENT_VM_VERSION_DSH":        "",
		"AGENT_VM_VERSION_PNPM":       "",
		"AGENT_INSTALL_SOFT_FAIL":     "",
		"DSH_FIXTURE_BEHAVIOUR":       "",
		"DSH_FIXTURE_VERSION":         "",
	}
	if c.run.contractUnset {
		delete(env, "AGENT_VM_CONTRACT_DIR")
	}
	// The stray fixture variable is a failing case, so a gate that forwarded it could
	// not pass the absence row by accident.
	if c.run.strayWebCase != "" {
		env["DSH_WEB_FIXTURE_CASE"] = c.run.strayWebCase
	}
	for name, value := range c.run.env {
		env[name] = value
	}
	return env
}

// fixtureFlags is every fixture input the web driver needs, named as a flag because the
// gate reads none of them from its environment. A bare row names its own words and
// nothing else, which is how the help rows are the invocation a person would type.
func (c *caseFixture) fixtureFlags() []string {
	if c.run.bare {
		return nil
	}
	record := filepath.Join(c.root, "child-env")
	flags := []string{
		"--fixture-child-env", "DSH_WEB_FIXTURE_SCRIPT=" + c.fixtureBin,
		"--fixture-child-env", "DSH_WEB_FIXTURE_PYTHON=" + c.fixtureBin,
		"--fixture-child-env", "DSH_WEB_FIXTURE_ENV_RECORD=" + record,
	}
	if c.run.webCase != "" {
		flags = append(flags, "--fixture-child-env", "DSH_WEB_FIXTURE_CASE="+c.run.webCase)
	}
	return flags
}

// gate runs the entry point the standard recipe runs, with the caller's own words first
// and this suite's fixture flags after them.
func (c *caseFixture) gate(t *testing.T) harness.Result {
	t.Helper()
	argv := append([]string{"sh", filepath.Join(c.repo, "images", "tools", "dsh", "verify-dsh.sh")},
		c.run.callerWords...)
	argv = append(argv, c.fixtureFlags()...)
	return harness.Run(t, harness.Spec{Argv: argv, Dir: c.repo, Env: c.baseEnv(), Clean: true})
}

// probeRow is one direct `dsh-probe` invocation. The probe has no environment seam of
// its own, so every fixture input here is a flag too.
type probeRow struct {
	webCase    string
	readiness  string
	escalation string
	delay      string
	execTmp    string
	interrupt  *interruptRow
	// requests asks the web fixture to record every request it answers, for a row whose
	// subject is what did and did not reach the server.
	requests bool
}

// interruptRow is when this case signals the driver, and what has to be true first.
//
// A row whose subject is *teardown* cannot show teardown by sleeping: a signal that lands
// during startup reports the same status for a different reason. So such a row names the
// records a running driver produces -- readiness served, teardown's own TERM delivered --
// and the pid that must survive that TERM. Those records exist only if the driver got
// that far.
type interruptRow struct {
	signal os.Signal
	// after is the wait for a row whose subject is an interruption at a known moment,
	// such as a child that never becomes ready.
	after time.Duration
	// waitOn names records that must appear before the signal is sent.
	waitOn []string
	// alive names the record of a pid that must still be running once waitOn exist.
	alive string
}

// probeSpec is the argv and environment of one direct `dsh-probe` invocation: the probe
// has no environment seam of its own, so every fixture input is a flag.
func (c *caseFixture) probeSpec(t *testing.T, row probeRow) harness.Spec {
	t.Helper()
	contract := filepath.Join(c.root, "recipe-contract")
	if _, err := os.Stat(contract); err != nil {
		harness.CopyTree(t, filepath.Join(contractContext(t), "out"), contract)
		makeReadable(t, contract)
	}
	execTmp := row.execTmp
	if execTmp == "" {
		execTmp = filepath.Join(c.root, "exec-temp")
	}
	argv := []string{
		filepath.Join(contractContext(t), "out", "recipe-contract"), "dsh-probe",
		"--source", filepath.Join(c.repo, "images", "tools", "dsh"),
		"--fixture-exec-tmpdir", execTmp,
		"--fixture-child-env", "DSH_WEB_FIXTURE_CASE=" + row.webCase,
		"--fixture-child-env", "DSH_WEB_FIXTURE_TMP_RECORD=" + filepath.Join(c.root, "exec-temp-path"),
		"--fixture-child-env", "DSH_WEB_FIXTURE_SCRIPT=" + c.fixtureBin,
		"--fixture-child-env", "DSH_WEB_FIXTURE_PYTHON=" + c.fixtureBin,
		"--fixture-child-env", "DSH_WEB_FIXTURE_PIDFILE=" + filepath.Join(c.root, "leak.pid"),
		"--fixture-child-env", "DSH_WEB_FIXTURE_PID_RECORD=" + c.pidRecord(),
		"--fixture-child-env", "DSH_WEB_FIXTURE_READY_RECORD=" + c.readyRecord(),
		"--fixture-child-env", "DSH_WEB_FIXTURE_TERM_RECORD=" + c.termRecord(),
		"--fixture-child-env", "DSH_WEB_FIXTURE_DELAY=" + row.delay,
		"--prefix", filepath.Join(c.root, "prefix"),
		"--command", filepath.Join(c.root, "bin", "dsh"),
		"--scratch-root", filepath.Join(c.root, "home", "scratch"),
		"--readiness-seconds", row.readiness,
	}
	if row.escalation != "" {
		argv = append(argv, "--escalation-seconds", row.escalation)
	}
	if row.requests {
		argv = append(argv, "--fixture-child-env", "DSH_WEB_FIXTURE_REQUEST_RECORD="+c.requestRecord())
	}
	return harness.Spec{Argv: argv, Dir: c.repo, Clean: true, Env: map[string]string{
		"PATH":                  suite.prerequisites + ":/usr/bin:/bin",
		"HOME":                  filepath.Join(c.root, "home"),
		"AGENT_VM_FIXTURE_ROOT": c.root,
		"AGENT_VM_CONTRACT_DIR": contract,
	}}
}

// startProbe starts the driver and returns it still running, for a case whose subject is
// what happens while it runs.
func (c *caseFixture) startProbe(t *testing.T, row probeRow) *harness.Process {
	t.Helper()
	return harness.Start(t, c.probeSpec(t, row))
}

// probe runs the bounded readiness driver directly, as the shell's run_probe did.
func (c *caseFixture) probe(t *testing.T, row probeRow) harness.Result {
	t.Helper()
	execTmp := row.execTmp
	if execTmp == "" {
		execTmp = filepath.Join(c.root, "exec-temp")
	}
	var result harness.Result
	if row.interrupt == nil {
		result = harness.Run(t, c.probeSpec(t, row))
	} else {
		// An interruption is the case: the driver has to report the signal's status and
		// still leave no scratch behind.
		process := c.startProbe(t, row)
		if len(row.interrupt.waitOn) == 0 {
			time.Sleep(row.interrupt.after)
		}
		for _, marker := range row.interrupt.waitOn {
			waitForMarker(t, process, marker)
		}
		if row.interrupt.alive != "" {
			requireAlive(t, row.interrupt.alive, "the fixture did not survive teardown's TERM")
		}
		process.Signal(row.interrupt.signal)
		result = process.Wait(t)
	}
	if execTmp == filepath.Join(c.root, "exec-temp") {
		requireEmpty(t, execTmp, "the exec TMPDIR survived success/failure")
	}
	return result
}

// requireEmpty fails when a directory the driver owns still holds anything.
func requireEmpty(t *testing.T, directory, what string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("cannot read %s: %v", directory, err)
	}
	if len(entries) != 0 {
		t.Fatalf("%s: %s still holds %s", what, directory, entries[0].Name())
	}
}

// interruptBound bounds the wait for a record a running driver is supposed to produce. It
// is longer than the readiness bound the interruption rows name, so a driver that never
// became ready is reported as a driver that finished before the record appeared -- which
// is what happened -- rather than as a slow fixture.
const interruptBound = 15 * time.Second

// waitForMarker waits for one record a running driver must produce, and fails when the
// driver finishes first: the absence is then a statement about the driver, not about the
// wait.
func waitForMarker(t *testing.T, process *harness.Process, path string) {
	t.Helper()
	waitForMarkerWithin(t, process, path, interruptBound)
}

// waitForMarkerWithin is waitForMarker with the bound named, so the harness's failure-path
// control can fail in a fraction of a second instead of waiting out a deadline.
func waitForMarkerWithin(t *testing.T, process *harness.Process, path string, bound time.Duration) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if !process.Running() {
			t.Fatalf("%s never appeared and the driver had already finished, so this case interrupted something else", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never appeared within %s, so the driver never reached the state this case interrupts", path, bound)
}

// requireAlive asserts the process a pid record names is still running.
func requireAlive(t *testing.T, record, why string) {
	t.Helper()
	body, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("%s: no pid was recorded at %s: %v", why, record, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil || pid <= 1 {
		t.Fatalf("%s: the recorded pid %q is not a usable pid", why, body)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("%s: %v", why, err)
	}
	// Signal 0 is the existence probe: it delivers nothing. Anything but success means
	// the process the driver was supposed to be escalating against is already gone.
	if err := process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("%s: pid %d is gone (%v)", why, pid, err)
	}
}

// pidRecord, readyRecord and termRecord are where the web fixture and the driver leave
// observable state for a case about interruption.
func (c *caseFixture) pidRecord() string     { return filepath.Join(c.root, "fixture.pid") }
func (c *caseFixture) readyRecord() string   { return filepath.Join(c.root, "ready") }
func (c *caseFixture) termRecord() string    { return filepath.Join(c.root, "term") }
func (c *caseFixture) requestRecord() string { return filepath.Join(c.root, "requests") }

// requestRecordContents is what the web fixture answered, one request per line.
//
// A missing or empty record is not "no request reached the server": it is a server that
// did not record, and a case that asserted anything about the requests would then be
// asserting it about nothing. So both fail here, by name.
func (c *caseFixture) requestRecordContents(t *testing.T) string {
	t.Helper()
	path := c.requestRecord()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the web fixture recorded no request at %s: %v", path, err)
	}
	record := string(body)
	if strings.TrimSpace(record) == "" {
		t.Fatalf("the web fixture's request record at %s is empty, so nothing proves which requests it answered", path)
	}
	return record
}

// readyPort is the port the web fixture actually bound, from the record it writes when it
// serves the frontend. It is not the port the driver says it reserved: the point is that a
// refusal naming a port names *this* fixture's port.
func (c *caseFixture) readyPort(t *testing.T) string {
	t.Helper()
	path := c.readyRecord()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the web fixture served no frontend page before teardown (%s): %v", path, err)
	}
	port := strings.TrimSpace(string(body))
	if port == "" {
		t.Fatalf("the web fixture's readiness record at %s is empty", path)
	}
	return port
}

// statusRecord is the gate's own record of what it measured.
//
// It is the artefact the gate exists to write, so a missing, unreadable or empty record
// fails the case rather than reading as "": `"" != "installed"` would make every row that
// must *not* say installed pass over a gate that wrote nothing at all.
func (c *caseFixture) statusRecord(t *testing.T) string {
	t.Helper()
	path := filepath.Join(c.statusDir, "dsh")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the gate wrote no status record at %s: %v", path, err)
	}
	record := strings.TrimSpace(string(body))
	if record == "" {
		t.Fatalf("the status record at %s is empty", path)
	}
	return record
}

// requireNoStatusRecord asserts the path itself is absent. A missing record and an
// empty one are different artefacts, and reading the file cannot tell them apart.
func (c *caseFixture) requireNoStatusRecord(t *testing.T, what string) {
	t.Helper()
	path := filepath.Join(c.statusDir, "dsh")
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		t.Fatalf("%s wrote a status record at %s", what, path)
	case !os.IsNotExist(err):
		t.Fatalf("cannot stat %s: %v", path, err)
	}
}

// childEnvRecord is the child environment the fixture command was actually handed.
func (c *caseFixture) childEnvRecord(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(c.root, "child-env"))
	if err != nil {
		t.Fatalf("the fixture recorded no child environment: %v", err)
	}
	return string(body)
}

// requireRecord asserts the exact record the gate must leave behind. A row whose subject
// is a failed measurement requires "pending" -- the record it resets before it measures --
// and a row whose subject is a successful one requires "installed".
func (c *caseFixture) requireRecord(t *testing.T, want string) {
	t.Helper()
	if record := c.statusRecord(t); record != want {
		t.Fatalf("the status record is %q, want %q", record, want)
	}
}

// mkdir creates one directory a case stages into.
func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", path, err)
	}
}

// remove deletes one file or link a case has to take away.
func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("cannot remove %s: %v", path, err)
	}
}

// hasEnvEntry reports whether the recorded child environment carries exactly this entry.
func hasEnvEntry(record, entry string) bool {
	for _, line := range strings.Split(record, "\n") {
		if line == entry {
			return true
		}
	}
	return false
}

// hasEnvName reports whether the recorded child environment carries this name at all.
func hasEnvName(record, name string) bool {
	for _, line := range strings.Split(record, "\n") {
		if strings.HasPrefix(line, name+"=") {
			return true
		}
	}
	return false
}

// sanitise names a case after one value the way the shell's `tr -c 'A-Za-z0-9' '_'` did,
// so a value's subtest keeps its shell name.
func sanitise(value string) string {
	var buffer strings.Builder
	for _, character := range value {
		if (character >= 'A' && character <= 'Z') || (character >= 'a' && character <= 'z') ||
			(character >= '0' && character <= '9') {
			buffer.WriteRune(character)
			continue
		}
		buffer.WriteByte('_')
	}
	return buffer.String()
}

// requireContains fails when the combined output does not carry needle. The shell
// merged the two streams, and a diagnostic's stream is not what these cases are about.
func requireContains(t *testing.T, result harness.Result, needle string) {
	t.Helper()
	if !strings.Contains(result.Stdout+result.Stderr, needle) {
		t.Fatalf("expected the output to carry %q\n%s", needle, result.Report())
	}
}

// requireNonZero is every "this must fail" row's first assertion.
func requireNonZero(t *testing.T, result harness.Result, why string) {
	t.Helper()
	if result.Status == 0 {
		t.Fatalf("%s\n%s", why, result.Report())
	}
}

// contractContext builds the composed helper once and returns its directory.
func contractContext(t *testing.T) string {
	t.Helper()
	path, err := buildHelper(t)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return path
}

// buildHelper compiles the composed helper in this checkout, once per run, and returns
// the directory the build printed. The shell suite built it the same way: with
// `--native`, so the helper under test is this host's, and once, because every case
// executes the same binary.
func buildHelper(reporter harness.Reporter) (string, error) {
	root := harness.Repository(reporter)
	built.Lock()
	defer built.Unlock()
	if built.path != "" {
		return built.path, nil
	}
	// A private copy, taken under the publication lock: the canonical directory is
	// swapped by every publisher -- this suite's neighbours included -- and a reader that
	// resolves it in the rename window sees it absent.
	command := exec.Command("bash", filepath.Join(root, "script", "build", "recipe-contract.sh"), "--native",
		"--copy-to", harness.PrivateContext(reporter, "dshverify"))
	command.Dir = root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("cannot build the native recipe-contract helper: %v\n%s\n%s",
			err, stdout.String(), stderr.String())
	}
	// The build prints the composed directory on stdout and its noise on stderr; the
	// last line is the answer, and it must be absolute because the gate stamps it into
	// every diagnostic it prints.
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("the helper build printed %q, which is not an absolute directory", path)
	}
	built.path = path
	return path, nil
}

var built = struct {
	sync.Mutex
	path string
}{}
