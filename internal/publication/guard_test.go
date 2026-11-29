package publication

// The pre-publication lifecycle (#263): one ownership word, one signal owner before the
// transaction exists. These cases drive the decision directly (newGuard installs no
// process handler) so the window is named rather than raced.

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// waitFor polls until the predicate holds, then fails the test after a bounded wait.
func waitFor(t *testing.T, what string, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if predicate() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not happen", what)
}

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
	if state, ok := child.ProcessState.Sys().(syscall.WaitStatus); !ok || !state.Signaled() {
		t.Fatalf("the child was not ended by a signal: %v", child.ProcessState)
	}
	if err := syscall.Kill(-group, 0); err == nil {
		t.Fatalf("the child's process group %d survived the signal", group)
	}
}

// TestGuardEndsADescendantInTheChildGroup: a leader that was reaped must not take its
// group's descendants with it out of the guard's set. The group is signalled as a
// group, and the descendant is the subject — never the runner's own group.
func TestGuardEndsADescendantInTheChildGroup(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "descendant")
	guard := newGuard(GuardOptions{})
	statuses := make(chan int, 1)
	guard.exit = func(status int) { statuses <- status }
	child := exec.Command("sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "_", pidfile)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	group := child.Process.Pid
	guard.Track(group)
	waitFor(t, "the descendant pid file", func() bool { return fileExists(pidfile) })
	guard.handle(syscall.SIGTERM)
	if status := <-statuses; status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the signal reported status %d", status)
	}
	_ = child.Wait()
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	descendant := atoi(string(raw))
	waitFor(t, "the descendant to be gone", func() bool {
		return syscall.Kill(descendant, 0) != nil
	})
	if err := syscall.Kill(-group, 0); err == nil {
		t.Fatalf("the child's process group %d survived the signal", group)
	}
}

// TestGuardHandsTheTransactionTheOwnershipWord: the publication adopts the guard's
// channel, state and exit, and the guard's handler slot points at the transaction.
func TestGuardHandsTheTransactionTheOwnershipWord(t *testing.T) {
	guard := newGuard(GuardOptions{})
	transaction := &Transaction{}
	transaction.adopt(guard)
	release, adopted := guard.adopt(transaction)
	if !adopted {
		t.Fatal("the adoption lost to nothing")
	}
	if transaction.state != guard.state || transaction.number != guard.number ||
		transaction.interrupted != guard.interrupted || transaction.exited != guard.exited {
		t.Fatal("the transaction did not adopt the guard's signal state")
	}
	if release == nil {
		t.Fatal("the adoption returned no release")
	}
	guard.mu.Lock()
	owner := guard.owner
	guard.mu.Unlock()
	if owner == nil {
		t.Fatal("the guard kept the pre-publication outcome after the handover")
	}
}

// TestGuardForwardsASignalTheTransactionOwns: a signal that loses the ownership word to
// an adoption is forwarded into the transaction, which decides. The guard removes
// nothing and never exits.
func TestGuardForwardsASignalTheTransactionOwns(t *testing.T) {
	scratch := t.TempDir()
	guard := newGuard(GuardOptions{Scratch: scratch})
	guardExited := false
	guard.exit = func(int) { guardExited = true }
	transaction := &Transaction{Work: t.TempDir(), removeAll: os.RemoveAll, exit: func(int) {}}
	transaction.adopt(guard)
	if _, adopted := guard.adopt(transaction); !adopted {
		t.Fatal("the adoption lost to nothing")
	}
	guard.handle(syscall.SIGTERM)
	if guardExited {
		t.Fatal("the guard decided an outcome the transaction owns")
	}
	if _, err := os.Lstat(scratch); err != nil {
		t.Fatalf("the guard removed the scratch: %v", err)
	}
	if _, err := os.Lstat(transaction.Work); err == nil {
		t.Fatal("the transaction did not decide the forwarded signal")
	}
	select {
	case <-transaction.exited:
	default:
		t.Fatal("the transaction did not end after the forwarded signal")
	}
}

// TestGuardAdoptionLosesToAnAcceptedSignal: once the guard owns the word, an adoption
// cannot write; it waits for the guard's decision instead.
func TestGuardAdoptionLosesToAnAcceptedSignal(t *testing.T) {
	guard := newGuard(GuardOptions{Scratch: t.TempDir()})
	guard.phase.Store(phaseSignalAccepted)
	transaction := &Transaction{}
	transaction.adopt(guard)
	if _, adopted := guard.adopt(transaction); adopted {
		t.Fatal("the adoption won after a signal owned the word")
	}
	guard.mu.Lock()
	guard.decided = 128 + int(syscall.SIGTERM)
	guard.mu.Unlock()
	close(guard.exited)
	if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
		t.Fatalf("Await = %d, want the guard's decision", status)
	}
}

// TestGuardRefusesToStartAChildAfterTheSignal: a writer cannot create a child after the
// ownership decision, so nothing starts behind the kill.
func TestGuardRefusesToStartAChildAfterTheSignal(t *testing.T) {
	guard := newGuard(GuardOptions{})
	guard.phase.Store(phaseSignalAccepted)
	if _, ok := guard.Starting(); ok {
		t.Fatal("a child was allowed to start after the signal")
	}
}

// TestGuardStopsReadingTheOutcomeOnceThePublicationCommitted: a signal after the
// handover is the transaction's, and one after the stop is answered by the decided
// outcome rather than a second exit.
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

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func atoi(text string) int {
	value := 0
	for _, character := range text {
		if character < '0' || character > '9' {
			continue
		}
		value = value*10 + int(character-'0')
	}
	return value
}
