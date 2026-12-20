package layerbuild

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultWatchdogPath(t *testing.T) {
	root := testRepoRoot(t)
	path := defaultWatchdogPath(root)
	want := filepath.Join(root, "script/test/host-watchdog.py")
	if path != want {
		t.Fatalf("default watchdog path = %q, want %q", path, want)
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		t.Fatalf("default watchdog %s is missing: %v", path, err)
	}
	sibling := filepath.Join(filepath.Dir(path), "inner-watchdog-fault.py")
	if info, err := os.Stat(sibling); err != nil || info.IsDir() {
		t.Fatalf("the fault fixture sibling %s is missing: %v", sibling, err)
	}
	r := &runner{watchdog: path}
	if got := r.streamWatchdog(false); got != path {
		t.Fatalf("non-graceful watchdog = %q", got)
	}
	if got := r.streamWatchdog(true); got != path {
		t.Fatalf("graceful default watchdog = %q", got)
	}
	r.fixture.EgressWatchdog = "/fixture/inner-watchdog-fault.py"
	if got := r.streamWatchdog(true); got != "/fixture/inner-watchdog-fault.py" {
		t.Fatalf("fixture egress watchdog was not used: %q", got)
	}
	if got := r.streamWatchdog(false); got != path {
		t.Fatalf("the fixture watchdog replaced a non-egress command: %q", got)
	}
}
