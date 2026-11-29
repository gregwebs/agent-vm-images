//go:build example_fixture

package main

// This file exists only in a `-tags example_fixture` build, and it is the only way a
// suite-only input reaches `avm-pin publish` (ADR 0017, decision D1). The tag is the
// boundary; publish_shipped.go is the other half, and
// cmd/avm-pin/publish_seams_test.go holds both by building both binaries and reading
// their bytes.
//
// Why an environment variable instead of the flags `avm-pin gopls` takes: the five
// tool-layer upgrades end in `exec "$AVM_PIN" publish …`, so the program is started by
// a shell entry point the suite also drives unchanged. A flag could only reach the
// program if the entry point learned to pass it, and an entry point that can pass a
// fixture flag in production is the seam the tag exists to remove. The environment is
// the one channel an exec-ing shell already forwards.
//
// The seams themselves are in internal/publication's own `example_fixture` file: the
// windows and the two fault points are inside the transaction, which no exported
// caller can reach in either build.

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// fixtureSeamsVariable names the seam list this build honours, and
// fixtureCaptureVariable the directory it records into. Nothing else reads either.
const (
	fixtureSeamsVariable   = "AVM_PIN_FIXTURE_SEAMS"
	fixtureCaptureVariable = "AVM_PIN_FIXTURE_CAPTURE"
)

// publishFixtureSeamNames are the suite-only inputs this build honours.
var publishFixtureSeamNames = []string{
	"fixture-seams", fixtureSeamsVariable, fixtureCaptureVariable, "pause-at",
	"fail-write", "fail-restore", "keep-owner",
}

// publishFixtureArguments is the suite-only grammar.
type publishFixtureArguments struct {
	FixtureSeams bool `arg:"--fixture-seams" help:"print the suite-only publication seams this build honours; writes nothing"`
}

// seamList reports the names this build honours, or nothing.
func (fixture publishFixtureArguments) seamList() publishSeamList {
	if !fixture.FixtureSeams {
		return publishSeamList{}
	}
	return publishSeamList{Requested: true, Names: publishFixtureSeamNames}
}

// publish installs the seams the environment names and runs the production
// transaction with them. A malformed seam list is a usage refusal rather than an
// ignored input: a suite that misspells a seam must not pass by doing nothing.
func (publishFixtureArguments) publish(request publication.Request) int {
	seams, err := publication.ParseFixtureSeams(os.Getenv(fixtureSeamsVariable))
	if err != nil {
		return refuse(publishPrefix, 2, err.Error())
	}
	seams.Capture = os.Getenv(fixtureCaptureVariable)
	return publication.PublishWithSeams(request, seams)
}
