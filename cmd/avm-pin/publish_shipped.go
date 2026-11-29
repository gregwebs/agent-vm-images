//go:build !example_fixture

package main

// A shipped `avm-pin` honours no fixture seam, and this file is what makes that the
// same statement for `publish` as for `gopls`: the seam grammar and the code that
// reads it are compiled only into a `-tags example_fixture` build
// (publish_fixture.go), so the binary the maintainer runs has neither the flag nor the
// environment variable. cmd/avm-pin/publish_seams_test.go holds both builds to it.

import (
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// publishFixtureArguments carries the fixture grammar. It is empty here, so the
// shipped binary's parser has no fixture flag to refuse and none to accept.
type publishFixtureArguments struct{}

// seamList reports no seam: a shipped build cannot be asked to list one.
func (publishFixtureArguments) seamList() publishSeamList { return publishSeamList{} }

// publish runs the production transaction. It is the only publication path a shipped
// build compiles.
func (publishFixtureArguments) publish(request publication.Request) int {
	return publication.Publish(request)
}
