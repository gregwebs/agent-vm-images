package dshupgrade

import (
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// #351: the writer's own retention line must name a directory the process leaves behind.
//
// `internal/dshwriter`'s run() printed `error: recovery material retained at <work>` when
// `prepare-lock.sh --refresh-lock` returned its retained status (3) and then concluded with
// no `keep`, so the guard's tail removed that very directory: the one line a caller needs to
// recover the run named a path that no longer existed. No row drove the status through this
// writer, which is why no row saw it -- the P rows in windows_test.go are status-3 windows of
// the pinned *shell* upgrade, a different writer.
//
// The row asserts the way back, not only the status: the printed path is a directory after
// the process exits, it holds the four staged inputs byte-identical to the committed ones
// (RequireRetainedInputs is RequireBackups' claim for a retained preparation), it is the only
// `dsh-upgrade.*` directory left at the case root (the tail keeps what the caller named and
// removes everything else it registered), and the five sources are untouched, because the
// retention exists so a human can recover rather than so a run can be half-published.
func TestRetainedRecovery(t *testing.T) {
	run(t, "preparation-retained", func(t *testing.T) {
		fixture := fx.New(t, "retained-recovery")
		fixture.FastGate()
		fixture.PrepareLockStatus(t, 3)
		out := fixture.Run(fixture.Call())
		if out.Status() != 3 {
			t.Fatalf("status %d, want 3\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		// The sentence is the one callers parse, so it is asserted as the writer prints it.
		requireContains(t, out.Output(), "error: recovery material retained at ")
		requireAbsentText(t, out.Output(), "==> pinned ")
		report := fixture.Report(t, out)
		if !report.HasRetention() {
			t.Fatalf("the run printed no retention line, so the path is not measured\n%s", out.Output())
		}
		report.RequireDirectory(t)
		fixture.RequireRetainedInputs(t, report)
		fixture.RequireOnlyRetainedScratch(t, report)
		fixture.Unchanged(t)
		fixture.RequireClean()
	})
}
