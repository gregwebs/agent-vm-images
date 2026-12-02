package dshupgrade

import (
	"path/filepath"
	"testing"
)

// TestDockerClientConfig is the caller's Docker client configuration.
//
// The redirect to a private HOME must not hide the operator's Docker client
// configuration: the gate's `context show`/`buildx inspect` resolve $DOCKER_CONFIG
// first and $HOME/.docker second, so the caller's directory is the only thing that
// keeps the buildx plugin directory and `currentContext` readable. The operator
// here relies on that default rather than on an exported variable.
func TestDockerClientConfig(t *testing.T) {
	run(t, "docker-config", func(t *testing.T) {
		fixture := newCase(t, "docker-config")
		fixture.env["HOME"] = suite.operatorHome
		delete(fixture.env, "DOCKER_CONFIG")
		out := fixture.run(invocation{})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		configs := dockerConfigs(t, out)
		// The premise for the set comparison below: the real focused gate really ran
		// the client. Over an empty list "every config is the operator's" would be
		// green and would measure nothing.
		if len(configs) == 0 {
			t.Fatalf("the gate ran no docker client, so its configuration is not measured\n%s", out.output)
		}
		operator := filepath.Join(suite.operatorHome, ".docker")
		// Exactly the operator's directory, so neither the redirect's own HOME nor an
		// invented path was used.
		for _, config := range configs {
			if config == nil {
				t.Fatalf("a docker event recorded no configuration, want %s", operator)
			}
			if *config != operator {
				t.Fatalf("the docker client was given %s, want %s", *config, operator)
			}
		}
		fixture.requireClean()
	})

	run(t, "docker-config-absent", func(t *testing.T) {
		fixture := newCase(t, "docker-config-absent")
		fixture.fastGate()
		fixture.env["HOME"] = suite.bareHome
		delete(fixture.env, "DOCKER_CONFIG")
		out := fixture.run(invocation{})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		// A caller with neither DOCKER_CONFIG nor $HOME/.docker has nothing to
		// preserve: no path is invented and no directory is created.
		requireContains(t, out.output, "docker-config=<unset>")
		bare := filepath.Join(suite.bareHome, ".docker")
		requireAbsent(t, bare)
		fixture.requireClean()
	})

	run(t, "docker-config-explicit", func(t *testing.T) {
		fixture := newCase(t, "docker-config-explicit")
		fixture.fastGate()
		fixture.env["HOME"] = suite.operatorHome
		fixture.env["DOCKER_CONFIG"] = "/nonexistent/client-config"
		out := fixture.run(invocation{})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		// An explicit caller value is passed through verbatim, existing or not.
		requireContains(t, out.output, "docker-config=/nonexistent/client-config")
		fixture.requireClean()
	})
}
