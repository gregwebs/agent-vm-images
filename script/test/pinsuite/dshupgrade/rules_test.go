package dshupgrade

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
)

// TestRules is the nine rules that had no row before #263, each with its mutation
// in mind.
//
// Every row leaves the five sources untouched and records the same event log, so a
// rule that moves below a child is visible here rather than only in a review. Each
// negative names its premise in place: "no fixture-mediated child started" is only a measurement
// over a run whose policy event is present, and "the gate did not run" is only one
// over a run that reached the resolutions.
func TestRules(t *testing.T) {
	// 1. Runtime injection: a Node preload would make every later check
	// untrustworthy, so it is refused before any fixture-mediated child.
	run(t, "runtime-injection", func(t *testing.T) {
		fixture := fx.New(t, "runtime-injection")
		fixture.Env("NODE_OPTIONS", "--require=/tmp/evil.js")
		out := fixture.Run(fixture.Call())
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "runtime injection is unsupported")
		// Premise: the policy ran, so the empty fixture-mediated child list is a measurement.
		fixture.RequireEntryPointRecorded(t, out)
		fixture.RequireNoChildren(t, out)
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	// 2. The CI refusal, and its scope: a real manager is refused in CI, the
	// fixture manager (which the same code path uses) is not.
	run(t, "ci-refusal", func(t *testing.T) {
		fixture := fx.New(t, "ci-refusal")
		fixture.Env("GITHUB_ACTIONS", "true")
		fixture.UnsetEnv("AGENT_VM_FIXTURE_PNPM", "AGENT_VM_FIXTURE_ROOT")
		out := fixture.Run(fixture.Call())
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "developer upgrade cannot run in GitHub Actions")
		fixture.RequireEntryPointRecorded(t, out)
		fixture.RequireNoChildren(t, out)
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	run(t, "ci-refusal-scoped", func(t *testing.T) {
		fixture := fx.New(t, "ci-refusal-scoped")
		fixture.FastGate()
		fixture.Env("GITHUB_ACTIONS", "true")
		out := fixture.Run(fixture.Call())
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		// The scoped claim is that the same code path *does* run with the fixture
		// manager, so the run must have published -- a stub exiting 0 passed the
		// Python row.
		requireContains(t, out.Output(), "==> pinned @deepseek-ai/dsh@"+fx.DSH)
		fixture.RequireClean()
	})

	// 3. The unsupported base: the pin must be the one reviewed manager.
	//
	// The base pin and the manifest both say 12.0.0, so no other refusal shadows the
	// base rule. Deleting the rule is still not accepted: the run then fails in
	// pnpm-lock on the committed bytes, so the row reddens on the message rather than
	// on a status.
	run(t, "unsupported-base", func(t *testing.T) {
		fixture := fx.New(t, "unsupported-base")
		fixture.FastGate()
		fixture.SetPin(t, "12.0.0")
		fixture.EditDerivation(t, func(manifest *orderedjson.Object) {
			manifest.Set("packageManager", orderedjson.Value("pnpm@12.0.0"))
		})
		fixture.Snapshot(t)
		out := fixture.Run(fixture.Call())
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "unsupported base manager")
		fixture.RequireEntryPointRecorded(t, out)
		fixture.RequireNoChildren(t, out)
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	// 4. The documented interface accepts empty-or-base, and the entry point this
	// replaces treated `--pnpm ''` as "not given". Parity, witnessed rather than
	// tightened.
	run(t, "pnpm-empty", func(t *testing.T) {
		fixture := fx.New(t, "pnpm-empty")
		fixture.FastGate()
		out := fixture.Run(fixture.Call().Args("--pnpm", ""))
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		selection := manifestSelection(t, fixture)
		if selection != fx.DSH {
			t.Fatalf("package.json selects %q, want %q", selection, fx.DSH)
		}
		requireContains(t, out.Output(), "==> pinned @deepseek-ai/dsh@"+fx.DSH)
		fixture.RequireClean()
	})

	// 5. packageManager is an assertion, not another selection.
	//
	// Unchanged map (refresh path): `pnpm-lock check` refuses first, and
	// dsh-prepare-lock is a second authority behind it. Changed map (reviewed
	// overrides): prepare-lock is not on that path, so the reader is the only
	// authority -- both legs are here because deleting the rule reddens them
	// differently.
	run(t, "package-manager-mismatch", func(t *testing.T) {
		fixture := fx.New(t, "package-manager-mismatch")
		fixture.FastGate()
		fixture.EditDerivation(t, func(manifest *orderedjson.Object) {
			manifest.Set("packageManager", orderedjson.Value("pnpm@12.0.0"))
		})
		fixture.Snapshot(t)
		message := `manifest.packageManager: expected "pnpm@11.11.0"`

		out := fixture.Run(fixture.Call())
		if out.Status() != 1 {
			t.Fatalf("unchanged-map leg: status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), message)
		fixture.Unchanged(t)
		fixture.RequireNoCopies(t)

		fixture.ReviewedMap(t, "reviewed.json", "1.1.5")
		out = fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("changed-map"))
		if out.Status() != 1 {
			t.Fatalf("changed-map leg: status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), message)
		fixture.Unchanged(t)
		fixture.RequireNoCopies(t)
		fixture.RequireClean()
	})

	// 6. A lock-generation tree must not reach the gate. The reviewed-map branch is
	// the one where prepare-lock.sh's own check does not shadow this rule.
	run(t, "lock-installed-tree", func(t *testing.T) {
		fixture := fx.New(t, "lock-installed-tree")
		fixture.ReviewedMap(t, "reviewed.json", "1.1.5")
		out := fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("node-modules"))
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "lock generation installed a tree")
		// The premise for "the gate did not run": this run reached the resolutions,
		// so the gate it must precede is one that could have run.
		fixture.RequireKindRole(t, out, eventlog.KindPNPM, eventlog.RoleResolve)
		// The real focused harness is the gate this refusal must precede: neither its
		// output nor a docker event exists.
		requireAbsentText(t, out.Output(), "standard-node-consumers")
		fixture.RequireNoDockerChild(t, out)
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	// 7. A relative Cordis path is resolved once, against the caller's directory.
	// From the repository root the spelling names the tracked file and collides; from
	// another directory the same spelling names a different file and is the caller's.
	run(t, "relative-cordis", func(t *testing.T) {
		fixture := fx.New(t, "relative-cordis")
		fixture.FastGate()
		out := fixture.Run(fixture.Call().Args("--propose-cordis-overrides", "reviewed.json").
			Mode("changed-map").In(fx.Name(".")))
		if out.Status() != 0 {
			t.Fatalf("leg 1: status %d, want 0\n%s", out.Status(), out.Output())
		}
		proposal := decodeObject(t, fixture.Read(t, "reviewed.json"), "the proposal")
		if got := timerValue(t, proposal); got != "1.1.5" {
			t.Fatalf("leg 1: the proposal names %q, want 1.1.5", got)
		}
		fixture.Mkdir(t, "elsewhere/images/tools/dsh")
		fixture.Write(t, "elsewhere/reviewed.json", fixture.Read(t, "reviewed.json"))
		// The same relative spelling from another working directory is another file:
		// the tracked-collision check must see the caller's file, not the repository's.
		out = fixture.Run(fixture.Call().Args("--propose-cordis-overrides", "images/tools/dsh/package.json").
			Mode("changed-map").In(fx.Name("elsewhere")))
		if out.Status() != 0 {
			t.Fatalf("leg 2: status %d, want 0\n%s", out.Status(), out.Output())
		}
		written := decodeObject(t, fixture.Read(t, "elsewhere/images/tools/dsh/package.json"), "the written file")
		if timerValue(t, written) != "1.1.5" {
			t.Fatalf("leg 2: the written file names %q, want 1.1.5", timerValue(t, written))
		}
		// From the repository root the same spelling *is* the tracked file.
		out = fixture.Run(fixture.Call().Args("--propose-cordis-overrides", "images/tools/dsh/package.json").
			Mode("changed-map").In(fx.Name(".")))
		if out.Status() != 1 {
			t.Fatalf("leg 3: status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "proposal collides with tracked source")
		// And the reviewed map, given relatively from another directory, decides the
		// graph.
		out = fixture.Run(fixture.Call().Args("--cordis-overrides", "reviewed.json").
			Mode("changed-map").In(fx.Name("elsewhere")))
		if out.Status() != 0 {
			t.Fatalf("leg 4: status %d, want 0\n%s", out.Status(), out.Output())
		}
		if selection := manifestSelection(t, fixture); selection != fx.DSH {
			t.Fatalf("leg 4 selects %q, want %q", selection, fx.DSH)
		}
		fixture.RequireClean()
	})

	// 8. A duplicated label is refused through the entry point, on the original
	// Dockerfile, with every source unchanged.
	run(t, "duplicate-label", func(t *testing.T) {
		fixture := fx.New(t, "duplicate-label")
		fixture.FastGate()
		body := string(fixture.Read(t, fx.Dockerfile))
		var labelled []string
		for _, line := range strings.Split(body, "\n") {
			if strings.Contains(line, "org.agent-vm.version.dsh=") {
				labelled = append(labelled, line)
			}
		}
		// The premise of the row: the case's own Dockerfile carries exactly one dsh
		// label, so "exactly one" is a rule the duplicate can break. The Python suite
		// took `next(...)` and would have passed over any number.
		if len(labelled) != 1 {
			t.Fatalf("the fixture Dockerfile carries %d dsh labels, want exactly one", len(labelled))
		}
		lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
		for index, line := range lines {
			if line == labelled[0] {
				lines = append(lines[:index], append([]string{line}, lines[index:]...)...)
				break
			}
		}
		fixture.Write(t, fx.Dockerfile, []byte(strings.Join(lines, "\n")+"\n"))
		fixture.Snapshot(t)
		out := fixture.Run(fixture.Call())
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "expected exactly one dsh label")
		fixture.Unchanged(t)
		fixture.RequireNoCopies(t)
		fixture.RequireClean()
	})
}

// manifestSelection is the published manifest's dsh dependency.
func manifestSelection(t *testing.T, fixture *fx.Case) string {
	t.Helper()
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(fixture.Read(t, fx.Manifest), &manifest); err != nil {
		t.Fatalf("the published package.json is not JSON: %v", err)
	}
	return manifest.Dependencies["@deepseek-ai/dsh"]
}
