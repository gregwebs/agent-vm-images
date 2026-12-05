package dshupgrade

import (
	"strings"
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestGateOrdering is the two gate-failure rows: the focused consumer harness runs
// before the publication, so its failure is the run's status and nothing is
// published.
//
// The two rows are also the only place the gate's own failure line is frozen: the
// real harness prints the failing argv and the status it exited with, and the two
// fixtures fail in different children (a `docker exec` probe and the layout
// oracle), which is why the statuses are 19 and 1 and not one number.
func TestGateOrdering(t *testing.T) {
	rows := []struct {
		name     string
		gate     string
		status   int
		headline string
		tail     string
	}{
		{"runtime-failure", "web", 19, "standard-node-consumers: ('docker', 'exec'", "): status 19: scripted failure: web"},
		{"oracle-failure", "layout", 1, "standard-node-consumers: ('python3',", "'--expect-version', '0.1.5-rc.2'): status 1: "},
	}
	for _, row := range rows {
		row := row
		run(t, row.name, func(t *testing.T) {
			fixture := fx.New(t, row.name)
			out := fixture.Run(fixture.Call().Gate(row.gate))
			// The exact status, not "not zero": a run that stopped for another reason
			// (a fixture defect, a refusal) would otherwise satisfy this row.
			if out.Status() != row.status {
				t.Fatalf("status %d, want %d\n%s", out.Status(), row.status, out.Output())
			}
			// The gate's own line, both ends of it: the child it failed in and the
			// status it exited with.
			var failing []string
			for _, line := range strings.Split(out.Output(), "\n") {
				if strings.HasPrefix(line, row.headline) {
					failing = append(failing, line)
				}
			}
			if len(failing) != 1 {
				t.Fatalf("the output carries %d gate failure lines beginning %q, want exactly one\n%s",
					len(failing), row.headline, out.Output())
			}
			requireContains(t, failing[0], row.tail)
			// The publication never started: the capture is created by the
			// transaction, and a refused gate precedes it. Absence is decided by an
			// Lstat that refuses every error but "not there", so an unreadable capture
			// cannot read as "nothing was published".
			fixture.RequireNoPublication(t)
			fixture.Unchanged(t)
			fixture.RequireClean()
		})
	}
}
