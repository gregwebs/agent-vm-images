package dshupgrade

import (
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
)

// refusal is one Python tuple: the case directory, its argv, the status it must
// exit with, the fixture mode behind it, the product's own diagnostic line, any
// further line it must print, any line it must not print, and whether the refusal
// must have happened before any manager, npm or Docker child.
//
// Every message is the frozen baseline's own text, not a paraphrase: the plan's
// P267 column was re-read from the baseline, and where the baseline differed from
// the plan the baseline won (it did, for `unpublished`, which prints both the
// selection error and the query error).
type refusal struct {
	name    string
	args    []string
	status  int
	mode    string
	message string
	also    []string
	absent  []string
	noStart bool
}

// refusals is the Python suite's table, one row per tuple, in its order.
//
// `noStart` is the first five rows: each refuses its arguments before a child, so
// "no manager, npm or Docker child" is a claim about a run that had every
// opportunity to start one -- which is why the premise below asserts that the
// policy's own `avm-pin` event is there.
var refusals = []refusal{
	// The base pin is an assertion about the reviewed manager, not another
	// selection.
	{name: "pnpm12", args: []string{"--pnpm", "12.0.0"}, status: 1,
		message: "error: --pnpm must equal the reviewed base pin", noStart: true},
	{name: "pnpm-tag", args: []string{"--pnpm", "latest"}, status: 1,
		message: "error: --pnpm must equal the reviewed base pin", noStart: true},
	// The documented interface, refused by its own usage line: two --pnpm, an
	// option without its file, and an option the interface does not have.
	{name: "duplicate", args: []string{"--pnpm", "11.11.0", "--pnpm", "11.11.0"}, status: 2,
		message: "usage: upgrade-dsh.sh [VERSION]", noStart: true},
	{name: "missing", args: []string{"--cordis-overrides"}, status: 2,
		message: "usage: upgrade-dsh.sh [VERSION]", noStart: true},
	{name: "unknown", args: []string{"--bad"}, status: 2,
		message: "usage: upgrade-dsh.sh [VERSION]", noStart: true},
	// A version the registry does not publish is named, and so is the query that
	// could not answer it.
	{name: "unpublished", args: []string{"9.9.9"}, status: 1,
		message: "error: @deepseek-ai/dsh@9.9.9 is not a published version",
		also:    []string{"error: could not query the registry for @deepseek-ai/dsh"}},
	// The registry itself failing is *not* "unpublished": the two are different
	// failures and the row says so.
	{name: "query-failure", status: 1, mode: "metadata-failure",
		message: "error: npm could not query @deepseek-ai/dsh (registry unreachable?)",
		also:    []string{"error: could not query the registry for @deepseek-ai/dsh"},
		absent:  []string{"not a published"}},
	// A manager whose version disagrees is refused by the writer's own check.
	// The wording reads oddly for a version mismatch; it is frozen as printed and
	// a follow-up issue is filed rather than changing the product here.
	{name: "manager12", status: 1, mode: "manager12",
		message: "error: manager is not authenticated pnpm 11.11.0"},
	// The derivation refuses to choose, and the refusal names the family, the
	// requirements and the flagged route.
	{name: "peer-conflict", status: 1, mode: "conflict",
		message: "no family selection satisfies the declared requirements: @deepseek-ai/cordis",
		also:    []string{"declarations@1.0.0 wants 4.0.3"}},
	{name: "ambiguous", status: 1, mode: "ambiguous",
		message: "dsh Cordis derivation: ambiguous family selection: @deepseek-ai/cordis-plugin-timer",
		also:    []string{"candidates: 1.1.5, 1.1.6", "pass --cordis-overrides after review"}},
	// The staged graph's structural rules, each named by the owner that enforces
	// it: pnpm-lock's three, and prepare-lock's map-changed rule.
	{name: "integrity", status: 1, mode: "integrity",
		message: "pnpm lock: missing key: integrity",
		also:    []string{"prepare-lock.sh: staged graph failed structural validation"}},
	{name: "sandbox", status: 1, mode: "sandbox",
		message: "pnpm lock: dsh sandbox must be reachable"},
	{name: "effective-peer", status: 1, mode: "effective-peer",
		message: "pnpm lock: dangling snapshot edge: @deepseek-ai/cordis@4.0.3"},
	{name: "map-change", status: 1, mode: "changed-map",
		message: "dsh upgrade: Cordis map changed; use --propose-cordis-overrides FILE then --cordis-overrides FILE"},
}

// TestRefusals is one row per Python tuple, each its own case and its own case
// directory.
//
// Every row runs at the real focused gate, as the Python rows did: the refusals
// happen before it, so the gate costs nothing here, and a refusal that moved below
// the gate would start one. Every row additionally asserts the product's own line
// (P267): a do-nothing writer that exits 1 must not satisfy a refusal row.
func TestRefusals(t *testing.T) {
	for _, row := range refusals {
		row := row
		run(t, row.name, func(t *testing.T) {
			fixture := newCase(t, row.name)
			out := fixture.run(invocation{args: row.args, mode: row.mode})

			if out.status != row.status {
				t.Fatalf("status %d, want %d\n%s", out.status, row.status, out.output)
			}
			// The premise for every negative in this table: the policy ran at all.
			// Without it a fixture that started nothing would satisfy "the refused
			// run started children: []".
			if !hasKind(out.events, eventlog.KindAVMPin) {
				t.Fatalf("the run recorded no avm-pin event, so its refusals are not measured\n%s", out.output)
			}
			requireContains(t, out.output, row.message)
			for _, line := range row.also {
				requireContains(t, out.output, line)
			}
			for _, line := range row.absent {
				requireAbsentText(t, out.output, line)
			}
			if row.noStart {
				for _, kind := range []eventlog.Kind{eventlog.KindNPM, eventlog.KindPNPM, eventlog.KindDocker} {
					if hasKind(out.events, kind) {
						t.Fatalf("the refused run started fixture-mediated children: %v\n%s", childKinds(children(out)), out.output)
					}
				}
			}
			fixture.unchanged()
			fixture.requireClean()
		})
	}
}
