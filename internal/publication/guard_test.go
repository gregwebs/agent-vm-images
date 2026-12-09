package publication

// The pre-publication lifecycle (#263): one ownership word, one signal owner before the
// transaction exists. These cases drive the decision directly (newGuard installs no
// process handler) so the window is named rather than raced.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
// kills the child's process group and reports 128+N; the writer goroutine's Await then
// removes the invocation scratch in the tail. The handler itself removes nothing.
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
	// The handler owns no directory: the scratch is still there until the writer
	// goroutine runs the tail.
	if _, err := os.Lstat(scratch); err != nil {
		t.Fatalf("the handler removed the scratch: %v", err)
	}
	if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the signal reported status %d, want %d", status, 128+int(syscall.SIGTERM))
	}
	if status := <-statuses; status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the tail exited %d", status)
	}
	if _, err := os.Lstat(scratch); err == nil {
		t.Fatalf("the scratch %s survived the tail", scratch)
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
	// The preceding case's tail ignored the three signals for the life of this process,
	// and a child forked afterwards inherits SIG_IGN, so this descendant cannot take the
	// TERM; the case's subject is that the group is ended, and the KILL is what ends it.
	previous := terminationGrace
	terminationGrace = 300 * time.Millisecond
	defer func() { terminationGrace = previous }()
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
	if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the signal reported status %d", status)
	}
	if status := <-statuses; status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the tail exited with %d", status)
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
	// The transaction owns the outcome, so its tail removes the guard's registered
	// directories too: the owner and the work directory are one lifecycle's scratch.
	for _, directory := range []string{scratch, transaction.Work} {
		if _, err := os.Lstat(directory); err == nil {
			t.Fatalf("the transaction's tail kept %s", directory)
		}
	}
	select {
	case <-transaction.exited:
	default:
		t.Fatal("the transaction did not end after the forwarded signal")
	}
}

// TestTransactionSurvivesASignalBeforePreparation: forwarding must not reach a
// transaction whose callbacks preparation has not set. The field handover installs
// them, so the decision runs rather than panicking on a nil pointer.
func TestTransactionSurvivesASignalBeforePreparation(t *testing.T) {
	guard := newGuard(GuardOptions{Scratch: t.TempDir()})
	transaction := &Transaction{Work: t.TempDir()}
	transaction.adopt(guard)
	if transaction.removeAll == nil || transaction.exit == nil || transaction.copyFile == nil {
		t.Fatal("adoption left a callback nil before preparation")
	}
	status := -1
	transaction.exit = func(decided int) { status = decided }
	transaction.onSignal(syscall.SIGTERM)
	if status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the pre-preparation signal decided %d", status)
	}
	if _, err := os.Lstat(transaction.Work); err == nil {
		t.Fatal("the decided transaction kept its work directory")
	}
}

// TestGuardAdoptedPreparationFailureIsReported: a preparation failure while a guard is
// live is the guard's decision: the transaction does not remove or exit on its own, the
// line is printed as the decision's report, and a later signal changes nothing.
func TestGuardAdoptedPreparationFailureIsReported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	owner := t.TempDir()
	guard := newGuard(GuardOptions{Scratch: owner})
	statuses := make(chan int, 2)
	guard.exit = func(status int) { statuses <- status }
	transaction := &Transaction{Work: filepath.Join(file, "work"), exit: func(int) {}}
	transaction.adopt(guard)
	if status := transaction.Run(""); status != 1 {
		t.Fatalf("a failed preparation returned %d", status)
	}
	if status := <-statuses; status != 1 {
		t.Fatalf("the guard's decision exited %d, want 1", status)
	}
	// The decision is taken; a signal arriving now is answered by it.
	guard.handle(syscall.SIGTERM)
	select {
	case status := <-statuses:
		t.Fatalf("a signal after the decision exited the process again with %d", status)
	default:
	}
}

