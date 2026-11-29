package dshwriter

// One child, under the pre-publication guard: a process group a signal can end, and a
// Go deadline instead of `timeout` (never both, #263). The envelope around the
// manager is `run-pnpm.sh`'s and stays there.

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
// guard, so a signal ends the manager's whole tree and not only its first process.
type runner struct {
	guard Lifecycle
}

// Guard is the subset of publication's pre-publication lifecycle this package uses.
// It is an interface so a test can drive the policy without a process-global signal
// handler; production passes *publication.Guard.
type Lifecycle interface {
	Context() context.Context
	Track(group int)
	Untrack(group int)
}

func (r runner) run(spec command) (result, error) {
	ctx := r.guard.Context()
	if spec.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, spec.timeout)
		defer cancel()
	}
	process := exec.CommandContext(ctx, spec.argv[0], spec.argv[1:]...)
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
		return result{}, fmt.Errorf("cannot start %s (%s)", spec.argv[0], err)
	}
	group := process.Process.Pid
	r.guard.Track(group)
	waitErr := process.Wait()
	r.guard.Untrack(group)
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
