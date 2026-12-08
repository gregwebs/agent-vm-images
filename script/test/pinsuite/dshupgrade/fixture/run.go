package fixture

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// Call is one call of the shipped entry point: its argv, the fixture mode and seam that
// shape the run, the gate it is configured with, and the few environment values the row
// itself overrides. A row builds it with Case.Call and the methods below; every word and
// value goes through the case's own rule when the child is built.
type Call struct {
	// fixture is the case the call belongs to: the environment setters ask it which names are
	// reserved, so a reserved name is refused where the row writes it rather than when the
	// child is built.
	fixture  *Case
	args     []string
	mode     string
	gate     string
	seams    string
	upstream string
	cwd      string
	env      map[string]string
	unset    []string
	// confined is the row's request for the OS exec boundary: the run is started under
	// the mechanism Setup proved, and the no-child claim it makes is read over it.
	confined bool
}

// Call starts a call with the fixture's defaults. A word or value may carry CaseToken or
// RecordToken (see Name and Marker); it is resolved when the child is built, never before.
func (f *Case) Call() *Call { return &Call{fixture: f} }

// Args are the words after the entry point.
func (c *Call) Args(words ...string) *Call {
	c.args = append(c.args, words...)
	return c
}

// Mode is the fixture mode that shapes the run.
func (c *Call) Mode(mode string) *Call {
	c.mode = mode
	return c
}

// Gate is the focused consumer harness the run is configured with; empty means "positive".
func (c *Call) Gate(gate string) *Call {
	c.gate = gate
	return c
}

// Seams are the fixture's own pause and injection words.
func (c *Call) Seams(seams string) *Call {
	c.seams = seams
	return c
}

// Upstream is the fake registry's reply shape.
func (c *Call) Upstream(upstream string) *Call {
	c.upstream = upstream
	return c
}

// In is the child's working directory; empty means the repository root, as the Python
// suite ran every invocation.
func (c *Call) In(dir string) *Call {
	c.cwd = dir
	return c
}

// Confined asks for the OS exec boundary this host proved. A row whose claim is that the
// run started no child must ask: the helpers refuse an unconfined outcome, because a run
// that can exec by absolute path makes the claim unmeasurable whichever events it records.
func (c *Call) Confined() *Call {
	c.confined = true
	return c
}

// Env sets one variable for this call only. The case's own environment is copied first,
// and the call's value wins. A reserved name is refused here, by the setter that was called:
// the case knows the list, so the message names the row's call, not the child it would have
// built. (`spec` checks the same list again where the environment is composed, as a second
// guard; through this setter it cannot fire.)
func (c *Call) Env(name, value string) *Call {
	if c.refuseReserved(name) {
		return c
	}
	if c.env == nil {
		c.env = map[string]string{}
	}
	c.env[name] = value
	return c
}

// Unset removes variables from this call's environment only. A reserved name is refused here,
// for the reason Env documents.
func (c *Call) Unset(names ...string) *Call {
	for _, name := range names {
		if c.refuseReserved(name) {
			continue
		}
		c.unset = append(c.unset, name)
	}
	return c
}

// refuseReserved reports whether the name was refused, and reports it through the case's
// failure surface. A Call is built by Case.Call, so it always has one.
func (c *Call) refuseReserved(name string) bool {
	if c.fixture == nil {
		return false
	}
	problem := c.fixture.reservedEnvProblem("call's", name)
	if problem == "" {
		return false
	}
	c.fixture.fail.Fatalf("%s", problem)
	return true
}

// Outcome is what a row may assert on: only values the funnel validated. A row reads the
// status, the combined output and the event readers in evidence.go; it does not get the
// child's process, a record path or a raw log.
type Outcome struct {
	status int
	output string
	events []eventlog.Event
	// entryPoint is the argv this case built for the recorder: `dsh-upgrade --project
	// <prefix>` and the row's own arguments. `children` removes exactly the event that
	// matches it, and nothing else that merely looks like the entry point.
	entryPoint string
	// confinedBy is the mechanism that started this run, and the empty mechanism means the
	// run was not confined. The two no-child helpers read it first: an unconfined outcome
	// cannot support the claim, and RequireNoDockerChild refuses a confined one because its
	// declaration names the unconfined boundary.
	confinedBy harness.Mechanism
}

// Status is the child's exit status.
func (o Outcome) Status() int { return o.status }

// Output is the child's combined stdout and stderr, which every row's diagnostics read.
func (o Outcome) Output() string { return o.output }

