package dshupgrade

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestPrePublicationSignals is the five signal rows.
//
// Each signal is delivered at a window the fixture names and is released by that
// signal, never by a timer (#248): the row cannot pass by racing a sleep, and a
// seam that never fired fails the run instead of publishing.
//
// The Python rows checked for `pin-publish.*` and `dsh-upgrade.*` entries at the
// case root, which for the publication's work directory was vacuous -- that
// directory lives inside the owner scratch, so a check at the root could never see
// it. The replacement is the opposite direction: every scratch directory *this
// run's events named* is gone, as an absolute path, with the run's own naming as
// its premise.
//
// Two removers are on those paths and the rows are not interchangeable:
// `(*Guard).removeScratch` removes the guard's own `options.Scratch` (the four
// signals below and not P2), and `(*Transaction).removeScratch` removes the
// transaction's `owner` directory (P2, and P6's leftover inside it). Skipping
// either one reddens the rows named for it and leaves the others green:
// `internal/publication/guard.go`'s skip reddens pre-publication-signal,
// pre-publication-signal-term-error, adoption-race and nested-manager-escalation;
// `internal/publication/publish.go`'s skip reddens P2 and P6. Both were taken; the
// text is `the run's scratch <absolute path> survived`.
func TestPrePublicationSignals(t *testing.T) {
	// A signal while a child is running: the one owner cancels the run, ends the
	// child's process group, removes the scratch and exits 128+N with the sources
	// untouched.
	run(t, "pre-publication-signal", func(t *testing.T) {
		fixture := newCase(t, "pre-publication-signal")
		ready := filepath.Join(fixture.root, "manager-ready.json")
		out := fixture.runUntilMarker(invocation{args: []string{"next"}, mode: "pause-manager",
			env: map[string]string{"DSH_TEST_READY": ready}}, ready, "the manager never started")
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		pid := managerPid(t, ready)
		requireContains(t, out.output, "interrupted before publication; sources unchanged")
		requireAbsentText(t, out.output, "==> pinned ")
		fixture.unchanged()
		requirePidGone(t, pid, "the manager")
		requireScratchGone(t, out.events, fixture.root)
		fixture.requireClean()
	})

	// The same signal, but the manager reacts to TERM by failing fast with an auth
	// error. That cancellation must not decide the run's status, so the row asserts
	// 143 and the owner's line, not the child's.
	run(t, "pre-publication-signal-term-error", func(t *testing.T) {
		fixture := newCase(t, "pre-publication-signal-term-error")
		fixture.fastGate()
		ready := filepath.Join(fixture.root, "manager-ready.json")
		marker := filepath.Join(fixture.root, "manager-term-marker")
		out := fixture.runUntilMarker(invocation{args: []string{"next"}, mode: "manager-term-error", env: map[string]string{
			"DSH_TEST_READY": ready, "DSH_TEST_TERM_MARKER": marker}},
			ready, "the manager never started")
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "interrupted before publication; sources unchanged")
		// Premise for the absent line: the handler really ran, so the run had an auth
		// failure to report and did not.
		if _, err := os.Lstat(marker); err != nil {
			t.Fatalf("the manager's TERM handler did not run: %v", err)
		}
		requireAbsentText(t, out.output, "manager is not authenticated")
		fixture.unchanged()
		requireScratchGone(t, out.events, fixture.root)
		fixture.requireClean()
	})

	// The ownership adjudication: the signal arrives while the publication is about
	// to adopt the process. Exactly one owner wins; the adoption loses, writes
	// nothing and exits with the guard's status.
	run(t, "adoption-race", func(t *testing.T) {
		fixture := newCase(t, "adoption-race")
		fixture.fastGate()
		out := fixture.runUntilPaused(invocation{args: []string{"next"}, seams: "pause-at=adopt"})
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "interrupted before publication; sources unchanged")
		requireAbsentText(t, out.output, "==> pinned ")
		fixture.unchanged()
		requireAbsent(t, fixture.copiesLog())
		requireScratchGone(t, out.events, fixture.root)
		fixture.requireClean()
	})

	// The signal is the transaction's, but a group whose leader exited leaving a
	// descendant is still the guard's to end: it kills retained groups before it
	// forwards. Without that, the descendant outlives the restored publication.
	run(t, "signal-leaves-descendant", func(t *testing.T) {
		fixture := newCase(t, "signal-leaves-descendant")
		fixture.fastGate()
		descendants := filepath.Join(fixture.root, "descendants")
		fixture.env["DSH_TEST_DESCENDANT"] = descendants
		proposal := fixture.reviewedMap("reviewed.json", "1.1.5")
		out := fixture.runUntilPaused(invocation{args: []string{"--cordis-overrides", proposal}, seams: "pause-at=publish:0",
			mode: "changed-map", gate: "manager-orphan"})
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		pids := readPids(t, descendants)
		if len(pids) == 0 {
			t.Fatalf("the run recorded no descendant, so its survival is not measured\n%s", out.output)
		}
		for _, pid := range pids {
			requirePidGone(t, pid, "a descendant of a reaped child")
		}
		fixture.unchanged()
		// A mid-copy signal retains the recovery material, as the publication rows
		// hold; the subject here is the descendants, not the retention.
		report := ownerReportOrFail(t, out.output)
		if report.retained == "" || report.owner == "" {
			t.Fatalf("a mid-copy signal retained no recovery material\n%s", out.output)
		}
		fixture.requireClean()
	})

	// The nested manager: `recipe-contract dsh-prepare-lock` runs it in a group of
	// its own, so the outer lifecycle must give the helper time to finish its own
	// TERM-to-KILL escalation before killing the helper's group.
	run(t, "nested-manager-escalation", func(t *testing.T) {
		fixture := newCase(t, "nested-manager-escalation")
		fixture.fastGate()
		nested := filepath.Join(fixture.root, "nested-ready")
		out := fixture.runUntilMarker(invocation{args: []string{"next"}, gate: "nested-ignore-hard",
			env: map[string]string{"DSH_TEST_NESTED_READY": nested}}, nested, "the nested manager never started")
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "interrupted before publication; sources unchanged")
		pid := readPid(t, nested)
		fixture.unchanged()
		requirePidGone(t, pid, "the nested manager")
		requireScratchGone(t, out.events, fixture.root)
		fixture.requireClean()
	})
}

