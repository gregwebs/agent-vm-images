package goplsstage

// The child boundary (#253, plan §4.4): every program this staging run may start is the
// pinned `go` ResolveToolchain named, and nothing else. The writer imports no program-start
// capability at all (the reviewed-import register), so its only way to a child is a runner;
// this one is the allowlist, and it is the one place a program name is compared to that
// compiler. ResolveToolchain's own child runs through ChildProgramRunner, because naming
// the allowlist cannot be subject to it.

import (
	"bytes"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// GuardRunner runs the resolved `go` under the pre-publication guard's child runner: one
// process group, one grace, one WaitDelay, and one allowed program. A writer that tried
// `git`, `docker`, `python3` or a shell gets a refusal, not a child.
type GuardRunner struct {
	// Go is the one program this runner will start, as goplsstage.ResolveGo spelled it.
	Go string
	// Children is the guarded runner: the group and the cancellation are its rules.
	Children *publication.ChildRunner
}

// NewGuardRunner is the constructor the writer uses: the run's lifecycle, the resolved
// compiler, and nothing the caller of the writer can add.
func NewGuardRunner(lifecycle publication.Lifecycle, goBinary string) *GuardRunner {
	return &GuardRunner{Go: goBinary, Children: publication.NewChildRunner(lifecycle)}
}

// Run is the allowlist and then the child. The program is compared before anything is
// started, so a refused program cannot leave a process, a group or a log line behind.
func (r *GuardRunner) Run(child gotool.Child) (gotool.Result, error) {
	if child.Program != r.Go {
		return gotool.Result{}, refusal("refusing to run %q; the only program this writer "+
			"runs is %q", child.Program, r.Go)
	}
	var stderr bytes.Buffer
	outcome, err := r.Children.Run(publication.ChildCommand{
		Argv:        append([]string{child.Program}, child.Argv...),
		Directory:   child.Dir,
		Environment: child.Env,
		Stderr:      &stderr,
	})
	if err != nil {
		return gotool.Result{}, err
	}
	return gotool.Result{Stdout: outcome.Stdout, Stderr: stderr.String(),
		Status: outcome.Status}, nil
}
