//go:build example_fixture

package main

// The `example_fixture` build installs the suite-only inputs `gopls-upgrade` honours: the
// publication's `AVM_PIN_FIXTURE_SEAMS` grammar and one loopback origin for the pinned
// `go` child. Nothing else differs between the two builds.
//
// The origin is bounded the same way the stager's `--fixture-proxy` is: it must be
// `http://<loopback IP>:<port>`, and the sum database is off, because the synthetic
// modules a suite stages are not in the transparency log and this run is never evidence
// of live checksum-database authentication. A fixture binary pointed anywhere else refuses
// instead of serving.

import (
	"fmt"
	"os"
	"strings"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/goplswriter"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// goplsProxyVariable names the fixture origin. No shipped build reads it.
const goplsProxyVariable = "AVM_PIN_FIXTURE_GOPLS_PROXY"

// goplsChildrenVariable names the children log: every child the run asks its runner for,
// one `program<TAB>argv` line each, appended. Plan §4.4 rule 4 holds every line's program
// to the resolved `go`, so a run that reached for `git`, `docker`, `python3` or a shell
// cannot pass unseen. The wrapper sits outside the guard runner on purpose: an attempt the
// runner refuses is recorded, not hidden.
const goplsChildrenVariable = "AVM_PIN_FIXTURE_CHILDREN"

// loggedRunner records one child before delegating. A log that cannot be written is
// reported to stderr and never changes the run: the fixture's recorder is not the
// publication.
type loggedRunner struct {
	inner gotool.Runner
	path  string
}

func (r loggedRunner) Run(child gotool.Child) (gotool.Result, error) {
	file, err := os.OpenFile(r.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot record the child: %v\n", err)
		return r.inner.Run(child)
	}
	if _, writeErr := fmt.Fprintf(file, "%s\t%s\n", child.Program,
		strings.Join(child.Argv, " ")); writeErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot record the child: %v\n", writeErr)
	}
	_ = file.Close()
	return r.inner.Run(child)
}

func goplsUpgradeSeams() (goplswriter.Seams, error) {
	publicationSeams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
	if err != nil {
		return goplswriter.Seams{}, &goplswriter.Refusal{Status: 2, Message: err.Error()}
	}
	environment := gotool.Install()
	if proxy := os.Getenv(goplsProxyVariable); proxy != "" {
		if err := gotool.RequireLoopback(goplsProxyVariable, proxy); err != nil {
			return goplswriter.Seams{}, &goplswriter.Refusal{Status: 2, Message: err.Error()}
		}
		environment = gotool.NewEnvironment(proxy, "off")
	}
	seams := goplswriter.Seams{
		Environment: environment,
		Publish: func(guard goplswriter.Guard, request publication.Request) int {
			concrete, ok := guard.(*publication.Guard)
			if !ok {
				_, _ = fmt.Fprintln(os.Stderr, "avm-pin-fixture: the guard is not the "+
					"publication's own; the window seams cannot be installed")
				return 1
			}
			return publication.PublishWithSeamsGuard(request, concrete, publicationSeams)
		},
	}
	if children := os.Getenv(goplsChildrenVariable); children != "" {
		seams.WrapRunner = func(inner gotool.Runner) gotool.Runner {
			return loggedRunner{inner: inner, path: children}
		}
	}
	return seams, nil
}
