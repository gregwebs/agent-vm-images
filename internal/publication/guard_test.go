package publication

// The pre-publication lifecycle (#263): one signal owner before the transaction
// exists. These cases drive the decision directly (newGuard installs no process
// handler) so the window is named rather than raced.

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestGuardSignalEndsTheChildGroupAndRemovesTheScratch: a signal while a child runs
// kills the child's process group, removes the invocation scratch and reports 128+N.
func TestGuardSignalEndsTheChildGroupAndRemovesTheScratch(t *testing.T) {
	scratch := t.TempDir()
	guard := newGuard(GuardOptions{Scratch: scratch})
	statuses := make(chan int, 1)
	guard.exit = func(status int) { statuses <- status }
	child := exec.Command("sleep", "30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	group := child.Process.Pid
	guard.Track(group)
	guard.handle(syscall.SIGTERM)
	select {
	case status := <-statuses:
		if status != 128+int(syscall.SIGTERM) {
			t.Fatalf("the signal reported status %d, want %d", status, 128+int(syscall.SIGTERM))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the guard did not end the process")
	}
	if _, err := os.Lstat(scratch); err == nil {
		t.Fatalf("the scratch %s survived the signal", scratch)
	}
	// Reap before asking whether the group is gone: an unreaped child is a zombie, and
	// `kill -0` on a zombie's group still succeeds.
	_ = child.Wait()
	status, ok := child.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() {
		t.Fatalf("the child was not ended by a signal: %v", child.ProcessState)
	}
	// The group is gone, not only the leader: a signal to the pid alone would leave a
	// manager's own children running.
	if err := syscall.Kill(-group, 0); err == nil {
		t.Fatalf("the child's process group %d survived the signal", group)
	}
}

// TestGuardHandsItsOneStateWordToTheTransaction: the publication adopts the guard's
// channel, state and exit rather than installing a second notification, so one
// accept decides the run.
func TestGuardHandsItsOneStateWordToTheTransaction(t *testing.T) {
	guard := newGuard(GuardOptions{})
	transaction := &Transaction{}
	transaction.adopt(guard)
	guard.adopt(transaction)
	if transaction.state != guard.state || transaction.number != guard.number ||
		transaction.interrupted != guard.interrupted || transaction.exited != guard.exited {
		t.Fatal("the transaction did not adopt the guard's signal state")
	}
	guard.mu.Lock()
	owner := guard.owner
	guard.mu.Unlock()
	if owner == nil {
		t.Fatal("the guard kept the pre-publication outcome after the handover")
	}
}

// TestGuardStopsReadingTheOutcomeOnceThePublicationCommitted: a signal after the
// handover is the transaction's, and one after the commit is answered with the decided
// status rather than a second exit.
func TestGuardStopsReadingTheOutcomeOnceThePublicationCommitted(t *testing.T) {
	guard := newGuard(GuardOptions{Scratch: t.TempDir()})
	exits := 0
	guard.exit = func(int) { exits++ }
	guard.Stop()
	guard.handle(syscall.SIGTERM)
	if exits != 0 {
		t.Fatalf("a stopped guard ended the process %d times", exits)
	}
	if _, err := os.Lstat(guard.options.Scratch); err != nil {
		t.Fatalf("a stopped guard removed the scratch: %v", err)
	}
}
