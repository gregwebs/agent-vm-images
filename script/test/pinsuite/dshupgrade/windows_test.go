package dshupgrade

import (
	"strings"
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestPublicationWindows is the six publication windows, named P1-P6.
//
// Each row pauses the publication at a window the fixture names and reads what the
// owner retained. The two assertions the Python suite hand-waved are here with
// premises: P2's copy log (the backup phase was *entered* and nothing was written
// or restored) and P6's leftover (a read-only directory the owner could not empty,
// named once, with the path taken from the message).
//
// Each row also reads the prefix claim (#292, decision b) -- its first event is the entry
// point's own invocation, argv-matched -- and nothing more about the child sequence: these
// rows are about a window of the publication, and RequireFirstEventIsEntryPoint states why
// the prefix is the claim a row like this carries, and what it is declared not to see.
func TestPublicationWindows(t *testing.T) {
	// P1: a signal after copies 0 and 1 and mid-copy 2 restores every destination
	// and keeps the complete backup set -- no half-published sources, no deleted
	// recovery.
	run(t, "P1-mid-copy-signal", func(t *testing.T) {
		fixture := fx.New(t, "publish-signal")
		fixture.FastGate()
		out := fixture.RunUntilPaused(fixture.Call().Args("next").Seams("pause-at=publish:2"))
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		fixture.Unchanged(t)
		requireContains(t, out.Output(), "publication interrupted; sources restored")
		requireAbsentText(t, out.Output(), "==> pinned ")
		report := fixture.Report(t, out)
		if !report.HasRetention() || !report.HasOwner() {
			t.Fatalf("the interrupted publication retained no recovery material\n%s", out.Output())
		}
		report.RequireDirectory(t)
		report.RequireOwnerDirectory(t)
		fixture.RequireBackups(t, report)
		report.RequireFile(t, "backup/.complete")
		report.RequireOwnerFile(t, "final/pnpm-workspace.yaml")
		fixture.RequireClean()
	})

	// P2: a signal while the backups are being taken lands before `.complete`, when
	// no destination has been written. The seam pauses after the first numbered
	// backup, so the row can say what the run had done: at least one backup, and no
	// publish or restore step at all.
	run(t, "P2-backup-phase-signal", func(t *testing.T) {
		fixture := fx.New(t, "backup-signal")
		fixture.FastGate()
		out := fixture.RunUntilPaused(fixture.Call().Args("next").Seams("pause-at=backup:0"))
		if out.Status() != 143 {
			t.Fatalf("status %d, want 143\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		requireContains(t, out.Output(), "interrupted before publication; sources unchanged")
		fixture.Unchanged(t)
		requireAbsentText(t, out.Output(), "==> pinned ")
		// R1 (ruled on #213): a backup-phase signal exits 128+N with the sources
		// unchanged and retains nothing. The shell engine reported 3 here and kept the
		// partial backup set; that branch was its bug, not its contract.
		report := fixture.Report(t, out)
		if report.HasRetention() || report.HasOwner() {
			t.Fatalf("a backup-phase signal retained material:\n%s", out.Output())
		}
		// The copy log is the premise *and* the new claim: it exists because the backup
		// phase was entered, and it holds no publish or restore step because nothing
		// was written or rolled back. The Python row asserted only that the sources
		// were unchanged, which is true of both a correct run and one that restored
		// after a backup.
		steps := fixture.CopySteps()
		backups := 0
		for _, step := range steps {
			switch {
			case strings.HasPrefix(step, "backup "):
				backups++
			case strings.HasPrefix(step, "publish "), strings.HasPrefix(step, "restore "):
				t.Fatalf("copies.log carries a restore line after a backup-phase signal: %v", steps)
			default:
				t.Fatalf("copies.log carries the unknown step %q", step)
			}
		}
		if backups == 0 {
			t.Fatalf("the copy log records no backup step, so the seam stopped before the backup phase: %v", steps)
		}
		// The scratch here is the transaction's `owner` directory, not the guard's
		// `options.Scratch`: skipping `(*Transaction).removeScratch`'s owner branch
		// reddens this row and no signal row.
		fixture.RequireScratchGone(t, out)
		fixture.RequireClean()
	})

	// P3: a signal in the status-3 window -- every copy attempted, recovery decision
	// pending -- keeps the complete backups at status 3, and the one restore that was
	// made to fail really is the only destination still carrying published bytes.
	run(t, "P3-restore-refused-signal", func(t *testing.T) {
		fixture := fx.New(t, "publish-window-3")
		fixture.FastGate()
		out := fixture.RunUntilPaused(fixture.Call().Args("next").Seams("pause-at=returned,fail-write=2,fail-restore=1"))
		if out.Status() != 3 {
			t.Fatalf("status %d, want 3\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		requireContains(t, out.Output(), "interrupted and restore incomplete")
		requireAbsentText(t, out.Output(), "==> pinned ")
		report := fixture.Report(t, out)
		report.RequireDirectory(t)
		report.RequireOwnerFile(t, "final/pnpm-workspace.yaml")
		fixture.RequireBackups(t, report)
		// The sources really were restored: only the destination whose restore was
		// injected to fail keeps the published bytes.
		for _, index := range []int{0, 2, 3, 4} {
			fixture.RequireTargetUnchanged(t, index)
		}
		fixture.RequireTargetChanged(t, 1)
		fixture.RequireClean()
	})

	// P4: a signal in the status-0 window leaves the completed publication in place
	// but still refuses to claim it: status 3 plus the retained recovery.
	run(t, "P4-copied-undecided-signal", func(t *testing.T) {
		fixture := fx.New(t, "publish-window-0")
		fixture.FastGate()
		out := fixture.RunUntilPaused(fixture.Call().Args("next").Seams("pause-at=returned"))
		if out.Status() != 3 {
			t.Fatalf("status %d, want 3\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		requireContains(t, out.Output(), "publication result undecided when the signal arrived")
		requireAbsentText(t, out.Output(), "==> pinned ")
		report := fixture.Report(t, out)
		report.RequireDirectory(t)
		report.RequireOwnerDirectory(t)
		// rc.1 is what this window was publishing: the row is about the window, not
		// about the selection, so the untouched bytes prove the publication had
		// completed before the signal.
		fixture.RequireSelection(t, "0.1.5-rc.1")
		fixture.RequireDockerfileCarries(t, "${AGENT_VERSION_DSH:-0.1.5-rc.1}")
		fixture.RequireClean()
	})

	// P5: a signal after the decision but before the exit must not report the signal
	// status nor delete $work: the outcome is undecided for the caller, so the script
	// exits 3 with the recovery material retained.
	run(t, "P5-decided-unreported-signal", func(t *testing.T) {
		fixture := fx.New(t, "decided-signal")
		fixture.FastGate()
		out := fixture.RunUntilPaused(fixture.Call().Args("next").Seams("pause-at=decided"))
		if out.Status() != 3 {
			t.Fatalf("status %d, want 3\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		requireContains(t, out.Output(), "publication result undecided when the signal arrived")
		requireAbsentText(t, out.Output(), "==> pinned ")
		report := fixture.Report(t, out)
		report.RequireDirectory(t)
		report.RequireOwnerFile(t, "final/pnpm-workspace.yaml")
		fixture.RequireBackups(t, report)
		fixture.RequireSelection(t, "0.1.5-rc.1")
		fixture.RequireClean()
	})

	// P6: #138's observed cause -- a read-only directory holding a file inside the
	// invocation scratch, which the writer cannot empty. The decided success is kept,
	// the leftover is named exactly once, and it is not recovery material.
	run(t, "P6-scratch-removal-failure", func(t *testing.T) {
		fixture := fx.New(t, "cleanup-failure")
		fixture.ReadOnlyScratch(t)
		out := fixture.Run(fixture.Call())
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		report := fixture.Report(t, out)
		if report.CleanupCount() != 1 {
			t.Fatalf("the output carries %d cleanup-failure lines, want exactly one\n%s", report.CleanupCount(), out.Output())
		}
		leftover := fixture.CleanupLeftover(t, report)
		leftover.RequireDirectory(t)
		leftover.RequireDirectlyInCase(t, fixture)
		leftover.RequireScratchName(t)
		requireContains(t, out.Output(), "==> pinned @deepseek-ai/dsh@"+fx.DSH)
		requireAbsentText(t, out.Output(), "recovery material retained")
		fixture.RequireSelection(t, fx.DSH)
		// Restore the permissions the row removed, then remove what it left behind:
		// the scratch is real, so the suite stays re-runnable (also under -count=2).
		leftover.Remove(t)
		leftover.RequireGone(t)
		fixture.RequireClean()
	})
}
