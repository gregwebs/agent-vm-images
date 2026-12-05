package dshupgrade

import (
	"errors"
	"syscall"
	"testing"
	"time"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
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
		fixture := fx.New(t, "pre-publication-signal")
		out := fixture.RunUntilMarker(fixture.Call().Args("next").Mode("pause-manager").
			Env("DSH_TEST_READY", fx.Marker("manager-ready.json")), "manager-ready.json", "the manager never started")
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		pid := fixture.ManagerPid(t, "manager-ready.json")
		requireContains(t, out.Output(), "interrupted before publication; sources unchanged")
		requireAbsentText(t, out.Output(), "==> pinned ")
		fixture.Unchanged(t)
		requirePidGone(t, pid, "the manager")
		fixture.RequireScratchGone(t, out)
		fixture.RequireClean()
	})

	// The same signal, but the manager reacts to TERM by failing fast with an auth
	// error. That cancellation must not decide the run's status, so the row asserts
	// 143 and the owner's line, not the child's.
	run(t, "pre-publication-signal-term-error", func(t *testing.T) {
		fixture := fx.New(t, "pre-publication-signal-term-error")
		fixture.FastGate()
		out := fixture.RunUntilMarker(fixture.Call().Args("next").Mode("manager-term-error").
			Env("DSH_TEST_READY", fx.Marker("manager-ready.json")).
			Env("DSH_TEST_TERM_MARKER", fx.Marker("manager-term-marker")),
			"manager-ready.json", "the manager never started")
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "interrupted before publication; sources unchanged")
		// Premise for the absent line: the handler really ran, so the run had an auth
		// failure to report and did not.
		if !fixture.MarkerPresent(t, "manager-term-marker") {
			t.Fatalf("the manager's TERM handler did not run: the marker is absent")
		}
		requireAbsentText(t, out.Output(), "manager is not authenticated")
		fixture.Unchanged(t)
		fixture.RequireScratchGone(t, out)
		fixture.RequireClean()
	})

	// The ownership adjudication: the signal arrives while the publication is about
	// to adopt the process. Exactly one owner wins; the adoption loses, writes
	// nothing and exits with the guard's status.
	run(t, "adoption-race", func(t *testing.T) {
		fixture := fx.New(t, "adoption-race")
		fixture.FastGate()
		out := fixture.RunUntilPaused(fixture.Call().Args("next").Seams("pause-at=adopt"))
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "interrupted before publication; sources unchanged")
		requireAbsentText(t, out.Output(), "==> pinned ")
		fixture.Unchanged(t)
		fixture.RequireNoCopies(t)
		fixture.RequireScratchGone(t, out)
		fixture.RequireClean()
	})

	// The signal is the transaction's, but a group whose leader exited leaving a
	// descendant is still the guard's to end: it kills retained groups before it
	// forwards. Without that, the descendant outlives the restored publication.
	run(t, "signal-leaves-descendant", func(t *testing.T) {
		fixture := fx.New(t, "signal-leaves-descendant")
		fixture.FastGate()
		fixture.Env("DSH_TEST_DESCENDANT", fx.Marker("descendants"))
		fixture.ReviewedMap(t, "reviewed.json", "1.1.5")
		out := fixture.RunUntilPaused(fixture.Call().
			Args("--cordis-overrides", fx.Name("reviewed.json")).Seams("pause-at=publish:0").
			Mode("changed-map").Gate("manager-orphan"))
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		pids := fixture.ReadPids(t, "descendants")
		if len(pids) == 0 {
			t.Fatalf("the run recorded no descendant, so its survival is not measured\n%s", out.Output())
		}
		for _, pid := range pids {
			requirePidGone(t, pid, "a descendant of a reaped child")
		}
		fixture.Unchanged(t)
		// A mid-copy signal retains the recovery material, as the publication rows
		// hold; the subject here is the descendants, not the retention.
		report := fixture.Report(t, out)
		if !report.HasRetention() || !report.HasOwner() {
			t.Fatalf("a mid-copy signal retained no recovery material\n%s", out.Output())
		}
		fixture.RequireClean()
	})

	// The nested manager: `recipe-contract dsh-prepare-lock` runs it in a group of
	// its own, so the outer lifecycle must give the helper time to finish its own
	// TERM-to-KILL escalation before killing the helper's group.
	run(t, "nested-manager-escalation", func(t *testing.T) {
		fixture := fx.New(t, "nested-manager-escalation")
		fixture.FastGate()
		out := fixture.RunUntilMarker(fixture.Call().Args("next").Gate("nested-ignore-hard").
			Env("DSH_TEST_NESTED_READY", fx.Marker("nested-ready")), "nested-ready", "the nested manager never started")
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "interrupted before publication; sources unchanged")
		pid := fixture.ReadPid(t, "nested-ready")
		fixture.Unchanged(t)
		requirePidGone(t, pid, "the nested manager")
		fixture.RequireScratchGone(t, out)
		fixture.RequireClean()
	})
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
