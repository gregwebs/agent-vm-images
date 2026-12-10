package dshwriter

// The dsh upgrade's one child invocation, on the shared runner: a process group a signal
// or a deadline ends, and a Go deadline instead of `timeout` (never both, #263). The
// runner itself lives in publication/child.go, where the gopls writer needs the same
// group, grace and WaitDelay. The envelope around the manager is `run-pnpm.sh`'s and
// stays there.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// statusCancelled is a child that a signal ended. It never becomes a process status:
// the run consults the guard and waits for its decision instead.
const statusCancelled = -1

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

// runner is the dsh writer's view of the shared child runner: the guard provides the
// context, the ownership answer and the child set.
type runner struct {
	guard publication.Lifecycle
}

func (r runner) run(spec command) (result, error) {
	outcome, err := publication.NewChildRunner(r.guard).Run(publication.ChildCommand{
		Argv:        spec.argv,
		Directory:   spec.directory,
		Environment: spec.environment,
		Stdout:      spec.stdout,
		Stderr:      spec.stderr,
		Timeout:     spec.timeout,
	})
	if errors.Is(err, publication.ErrCancelled) {
		return result{}, errCancelled
	}
	if err != nil {
		return result{}, err
	}
	return result{stdout: outcome.Stdout, status: outcome.Status}, nil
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
