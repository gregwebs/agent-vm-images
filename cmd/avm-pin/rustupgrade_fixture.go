//go:build example_fixture

package main

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

func rustUpgradePublish() func(*publication.Guard, publication.Request) int {
	return func(guard *publication.Guard, request publication.Request) int {
		seams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
		if err != nil {
			return refuse("rust-toolchain: ", 2, err.Error())
		}
		seams.Capture = os.Getenv(fixtureCaptureVariable)
		return publication.PublishWithSeamsGuard(request, guard, seams)
	}
}
