//go:build !example_fixture

package main

// A shipped `avm-pin gopls-upgrade` honours no fixture seam: it parses no seam grammar,
// names no origin in the environment, and builds the child's environment here from the
// reviewed proxy and verifier key. The file that names the seams exists only in a
// `-tags example_fixture` build (ADR 0017, decision D1); the exported surface of
// goplswriter has no field a command line or an environment variable reaches, and
// cmd/avm-pin/gopls_upgrade_seams_test.go holds both builds by their bytes and by driving
// the shipped binary with the fixture variable set.

import (
	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/goplswriter"
)

func goplsUpgradeSeams() (goplswriter.Seams, error) {
	return goplswriter.Seams{
		Environment: gotool.Install(),
		Transport:   gotool.ProductionTransport(),
	}, nil
}
