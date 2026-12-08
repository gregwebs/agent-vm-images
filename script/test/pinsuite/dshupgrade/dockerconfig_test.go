package dshupgrade

import (
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestDockerClientConfig is the caller's Docker client configuration.
//
// The redirect to a private HOME must not hide the operator's Docker client
// configuration: the gate's `context show`/`buildx inspect` resolve $DOCKER_CONFIG
// first and $HOME/.docker second, so the caller's directory is the only thing that
// keeps the buildx plugin directory and `currentContext` readable. The operator
// here relies on that default rather than on an exported variable.
//
// Every row also reads the prefix claim (#292, decision b): its first event is the entry
// point's own invocation, argv-matched, and the children after it are asserted by what this
// row is about -- here the Docker config each of them was handed. RequireFirstEventIsEntryPoint
// states why the prefix is the claim and what it is declared not to see.
func TestDockerClientConfig(t *testing.T) {
	run(t, "docker-config", func(t *testing.T) {
		fixture := fx.New(t, "docker-config")
		fixture.UseOperatorHome()
		out := fixture.Run(fixture.Call())
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		// The premise for the set comparison below -- the real focused gate really ran
		// the client -- is inside RequireDockerConfigIsOperator: over an empty list
		// "every config is the operator's" would be green and would measure nothing.
		fixture.RequireDockerConfigIsOperator(t, out)
		fixture.RequireClean()
	})

	run(t, "docker-config-absent", func(t *testing.T) {
		fixture := fx.New(t, "docker-config-absent")
		fixture.FastGate()
		fixture.UseBareHome()
		out := fixture.Run(fixture.Call())
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		// A caller with neither DOCKER_CONFIG nor $HOME/.docker has nothing to
		// preserve: no path is invented and no directory is created.
		requireContains(t, out.Output(), "docker-config=<unset>")
		fixture.RequireBareDockerAbsent(t)
		fixture.RequireClean()
	})

	run(t, "docker-config-explicit", func(t *testing.T) {
		fixture := fx.New(t, "docker-config-explicit")
		fixture.FastGate()
		fixture.UseOperatorHome()
		fixture.Env("DOCKER_CONFIG", "/nonexistent/client-config")
		out := fixture.Run(fixture.Call())
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		fixture.RequireFirstEventIsEntryPoint(t, "the run", out)
		// An explicit caller value is passed through verbatim, existing or not.
		requireContains(t, out.Output(), "docker-config=/nonexistent/client-config")
		fixture.RequireClean()
	})
}
