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

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/goplswriter"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// goplsProxyVariable names the fixture origin. No shipped build reads it.
const goplsProxyVariable = "AVM_PIN_FIXTURE_GOPLS_PROXY"

func goplsUpgradeSeams() (goplswriter.Seams, error) {
	seams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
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
	return goplswriter.Seams{
		Environment: environment,
		Publish: func(guard goplswriter.Guard, request publication.Request) int {
			concrete, ok := guard.(*publication.Guard)
			if !ok {
				_, _ = fmt.Fprintln(os.Stderr, "avm-pin-fixture: the guard is not the "+
					"publication's own; the window seams cannot be installed")
				return 1
			}
			return publication.PublishWithSeamsGuard(request, concrete, seams)
		},
	}, nil
}
