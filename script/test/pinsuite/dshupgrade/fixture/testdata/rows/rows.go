// Package rows is the other half of the compile control: the acts a row performs, written
// through the fixture's surface. It must build with no diagnostic, so the control cannot
// pass over a build that never ran.
package rows

import (
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
)

// pass is one correct row: stage a case, name its files and places, run the entry point
// three ways, and read every kind of evidence the fixture offers.
func pass(t *testing.T, c *fx.Case) {
	c.Write(t, "proposal.json", []byte("{}\n"))
	c.Write(t, fx.Manifest, []byte("{}"))
	c.Append(t, "notes.txt", "more\n")
	c.Mkdir(t, "elsewhere/images/tools/dsh")
	c.Write(t, "elsewhere/reviewed.json", c.Read(t, "proposal.json"))
	if c.Absent(t, "cmd/avm-pin") {
		c.Remove(t, "notes.txt")
	}
	c.RequireAbsent(t, "cmd/avm-pin", "the case has no avm-pin to build")
	_ = c.Present(t, "proposal.json")
	_ = c.Mode(t, "proposal.json")

	c.FastGate()
	c.ReadOnlyScratch(t)
	c.CleanCheckout(t)
	c.RecordAdapter(t)
	c.UseCheckoutContext()
	c.ForgetCheckoutContext()
	c.SetPin(t, fx.Pnpm)
	c.EditDerivation(t, func(manifest *orderedjson.Object) {})
	c.Snapshot(t)
	c.Unchanged(t)
	c.ReviewedMap(t, "reviewed.json", "1.1.5")
	_ = c.DockerfileWithLabel(fx.DSH)
	c.UseOperatorHome()
	c.UseBareHome()
	c.UseHostManager()
	c.Env("DSH_TEST_READY", fx.Marker("manager-ready.json"))
	c.SetEnv(map[string]string{"GITHUB_ACTIONS": "true"})
	c.UnsetEnv("GITHUB_ACTIONS")

	call := c.Call().Args("next", "--cordis-overrides", fx.Name("reviewed.json")).
		Mode("changed-map").Gate("positive").Seams("pause-at=decided").
		Upstream("deprecated-dropped").In(fx.Name(".")).
		Env("DSH_TEST_TERM_MARKER", fx.Marker("manager-term-marker")).Unset("NO_PROXY").Confined()
	out := c.Run(call)
	if out.Status() != 0 || out.Output() == "" {
		t.Fatalf("the run must succeed")
	}
	out = c.RunUntilPaused(c.Call().Args("next").Seams("pause-at=publish:2"))
	_ = out.Status()
	out = c.RunUntilMarker(c.Call().Args("next").Mode("pause-manager").
		Env("DSH_TEST_READY", fx.Marker("manager-ready.json")), "manager-ready.json", "the manager never started")
	_ = out.Output()

	c.RequireEntryPointRecorded(t, out)
	c.RequireKindRole(t, out, eventlog.KindPNPM, eventlog.RoleResolve)
	c.RequireNoDockerChild(t, out)
	c.RequireFirstEventIsEntryPoint(t, "leg 1", out)
	c.RequireOnlyEntryPointEvents(t, out)
	c.RequireNoChildren(t, out)
	children := c.Children(out).Append(c.Children(out))
	_ = children.Len()
	c.RequireEveryKind(t, children, eventlog.KindGo, eventlog.KindDocker)
	c.RequireGoVersionCallsOnly(t, children)

	_ = c.Copies("publish")
	_ = c.CopySteps()
	c.RequireDestinations(t)
	c.RequireNoPublication(t)
	c.RequireScratchGone(t, out)
	c.RequireScratchNamed(t, out)
	c.RequireNoScratchAtRoot(t)
	_ = c.PublishedWorkspace(t)
	c.RequireUploadedFinalInputs(t, 4)
	c.RequireSelection(t, fx.DSH)
	c.RequireQueries(t, out, fx.DSH)
	c.RequireManagerCalls(t, out)
	c.RequireRealGate(t, out)
	c.RequireTargetUnchanged(t, 0)
	c.RequireTargetChanged(t, 1)
	c.RequireRestoreIncomplete(t, out, 2)
	c.RequireManifestCarries(t, `"@deepseek-ai/dsh"`)
	c.RequireDockerfileCarries(t, "${AGENT_VERSION_DSH:-")
	report := c.Report(t, out)
	if report.HasRetention() || report.HasOwner() {
		report.RequireDirectory(t)
		report.RequireOwnerDirectory(t)
		report.RequireFile(t, "backup/.complete")
		report.RequireOwnerFile(t, "final/pnpm-workspace.yaml")
		c.RequireBackups(t, report)
	}
	_ = report.CleanupCount()
	leftover := c.CleanupLeftover(t, report)
	leftover.RequireDirectory(t)
	leftover.RequireDirectlyInCase(t, c)
	leftover.RequireScratchName(t)
	leftover.Remove(t)
	leftover.RequireGone(t)
	c.RequireDockerConfigIsOperator(t, out)
	c.RequireBareDockerAbsent(t)
	c.RequireClean()
	_ = c.ReadPid(t, "manager-ready.json")
	_ = c.ReadPids(t, "descendants")
	_ = c.MarkerPresent(t, "manager-ready.json")
	_ = c.ManagerPid(t, "manager-ready.json")
	_ = c.Mode(t, fx.Workspace)

	// The suite's own entry points and the tokens a row names places with.
	_ = fx.DSH
	_ = fx.Pnpm
	_ = fx.CaseToken
	_ = fx.Name("reviewed.json")
	_ = fx.Marker("manager-ready.json")
	_ = fx.RecordToken
	_ = fx.Manifest
	_ = fx.Lock
	_ = fx.Workspace
	_ = fx.Pins
	_ = fx.Dockerfile
	_ = fx.TimerSelector
	_ = fx.ReviewedOverrides()
	_ = fx.Setup
	_ = fx.Close
	_ = fx.MainReporter()
}

const (
	// interrupt is the signal the signal rows send: the hook's own 143.
	interrupt = syscall.SIGTERM
	// bound is how long a signal row waits for a running child to leave its record.
	bound = 10 * time.Second
)
