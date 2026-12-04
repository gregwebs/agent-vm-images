package dshpreparelock

// The case assertions a row makes on what a program printed and on the status it exited with.
// They live here rather than in the fixture package because they are the rows' vocabulary: the
// fixture answers what happened, and a row decides whether that is what the contract says.

import (
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshpreparelock/fixture"
)

// requireContains fails when the combined output does not carry needle. The shell merged
// the two streams, and a diagnostic's stream is not what these cases are about.
func requireContains(t *testing.T, result fixture.Result, needle string) {
	t.Helper()
	if !strings.Contains(result.Output(), needle) {
		t.Fatalf("expected the output to carry %q\n%s", needle, result.Report())
	}
}

// requireNoOutputContains is a row's negative half: a word that must not appear.
func requireNoOutputContains(t *testing.T, result fixture.Result, needle, why string) {
	t.Helper()
	if strings.Contains(result.Output(), needle) {
		t.Fatalf("%s\n%s", why, result.Report())
	}
}

// requireStatus is every "this must fail" row's first assertion, with the status named.
func requireStatus(t *testing.T, result fixture.Result, want int, why string) {
	t.Helper()
	if result.Status() != want {
		t.Fatalf("%s: status %d, want %d\n%s", why, result.Status(), want, result.Report())
	}
}

// requireFailure asserts a nonzero status: the shape every refusal row starts with.
func requireFailure(t *testing.T, result fixture.Result, why string) {
	t.Helper()
	if result.Status() == 0 {
		t.Fatalf("%s\n%s", why, result.Report())
	}
}

// requireSuccess asserts the status a happy-path row needs.
func requireSuccess(t *testing.T, result fixture.Result, why string) {
	t.Helper()
	if result.Status() != 0 {
		t.Fatalf("%s\n%s", why, result.Report())
	}
}
