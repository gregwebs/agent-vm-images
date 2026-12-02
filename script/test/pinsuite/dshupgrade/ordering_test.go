package dshupgrade

import (
	"path/filepath"
	"strings"
	"testing"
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
			fixture := newCase(t, row.name)
			out := fixture.run(invocation{gate: row.gate})
			// The exact status, not "not zero": a run that stopped for another reason
			// (a fixture defect, a refusal) would otherwise satisfy this row.
			if out.status != row.status {
				t.Fatalf("status %d, want %d\n%s", out.status, row.status, out.output)
			}
			// The gate's own line, both ends of it: the child it failed in and the
			// status it exited with.
			var failing []string
			for _, line := range strings.Split(out.output, "\n") {
				if strings.HasPrefix(line, row.headline) {
					failing = append(failing, line)
				}
			}
			if len(failing) != 1 {
				t.Fatalf("the output carries %d gate failure lines beginning %q, want exactly one\n%s",
					len(failing), row.headline, out.output)
			}
			requireContains(t, failing[0], row.tail)
			// The publication never started: the capture is created by the
			// transaction, and a refused gate precedes it.
			requireAbsent(t, filepath.Join(fixture.capture, "copies.log"))
			// requireAbsent, not `if err == nil`: an Lstat that failed for a reason other
			// than "not there" must fail the row rather than read as an absence.
			requireAbsent(t, filepath.Join(fixture.capture, "destinations.json"))
			fixture.unchanged()
			fixture.requireClean()
		})
	}
}
