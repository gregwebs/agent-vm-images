package dshwriter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// fakeLifecycle is the runner's view of the pre-publication guard: a context, the
// ownership answer and the child set.
type fakeLifecycle struct {
	ctx      context.Context
	accepted bool
	groups   map[int]bool
}

func (f *fakeLifecycle) Context() context.Context { return f.ctx }
func (f *fakeLifecycle) SignalAccepted() bool     { return f.accepted }
func (f *fakeLifecycle) Starting() (func(), bool) { return func() {}, !f.accepted }
func (f *fakeLifecycle) Track(group int)          { f.groups[group] = true }
func (f *fakeLifecycle) Untrack(group int)        { delete(f.groups, group) }

// TestDeadlineEndsTheGrandchild: a Go deadline replaces `timeout`, and it must end the
// group — a resolver or manager descendant outliving the returned status would keep
// writing into a scratch the upgrade removes.
func TestDeadlineEndsTheGrandchild(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "grandchild")
	life := &fakeLifecycle{ctx: context.Background(), groups: map[int]bool{}}
	start := time.Now()
	outcome, err := runner{guard: life}.run(command{
		argv: []string{"sh", "-c", `sleep 60 & echo $! > "$1"; exec sleep 60`, "_", pidfile},
		// Files, not the runner's pipes: a surviving grandchild must not keep a pipe
		// open and mask the group question behind Wait's I/O copy.
		stdout: os.Stdout, stderr: os.Stderr,
		timeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("run returned after %s with status %d", time.Since(start), outcome.status)
	if outcome.status != timeoutStatus {
		t.Fatalf("status = %d, want %d", outcome.status, timeoutStatus)
	}
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	descendant := 0
	for _, character := range string(raw) {
		if character < '0' || character > '9' {
			continue
		}
		descendant = descendant*10 + int(character-'0')
	}
	if descendant == 0 {
		t.Fatalf("the grandchild pid is %q", raw)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(descendant, 0) != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the grandchild %d survived the deadline", descendant)
}

// TestRunnerStartsNothingAfterTheSignal: a child created after the ownership decision
// would be invisible to the handler's snapshot.
func TestRunnerStartsNothingAfterTheSignal(t *testing.T) {
	life := &fakeLifecycle{ctx: context.Background(), accepted: true, groups: map[int]bool{}}
	_, err := runner{guard: life}.run(command{argv: []string{"true"}})
	if !errors.Is(err, errCancelled) {
		t.Fatalf("a start after the signal returned %v", err)
	}
}
