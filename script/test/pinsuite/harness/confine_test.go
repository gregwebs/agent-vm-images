package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProbeConfinement is the mechanism's own both-sided reading, on this host.
//
// ProbeConfinement already owns both directions: the escapes write their witnesses with
// no launcher, and neither survives the launcher. This case is what makes that a measured
// prerequisite rather than an assumption, and it is the one that goes red the moment the
// deny rule (macOS) or the empty root (Linux) stops being applied -- the confined leg then
// finds the witness the unconfined leg just proved this host can write.
func TestProbeConfinement(t *testing.T) {
	confinement, err := ProbeConfinement(t.TempDir())
	if err != nil {
		t.Fatalf("%v", err)
	}
	switch confinement.Mechanism() {
	case SandboxExec, Bubblewrap:
	default:
		t.Fatalf("the probe returned the mechanism %q, which no suite claim can name", confinement.Mechanism())
	}
	// The value a suite holds is the one it wraps with, so the launcher must be the
	// mechanism's own and not a path that merely resolved once.
	if confinement.launcher.invoked == "" || confinement.launcher.resolved == "" {
		t.Fatalf("the probe returned a confinement with no launcher: %+v", confinement)
	}
	if _, err := os.Stat(confinement.launcher.invoked); err != nil {
		t.Fatalf("the probed launcher %s is not there: %v", confinement.launcher.invoked, err)
	}
}

// TestResolveExecutable is the path rule the profile and the bind list depend on: a path
// that is relative, empty, quoted, backslashed or absent is refused where it is named, so
// it can never reach SBPL text or a bwrap argument.
func TestResolveExecutable(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("cannot name this test binary: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatalf("cannot resolve this test binary: %v", err)
	}
	rows := []struct {
		name string
		path string
		want string
	}{
		{"empty", "", "and it is empty"},
		{"relative", "bin/bash", "is relative"},
		{"quote", `/usr/bin/a"b`, "carries a quote or a backslash"},
		{`backslash`, `/usr/bin/a\b`, "carries a quote or a backslash"},
		{"missing", filepath.Join(t.TempDir(), "absent"), "must resolve"},
		{"directory", filepath.Dir(self), "is not a file"},
	}
	for _, row := range rows {
		executable, err := ResolveExecutable(row.path)
		if err == nil {
			t.Fatalf("%s: %q was accepted as %+v", row.name, row.path, executable)
		}
		if !strings.Contains(err.Error(), row.want) {
			t.Fatalf("%s: the refusal %q does not name %q", row.name, err, row.want)
		}
	}
	executable, err := ResolveExecutable(self)
	if err != nil {
		t.Fatalf("an absolute executable must resolve: %v", err)
	}
	if executable.invoked != self || executable.resolved != resolved {
		t.Fatalf("the executable is %+v, want %q resolved to %q", executable, self, resolved)
	}
}
