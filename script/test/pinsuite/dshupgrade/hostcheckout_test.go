package dshupgrade

import (
	"path/filepath"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestHostCheckout is the source checkout: no composed helper, only a build.
//
// A source checkout carries no `AGENT_VM_CONTRACT_DIR`, so the native build has to
// happen before the first guard -- and the refusal stays ahead of that build, so an
// unreviewed `--pnpm` never spends a compile or any other child.
//
// The witness arrangement is the point: the refusal leg records no child at all,
// which covers go (the build's compiler), the recipe-contract adapter (reached only
// through go or the composed reuse), the manager, npm, docker, git and python3.
// The reference floor is the positive legs, which record at least one of each.
//
// Declared limit L1: the floor is the *adapter invocation*, not a compile -- this
// fixture's `go` refuses to build, so the compile phase is not observable here, and
// the weaker claim is stated rather than implied.
//
// Declared limit L2: avm-pin's own build is not counted. The suite supplies the
// writer on PATH, so the case carries no `cmd/avm-pin`; if it did, the locator
// would build it and the four legs below would be measuring that build instead of
// the policy.
func TestHostCheckout(t *testing.T) {
	run(t, "host-checkout", func(t *testing.T) {
		fixture := newCase(t, "host-checkout")
		// L2, before anything runs: the case has no avm-pin to build, and every leg
		// below starts with the policy's own event.
		requireAbsent(t, filepath.Join(fixture.root, "cmd/avm-pin"))

		// Leg 1: the positive leg at the real focused gate.
		leg1 := fixture.run(invocation{})
		if leg1.status != 0 {
			t.Fatalf("leg 1: status %d, want 0\n%s", leg1.status, leg1.output)
		}
		requireFirstEventIsAVMPin(t, "leg 1", leg1)
		children1 := children(leg1)

		// Leg 2: the propose route runs the one git child this policy starts, and it
		// stops before the gate -- the floor covers both halves of the same row.
		leg2 := fixture.run(invocation{args: []string{"--propose-cordis-overrides",
			filepath.Join(fixture.root, "proposal.json")}, mode: "changed-map"})
		if leg2.status != 0 {
			t.Fatalf("leg 2: status %d, want 0\n%s", leg2.status, leg2.output)
		}
		requireFirstEventIsAVMPin(t, "leg 2", leg2)
		children2 := children(leg2)
		// The premise for the "no scratch at the root" assertion below: legs 1 and 2
		// named a scratch under this case root, so the case's TMPDIR is honoured and a
		// later absence is a measurement.
		observed := append(observedScratch(t, leg1.events, fixture.root), observedScratch(t, leg2.events, fixture.root)...)
		if len(observed) == 0 {
			t.Fatalf("legs 1 and 2 named no scratch under %s, so the case's TMPDIR is not honoured", fixture.root)
		}

		// Leg 3: a source checkout, an adapter that records its own invocation, and an
		// unreviewed --pnpm. The reuse context stands in for a compile; removing it
		// makes the adapter call itself the observable, so a refusal that moved below
		// the adapter would be visible.
		fixture.cleanCheckout()
		fixture.recordAdapter()
		delete(fixture.env, "RECIPE_CONTRACT_CONTEXT")
		leg3 := fixture.run(invocation{args: []string{"--pnpm", "12.0.0"}})
		if leg3.status != 1 {
			t.Fatalf("leg 3: status %d, want 1\n%s", leg3.status, leg3.output)
		}
		requireContains(t, leg3.output, "--pnpm must equal the reviewed base pin")
		requireFirstEventIsAVMPin(t, "leg 3", leg3)
		if refused := children(leg3); len(refused) != 0 {
			t.Fatalf("the refused run started fixture-mediated children: %v\n%s", childKinds(refused), leg3.output)
		}
		// No scratch left at the case root: the scratch lives directly under the case
		// root because TMPDIR is the case, which legs 1-2 proved.
		entries, err := filepath.Glob(filepath.Join(fixture.root, "dsh-upgrade.*"))
		if err != nil {
			t.Fatalf("cannot list the case root: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("the refused run left scratch at the case root: %v", entries)
		}

		// Leg 4: the same checkout, allowed to run, reaches the native adapter and
		// publishes. The adapter's reuse stands in for the compile a host would run, so
		// the gate is the trivial one here.
		fixture.env["RECIPE_CONTRACT_CONTEXT"] = filepath.Dir(fixture.nativeContract)
		fixture.fastGate()
		leg4 := fixture.run(invocation{})
		if leg4.status != 0 {
			t.Fatalf("leg 4: status %d, want 0\n%s", leg4.status, leg4.output)
		}
		requireFirstEventIsAVMPin(t, "leg 4", leg4)
		requireAbsentText(t, leg4.output, "no executable recipe-contract")
		children4 := children(leg4)

		// The reference floor: every child kind the refusal had to precede, over the
		// three legs that ran. The adapter invocation is in it (L1), and the fake's
		// own `go` calls are version checks only.
		roster := append(append(append([]eventlog.Event{}, children1...), children2...), children4...)
		for _, kind := range []eventlog.Kind{eventlog.KindGo, eventlog.KindPNPM, eventlog.KindNPM,
			eventlog.KindDocker, eventlog.KindGit, eventlog.KindPython3, eventlog.KindRecipeBuild} {
			if !hasKind(roster, kind) {
				t.Fatalf("the reference floor records no %s child: %v", kind, childKinds(roster))
			}
		}
		for _, call := range goCalls(t, outcome{events: roster}) {
			if len(call) == 0 || call[0] != "version" {
				t.Fatalf("a go call was %v, and the fixture's go refuses to build", call)
			}
		}
		requireContains(t, string(harness.ReadFile(t, fixture.targets[0])), `"@deepseek-ai/dsh": "`+fixtureDSH+`"`)
		requireContains(t, string(harness.ReadFile(t, fixture.targets[4])), "${AGENT_VERSION_DSH:-"+fixtureDSH+"}")
		fixture.requireClean()
	})
}

// requireFirstEventIsAVMPin is L2's second half: each leg's *first* event is the policy
// handing itself to the writer, and it is identified by its full recorded argv, so a leg
// that began with a build -- or with a nested recorder invocation -- is visible here
// rather than only in a reader's head.
func requireFirstEventIsAVMPin(t *testing.T, what string, out outcome) {
	t.Helper()
	if len(out.events) == 0 {
		t.Fatalf("%s recorded no events at all", what)
	}
	// Equality of the full recorded argv, not a prefix: a nested `avm-pin dsh-upgrade …`
	// placed first is the same family and a different process, and a prefix test would
	// accept it.
	if got := eventArgvOf(out.events[0]); got != out.entryPoint {
		t.Fatalf("%s begins with %s %s (%q), not the policy's own invocation %q",
			what, out.events[0].Kind, string(out.events[0].Value), got, out.entryPoint)
	}
}
