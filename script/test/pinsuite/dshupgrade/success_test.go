package dshupgrade

import (
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// successCase is one of the four success rows: its argv, the version the registry
// makes it select, and whether it runs the real focused gate.
type successCase struct {
	name      string
	args      []string
	selection string
	realGate  bool
}

// successCases are the Python suite's four rows. `default` proves the real
// focused gate runs before publication; the other three are argv/selection vectors
// that do not spend the gate's time re-running the same harness.
var successCases = []successCase{
	{name: "default", selection: fx.DSH, realGate: true},
	{name: "exact", args: []string{"0.1.5-rc.1"}, selection: "0.1.5-rc.1"},
	{name: "tag", args: []string{"next"}, selection: "0.1.5-rc.1"},
	{name: "base", args: []string{"--pnpm", fx.Pnpm}, selection: fx.DSH},
}

// TestSuccess is the whole success contract: the selection, the four inputs, the
// Dockerfile's label, the resolver's two queries, the manager's four calls, the
// publication's destinations, and -- for the real gate -- that the harness's
// success line precedes the publication's report on one stream.
//
// The claim about children is the prefix, not the sequence (#292, decision b): every row
// here requires that its first event is the entry point's own invocation, argv-matched, and
// then asserts only the role sequence this row is about. Asserting the whole child sequence
// would redden these rows on a legitimate reordering of two reviewer-visible children for
// no gain; the class worth catching is "something ran before the entry point", which costs
// one assertion per row. RequireFirstEventIsEntryPoint states the claim, its argv rule and
// the limit it is declared with.
func TestSuccess(t *testing.T) {
	for _, row := range successCases {
		row := row
		run(t, row.name, func(t *testing.T) {
			fixture := fx.New(t, row.name)
			if !row.realGate {
				fixture.FastGate()
			}
			out := fixture.Run(fixture.Call().Args(row.args...))
			if out.Status() != 0 {
				t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
			}
			fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
			fixture.RequireSelection(t, row.selection)
			fixture.RequireQueries(t, out, row.selection)
			fixture.RequireManagerCalls(t, out)
			// E14: the publication's destinations are the five targets, in order, and no
			// other project's file is published (E15).
			fixture.RequireDestinations(t)
			if row.realGate {
				fixture.RequireRealGate(t, out)
			}
			fixture.RequireClean()
		})
	}
}
