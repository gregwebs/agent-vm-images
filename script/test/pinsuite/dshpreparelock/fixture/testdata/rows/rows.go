// Package rows is the other half of the compile control: the same acts a row performs, written
// through the fixture's surface. It must build, so the control cannot pass over a build that
// never ran.
package rows

import (
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshpreparelock/fixture"
)

// pass is one correct row: stage a case, drive the two entry points, and read every kind of
// evidence the fixture offers.
func pass(t *testing.T, c *fixture.Case) {
	c.Layout("ok")
	c.SetEnv(map[string]string{"NODE_PATH": fixture.CaseToken})
	c.Write(t, "prefix/.npmrc", []byte("registry=https://caller.invalid\n"))
	c.Append(t, "prefix/pnpm-workspace.yaml", "drift\n")
	c.Mkdir(t, "scratch")
	c.Chmod(t, "prefix", 0o555)
	c.Chmod(t, "prefix", 0o755)
	if c.Absent(t, "prefix/node_modules") {
		c.Remove(t, "prefix/.npmrc")
	}
	c.RequireAbsent(t, "prefix/node_modules", "the preparation wrote no payload")
	c.RequireDir(t, "prefix", "the prefix is a directory")
	_ = c.Mode(t, "prefix/package.json")

	c.WriteResult(t, "tiny-dsh-previous", ".")
	c.RewritePrefixLock(t, ".")
	c.RewriteManifest(t, "tiny-dsh", ".")
	c.WriteResultFromPrefix(t, ".")
	_ = c.Read(t, "prefix/package.json")
	_ = c.ManifestSelection(t)
	_ = c.LockValue(t, `.packages`)
	c.RequireNames(t, c.Prepare(t, "", ""), "{prefix}/package.json", "the diagnostic names the prefix")
	_ = c.JSON(t, "prefix/package.json", ".name")

	before := c.PrefixDigest(t)
	c.RequirePrefixUnchanged(t, before)
	_ = c.LockDigest(t).Sum()
	_ = c.ReviewedDigest(t)
	_ = c.PublishedPins(t)
	_ = c.CommittedLockDigest(t, "tiny-dsh")
	_ = c.CallerHomeDigest(t)
	_ = c.InCallerHome("")
	c.RequireRecovery(t, c.PrefixModes(t))
	c.RemoveScratch(t)
	c.RequireNoScratch(t)

	result := c.Prepare(t, "", "")
	if result.Status() != 0 {
		t.Fatalf("the preparation must succeed\n%s", result.Report())
	}
	if result.Output() == "" {
		t.Fatalf("the preparation printed nothing")
	}
	result = c.PrepareWithPrefix(t, "--help")
	_ = result.Status()
	_ = c.PreparesWithEnv(t, "AGENT_VM_FIXTURE_ROOT")

	for _, call := range c.Calls(t) {
		_ = call.Index()
		_ = call.Value(t, "cwd")
		_, _ = call.Facts().Get("payload-manifest")
	}
	_ = c.Call(t, 0)
	_ = c.InstallCall(t).Facts().Require(t, "payload-manifest")
	_ = c.Env(t, "HOME")
	_ = c.EnvValues(t, "XDG_CONFIG_HOME")
	c.RequireCalls(t, "")
	c.RequireSeed(t, "seed=none")
	c.RequireTwoCalls(t)
	c.RequireResolutionFlags(t)
	c.RequireFrozenInstallFlags(t)

	entry := c.StartPrepare(t, "", "")
	_ = entry.Pid()
	_ = entry.Running()
	entry.Signal(interrupt)
	_ = entry.Wait(t).Status()
	c.WaitFor(t, entry, "manager.pid", bound)
	c.WaitForManagerPID(t, entry, bound)
	_ = c.StartInstall(t).Wait(t).Status()
	_ = c.Install(t).Status()
	c.RequireManagerGone(t)

	escape := c.StageEscape(t)
	_ = escape.Digest(t)
	_ = escape.Prepare(t, "", "")
	c.StageForeignRoot(t)
	c.HoldBasePin(t)
	c.NoFixtureRoot()
	c.MissingContract()
	c.HostCheckout()
	c.FailLock()
	c.FailInstall()
	c.FailVersion()
	c.ManagerReports(fixture.ForeignPnpm)
	c.InstallsVersion(fixture.DSH)
	c.MutatePrefix()
	c.Sleep("3")
	c.SleepResolution("5")
	c.Slots(fixture.DSH, fixture.Pnpm)
	c.SoftFail("1")
}

const (
	// interrupt is the signal the signal rows send: the hook's own 143.
	interrupt = syscall.SIGTERM
	// bound is how long a signal row waits for a running child to leave its record.
	bound = 10 * time.Second
)
