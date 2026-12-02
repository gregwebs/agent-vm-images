package dshupgrade

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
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
	{name: "default", selection: fixtureDSH, realGate: true},
	{name: "exact", args: []string{"0.1.5-rc.1"}, selection: "0.1.5-rc.1"},
	{name: "tag", args: []string{"next"}, selection: "0.1.5-rc.1"},
	{name: "base", args: []string{"--pnpm", fixturePnpm}, selection: fixtureDSH},
}

// TestSuccess is the whole success contract: the selection, the four inputs, the
// Dockerfile's label, the resolver's two queries, the manager's four calls, the
// publication's destinations, and -- for the real gate -- that the harness's
// success line precedes the publication's report on one stream.
func TestSuccess(t *testing.T) {
	for _, row := range successCases {
		row := row
		run(t, row.name, func(t *testing.T) {
			fixture := newCase(t, row.name)
			if !row.realGate {
				fixture.fastGate()
			}
			out := fixture.run(invocation{args: row.args})
			if out.status != 0 {
				t.Fatalf("status %d, want 0\n%s", out.status, out.output)
			}
			fixture.assertSelection(t, row.selection)
			fixture.assertQueries(t, out, row.selection)
			fixture.assertManagerCalls(t, out)
			// E14: the publication's destinations are the five targets, in order,
			// and no other project's file is published (E15).
			destinations := fixture.destinations()
			if strings.Join(destinations, "\n") != strings.Join(fixture.targets, "\n") {
				t.Fatalf("destinations %v, want %v", destinations, fixture.targets)
			}
			for _, source := range []string{"images/tools/pi/package.json", "images/tools/pi/bridge/package.json",
				"images/tools/pi/antigravity/package.json"} {
				for _, destination := range destinations {
					if destination == fixture.root+"/"+source {
						t.Fatalf("the publication wrote another project's file: %s", destination)
					}
				}
			}
			if row.realGate {
				fixture.assertRealGate(t, out)
			}
			fixture.requireClean()
		})
	}
}

// assertSelection is E2-E6: the pinned dependency, the label, the absence of the
// old pnpm label, the helper's own bytes for the Dockerfile, and the untouched
// pnpm pin.
func (f *caseFixture) assertSelection(t *testing.T, selection string) {
	t.Helper()
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(harness.ReadFile(t, f.targets[0]), &manifest); err != nil {
		t.Fatalf("the published package.json is not JSON: %v", err)
	}
	if got := manifest.Dependencies["@deepseek-ai/dsh"]; got != selection {
		t.Fatalf("package.json selects %q, want %q", got, selection)
	}
	dockerfile := string(harness.ReadFile(t, f.targets[4]))
	requireContains(t, dockerfile, "${AGENT_VERSION_DSH:-"+selection+"}")
	if strings.Contains(dockerfile, "org.agent-vm.version.pnpm=") {
		t.Fatalf("the Dockerfile still carries the retired pnpm label")
	}
	// The subject is the helper the run uses: the suite runs dockerfile-label.sh on
	// the original bytes, so a hand-written regex here cannot agree with a broken
	// helper.
	if got := harness.ReadFile(t, f.targets[4]); string(got) != string(f.dockerfileWithLabel(selection)) {
		t.Fatalf("the Dockerfile is not the helper's own bytes for %s:\n%s", selection, diffBody(f.dockerfileWithLabel(selection), got))
	}
	repository := harness.Repository(t)
	published := harness.ReadFile(t, f.targets[0])
	_ = published
	if got := harness.ReadFile(t, f.root+"/images/pnpm/pin.json"); string(got) !=
		string(harness.ReadFile(t, repository+"/images/pnpm/pin.json")) {
		t.Fatalf("images/pnpm/pin.json changed")
	}
}

// assertQueries is E8 and E9: exactly one dist-tags query and exactly one metadata
// query, each compared as a whole argv.
//
// The Python rows used `next(q for q in queries if 'dist-tags' in q)`, which folds
// the collection to its first element: a second query, or a query for another
// package, was invisible. Here the role is what the fixture recorded and the count
// is exact.
func (f *caseFixture) assertQueries(t *testing.T, out outcome, selection string) {
	t.Helper()
	resolver := requireExactlyOneQuery(t, out, eventlog.RoleDistTags)
	want := []string{"view", "@deepseek-ai/dsh", "dist-tags", "versions", "--json"}
	if strings.Join(resolver, " ") != strings.Join(want, " ") {
		t.Fatalf("npm dist-tags queries %v, want %v", resolver, want)
	}
	metadata := requireExactlyOneQuery(t, out, eventlog.RoleMetadata)
	want = []string{"view", "@deepseek-ai/dsh@" + selection, "version", "dist", "peerDependencies", "--json"}
	if strings.Join(metadata, " ") != strings.Join(want, " ") {
		t.Fatalf("npm metadata queries %v, want %v", metadata, want)
	}
}

// assertManagerCalls is E7 and E13: four manager calls -- two version checks, the
// tentative resolution, and the final preparation -- in that role order, each
// having passed the fake's own policy checks (a missing flag is a violation the
// funnel refuses), and no Docker container or volume left behind.
func (f *caseFixture) assertManagerCalls(t *testing.T, out outcome) {
	t.Helper()
	roles := managerRoles(out)
	want := []eventlog.Role{eventlog.RoleVersion, eventlog.RoleResolve, eventlog.RoleVersion, eventlog.RoleResolve}
	if len(roles) != len(want) {
		t.Fatalf("the manager was called %d times (%v), want %d", len(roles), roles, len(want))
	}
	for index := range want {
		if roles[index] != want[index] {
			t.Fatalf("the manager role sequence %v, want %v", roles, want)
		}
	}
}

// assertRealGate is the real focused gate's own claims: its success line precedes
// the publication's report on the one combined stream (E10), the capture exists
// (E11), and the client really uploaded the four final inputs (E12).
func (f *caseFixture) assertRealGate(t *testing.T, out outcome) {
	t.Helper()
	gate := "standard-node-consumers: dsh PASS"
	requireContains(t, out.output, gate)
	at := strings.Index(out.output, gate)
	published := strings.Index(out.output, "==> pinned @deepseek-ai/dsh@")
	if published < 0 {
		t.Fatalf("the output carries no pinned line\n%s", out.output)
	}
	if at > published {
		t.Fatalf("the gate's success line follows the publication's report\n%s", out.output)
	}
	// E11: the capture exists and is a non-empty record, read through the accessor
	// that refuses a missing or empty one.
	steps := f.copySteps()
	if len(steps) == 0 {
		t.Fatalf("the capture holds no copy steps")
	}
	// E12: exactly four uploads, every source under /final/, none tentative.
	state := f.dockerState()
	uploaded, _ := state["uploads"].(map[string]any)
	if len(uploaded) != 4 {
		t.Fatalf("the gate uploaded %d files, want exactly four: %v", len(uploaded), state)
	}
	for _, source := range uploaded {
		text, isString := source.(string)
		if !isString {
			t.Fatalf("an upload source is %T, not a path", source)
		}
		if !strings.Contains(text, "/final/") || strings.Contains(text, "/tentative/") {
			t.Fatalf("the gate uploaded a source that is not a final input: %s", text)
		}
	}
}
