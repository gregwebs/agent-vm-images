package goplsstage

// Resolving the one program a run starts (#253, plan §4.4 rule 1). The host `go` on a
// maintainer's PATH need not be the pinned version; asking it to run anything under
// `GOTOOLCHAIN=go<version>` makes it re-exec the toolchain's own binary, and the guard
// runner allows exactly one program. So the pin is resolved once, before any guarded child,
// and every later child is <root>/bin/go.
//
// The deletion mutation is the case itself: hand the runner the host `go` instead of this
// one and `TestTheRunnerGetsThePinnedCompiler` in goplswriter reddens, while a real host
// whose `go` is not the pin refuses `refusing to run ".../toolchain@v0.0.1-go1.27.3…/bin/
// go"; the only program this writer runs is ".../go"`.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hostLifecycle is the guard's part of a child runner: a background context, no signal,
// and a start grant. The runner is the real one, so the resolution test starts a real
// child -- a fake host `go` -- with the guard's group semantics.
type hostLifecycle struct{ starts int }

func (l *hostLifecycle) Context() context.Context { return context.Background() }
func (l *hostLifecycle) SignalAccepted() bool     { return false }
func (l *hostLifecycle) Track(int)                {}
func (l *hostLifecycle) Untrack(int)              {}
func (l *hostLifecycle) Starting() (func(), bool) {
	l.starts++
	return func() {}, true
}

// fakeHostGo writes a `go` that answers `env GOROOT` with root, and records the
// GOTOOLCHAIN it was run under beside itself.
func fakeHostGo(t *testing.T, root, record string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "go")
	body := "#!/bin/sh\n" +
		"printf '%s\\n' \"$GOTOOLCHAIN\" > " + record + "\n" +
		"printf '%s\\n' " + root + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func writeCompiler(t *testing.T, root string) {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestResolveToolchainNamesThePinnedProgram(t *testing.T) {
	root := filepath.Join(t.TempDir(), "toolchain@v0.0.1-go1.27.3.darwin-arm64")
	writeCompiler(t, root)
	record := filepath.Join(t.TempDir(), "gotoolchain")
	hostGo := fakeHostGo(t, root, record)
	// A caller's own selection must not decide what the writer runs: the fixture overrides
	// it so a host that exported `GOTOOLCHAIN=local` is still held to the pin.
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "-mod=vendor")
	resolved, err := ResolveToolchain(NewChildProgramRunner(&hostLifecycle{}), hostGo,
		"1.27.3")
	if err != nil {
		t.Fatalf("cannot resolve go1.27.3: %v", err)
	}
	if want := filepath.Join(root, "bin", "go"); resolved != want {
		t.Fatalf("the pinned compiler is %q, want %q", resolved, want)
	}
	// The pin was the selection handed to the host `go`; that is what makes it answer the
	// pinned root instead of its own.
	recorded, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(recorded)) != "go1.27.3" {
		t.Fatalf("the host go was run under GOTOOLCHAIN=%q", strings.TrimSpace(string(recorded)))
	}
}

func TestResolveToolchainRefusesARootWithoutACompiler(t *testing.T) {
	// A root that answers `go env GOROOT` and holds no bin/go is not a compiler: the
	// writer would otherwise start the host `go` under a selection that names a root with
	// no program in it.
	root := filepath.Join(t.TempDir(), "empty-root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	hostGo := fakeHostGo(t, root, filepath.Join(t.TempDir(), "record"))
	if _, err := ResolveToolchain(NewChildProgramRunner(&hostLifecycle{}), hostGo,
		"1.27.3"); err == nil {
		t.Fatal("a root with no bin/go was accepted")
	} else if !strings.Contains(err.Error(), "cannot resolve the maintenance compiler go1.27.3") {
		t.Fatalf("the refusal is %q", err)
	}
}

func TestResolveToolchainRefusesAFailedHostGo(t *testing.T) {
	// The shape a Dockerfile slot the host cannot provide produces: the go command's own
	// error is the refusal, and it names the version that could not be fetched.
	script := filepath.Join(t.TempDir(), "go")
	body := "#!/bin/sh\necho 'go: downloading go1.28.0: module lookup disabled' >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveToolchain(NewChildProgramRunner(&hostLifecycle{}), script, "1.28.0")
	if err == nil {
		t.Fatal("a failing host go was accepted")
	}
	for _, want := range []string{"cannot resolve the maintenance compiler go1.28.0",
		"go: downloading go1.28.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal %q does not name %q", err, want)
		}
	}
}

func TestResolveToolchainRefusesARelativeHostGo(t *testing.T) {
	// The run's paths are absolute by construction (goplswriter chdirs to the root), and a
	// relative program name would be resolved against whatever directory the child inherits.
	if _, err := ResolveToolchain(NewChildProgramRunner(&hostLifecycle{}), "go",
		"1.27.3"); err == nil {
		t.Fatal("a relative host go was accepted")
	}
}
