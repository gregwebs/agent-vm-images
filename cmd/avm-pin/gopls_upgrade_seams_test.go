//go:build !example_fixture

package main

// `avm-pin gopls-upgrade`: the shipped build's seam absence (#253, plan §4.2, ADR 0017
// decision D1). Two builds are made from this package. The assertions are over the
// compiled bytes *and* over what the shipped binary does when the fixture variables are
// set: a name found absent by `strings` is not behaviour absent, so the shipped binary is
// driven with the seam variables and must reach the production refusal instead.
//
// The seam's own behaviour — the paused windows, the retained material — is the parity
// suite's subject (#253 step 7), not this file's.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goplsUpgradeSeamNames are the suite-only inputs a fixture build honours. Written out
// rather than imported, because a shipped build cannot compile the tagged file: this list
// is the contract the test holds.
var goplsUpgradeSeamNames = []string{"AVM_PIN_FIXTURE_SEAMS", "AVM_PIN_FIXTURE_GOPLS_PROXY",
	"AVM_PIN_FIXTURE_CHILDREN", "fixture-seams", "pause-at", "fail-write",
	"fail-restore", "keep-owner"}

// runSeamEnv is runAVMPinEnv with the CI variable cleared. On a runner, GITHUB_ACTIONS=true
// would answer every publishing leg below with the writer's own CI refusal before the refusal
// the leg is about, so the environment is stated here rather than inherited: the variable
// these legs vary is the seam, and the runner's CI variable is not part of the subject. The
// shipped and fixture builds are driven with the same cleared environment on both sides.
func runSeamEnv(t *testing.T, binary string, extra []string, args ...string) (string, int) {
	t.Helper()
	return runAVMPinEnv(t, binary, append([]string{"GITHUB_ACTIONS="}, extra...), args...)
}

func TestShippedGoplsUpgradeCarriesNoFixtureSeam(t *testing.T) {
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
	for _, name := range goplsUpgradeSeamNames {
		if !bytes.Contains(tagged, []byte(name)) {
			t.Errorf("the example_fixture build does not carry the seam %q, so the absence "+
				"check below proves nothing", name)
		}
		if bytes.Contains(shipped, []byte(name)) {
			t.Errorf("the shipped binary carries the fixture seam %q", name)
		}
	}
}

// TestTheShippedGoplsUpgradeCannotBeReachedByTheSeamVariables drives both binaries with
// the fixture variables set. The fixture build refuses the malformed seam; the shipped
// build has no such reader and reaches its own production refusal.
func TestTheShippedGoplsUpgradeCannotBeReachedByTheSeamVariables(t *testing.T) {
	shippedPath := buildAVMPin(t, "")
	taggedPath := buildAVMPin(t, "example_fixture")
	root := t.TempDir()
	// `--check` writes nothing, so the shipped side's refusal is the missing committed
	// data — a refusal no seam can produce.
	env := []string{"AVM_PIN_FIXTURE_SEAMS=bogus-seam"}
	output, status := runSeamEnv(t, shippedPath, env, "gopls-upgrade", "--root", root,
		"--check")
	if status != 1 || !strings.Contains(output,
		"gopls-closure: refusing to continue without committed gopls closure data") {
		t.Fatalf("the shipped binary did not reach its production refusal: status %d\n%s",
			status, output)
	}
	if strings.Contains(output, "fixture seam") {
		t.Fatalf("the shipped binary read the fixture seam: status %d\n%s", status, output)
	}
	output, status = runSeamEnv(t, taggedPath, env, "gopls-upgrade", "--root", root,
		"--check")
	if status != 2 || !strings.Contains(output, `unknown fixture seam "bogus-seam"`) {
		t.Fatalf("the fixture binary did not refuse the seam: status %d\n%s", status, output)
	}

	// The loopback origin: a shipped run must never evaluate it, so an origin that is not
	// loopback makes no difference to it, while the fixture build refuses it before any
	// work.
	writeCopy := func(directory string) string {
		if err := os.MkdirAll(filepath.Join(directory, "examples", "layers", "go-dev"),
			0o755); err != nil {
			t.Fatal(err)
		}
		dockerfile := filepath.Join(directory, "examples", "layers", "go-dev", "Dockerfile")
		// Two GO_VERSION lines: the writer's own slot refusal, reached before any child.
		if err := os.WriteFile(dockerfile, []byte("ARG GOPLS_VERSION=v1.2.3\n"+
			"ARG GO_VERSION=1.27.3\nARG GO_VERSION=1.27.4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return directory
	}
	env = []string{"AVM_PIN_FIXTURE_GOPLS_PROXY=https://proxy.golang.org"}
	writeRoot := writeCopy(t.TempDir())
	output, status = runSeamEnv(t, shippedPath, env, "gopls-upgrade", "--root", writeRoot,
		"v1.2.3")
	if status != 1 || !strings.Contains(output,
		"expected exactly one ARG GO_VERSION line in examples/layers/go-dev/Dockerfile") {
		t.Fatalf("the shipped binary did not reach its slot refusal: status %d\n%s", status,
			output)
	}
	if strings.Contains(output, "must be http://IP:PORT") {
		t.Fatalf("the shipped binary evaluated the fixture origin: status %d\n%s", status,
			output)
	}
	writeRoot = writeCopy(t.TempDir())
	output, status = runSeamEnv(t, taggedPath, env, "gopls-upgrade", "--root", writeRoot,
		"v1.2.3")
	if status != 2 || !strings.Contains(output,
		"AVM_PIN_FIXTURE_GOPLS_PROXY must be http://IP:PORT") {
		t.Fatalf("the fixture binary did not refuse the origin: status %d\n%s", status,
			output)
	}
	// A loopback origin is accepted by the fixture build, which then reaches the same slot
	// refusal: the seam that is refused above is the value, not every value.
	env = []string{"AVM_PIN_FIXTURE_GOPLS_PROXY=http://127.0.0.1:1"}
	writeRoot = writeCopy(t.TempDir())
	output, status = runSeamEnv(t, taggedPath, env, "gopls-upgrade", "--root", writeRoot,
		"v1.2.3")
	if status != 1 || !strings.Contains(output, "expected exactly one ARG GO_VERSION line") {
		t.Fatalf("the fixture build refused its own loopback origin: status %d\n%s", status,
			output)
	}
}