// Run starts the entry point and waits for it, then validates before returning:
//
//  1. every event line decodes, its kind is known and its role belongs to it;
//  2. no violation event -- the message is the failure, whatever the status was;
//  3. a run that reached the publication carries the configured gate's own
//     success line, so "the gate ran" is not inferred from a configuration;
//  4. the outcome holds validated values only.
//
// "Reached the publication" is measured, not assumed: this run created
// `capture/copies.log`, meaning the path was absent before it or is a different
// file than the one `os.Lstat` saw. Existence alone would be wrong -- the capture
// is never cleared between invocations, as in the Python suite, so a second leg of
// one case would otherwise see the first leg's log and believe it published.
func (f *Case) Run(call *Call) Outcome {
	f.t.Helper()
	f.prepareRun()
	spec, argv := f.spec(call)
	result := harness.Run(f.t, spec)
	recordedConfinement(call)
	f.validate(result.Output, call, f.createdCopies())
	return f.outcome(call, result.Status, result.Output, argv)
}

// RunUntilPaused starts the entry point and delivers SIGTERM at the window the
// seam names.
//
// The fixture seam blocks at the named phase and is released by the delivered
// signal, never by a timer (#248): the row cannot pass by racing a sleep, and a
// seam that never fired fails the run instead of publishing.
func (f *Case) RunUntilPaused(call *Call) Outcome {
	f.t.Helper()
	return f.runUntil(call, func(process *harness.Process) bool {
		return strings.Contains(process.Output(), "avm-pin-fixture: paused at ")
	}, "the fixture seam never paused")
}

// RunUntilMarker starts the entry point and releases it at the marker the case names: a
// manager or nested manager that has started and written its own pid. The marker is a
// record-relative name, the same name the row gives the child through Marker and later reads
// with ReadPid, so the wait and the read cannot name two files.
func (f *Case) RunUntilMarker(call *Call, marker string, what string) Outcome {
	f.t.Helper()
	path, problem := f.resolveRecord(marker)
	if problem != "" {
		f.t.Fatalf("%s", problem)
		return Outcome{}
	}
	return f.runUntil(call, func(process *harness.Process) bool {
		_, err := os.Lstat(path)
		return err == nil
	}, what)
}

