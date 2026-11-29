package dshwriter

// One child, under the pre-publication guard: a process group a signal or a deadline
// ends, and a Go deadline instead of `timeout` (never both, #263). The envelope around
// the manager is `run-pnpm.sh`'s and stays there.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// timeoutStatus is what GNU `timeout` reports for an expired bound; the script it
// replaces read it as a failed query rather than a version.
const timeoutStatus = 124

// statusCancelled is a child that a signal ended. It never becomes a process status:
// the run consults the guard and waits for its decision instead.
const statusCancelled = -1

// terminationGrace is the `--kill-after=5` of the shell the child replaced: TERM, then
// KILL five seconds later.
const terminationGrace = 5 * time.Second

// errCancelled reports a child ended by the run's own cancellation.
var errCancelled = errors.New("the run was cancelled")

// command is one child invocation.
type command struct {
	argv        []string
	directory   string
	environment []string
	stdout      io.Writer
	stderr      io.Writer
	timeout     time.Duration
}

// result is a finished child: its captured stdout and its status. A non-zero status is
// not an error here; several rules read it.
type result struct {
	stdout string
	status int
}

// runner starts children in their own process group and registers the group with the
// guard, so a signal or a deadline ends the manager's whole tree and not only its
// first process.
type runner struct {
	guard Lifecycle
}

// Lifecycle is the subset of publication's pre-publication lifecycle this package uses.
// It is an interface so a test can drive the policy without a process-global signal
// handler; production passes *publication.Guard.
type Lifecycle interface {
	Context() context.Context
	SignalAccepted() bool
	Starting() (func(), bool)
	Track(group int)
	Untrack(group int)
}

func (r runner) run(spec command) (result, error) {
	if r.guard.SignalAccepted() {
		return result{}, errCancelled
	}
	done, ok := r.guard.Starting()
	if !ok {
		return result{}, errCancelled
	}
	ctx := r.guard.Context()
	if spec.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.timeout)
		defer cancel()
	}
	process := exec.Command(spec.argv[0], spec.argv[1:]...)
	process.Dir = spec.directory
	process.Env = spec.environment
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout bytes.Buffer
	if spec.stdout != nil {
		process.Stdout = spec.stdout
	} else {
		process.Stdout = &stdout
	}
	if spec.stderr != nil {
		process.Stderr = spec.stderr
	} else {
		process.Stderr = io.Discard
	}
	if err := process.Start(); err != nil {
		done()
		return result{}, fmt.Errorf("cannot start %s (%s)", spec.argv[0], err)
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
		// The deadline or a signal owns this child now. TERM the group, then KILL it:
		// a manager's descendants are in the group, and a signal to the pid alone
		// would leave them running after the upgrade returned.
		waitErr = terminateGroup(group, wait)
	}
	r.guard.Untrack(group)
	if r.guard.Context().Err() != nil {
		return result{}, errCancelled
	}
	if ctx.Err() == context.DeadlineExceeded {
		return result{stdout: stdout.String(), status: timeoutStatus}, nil
	}
	if waitErr != nil {
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) {
			return result{stdout: stdout.String(), status: exit.ExitCode()}, nil
		}
		return result{}, fmt.Errorf("%s failed (%s)", spec.argv[0], waitErr)
	}
	return result{stdout: stdout.String(), status: 0}, nil
}

// terminateGroup ends a child's process group: TERM, up to the five-second grace for
// the leader to be reaped, then KILL for everything left in the group. It returns the
// leader's wait error.
func terminateGroup(group int, wait <-chan error) error {
	_ = syscall.Kill(-group, syscall.SIGTERM)
	timer := time.NewTimer(terminationGrace)
	defer timer.Stop()
	select {
	case err := <-wait:
		_ = syscall.Kill(-group, syscall.SIGKILL)
		return err
	case <-timer.C:
		_ = syscall.Kill(-group, syscall.SIGKILL)
		return <-wait
	}
}

// environment sets one variable for this process and every child after it. The shell
// it replaces exported the same redirects, so a child reads them exactly as before.
func environment(key, value string) error {
	if err := os.Setenv(key, value); err != nil {
		return fmt.Errorf("cannot set %s (%s)", key, err)
	}
	return nil
}

// unsetEnvironment drops a variable the metadata query alone may see.
func unsetEnvironment(key string) error {
	if err := os.Unsetenv(key); err != nil {
		return fmt.Errorf("cannot unset %s (%s)", key, err)
	}
	return nil
}

// lookPath is `command -v`, with the shell's own message.
func lookPath(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s is required", name)
	}
	return path, nil
}
