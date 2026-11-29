package main

// The guard boundary (#263): `avm-pin` must not link `internal/dshupgrade`.
//
// The recipe-contract staging rules run from the directory `project.py contract-dir`
// authorized, and that directory is the only authority for the code that stages a
// graph. Linking the package into this binary would run the same policy from a
// program the guard never authorized, so the boundary is a build property rather
// than a comment: this test reads the binary's own import closure and fails when the
// package appears anywhere in it.

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// refuseLinked is the one module path that may not enter `avm-pin`.
const refuseLinked = mainModulePath + "/internal/dshupgrade"

// mainModulePath names this module without importing it, so the test does not depend
// on the package that is under test.
const mainModulePath = "github.com/gregwebs/agent-vm-images"

func TestAVMPinDoesNotLinkTheDshStagePackage(t *testing.T) {
	command := exec.Command("go", "list", "-deps", ".")
	command.Env = append(os.Environ(), "GOFLAGS=-mod=vendor", "GOPROXY=off")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("go list -deps .: %v", err)
	}
	packages := strings.Fields(string(output))
	// A closure that found almost nothing must be red: an absence assertion over an
	// empty list is the green check this test exists to prevent.
	if len(packages) < 50 {
		t.Fatalf("the closure has %d packages, want at least 50: the walk is not looking "+
			"at avm-pin", len(packages))
	}
	for _, path := range packages {
		if path == refuseLinked {
			t.Fatalf("avm-pin links %s: the staging policy must run only from the "+
				"authorized contract directory", refuseLinked)
		}
	}
}