// TestGuardForwardsAfterEndingRetainedGroups: a child that exited leaving a descendant
// keeps its group; a transaction-owned signal must end that group before the handover.
func TestGuardForwardsAfterEndingRetainedGroups(t *testing.T) {
	// A previous case's tail ignored the three signals for the life of this process, and
	// a child forked afterwards inherits SIG_IGN, so it cannot take the TERM and the KILL
	// is what ends it. The grace is shortened so the case's subject -- the forwarded
	// signal ending a retained descendant group -- is what the time is spent on.
	previous := terminationGrace
	terminationGrace = 500 * time.Millisecond
	defer func() { terminationGrace = previous }()
	pidfile := filepath.Join(t.TempDir(), "descendant")
	child := exec.Command("sh", "-c", `sleep 60 & echo $! > "$1"`, "_", pidfile)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	group := child.Process.Pid
	if err := child.Wait(); err != nil {
		t.Fatalf("the leader did not exit: %v", err)
	}
	waitFor(t, "the descendant pid file", func() bool { return fileExists(pidfile) })
	raw, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	descendant := atoi(string(raw))
	guard := newGuard(GuardOptions{})
	guard.Track(group)
	guard.exit = func(int) { t.Error("the guard decided a transaction-owned signal") }
	transaction := &Transaction{Work: t.TempDir(), removeAll: os.RemoveAll, exit: func(int) {}}
	transaction.adopt(guard)
	if _, adopted := guard.adopt(transaction); !adopted {
		t.Fatal("the adoption lost to nothing")
	}
	guard.handle(syscall.SIGTERM)
	waitFor(t, "the descendant to be gone after the forwarded signal", func() bool {
		return syscall.Kill(descendant, 0) != nil
	})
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
	guard.closeExited()
	statuses := make(chan int, 1)
	guard.exit = func(status int) { statuses <- status }
	if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
		t.Fatalf("Await = %d, want the guard's decision", status)
	}
	if status := <-statuses; status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the tail exited %d, want the guard's decision", status)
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
	guard.stop()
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

