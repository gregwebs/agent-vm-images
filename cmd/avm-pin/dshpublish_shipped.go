//go:build !example_fixture

package main

import "github.com/gregwebs/agent-vm-images/internal/publication"

// A shipped `avm-pin dsh-upgrade` publishes through the production transaction: no
// seam grammar and no environment variable is compiled into this binary (ADR 0017,
// decision D1). cmd/avm-pin/publish_seams_test.go holds the absence over the compiled
// bytes; the file that names the seams exists only in the fixture build.
func dshPublish() func(*publication.Guard, publication.Request) int { return nil }