// runUntil is the one place a case interrupts a running invocation: wait for a
// condition a live child is supposed to produce, then TERM it and take its status.
func (f *Case) runUntil(call *Call, ready func(*harness.Process) bool, missing string) Outcome {
	f.t.Helper()
	f.prepareRun()
	spec, argv := f.spec(call)
	process := harness.Start(f.t, spec)
	deadline := time.Now().Add(120 * time.Second)
	reached := false
	for time.Now().Before(deadline) {
		if ready(process) {
			reached = true
			break
		}
		if !process.Running() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !reached {
		result := process.Wait(f.t)
		f.t.Fatalf("%s\n%s", missing, result.Report())
	}
	process.Signal(syscall.SIGTERM)
	result := process.Wait(f.t)
	recordedConfinement(call)
	f.validate(result.Output, call, f.createdCopies())
	return f.outcome(call, result.Status, result.Output, argv)
}

// cleanDockerState is the fake docker client's state before anything ran. The
// client refuses to start without it, so both the run harness and the docker
// persona's probe use this one literal rather than two that can drift.
const cleanDockerState = `{"commands": [], "containers": [], "volume": null, "network": null}`

// dockerStateFile is where the fake docker client's state lives, inside the case root.
const dockerStateFile = "docker.json"

// prepareRun resets the two pieces of state every invocation starts from: the
// event log and the fake docker client's state. It returns whether the capture
// path already held a copy log, which is half of the "this run published" test.
func (f *Case) prepareRun() {
	f.t.Helper()
	if err := os.WriteFile(f.log, nil, 0o644); err != nil {
		f.t.Fatalf("cannot truncate the event log: %v", err)
	}
	harness.WriteFile(f.t, f.state, []byte(cleanDockerState))
	// The copy log's identity before the run: nil when the path is absent, which is
	// the other half of "this run published".
	info, err := os.Lstat(f.copiesLog())
	if err != nil {
		f.copiesBefore = nil
		return
	}
	f.copiesBefore = info
}

// spec is the child: the shipped entry point, under the case's environment plus
// this call's own edits. Every argv word, environment value and working directory is
// resolved here through the case's own rule, so a token a row wrote becomes a path only
// for the child that needs one.
func (f *Case) spec(call *Call) (harness.Spec, []string) {
	f.t.Helper()
	f.checkCallEnvironment(f.t, call)
	environment := map[string]string{}
	for name, value := range f.env {
		environment[name] = f.tokenPath(f.t, value, "the case will not resolve an environment value")
	}
	for name, value := range call.env {
		environment[name] = f.tokenPath(f.t, value, "the call will not resolve an environment value")
	}
	gate := call.gate
	if gate == "" {
		gate = "positive"
	}
	environment["DSH_TEST_MODE"] = call.mode
	environment["AVM_FAKE_CASE"] = gate
	environment["DSH_TEST_UPSTREAM"] = call.upstream
	environment["AVM_PIN_FIXTURE_SEAMS"] = call.seams
	dir := call.cwd
	if dir == "" {
		// The Python suite ran every invocation from the repository root, and the
		// relative-path rule is about exactly that difference.
		dir = harness.Repository(f.t)
	} else {
		dir = f.tokenPath(f.t, dir, "the call will not resolve its working directory")
	}
	argv := []string{entryInterpreter, filepath.Join(f.prefix, "upgrade-dsh.sh")}
	for index, word := range call.args {
		argv = append(argv, f.tokenPath(f.t, word, "the call will not resolve argument "+strconv.Itoa(index+1)))
	}
	unset := append([]string{}, call.unset...)
	for name := range call.env {
		unset = append(unset, name)
	}
	spec := harness.Spec{Argv: argv, Dir: dir, Env: environment, Unset: unset, Clean: true, Combined: true}
	if call.confined {
		spec = suite.confinement.Wrap(spec, f.refusedRunAllowance(argv, dir))
	}
	return spec, argv
}

// validate is the funnel's four rules, in order.
func (f *Case) validate(output string, call *Call, published bool) {
	f.t.Helper()
	log, err := eventlog.Read(f.log)
	if err != nil {
		f.t.Fatalf("%v\n%s", err, output)
	}
	if len(log.Violations) > 0 {
		f.t.Fatalf("fixture violation: %s\n%s", strings.Join(log.Violations, "; "), output)
	}
	if published {
		line := f.gateSuccessLine()
		if !strings.Contains(output, line) {
			f.t.Fatalf("the publication ran but the output lacks the configured gate's line %q\n%s", line, output)
		}
	}
}

// gateSuccessLine is the line the gate this case configured prints when it
// succeeds. It is read from the configured gate itself rather than from the
// invocation's mode: a case that substituted the trivial harness must not be
// satisfied by the real harness's line, and a case that left the real harness in
// place is not satisfied by the fixture's.
func (f *Case) gateSuccessLine() string {
	body := harness.ReadFile(f.t, filepath.Join(f.root, "script/test/standard-node-consumers.sh"))
	if strings.Contains(string(body), "fast-gate-consumers:") {
		return "fast-gate-consumers:"
	}
	return "standard-node-consumers: dsh PASS"
}

// outcome reads the log and returns the validated values. The argv is the child's own, with
// every token resolved: the entry point a refusal row compares against is what the policy
// handed the recorder, not what the row typed.
func (f *Case) outcome(call *Call, status int, output string, argv []string) Outcome {
	f.t.Helper()
	log, err := eventlog.Read(f.log)
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	return Outcome{status: status, output: output, events: log.Events, entryPoint: f.entryPointOf(argv[2:]),
		confinedBy: f.confinedBy(call)}
}

// confinedBy is the mechanism this call's outcome was produced under, or the empty
// mechanism for a run that was not confined.
func (f *Case) confinedBy(call *Call) harness.Mechanism {
	if !call.confined {
		return ""
	}
	return suite.confinement.Mechanism()
}

// copiesLog is the publication's own record of what it copied, at the path the
// environment names.
func (f *Case) copiesLog() string { return filepath.Join(f.capture, "copies.log") }

// createdCopies reports whether this run's publication created the copy log: the
// path is present now, and either it was absent before the run or it is a
// different file than the one `os.Lstat` saw then. Existence alone would be
// wrong, because the capture is never cleared between invocations.
func (f *Case) createdCopies() bool {
	after, err := os.Lstat(f.copiesLog())
	if err != nil {
		return false
	}
	if f.copiesBefore == nil {
		return true
	}
	return !os.SameFile(f.copiesBefore, after)
}

// entryPointArgv is the argv the policy hands the recorder: `dsh-upgrade --project
// <prefix>` and then the caller's own arguments. A case knows it because it builds it,
// so the refusal rows can require the recorder was invoked *that* way and no other.
func (f *Case) entryPointArgv(args []string) []string {
	return append([]string{"dsh-upgrade", "--project", f.prefix}, args...)
}

// entryPointOf is that argv as the recorder joins it.
func (f *Case) entryPointOf(args []string) string {
	return strings.Join(f.entryPointArgv(args), " ")
}