// TestRecordBeforeKillStopsACommit is the ordering witness: a handler records the
// transaction's signal before it ends the children, so a publication that resumes
// during the grace cannot commit. It holds a real copy window open, delivers the
// signal through Guard.handle, and asserts 143 with the source restored.
//
// The subject is the child's own wait status, recorded by a reaper goroutine. `kill
// -pgid 0` is not the subject: on Linux an unreaped zombie leader keeps the probe
// succeeding, so a TERM-default child used to pass on Linux while proving nothing
// about the ordering. A TERM-ignoring child can only end by the KILL that follows the
// grace, which follows the release of the copy window; anything else is a failure.
func TestRecordBeforeKillStopsACommit(t *testing.T) {
	previous := terminationGrace
	terminationGrace = 500 * time.Millisecond
	defer func() { terminationGrace = previous }()

	root := t.TempDir()
	destination := filepath.Join(root, "file")
	if err := os.WriteFile(destination, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	request := Request{
		Prefix:   "test: ",
		Root:     root,
		TempRoot: t.TempDir(),
		Files:    []Staged{{Path: "file", Raw: []byte("new\n")}},
	}
	guard := newGuard(GuardOptions{Scratch: t.TempDir()})
	// A tracked group that ignores TERM, so the grace is what the handler spends its
	// time on. It writes a marker only after the trap is installed: the test waits for
	// that, and asserts the group is still alive when the copy window is released.
	ready := filepath.Join(t.TempDir(), "stubborn-ready")
	stubborn := exec.Command("sh", "-c", `trap "" TERM; : > "$1"; exec sleep 60`, "_", ready)
	stubborn.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := stubborn.Start(); err != nil {
		t.Fatal(err)
	}
	group := stubborn.Process.Pid
	guard.Track(group)
	// One wait, in the reaper: the child's exit is observable as an event and as a
	// wait status, which is what the ordering is about. `ProcessState` is written
	// before `exited` is closed, so every read below is ordered after the write.
	exited := make(chan struct{})
	var waitStatus syscall.WaitStatus
	go func() {
		_ = stubborn.Wait()
		if state, ok := stubborn.ProcessState.Sys().(syscall.WaitStatus); ok {
			waitStatus = state
		}
		close(exited)
	}()
	defer func() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		<-exited
	}()
	waitFor(t, "the child to be ready", func() bool { return fileExists(ready) })

	transaction := request.transaction(t.TempDir())
	transaction.adopt(guard)
	statuses := make(chan int, 2)
	transaction.exit = func(status int) { statuses <- status }
	copied := make(chan struct{})
	release := make(chan struct{})
	transaction.hook = func(at window, index int) {
		if at == windowCopy && index == 0 {
			close(copied)
			<-release
		}
	}
	// The publication resumes exactly while the handler is inside the grace, after its
	// TERM and before its KILL: the window the ordering exists for.
	guard.terminationHook = func() {
		// TERM has been sent. A child that takes it exits within a millisecond; the
		// subject is one that is still alive after a settle interval and through the
		// release of the copy window, which is inside the grace. The question is asked
		// of the child's own exit, not of a group probe a zombie can satisfy.
		settle := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(settle) {
			select {
			case <-exited:
				t.Errorf("the tracked child exited before the copy window was released (status %v)", waitStatus)
				close(release)
				return
			default:
			}
			time.Sleep(10 * time.Millisecond)
		}
		close(release)
	}
	done := make(chan struct{})
	go func() {
		transaction.Run("")
		close(done)
	}()
	<-copied
	handler := make(chan struct{})
	go func() {
		guard.handle(syscall.SIGTERM)
		close(handler)
	}()
	// The hook releases the copy window; the handler continues through its grace. With
	// the record before the kill the publication must lose the commit and wait.
	<-handler
	<-done
	close(statuses)
	seen := []int{}
	for status := range statuses {
		seen = append(seen, status)
	}
	if len(seen) != 1 || seen[0] != 128+int(syscall.SIGTERM) {
		t.Fatalf("statuses = %v, want only %d", seen, 128+int(syscall.SIGTERM))
	}
	raw, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "old\n" {
		t.Fatalf("the destination committed during the grace: %q", raw)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the tracked child did not exit after the handler's KILL")
	}
	// The child can only have ended by the KILL that follows the grace: TERM was
	// ignored, and the grace only ends after the copy window was released.
	if !waitStatus.Signaled() || waitStatus.Signal() != syscall.SIGKILL {
		t.Fatalf("the tracked child ended by %v, want the KILL after the grace", waitStatus)
	}
	if err := syscall.Kill(-group, 0); err == nil {
		t.Fatal("the TERM-ignoring group survived the handler's KILL")
	}
}

// TestGuardRemovesRegisteredScratch: the work directory is created and registered in
// one operation, so a guard-owned signal removes it with the owner scratch. The work
// directory is deliberately outside the owner; both exist before the signal.
func TestGuardRemovesRegisteredScratch(t *testing.T) {
	owner := t.TempDir()
	guard := newGuard(GuardOptions{Scratch: owner})
	work, err := guard.NewScratch(t.TempDir(), "pin-publish.")
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{owner, work} {
		if _, err := os.Lstat(directory); err != nil {
			t.Fatalf("%s was not created", directory)
		}
	}
	statuses := make(chan int, 1)
	guard.exit = func(status int) { statuses <- status }
	guard.handle(syscall.SIGTERM)
	if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the signal reported %d", status)
	}
	if status := <-statuses; status != 128+int(syscall.SIGTERM) {
		t.Fatalf("the tail exited with %d", status)
	}
	for _, directory := range []string{owner, work} {
		if _, err := os.Lstat(directory); err == nil {
			t.Fatalf("%s survived the tail", directory)
		}
	}
}