// managerPid is the pid a manager wrote into its ready marker.
func managerPid(t *testing.T, path string) int {
	t.Helper()
	var marker struct {
		Pid int `json:"pid"`
	}
	if err := jsonUnmarshalFile(t, path, &marker); err != nil {
		t.Fatalf("the manager's ready marker is unreadable: %v", err)
	}
	if marker.Pid <= 0 {
		t.Fatalf("the manager's ready marker holds no pid: %d", marker.Pid)
	}
	return marker.Pid
}

// readPid is a marker file holding one pid.
func readPid(t *testing.T, path string) int {
	t.Helper()
	body := strings.TrimSpace(string(harness.ReadFile(t, path)))
	pid := 0
	for _, character := range body {
		if character < '0' || character > '9' {
			t.Fatalf("%s holds %q, not a pid", filepath.Base(path), body)
		}
		pid = pid*10 + int(character-'0')
	}
	if pid <= 0 {
		t.Fatalf("%s holds no pid", filepath.Base(path))
	}
	return pid
}

// readPids is one pid per line.
func readPids(t *testing.T, path string) []int {
	t.Helper()
	body := harness.ReadFile(t, path)
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		pid := 0
		for _, character := range line {
			if character < '0' || character > '9' {
				t.Fatalf("%s holds %q, not a pid", filepath.Base(path), line)
			}
			pid = pid*10 + int(character-'0')
		}
		pids = append(pids, pid)
	}
	return pids
}

// requirePidGone polls `kill(pid, 0)` until the process is gone, bounded.
//
// The bound is the row's claim: a child that outlives its case is the leak the case
// exists to rule out, so a pid that is still there after ten seconds is a failure
// naming the pid rather than a slow machine.
func requirePidGone(t *testing.T, pid int, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return
			}
			// EPERM means the process exists and belongs to someone else; treat it as
			// alive rather than as gone.
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("pid %d survived the signal (%s)", pid, what)
}

// jsonUnmarshalFile reads one small JSON fixture file.
func jsonUnmarshalFile(t *testing.T, path string, value any) error {
	t.Helper()
	return jsonUnmarshal(harness.ReadFile(t, path), value)
}
