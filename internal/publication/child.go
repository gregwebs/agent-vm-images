package publication

// One child, under the pre-publication guard: a process group a signal or a deadline
// ends, and a Go deadline instead of `timeout` (never both, #263). Moved here from
// `internal/dshwriter` so the gopls writer's `go` children get the same group, the same
// grace and the same WaitDelay; the shell envelope around a manager stays in its shell.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// ChildTimeoutStatus is what GNU `timeout` reports for an expired bound; the script it
// replaces read it as a failed query rather than a version.
const ChildTimeoutStatus = 124

// ErrCancelled reports a child ended by the run's own cancellation. It never becomes a
// process status: the run consults the guard and waits for its decision instead.
var ErrCancelled = errors.New("the run was cancelled")

// ChildCommand is one child invocation.
type ChildCommand struct {
	Argv        []string
	Directory   string
	Environment []string
	Stdout      io.Writer
	Stderr      io.Writer
	Timeout     time.Duration
}

// ChildOutcome is a finished child: its captured stdout and its status. A non-zero
// status is not an error here; several rules read it.
type ChildOutcome struct {
	Stdout string
	Status int
}

// Lifecycle is the subset of the pre-publication lifecycle a child needs: the context a
// start is refused on, the ownership answer, and the child set. It is an interface so a
// test can drive a runner without a process-global signal handler; production passes
// *Guard.
type Lifecycle interface {
	Context() context.Context
	SignalAccepted() bool
	Starting() (func(), bool)
	Track(group int)
	Untrack(group int)
}

// LookPath is `command -v`, with the shell's own message. It lives with the child runner
// because resolving a program is the one os/exec capability a writer has, and the
// reviewed-import register names one file for both.
func LookPath(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s is required", name)
	}
	return path, nil
}

// ChildRunner starts children in their own process group and registers the group with the
// lifecycle, so a signal or a deadline ends the whole tree and not only its first
// process.
type ChildRunner struct {
	guard Lifecycle
}

// NewChildRunner is the one constructor: a runner without a lifecycle would start a child
// nothing can end.
func NewChildRunner(lifecycle Lifecycle) *ChildRunner {
	return &ChildRunner{guard: lifecycle}
}

// Run starts one child and waits for it, its deadline, or the run's cancellation.
func (r *ChildRunner) Run(spec ChildCommand) (ChildOutcome, error) {
	if r.guard.SignalAccepted() {
		return ChildOutcome{}, ErrCancelled
	}
	done, ok := r.guard.Starting()
	if !ok {
		return ChildOutcome{}, ErrCancelled
	}
	ctx := r.guard.Context()
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}
	if len(spec.Argv) == 0 {
		done()
		return ChildOutcome{}, fmt.Errorf("a child needs a program")
	}
	process := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	process.Dir = spec.Directory
	process.Env = spec.Environment
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A descendant that escaped the group and holds the child's pipe open cannot make
	// Wait outlive the grace: after the process exits, WaitDelay closes the pipes and
	// returns. The group rule already bound the group; this bounds the wait for it.
	process.WaitDelay = TerminationGrace
	var stdout bytes.Buffer
	if spec.Stdout != nil {
		process.Stdout = spec.Stdout
	} else {
		process.Stdout = &stdout
	}
	if spec.Stderr != nil {
		process.Stderr = spec.Stderr
	} else {
		process.Stderr = io.Discard
	}
	if err := process.Start(); err != nil {
		done()
		return ChildOutcome{}, fmt.Errorf("cannot start %s (%s)", spec.Argv[0], err)
	}
	group := process.Process.Pid
	r.guard.Track(group)
	done()
	wait := make(chan error, 1)
	go func() { wait <- process.Wait() }()
	var waitErr error
	select {
	case waitErr = <-wait:
	case <-ctx.Done():
		// The deadline or a signal owns this child now. TERM the group, then KILL it: a
		// manager's descendants are in the group, and a signal to the pid alone would
		// leave them running after the upgrade returned.
		waitErr = terminateChildGroup(group, wait)
	}
	r.guard.Untrack(group)
	if r.guard.Context().Err() != nil {
		return ChildOutcome{}, ErrCancelled
	}
	if ctx.Err() == context.DeadlineExceeded {
		return ChildOutcome{Stdout: stdout.String(), Status: ChildTimeoutStatus}, nil
	}
	if waitErr != nil {
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) {
			return ChildOutcome{Stdout: stdout.String(), Status: exit.ExitCode()}, nil
		}
		return ChildOutcome{}, fmt.Errorf("%s failed (%s)", spec.Argv[0], waitErr)
	}
	return ChildOutcome{Stdout: stdout.String(), Status: 0}, nil
}

// terminateChildGroup ends a child's process group with the lifecycle's own rule: TERM,
// the group grace, then KILL for whatever is left. It returns the leader's wait error
// once the group is gone.
func terminateChildGroup(group int, wait <-chan error) error {
	TerminateGroups([]int{group}, TerminationGrace)
	return <-wait
}
