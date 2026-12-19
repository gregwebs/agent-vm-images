//go:build example_fixture

package main

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

func chromeMCPPublish() func(publication.Request) int {
	return func(request publication.Request) int {
		seams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
		if err != nil {
			return refuse("chrome-mcp-upgrade: ", 2, err.Error())
		}
		seams.Capture = os.Getenv(fixtureCaptureVariable)
		return publication.PublishWithSeams(request, seams)
	}
}