// TestNewScratchRefusesAfterTheSignal: a signal that owns the run has already
// snapshotted the scratch set, so a directory created after that would be orphaned;
// creation is refused instead, and no second removal pass exists.
func TestNewScratchRefusesAfterTheSignal(t *testing.T) {
	guard := newGuard(GuardOptions{})
	statuses := make(chan int, 1)
	guard.exit = func(status int) { statuses <- status }
	parent := t.TempDir()
	// A real accept, not a hand-written state word: the accept moves the phase word and
	// leaves the outcome state at running, which is the state a state-word check reads
	// (probe B).
	guard.handle(syscall.SIGTERM)
	if !guard.SignalAccepted() {
		t.Fatal("the accept did not move the ownership word")
	}
	if _, err := guard.NewScratch(parent, "pin-publish."); err == nil {
		t.Fatal("a scratch was created after the signal owned the run")
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("the refused creation left %d entries", len(entries))
	}
	if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
		t.Fatalf("Await = %d", status)
	}
}

// TestTheTailDrainsAPendingSignal: the commit's exit path stops delivery, joins the
// watch and handles a buffered signal synchronously. The group is ended and the
// committed outcome is not overridden.
func TestTheTailDrainsAPendingSignal(t *testing.T) {
	previous := terminationGrace
	terminationGrace = 300 * time.Millisecond
	defer func() { terminationGrace = previous }()
	guard := newGuard(GuardOptions{Scratch: t.TempDir()})
	// The publication already committed: the phase is the transaction's and the outcome
	// word is committed, so the drained signal must not take it.
	guard.phase.Store(phaseTransaction)
	guard.state.Store(int32(stateCommitted))
	statuses := make(chan int, 1)
	guard.exit = func(status int) { statuses <- status }
	ready := filepath.Join(t.TempDir(), "ready")
	child := exec.Command("sh", "-c", `trap "" TERM; : > "$1"; exec sleep 60`, "_", ready)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	group := child.Process.Pid
	guard.Track(group)
	defer func() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		_ = child.Wait()
	}()
	waitFor(t, "the TERM-ignoring child to be ready", func() bool { return fileExists(ready) })
	guard.signals <- syscall.SIGTERM
	waited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(waited)
	}()
	guard.tail(guard.exit, 0, nil, true)
	if status := <-statuses; status != 0 {
		t.Fatalf("the tail exited %d, want the committed 0", status)
	}
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		t.Fatal("the buffered signal did not end the group")
	}
	if err := syscall.Kill(-group, 0); err == nil {
		t.Fatal("the buffered signal left the group alive")
	}
}

// TestASignalAfterNotificationsStopKeepsTheDecidedStatus re-executes this test binary.
// The child decides its status, and the substituted exit sends SIGTERM to the process
// after the tail's stop and before os.Exit. Stop alone restores the default action, so
// the child dies by signal 15 over a decided 0 or 1 (probe D: 5/5 on darwin and Linux);
// the stop's Ignore keeps the decided status.
func TestASignalAfterNotificationsStopKeepsTheDecidedStatus(t *testing.T) {
	if path := os.Getenv("GUARD_AFTER_STOP_CHILD"); path != "" {
		afterStopChild(t, path)
		return
	}
	for _, path := range []string{"commit", "decided"} {
		want := 0
		if path == "decided" {
			want = 1
		}
		command := exec.Command(os.Args[0], "-test.run=TestASignalAfterNotificationsStopKeepsTheDecidedStatus")
		command.Env = append(os.Environ(), "GUARD_AFTER_STOP_CHILD="+path,
			"GUARD_AFTER_STOP_DIR="+t.TempDir())
		var output bytes.Buffer
		command.Stdout = &output
		command.Stderr = &output
		err := command.Run()
		status := 0
		if err != nil {
			exit, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatalf("%s: running the child: %v\n%s", path, err, output.String())
			}
			if wait, ok := exit.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
				t.Fatalf("%s: the child died by signal %v over a decided %d:\n%s", path,
					wait.Signal(), want, output.String())
			}
			status = exit.ExitCode()
		}
		if status != want {
			t.Fatalf("%s: the child exited %d, want the decided %d:\n%s", path, status,
				want, output.String())
		}
	}
}

