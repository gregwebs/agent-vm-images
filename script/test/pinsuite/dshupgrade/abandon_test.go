package dshupgrade

// #347: this caller's half of #253 step 2's ordering rule -- removal happens while
// notifications are live, and the owner is never removed under a live writer.
//
// The publication path has O-cases that redden on an inversion of it
// (internal/publication's TestTailEndsGroupsBeforeRemoval,
// TestPrePublicationSignalNeverRacesTheWriter and
// TestASignalDuringDecidedCleanupKeepsTheDecidedStatus). The dsh writer had none: with
// the pre-#345 removal restored in `abandon` (`u.discard()`, verbatim from
// 8222d12^:internal/dshwriter/upgrade.go) the whole suite stayed green -- 676 s, exit
// 0, #347's measurement -- because no dsh row reached `abandon` with anything the
// writer's own removal could report.
//
// This row is that witness, and it needs no pause seam. P6's `readOnlyScratch` leaves a
// directory 0500 inside the invocation scratch (the writer cannot empty it, on either
// order), and the run then fails at the Dockerfile label step, which is after the gate
// that plants it and before the publication: the failure reaches `abandon` with that
// directory in the scratch. The count of cleanup-failure lines is then a statement about
// how many removers ran -- one, the guard's tail, which reaches a scratch the writer has
// not touched.
//
// What this row does not witness, stated because the rule has two halves. It observes
// the removal: one remover, and the directory the tail could not empty was still there
// for it. It does not observe the notification state inside a writer-side removal
// window, because there is no window to observe while the writer removes nothing: a
// silent writer-side removal that reported nothing would leave this count at one. That
// half -- a signal during the decided cleanup cannot undo the decided status -- is
// internal/publication's TestASignalDuringDecidedCleanupKeepsTheDecidedStatus, on the
// tail both callers share, and it does not distinguish a caller that removed before its
// own decision either: the tail removes after the decision on either order. The dsh
// writer's contribution to that half is exactly "no removal before Conclude", which is
// what the count below holds.

import (
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestAbandonRemovesNothing is #347's row: a failure before publication leaves the
// scratch to the guard's one removal, so the run carries one cleanup-failure line and it
// names the owner scratch.
func TestAbandonRemovesNothing(t *testing.T) {
	runCase(t, func(t *testing.T) {
		fixture := fx.New(t, "abandon-removes-nothing")
		fixture.ReadOnlyScratch(t)
		duplicateDshLabel(t, fixture)
		fixture.Snapshot(t)
		out := fixture.Run(fixture.Call())
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		// The premise the row stands on: the run really failed at the step after the
		// gate, so `abandon` is on its path and the locked directory is in the scratch.
		requireContains(t, out.Output(), "expected exactly one dsh label")
		fixture.Unchanged(t)
		fixture.RequireNoCopies(t)
		if lines := cleanupFailureLines(out.Output()); len(lines) != 1 {
			t.Fatalf("the run printed %d scratch cleanup-failure lines, want the guard tail's one: "+
				"a second is a removal this writer did itself before Conclude\n%s", len(lines), out.Output())
		}
		report := fixture.Report(t, out)
		if report.CleanupCount() != 1 {
			t.Fatalf("the one cleanup line does not name the owner scratch, so the tail is not the remover\n%s",
				out.Output())
		}
		leftover := fixture.CleanupLeftover(t, report)
		leftover.RequireDirectory(t)
		leftover.RequireDirectlyInCase(t, fixture)
		leftover.RequireScratchName(t)
		// Restore the mode the fixture took away and remove what it left, so the suite
		// stays re-runnable (also under -count=2).
		leftover.Remove(t)
		leftover.RequireGone(t)
		fixture.RequireClean()
	})
}
