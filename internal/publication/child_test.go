package publication

// The shared child runner's own deadlines: a Go deadline replaces `timeout`, and it must
// end the child's whole process group, not one process. These cases ran in
// internal/dshwriter before the runner moved here (#253).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stubLifecycle is the runner's view of the pre-publication guard: a context, the
// ownership answer and the child set.
type stubLifecycle struct {
	ctx      context.Context
	accepted bool
	groups   map[int]bool
}

func (f *stubLifecycle) Context() context.Context { return f.ctx }
func (f *stubLifecycle) SignalAccepted() bool     { return f.accepted }
func (f *stubLifecycle) Starting() (func(), bool) { return func() {}, !f.accepted }
func (f *stubLifecycle) Track(group int)          { f.groups[group] = true }
func (f *stubLifecycle) Untrack(group int)        { delete(f.groups, group) }

// TestDeadlineEndsTheGrandchild: a Go deadline replaces `timeout`, and it must end the
// group — a resolver or manager descendant outliving the returned status would keep
// writing into a scratch the upgrade removes.
func TestDeadlineEndsTheGrandchild(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "grandchild")
	life := &stubLifecycle{ctx: context.Background(), groups: map[int]bool{}}
	start := time.Now()
	outcome, err := NewChildRunner(life).Run(ChildCommand{
		Argv: []string{"sh", "-c", `sleep 60 & echo $! > "$1"; exec sleep 60`, "_", pidfile},
		// Files, not the runner's pipes: a surviving grandchild must not keep a pipe
		// open and mask the group question behind Wait's I/O copy.
		Stdout: os.Stdout, Stderr: os.Stderr,
		Timeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("run returned after %s with status %d", elapsed, outcome.Status)
	if outcome.Status != ChildTimeoutStatus {
		t.Fatalf("status = %d, want %d", outcome.Status, ChildTimeoutStatus)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("a group that dies on TERM took %s, want well under the grace", elapsed)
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

// TestDeadlineGraceBoundsTheGroup: the leader exits on TERM but a descendant ignores
// it. The grace is the group's, so the run waits it out and then KILLs — measured, not
// left to be discovered.
func TestDeadlineGraceBoundsTheGroup(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "stubborn")
	life := &stubLifecycle{ctx: context.Background(), groups: map[int]bool{}}
	start := time.Now()
	outcome, err := NewChildRunner(life).Run(ChildCommand{
		Argv:    []string{"sh", "-c", `sh -c 'trap "" TERM; sleep 60' & echo $! > "$1"; exec sleep 60`, "_", pidfile},
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Timeout: 300 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status != ChildTimeoutStatus {
		t.Fatalf("status = %d, want %d", outcome.Status, ChildTimeoutStatus)
	}
	if elapsed < 4*time.Second {
		t.Fatalf("a TERM-ignoring descendant was killed after %s; the grace must bound the group", elapsed)
	}
	t.Logf("a TERM-ignoring descendant was ended after %s", elapsed)
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	stubborn, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && syscall.Kill(stubborn, 0) == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if syscall.Kill(stubborn, 0) == nil {
		t.Fatal("the TERM-ignoring descendant survived the KILL")
	}
}

// TestDeadlineGraceBoundsALeaderThatIgnoresTerm: the same bound applies to a leader that
// ignores TERM, so the two cases have one number rather than two.
func TestDeadlineGraceBoundsALeaderThatIgnoresTerm(t *testing.T) {
	life := &stubLifecycle{ctx: context.Background(), groups: map[int]bool{}}
	start := time.Now()
	outcome, err := NewChildRunner(life).Run(ChildCommand{
		Argv:    []string{"sh", "-c", `trap "" TERM; exec sleep 60`},
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Timeout: 300 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Status != ChildTimeoutStatus {
		t.Fatalf("status = %d, want %d", outcome.Status, ChildTimeoutStatus)
	}
	if elapsed < 4*time.Second {
		t.Fatalf("a TERM-ignoring leader was killed after %s; the grace must bound it", elapsed)
	}
	t.Logf("a TERM-ignoring leader was ended after %s", elapsed)
}

// TestRunnerStartsNothingAfterTheSignal: a child created after the ownership decision
// would be invisible to the handler's snapshot.
func TestRunnerStartsNothingAfterTheSignal(t *testing.T) {
	life := &stubLifecycle{ctx: context.Background(), accepted: true, groups: map[int]bool{}}
	_, err := NewChildRunner(life).Run(ChildCommand{Argv: []string{"true"}})
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("a start after the signal returned %v", err)
	}
}