// afterStopChild is the child half of TestASignalAfterNotificationsStopKeepsTheDecidedStatus.
func afterStopChild(t *testing.T, path string) {
	directory := os.Getenv("GUARD_AFTER_STOP_DIR")
	owner := filepath.Join(directory, "owner")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	guard := StartGuard(GuardOptions{Scratch: owner})
	// The exit runs after the tail's stop. A signal sent then must not kill the process:
	// the decided status is what the caller reads.
	signalThenExit := func(status int) {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(200 * time.Millisecond)
		os.Exit(status)
	}
	switch path {
	case "decided":
		guard.exit = signalThenExit
		guard.Conclude(1, nil, nil)
	case "commit":
		root := filepath.Join(directory, "root")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "file"), []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		request := Request{
			Prefix:   "child: ",
			Root:     root,
			TempRoot: directory,
			Files:    []Staged{{Path: "file", Raw: []byte("new\n")}},
		}
		request.publishWithGuard(guard, func(transaction *Transaction) {
			transaction.exit = signalThenExit
		})
	default:
		t.Fatalf("unknown child path %q", path)
	}
	t.Fatal("the publication returned instead of exiting the process")
}

// TestASignalDuringDecidedCleanupKeepsTheDecidedStatus is the A2 window: the writer has
// decided 1 and the tail is removing the scratch when the signal arrives. The ownership
// comparison runs before any cleanup, so the handler loses it and may only end groups;
// with the comparison after the cleanup the handler would report 143 over the decided 1.
func TestASignalDuringDecidedCleanupKeepsTheDecidedStatus(t *testing.T) {
	previous := terminationGrace
	terminationGrace = 200 * time.Millisecond
	defer func() { terminationGrace = previous }()
	owner := t.TempDir()
	guard := newGuard(GuardOptions{Scratch: owner})
	exits := make(chan int, 2)
	guard.exit = func(status int) { exits <- status }
	removing := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	guard.removeAll = func(path string) error {
		once.Do(func() {
			close(removing)
			<-release
		})
		return os.RemoveAll(path)
	}
	// A tracked group gives the losing handler work that is still its own: it ends the
	// group and changes no status.
	child := exec.Command("sh", "-c", `trap "" TERM; exec sleep 60`)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	group := child.Process.Pid
	guard.Track(group)
	defer func() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		_ = child.Wait()
	}()
	go func() { guard.Conclude(1, nil, nil) }()
	<-removing
	handler := make(chan struct{})
	go func() {
		guard.handle(syscall.SIGTERM)
		close(handler)
	}()
	// The handler loses the ownership word; it must not choose a status or exit.
	time.Sleep(100 * time.Millisecond)
	close(release)
	<-handler
	select {
	case status := <-exits:
		if status != 1 {
			t.Fatalf("the cleanup signal decided %d, want the decided 1", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tail did not exit")
	}
	select {
	case extra := <-exits:
		t.Fatalf("a second exit %d: the losing handler ended the process too", extra)
	default:
	}
}

// TestTailEndsGroupsBeforeRemoval (O1): a tracked child that ignores TERM and recreates
// the owner keeps it alive when the tail removes before it ends the groups. With the
// groups ended first, the removal is the last write to that path.
func TestTailEndsGroupsBeforeRemoval(t *testing.T) {
	previous := terminationGrace
	terminationGrace = 300 * time.Millisecond
	defer func() { terminationGrace = previous }()
	owner := t.TempDir()
	guard := newGuard(GuardOptions{Scratch: owner})
	guard.exit = func(int) {}
	child := exec.Command("sh", "-c",
		`trap "" TERM; while :; do mkdir -p "$1"; : > "$1/entry"; sleep 0.02; done`, "_", owner)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	group := child.Process.Pid
	guard.Track(group)
	defer func() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
		_ = child.Wait()
	}()
	waitFor(t, "the child to write into the owner", func() bool {
		return fileExists(filepath.Join(owner, "entry"))
	})
	if status := guard.Conclude(0, nil, nil); status != 0 {
		t.Fatalf("the tail exited %d", status)
	}
	if _, err := os.Lstat(owner); err == nil {
		entries, _ := os.ReadDir(owner)
		t.Fatalf("the owner survived the tail with %d entries: the groups were ended after the removal",
			len(entries))
	}
}

