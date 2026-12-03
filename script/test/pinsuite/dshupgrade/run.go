package dshupgrade

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// invocation is one call of the shipped entry point: its argv, the fixture mode
// and seam that shape the run, the gate it is configured with, and the few
// environment values the row itself overrides.
type invocation struct {
	args     []string
	mode     string
	gate     string
	seams    string
	upstream string
	cwd      string
	env      map[string]string
	unset    []string
}

// outcome is what a row may assert on: only values the funnel validated. A row
// that read the child's process or a file the fixture wrote directly would be
// able to assert on evidence the funnel never checked.
type outcome struct {
	status int
	output string
	events []eventlog.Event
	// entryPoint is the argv this case built for the recorder: `dsh-upgrade --project
	// <prefix>` and the row's own arguments. `children` removes exactly the event that
	// matches it, and nothing else that merely looks like the entry point.
	entryPoint string
}

// run starts the entry point and waits for it, then validates before returning:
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
func (f *caseFixture) run(inv invocation) outcome {
	f.t.Helper()
	f.prepareRun()
	spec, _ := f.spec(inv)
	result := harness.Run(f.t, spec)
	f.validate(result.Output, inv, f.createdCopies())
	return f.outcome(result.Status, result.Output, inv)
}

// runUntilPaused starts the entry point and delivers SIGTERM at the window the
// seam names.
//
// The fixture seam blocks at the named phase and is released by the delivered
// signal, never by a timer (#248): the row cannot pass by racing a sleep, and a
// seam that never fired fails the run instead of publishing.
func (f *caseFixture) runUntilPaused(inv invocation) outcome {
	f.t.Helper()
	return f.runUntil(inv, func(process *harness.Process) bool {
		return strings.Contains(process.Output(), "avm-pin-fixture: paused at ")
	}, "the fixture seam never paused")
}

// runUntilMarker starts the entry point and releases it at the marker path the
// case's row asks for: a manager or nested manager that has started and written
// its own pid.
func (f *caseFixture) runUntilMarker(inv invocation, marker string, what string) outcome {
	f.t.Helper()
	return f.runUntil(inv, func(process *harness.Process) bool {
		_, err := os.Lstat(marker)
		return err == nil
	}, what)
}

// runUntil is the one place a case interrupts a running invocation: wait for a
// condition a live child is supposed to produce, then TERM it and take its status.
func (f *caseFixture) runUntil(inv invocation, ready func(*harness.Process) bool, missing string) outcome {
	f.t.Helper()
	f.prepareRun()
	spec, _ := f.spec(inv)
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
	f.validate(result.Output, inv, f.createdCopies())
	return f.outcome(result.Status, result.Output, inv)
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
func (f *caseFixture) prepareRun() {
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
// this invocation's own edits.
func (f *caseFixture) spec(inv invocation) (harness.Spec, []string) {
	f.t.Helper()
	environment := map[string]string{}
	for name, value := range f.env {
		environment[name] = value
	}
	for name, value := range inv.env {
		environment[name] = value
	}
	gate := inv.gate
	if gate == "" {
		gate = "positive"
	}
	environment["DSH_TEST_MODE"] = inv.mode
	environment["AVM_FAKE_CASE"] = gate
	environment["DSH_TEST_UPSTREAM"] = inv.upstream
	environment["AVM_PIN_FIXTURE_SEAMS"] = inv.seams
	dir := inv.cwd
	if dir == "" {
		// The Python suite ran every invocation from the repository root, and the
		// relative-path rule is about exactly that difference.
		dir = harness.Repository(f.t)
	}
	argv := append([]string{"/bin/bash", filepath.Join(f.prefix, "upgrade-dsh.sh")}, inv.args...)
	unset := append([]string{}, inv.unset...)
	for name := range inv.env {
		unset = append(unset, name)
	}
	return harness.Spec{Argv: argv, Dir: dir, Env: environment, Unset: unset, Clean: true, Combined: true}, argv
}

// validate is the funnel's four rules, in order.
func (f *caseFixture) validate(output string, inv invocation, published bool) {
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
func (f *caseFixture) gateSuccessLine() string {
	body := harness.ReadFile(f.t, filepath.Join(f.root, "script/test/standard-node-consumers.sh"))
	if strings.Contains(string(body), "fast-gate-consumers:") {
		return "fast-gate-consumers:"
	}
	return "standard-node-consumers: dsh PASS"
}

// outcome reads the log and returns the validated values.
func (f *caseFixture) outcome(status int, output string, inv invocation) outcome {
	f.t.Helper()
	log, err := eventlog.Read(f.log)
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	return outcome{status: status, output: output, events: log.Events, entryPoint: f.entryPointOf(inv.args)}
}

// copiesLog is the publication's own record of what it copied, at the path the
// environment names.
func (f *caseFixture) copiesLog() string { return filepath.Join(f.capture, "copies.log") }

// createdCopies reports whether this run's publication created the copy log: the
// path is present now, and either it was absent before the run or it is a
// different file than the one `os.Lstat` saw then. Existence alone would be
// wrong, because the capture is never cleared between invocations.
func (f *caseFixture) createdCopies() bool {
	after, err := os.Lstat(f.copiesLog())
	if err != nil {
		return false
	}
	if f.copiesBefore == nil {
		return true
	}
	return !os.SameFile(f.copiesBefore, after)
}

// requireAbsent is an `os.Lstat` at a path: it must not be there, and any error
// other than "not there" is a fixture failure.
func requireAbsent(t *testing.T, path string) {
	t.Helper()
	_, err := os.Lstat(path)
	if err == nil {
		t.Fatalf("%s is there, and it must not be", path)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("cannot inspect %s: %v", path, err)
	}
}
