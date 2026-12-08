package dshupgrade

import (
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestHostCheckout is the source checkout: no composed helper, only a build.
//
// A source checkout carries no `AGENT_VM_CONTRACT_DIR`, so the native build has to
// happen before the first guard -- and the refusal stays ahead of that build, so an
// unreviewed `--pnpm` never spends a compile or any child the fixture answers.
//
// The witness arrangement is the point: leg 3 runs confined, so the exec that would start
// a child is denied by the OS, and the leg records no child the fixture answers -- go (the
// build's compiler), the recipe-contract adapter (reached only through go or the composed
// reuse), the manager, npm, docker, git and python3. The reference floor is the positive
// legs, which record at least one of each. What such a run still cannot see is declared with
// the boundary, once, in fixture/confinement.go (entryHostTools, unrecordedAllowances,
// declaredLimits, unconfinedInvisibilities); this comment does not restate it.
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
		fixture := fx.New(t, "host-checkout")
		// L2, before anything runs: the case has no avm-pin to build, and every leg
		// below starts with the policy's own event.
		fixture.RequireAbsent(t, "cmd/avm-pin", "the case has no avm-pin to build")

		// Leg 1: the positive leg at the real focused gate.
		leg1 := fixture.Run(fixture.Call())
		if leg1.Status() != 0 {
			t.Fatalf("leg 1: status %d, want 0\n%s", leg1.Status(), leg1.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "leg 1", leg1)
		children := fixture.Children(leg1)

		// Leg 2: the propose route runs the one git child this policy starts, and it
		// stops before the gate -- the floor covers both halves of the same row.
		leg2 := fixture.Run(fixture.Call().Args("--propose-cordis-overrides", fx.Name("proposal.json")).Mode("changed-map"))
		if leg2.Status() != 0 {
			t.Fatalf("leg 2: status %d, want 0\n%s", leg2.Status(), leg2.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "leg 2", leg2)
		children = children.Append(fixture.Children(leg2))
		// The premise for the "no scratch at the root" assertion below: legs 1 and 2
		// named a scratch under this case root, so the case's TMPDIR is honoured and a
		// later absence is a measurement.
		fixture.RequireScratchNamed(t, leg1)
		fixture.RequireScratchNamed(t, leg2)

		// Leg 3: a source checkout, an adapter that records its own invocation, and an
		// unreviewed --pnpm. The reuse context stands in for a compile; removing it
		// makes the adapter call itself the observable, so a refusal that moved below
		// the adapter would be visible.
		fixture.CleanCheckout(t)
		fixture.RecordAdapter(t)
		fixture.ForgetCheckoutContext()
		leg3 := fixture.Run(fixture.Call().Args("--pnpm", "12.0.0").Confined())
		if leg3.Status() != 1 {
			t.Fatalf("leg 3: status %d, want 1\n%s", leg3.Status(), leg3.Output())
		}
		requireContains(t, leg3.Output(), "--pnpm must equal the reviewed base pin")
		fixture.RequireFirstEventIsEntryPoint(t, "leg 3", leg3)
		fixture.RequireNoChildren(t, leg3)
		// No scratch left at the case root: the scratch lives directly under the case
		// root because TMPDIR is the case, which legs 1-2 proved.
		fixture.RequireNoScratchAtRoot(t)

		// Leg 4: the same checkout, allowed to run, reaches the native adapter and
		// publishes. The adapter's reuse stands in for the compile a host would run, so
		// the gate is the trivial one here.
		fixture.UseCheckoutContext()
		fixture.FastGate()
		leg4 := fixture.Run(fixture.Call())
		if leg4.Status() != 0 {
			t.Fatalf("leg 4: status %d, want 0\n%s", leg4.Status(), leg4.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "leg 4", leg4)
		requireAbsentText(t, leg4.Output(), "no executable recipe-contract")
		children = children.Append(fixture.Children(leg4))

		// The reference floor: every child kind the refusal had to precede, over the
		// three legs that ran. The adapter invocation is in it (L1), and the fake's
		// own `go` calls are version checks only.
		fixture.RequireEveryKind(t, children, eventlog.KindGo, eventlog.KindPNPM, eventlog.KindNPM,
			eventlog.KindDocker, eventlog.KindGit, eventlog.KindPython3, eventlog.KindRecipeBuild)
		fixture.RequireGoVersionCallsOnly(t, children)
		fixture.RequireManifestCarries(t, `"@deepseek-ai/dsh": "`+fx.DSH+`"`)
		fixture.RequireDockerfileCarries(t, "${AGENT_VERSION_DSH:-"+fx.DSH+"}")
		fixture.RequireClean()
	})
}