// TestPrePublicationSignalNeverRacesTheWriter (O6): the writer goroutine is the only
// remover. A signal accepted while the writer is inside an in-process segment records the
// decision and stops the children; it removes nothing, so the directory a writer is still
// writing into cannot be recreated behind a removal (probe E2: the old handler left the
// owner behind in 16/20 darwin and 17/20 Linux runs). The writer's Await then removes
// once, after the writer has stopped.
//
// `keep` is the witness that the handler removed nothing: the writer never writes it, so
// a removal by the handler leaves it gone.
func TestPrePublicationSignalNeverRacesTheWriter(t *testing.T) {
	for run := 0; run < 20; run++ {
		owner := t.TempDir()
		keep := filepath.Join(owner, "keep")
		if err := os.WriteFile(keep, []byte("keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		guard := newGuard(GuardOptions{Scratch: owner})
		guard.exit = func(int) {}
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			for !guard.SignalAccepted() {
				// One in-process segment: writes with no child and no guard call, which no
				// "stop work" can interrupt.
				expiry := time.Now().Add(100 * time.Millisecond)
				for time.Now().Before(expiry) {
					_ = os.MkdirAll(filepath.Join(owner, "segment"), 0o755)
					_ = os.WriteFile(filepath.Join(owner, "segment", "entry"), []byte("x"), 0o644)
				}
			}
		}()
		waitFor(t, "the writer's first write", func() bool {
			return fileExists(filepath.Join(owner, "segment", "entry"))
		})
		guard.handle(syscall.SIGTERM)
		<-writerDone
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("run %d: the handler removed the owner while the writer was inside a segment: %v",
				run, err)
		}
		if status := guard.Await(); status != 128+int(syscall.SIGTERM) {
			t.Fatalf("run %d: Await = %d", run, status)
		}
		if _, err := os.Lstat(owner); err == nil {
			t.Fatalf("run %d: the owner survived the writer's removal", run)
		}
	}
}

