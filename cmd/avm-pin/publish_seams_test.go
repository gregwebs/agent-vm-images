//go:build !example_fixture

package main

// `avm-pin publish`: the shippped build's grammar, and the fixture seam's absence from
// it (ADR 0017, decision D1). Two builds are made from this package and the assertions
// are over the compiled bytes and the parser's grammar, so a seam that leaked into the
// shipped binary fails here even if nothing calls it. The seam's own behaviour is held
// by the shell suites that drive it (script/test/upgrade-scripts.sh,
// script/test/pinsuite/dshupgrade, script/test/opencode-pnpm-upgrade.sh).

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// publishSeamNames are the suite-only inputs a fixture build honours. Written out
// rather than imported, because a shipped build cannot compile the tagged file: this
// list is the contract the test holds.
var publishSeamNames = []string{"fixture-seams", "AVM_PIN_FIXTURE_SEAMS",
	"AVM_PIN_FIXTURE_CAPTURE", "pause-at", "fail-write", "fail-restore", "keep-owner"}

func TestShippedPublishCarriesNoFixtureSeam(t *testing.T) {
	shippedPath := buildAVMPin(t, "")
	taggedPath := buildAVMPin(t, "example_fixture")
	shipped, err := os.ReadFile(shippedPath)
	if err != nil {
		t.Fatal(err)
	}
	tagged, err := os.ReadFile(taggedPath)
	if err != nil {
		t.Fatal(err)
	}
	// The control first: the fixture build must carry the names, or the absence below
	// would pass for a program that names no seam at all.
	for _, name := range publishSeamNames {
		if !bytes.Contains(tagged, []byte(name)) {
			t.Errorf("the example_fixture build does not carry the seam %q, so the absence "+
				"check below proves nothing", name)
		}
		if bytes.Contains(shipped, []byte(name)) {
			t.Errorf("the shipped binary carries the fixture seam %q", name)
		}
	}
	output, status := runAVMPin(t, shippedPath, "publish", "--fixture-seams")
	if status != 2 {
		t.Fatalf("the shipped binary answered --fixture-seams with status %d, want 2:\n%s",
			status, output)
	}
	if !strings.Contains(output, "unknown argument --fixture-seams") {
		t.Fatalf("the shipped binary's refusal is not the parser's unknown-argument answer:\n%s",
			output)
	}
	output, status = runAVMPin(t, taggedPath, "publish", "--fixture-seams")
	if status != 0 {
		t.Fatalf("the example_fixture build refused --fixture-seams with status %d:\n%s",
			status, output)
	}
	for _, name := range publishSeamNames {
		if !strings.Contains(output, name) {
			t.Errorf("the example_fixture build did not list the seam %q:\n%s", name, output)
		}
	}
}

// TestTheShippedPublishIgnoresTheFixtureSeamVariable is the negative direction of the
// same claim: the environment the fixture build parses is read by nothing in the
// shipped build, so a shipped publication asked to fail its first write publishes it.
func TestTheShippedPublishIgnoresTheFixtureSeamVariable(t *testing.T) {
	shippedPath := buildAVMPin(t, "")
	root := t.TempDir()
	source := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(source, []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "file")
	owner := filepath.Join(t.TempDir(), "owner")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(t.TempDir(), "capture")
	output, status := runAVMPinEnv(t, shippedPath,
		[]string{"AVM_PIN_FIXTURE_SEAMS=fail-write=0", "AVM_PIN_FIXTURE_CAPTURE=" + capture},
		"publish", "--root", root, "--owner", owner, "--owner-token", tokenFor(t, owner),
		source, destination)
	if status != 0 {
		t.Fatalf("the shipped binary refused a publication with the fixture variable set: "+
			"status %d:\n%s", status, output)
	}
	published, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(published) != "staged\n" {
		t.Fatalf("the destination is %q, want the staged bytes", published)
	}
	// Neither seam may exist in the shipped build: the capture directory is not created,
	// and no copy was recorded.
	if _, err := os.Lstat(capture); err == nil {
		t.Fatalf("the shipped binary created the fixture capture directory %s", capture)
	}
}

// tokenFor writes a handover marker the way the shell helper does and returns its token.
func tokenFor(t *testing.T, owner string) string {
	t.Helper()
	token := "fedcba9876543210fedcba9876543210"
	if err := os.WriteFile(filepath.Join(owner, handoverMarker), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return token
}
