package dshupgrade

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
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
		fixture := newCase(t, "runtime-injection")
		fixture.env["NODE_OPTIONS"] = "--require=/tmp/evil.js"
		out := fixture.run(invocation{})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "runtime injection is unsupported")
		// Premise: the policy ran, so the empty fixture-mediated child list is a measurement.
		if !hasKind(out.events, eventlog.KindAVMPin) {
			t.Fatalf("the run recorded no avm-pin event\n%s", out.output)
		}
		if started := children(out); len(started) != 0 {
			t.Fatalf("the refused run started fixture-mediated children: %v\n%s", childKinds(started), out.output)
		}
		fixture.unchanged()
		fixture.requireClean()
	})

	// 2. The CI refusal, and its scope: a real manager is refused in CI, the
	// fixture manager (which the same code path uses) is not.
	run(t, "ci-refusal", func(t *testing.T) {
		fixture := newCase(t, "ci-refusal")
		fixture.env["GITHUB_ACTIONS"] = "true"
		delete(fixture.env, "AGENT_VM_FIXTURE_PNPM")
		delete(fixture.env, "AGENT_VM_FIXTURE_ROOT")
		out := fixture.run(invocation{})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "developer upgrade cannot run in GitHub Actions")
		if !hasKind(out.events, eventlog.KindAVMPin) {
			t.Fatalf("the run recorded no avm-pin event\n%s", out.output)
		}
		if started := children(out); len(started) != 0 {
			t.Fatalf("the refused run started fixture-mediated children: %v\n%s", childKinds(started), out.output)
		}
		fixture.unchanged()
		fixture.requireClean()
	})

	run(t, "ci-refusal-scoped", func(t *testing.T) {
		fixture := newCase(t, "ci-refusal-scoped")
		fixture.fastGate()
		fixture.env["GITHUB_ACTIONS"] = "true"
		out := fixture.run(invocation{})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		// The scoped claim is that the same code path *does* run with the fixture
		// manager, so the run must have published -- a stub exiting 0 passed the
		// Python row.
		requireContains(t, out.output, "==> pinned @deepseek-ai/dsh@"+fixtureDSH)
		fixture.requireClean()
	})

	// 3. The unsupported base: the pin must be the one reviewed manager.
	//
	// The base pin and the manifest both say 12.0.0, so no other refusal shadows the
	// base rule. Deleting the rule is still not accepted: the run then fails in
	// pnpm-lock on the committed bytes, so the row reddens on the message rather than
	// on a status.
	run(t, "unsupported-base", func(t *testing.T) {
		fixture := newCase(t, "unsupported-base")
		fixture.fastGate()
		fixture.setPin("12.0.0")
		fixture.editDerivation(func(manifest *orderedjson.Object) {
			manifest.Set("packageManager", orderedjson.Value("pnpm@12.0.0"))
		})
		fixture.snapshot()
		out := fixture.run(invocation{})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "unsupported base manager")
		if !hasKind(out.events, eventlog.KindAVMPin) {
			t.Fatalf("the run recorded no avm-pin event\n%s", out.output)
		}
		if started := children(out); len(started) != 0 {
			t.Fatalf("the refused run started fixture-mediated children: %v\n%s", childKinds(started), out.output)
		}
		fixture.unchanged()
		fixture.requireClean()
	})

	// 4. The documented interface accepts empty-or-base, and the entry point this
	// replaces treated `--pnpm ''` as "not given". Parity, witnessed rather than
	// tightened.
	run(t, "pnpm-empty", func(t *testing.T) {
		fixture := newCase(t, "pnpm-empty")
		fixture.fastGate()
		out := fixture.run(invocation{args: []string{"--pnpm", ""}})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		var manifest struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if err := json.Unmarshal(harness.ReadFile(t, fixture.targets[0]), &manifest); err != nil {
			t.Fatalf("the published package.json is not JSON: %v", err)
		}
		if got := manifest.Dependencies["@deepseek-ai/dsh"]; got != fixtureDSH {
			t.Fatalf("package.json selects %q, want %q", got, fixtureDSH)
		}
		requireContains(t, out.output, "==> pinned @deepseek-ai/dsh@"+fixtureDSH)
		fixture.requireClean()
	})

	// 5. packageManager is an assertion, not another selection.
	//
	// Unchanged map (refresh path): `pnpm-lock check` refuses first, and
	// dsh-prepare-lock is a second authority behind it. Changed map (reviewed
	// overrides): prepare-lock is not on that path, so the reader is the only
	// authority -- both legs are here because deleting the rule reddens them
	// differently.
	run(t, "package-manager-mismatch", func(t *testing.T) {
		fixture := newCase(t, "package-manager-mismatch")
		fixture.fastGate()
		fixture.editDerivation(func(manifest *orderedjson.Object) {
			manifest.Set("packageManager", orderedjson.Value("pnpm@12.0.0"))
		})
		fixture.snapshot()
		message := `manifest.packageManager: expected "pnpm@11.11.0"`

		out := fixture.run(invocation{})
		if out.status != 1 {
			t.Fatalf("unchanged-map leg: status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, message)
		fixture.unchanged()
		requireAbsent(t, fixture.copiesLog())

		proposal := fixture.reviewedMap("reviewed.json", "1.1.5")
		out = fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "changed-map"})
		if out.status != 1 {
			t.Fatalf("changed-map leg: status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, message)
		fixture.unchanged()
		requireAbsent(t, fixture.copiesLog())
		fixture.requireClean()
	})

	// 6. A lock-generation tree must not reach the gate. The reviewed-map branch is
	// the one where prepare-lock.sh's own check does not shadow this rule.
	run(t, "lock-installed-tree", func(t *testing.T) {
		fixture := newCase(t, "lock-installed-tree")
		proposal := fixture.reviewedMap("reviewed.json", "1.1.5")
		out := fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "node-modules"})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "lock generation installed a tree")
		// The premise for "the gate did not run": this run reached the resolutions,
		// so the gate it must precede is one that could have run.
		if !hasKindRole(out.events, eventlog.KindPNPM, eventlog.RoleResolve) {
			t.Fatalf("the run recorded no manager resolution, so its gate is not measured\n%s", out.output)
		}
		// The real focused harness is the gate this refusal must precede: neither its
		// output nor a docker event exists.
		requireAbsentText(t, out.output, "standard-node-consumers")
		if hasKind(out.events, eventlog.KindDocker) {
			t.Fatalf("the refused run started a docker child: %v", childKinds(children(out)))
		}
		fixture.unchanged()
		fixture.requireClean()
	})

	// 7. A relative Cordis path is resolved once, against the caller's directory.
	// From the repository root the spelling names the tracked file and collides; from
	// another directory the same spelling names a different file and is the caller's.
	run(t, "relative-cordis", func(t *testing.T) {
		fixture := newCase(t, "relative-cordis")
		fixture.fastGate()
		out := fixture.run(invocation{args: []string{"--propose-cordis-overrides", "reviewed.json"},
			mode: "changed-map", cwd: fixture.root})
		if out.status != 0 {
			t.Fatalf("leg 1: status %d, want 0\n%s", out.status, out.output)
		}
		proposal := filepath.Join(fixture.root, "reviewed.json")
		if got := readObject(t, proposal); timerValue(t, got) != "1.1.5" {
			t.Fatalf("leg 1: the proposal names %q, want 1.1.5", timerValue(t, got))
		}
		elsewhere := filepath.Join(fixture.root, "elsewhere")
		if err := os.MkdirAll(filepath.Join(elsewhere, "images/tools/dsh"), 0o755); err != nil {
			t.Fatalf("cannot create the caller's directory: %v", err)
		}
		harness.CopyFile(t, proposal, filepath.Join(elsewhere, "reviewed.json"))
		// The same relative spelling from another working directory is another file:
		// the tracked-collision check must see the caller's file, not the repository's.
		out = fixture.run(invocation{args: []string{"--propose-cordis-overrides", "images/tools/dsh/package.json"},
			mode: "changed-map", cwd: elsewhere})
		if out.status != 0 {
			t.Fatalf("leg 2: status %d, want 0\n%s", out.status, out.output)
		}
		written := readObject(t, filepath.Join(elsewhere, "images/tools/dsh/package.json"))
		if timerValue(t, written) != "1.1.5" {
			t.Fatalf("leg 2: the written file names %q, want 1.1.5", timerValue(t, written))
		}
		// From the repository root the same spelling *is* the tracked file.
		out = fixture.run(invocation{args: []string{"--propose-cordis-overrides", "images/tools/dsh/package.json"},
			mode: "changed-map", cwd: fixture.root})
		if out.status != 1 {
			t.Fatalf("leg 3: status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "proposal collides with tracked source")
		// And the reviewed map, given relatively from another directory, decides the
		// graph.
		out = fixture.run(invocation{args: []string{"--cordis-overrides", "reviewed.json"},
			mode: "changed-map", cwd: elsewhere})
		if out.status != 0 {
			t.Fatalf("leg 4: status %d, want 0\n%s", out.status, out.output)
		}
		var manifest struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if err := json.Unmarshal(harness.ReadFile(t, fixture.targets[0]), &manifest); err != nil {
			t.Fatalf("the published package.json is not JSON: %v", err)
		}
		if got := manifest.Dependencies["@deepseek-ai/dsh"]; got != fixtureDSH {
			t.Fatalf("leg 4 selects %q, want %q", got, fixtureDSH)
		}
		fixture.requireClean()
	})

	// 8. A duplicated label is refused through the entry point, on the original
	// Dockerfile, with every source unchanged.
	run(t, "duplicate-label", func(t *testing.T) {
		fixture := newCase(t, "duplicate-label")
		fixture.fastGate()
		dockerfile := fixture.targets[4]
		body := string(harness.ReadFile(t, dockerfile))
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
		harness.WriteFile(t, dockerfile, []byte(strings.Join(lines, "\n")+"\n"))
		fixture.snapshot()
		out := fixture.run(invocation{})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "expected exactly one dsh label")
		fixture.unchanged()
		requireAbsent(t, fixture.copiesLog())
		fixture.requireClean()
	})
}

// hasKindRole reports whether a run recorded a child of one kind under one role.
func hasKindRole(events []eventlog.Event, kind eventlog.Kind, role eventlog.Role) bool {
	for _, event := range events {
		if event.Kind == kind && event.Role == role {
			return true
		}
	}
	return false
}

// timerValue is the timer override a proposal or a workspace names.
func timerValue(t *testing.T, object *orderedjson.Object) string {
	t.Helper()
	value, found := object.Get(timerSelector)
	if !found {
		t.Fatalf("the map carries no %s", timerSelector)
	}
	text, isString := value.(string)
	if !isString {
		t.Fatalf("%s is %s, not a version", timerSelector, orderedjson.Kind(value))
	}
	return text
}