// TestRemovalOpensAReadOnlyModuleCache: the Go module cache makes every directory it
// extracts read-only (0555), and `os.RemoveAll` reports permission denied on it, so a
// signal during staging would leave the owner. The guard's removal opens exactly that
// mode. A 0500 directory is not opened: its failed removal is the #138 line P6 witnesses.
func TestRemovalOpensAReadOnlyModuleCache(t *testing.T) {
	if os.Geteuid() == 0 {
		// root removes a 0555 tree without opening it, so the subject cannot exist. The
		// capability is still exercised on the developer host and in the darwin contract.
		t.Skip("root does not hit the permission the module cache's mode creates")
	}
	root := filepath.Join(t.TempDir(), "cache")
	module := filepath.Join(root, "example.com@v1.0.0")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module example.com\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{module, root} {
		if err := os.Chmod(directory, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(root); err == nil {
		t.Fatal("the premise: os.RemoveAll removed a 0555 tree")
	}
	if err := removeTree(root); err != nil {
		t.Fatalf("the module cache could not be removed: %v", err)
	}
	if _, err := os.Lstat(root); err == nil {
		t.Fatal("the module cache survived the removal")
	}
}

// TestARemovalThatCannotBeVerifiedIsNamed: an Lstat that fails with anything but "does
// not exist" is not evidence that a directory is gone. An unreadable parent (EACCES, or
// ENOTDIR for a file used as one) used to read as a removed directory; a removal claimed
// done and unverifiable is named.
func TestARemovalThatCannotBeVerifiedIsNamed(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stderrPath := filepath.Join(t.TempDir(), "stderr")
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	removeVerified(func(string) error { return nil }, filepath.Join(parent, "child"),
		"owner scratch", "test: ", stderr)
	if err := stderr.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "owner scratch cleanup could not be verified") {
		t.Fatalf("an unverifiable removal was not named: %q", raw)
	}
}

// TestCommitRemovalSurvivesASignal re-executes this test binary: the child commits a
// publication, slows its removal, signals itself during it, and must exit with the
// decided 0, both scratch directories removed, and the tracked group ended. A commit
// that stops notifications before its removal dies by the default action here.
func TestCommitRemovalSurvivesASignal(t *testing.T) {
	if os.Getenv("GUARD_REMOVAL_CHILD") == "1" {
		commitRemovalChild(t)
		return
	}
	directory := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=TestCommitRemovalSurvivesASignal")
	command.Env = append(os.Environ(), "GUARD_REMOVAL_CHILD=1", "GUARD_REMOVAL_DIR="+directory)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	err := command.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("the child exited %d, want the decided 0 (a default-action signal is the regression):\n%s",
			exit.ExitCode(), output.String())
	}
	if err != nil {
		t.Fatalf("running the child: %v\n%s", err, output.String())
	}
	for _, name := range []string{"owner"} {
		if _, err := os.Lstat(filepath.Join(directory, name)); err == nil {
			t.Fatalf("%s survived the commit's removal", name)
		}
	}
	entries, err := os.ReadDir(filepath.Join(directory, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "pin-publish.") {
			t.Fatalf("the work directory %s survived the commit's removal", entry.Name())
		}
	}
	raw, err := os.ReadFile(filepath.Join(directory, "root", "file"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "new\n" {
		t.Fatalf("the committed destination is %q", raw)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(mustRead(t, filepath.Join(directory, "stubborn.pid")))))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the tracked group %d survived the signal during removal", pid)
}

// commitRemovalChild is the child half of TestCommitRemovalSurvivesASignal.
func commitRemovalChild(t *testing.T) {
	directory := os.Getenv("GUARD_REMOVAL_DIR")
	root := filepath.Join(directory, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	owner := filepath.Join(directory, "owner")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	guard := StartGuard(GuardOptions{Scratch: owner})
	terminationGrace = 500 * time.Millisecond
	pidfile := filepath.Join(directory, "stubborn.pid")
	stubborn := exec.Command("sh", "-c", `trap "" TERM; echo $$ > "$1"; exec sleep 60`, "_", pidfile)
	stubborn.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := stubborn.Start(); err != nil {
		t.Fatal(err)
	}
	// The commit's tail ends the group before the removal, so the pid file must exist
	// before the publication starts: the subject is a signal during the removal, not a
	// race with the shell that writes the file.
	waitFor(t, "the stubborn child's pid file", func() bool { return fileExists(pidfile) })
	guard.Track(stubborn.Process.Pid)
	tmp := filepath.Join(directory, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	work, err := guard.NewScratch(tmp, "pin-publish.")
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		Prefix:   "child: ",
		Root:     root,
		TempRoot: filepath.Join(directory, "tmp"),
		Files:    []Staged{{Path: "file", Raw: []byte("new\n")}},
	}
	transaction := request.transaction(work)
	transaction.adopt(guard)
	// The commit's removal is the guard's now, so the slow seam is there, and the signal
	// is sent only once the removal has started: the window is named, not timed.
	removing := make(chan struct{})
	guard.removeAll = func(path string) error {
		select {
		case removing <- struct{}{}:
		default:
		}
		time.Sleep(200 * time.Millisecond)
		return os.RemoveAll(path)
	}
	go func() {
		<-removing
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
	transaction.Run(owner)
	t.Fatal("Run returned instead of ending the process")
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
