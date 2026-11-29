//go:build example_fixture

package main

// The `example_fixture` build installs the publication's window and fault seams for
// `dsh-upgrade` exactly as it does for `publish`: the suites drive the upgrade through
// its shell entry point, which cannot pass a flag, so the grammar is the same
// environment variable. Nothing else differs between the two builds.

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/dshwriter"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

func dshPublish() func(*publication.Guard, publication.Request) int {
	return func(guard *publication.Guard, request publication.Request) int {
		seams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
		if err != nil {
			return refuse(dshwriter.Prefix, 2, err.Error())
		}
		seams.Capture = os.Getenv(fixtureCaptureVariable)
		return publication.PublishWithSeamsGuard(request, guard, seams)
	}
}
