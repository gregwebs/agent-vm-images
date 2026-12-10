package goplsstage

// The program allowlist (#253, plan §4.4 rule 1): a referee that records what was started,
// one refusal for a program that is not the resolved `go`, and one allowed program that
// really runs. The deletion mutation is the refusal branch: removing it makes the first
// case start `git` and pass status 0.

import (
	"context"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
)

// referee is a lifecycle that counts starts and owns no signal.
type referee struct{ starts int }

func (r *referee) Context() context.Context { return context.Background() }
func (r *referee) SignalAccepted() bool     { return false }
func (r *referee) Track(int)                {}
func (r *referee) Untrack(int)              {}
func (r *referee) Starting() (func(), bool) {
	r.starts++
	return func() {}, true
}

func TestGuardRunnerRefusesEveryOtherProgram(t *testing.T) {
	lifecycle := &referee{}
	runner := NewGuardRunner(lifecycle, "/usr/local/go/bin/go")
	// The toolchain's own binary is the shape step 8 found: a host `go` under
	// `GOTOOLCHAIN=go<version>` re-execs it, so a run that started it would be a run with
	// two programs. The allowlist is still one name, and resolving the pin up front
	// (ResolveToolchain) is how the run stays inside it.
	for _, program := range []string{"/usr/bin/git", "/usr/bin/docker", "/bin/sh",
		"/usr/bin/python3", "go",
		"/home/maintainer/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.3.darwin-arm64/bin/go"} {
		result, err := runner.Run(gotool.Child{Program: program, Argv: []string{"version"}})
		if err == nil {
			t.Fatalf("%q ran: %+v", program, result)
		}
		if !strings.Contains(err.Error(), "the only program this writer runs") {
			t.Fatalf("%q was refused with %q", program, err)
		}
	}
	// The refusal happens before the child runner, so nothing was started: a refusal that
	// still started a process group would leave a child the guard never tracked.
	if lifecycle.starts != 0 {
		t.Fatalf("a refused program started %d children", lifecycle.starts)
	}
}

func TestGuardRunnerRunsTheResolvedGo(t *testing.T) {
	lifecycle := &referee{}
	// The allowed program is injected, so this case needs no compiler: the rule is the
	// comparison, not the name `go`.
	runner := NewGuardRunner(lifecycle, "/bin/echo")
	result, err := runner.Run(gotool.Child{Program: "/bin/echo", Argv: []string{"hello"}})
	if err != nil {
		t.Fatalf("the allowed program did not run: %v", err)
	}
	if result.Status != 0 || strings.TrimSpace(result.Stdout) != "hello" {
		t.Fatalf("the allowed program answered %+v", result)
	}
	if lifecycle.starts != 1 {
		t.Fatalf("the allowed program started %d children, want 1", lifecycle.starts)
	}
}
