package fixture_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestCompileControl is what keeps this package a boundary rather than a renamed convention.
//
// The issue's two bypasses -- reading the fake manager's record off the fixture, and waiting on
// the entry point's process beside the check -- were in-package expressions, so unexported was
// the only thing that had to hold and a row could simply not hold it. Here the same two lines are
// a package the compiler is asked to refuse, and a correct row is a package it is asked to
// accept: a boundary proven only by a failure could be a build that never ran.
func TestCompileControl(t *testing.T) {
	root := harness.Repository(t)
	build := func(t *testing.T, source string) (string, error) {
		t.Helper()
		command := exec.Command("go", "build", "./script/test/pinsuite/dshpreparelock/fixture/"+source)
		command.Dir = root
		output, err := command.CombinedOutput()
		return string(output), err
	}
	t.Run("bypasses", func(t *testing.T) {
		output, err := build(t, "testdata/bypasses")
		if err == nil {
			t.Fatalf("the two expressions from #284 must not compile, and they built:\n%s", output)
		}
		// The message must name the missing identifier: a build that failed for an unrelated
		// reason -- a misspelt import, a moved package -- would otherwise pass this control.
		for _, missing := range []string{"c.envLog undefined", "p.process undefined"} {
			if !strings.Contains(output, missing) {
				t.Fatalf("the build must fail naming %q, and it said:\n%s", missing, output)
			}
		}
	})
	t.Run("rows", func(t *testing.T) {
		output, err := build(t, "testdata/rows")
		if err != nil {
			t.Fatalf("an equivalent correct row must build: %v\n%s", err, output)
		}
		if output != "" {
			t.Fatalf("a correct row must build with no diagnostic:\n%s", output)
		}
	})
}
