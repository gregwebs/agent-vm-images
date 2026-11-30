package publication

// The pre-publication lifecycle: one signal owner from before the first child to
// the exit (#263).
//
// A writer that stages through children and then publishes in-process runs for
// minutes before the transaction exists. The transaction's own windows begin at
// its first stage write, so a signal that arrives while a child is running has no
// owner — and a second `signal.Notify` in the writer would be two owners for one
// process. Guard is that earlier owner: it installs the process's one notification,
// ends every child process group and removes the invocation scratch on a signal
// (128+N, sources untouched), and hands the same state word, channel and handler
// slot to the Transaction when the publication begins.
//
// # Accept, stop work, decide
//
// The three steps are ordered and each one is what makes the next safe. A handler
// first marks a termination in progress, then records the signal in the transaction
// (CAS its outcome word to accepted and close its interrupted channel), then ends the
// child groups, and only then lets the transaction roll back and end. Recording before
// the kill is what keeps a publication from committing during the grace: its commit
// loses the word the record took. A commit that won the word before the record still
// waits for the termination to finish before it exits, so no status is reported while a
// KILL is pending.
//
// # The exit path
//
// A commit is the one path that can race a signal at exit, and it does not snapshot a
// "terminating" flag. Removal of the scratch happens with notifications live, so a
// signal during it is answered by the losing handler (it kills the groups and changes no
// status) rather than by the default action, and the removal completes. Then
// FinishBeforeExit ends delivery with `signal.Stop`, joins the watch goroutine, and
// drains one already-buffered signal synchronously; the decided status stands.
//
// The signals channel has capacity one and `os/signal` sends to it without blocking, so a
// second signal that arrives before the watch reads the first is dropped by the runtime,
// not queued and not a sender stall. The drain at exit therefore reads at most one, and a
// signal that arrives while notifications are live is either handled by the watch or is
// the one the drain handles. This is why the exit path needs one drain rather than a
// loop, and why it must not stop notifications before the removal.
//
// # Which owner decides is its own word
//
// The publication's outcome state adjudicates *what* the process reports; it cannot
// also adjudicate *who* reports it, because the loser must not act at all. A second
// word does that: a signal handler CompareAndSwaps `phaseChild → phaseSignalAccepted`
// and a publication's adoption CompareAndSwaps `phaseChild → phaseTransaction`, so
// exactly one wins. A handler that loses forwards the signal to the transaction's own
// handler and returns; it removes nothing, kills nothing and never exits. An adoption
// that loses waits for the handler's decision. Neither path reads the owner and then
// acts on it later: the atomic word is the decision, and the mutex only guards the
// owner slot and the child set.
//
// # Children
//
// A child is registered before it can do any work, and a start in progress is counted
// so a signal cannot snapshot the child set between `Start` and `Track`. The snapshot
// and the group signal (TERM) happen under one lock; the grace bounds the group, not
// one leader — after the grace a KILL ends whatever is left, whether the leader or a
// descendant ignored TERM. A group is dropped only once `kill -pgid 0` says it is empty
// at that moment.
//
// That probe is existence, not identity: if a group's last member exits after the probe
// and before a later signal, the numeric PGID can be reused and the signal would reach
// an unrelated group. The window is bounded by the run, no child starts after the
// ownership decision, and the alternative (assuming emptiness) would leave a live
// descendant unkillable. This is stated as the residual risk rather than claimed away.

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// GuardOptions is what a writer must name before it starts its first child.
type GuardOptions struct {
	// Prefix is the writer's diagnostic prefix on the interruption lines, the same
	// prefix the publication uses.
	Prefix string
	// Stderr receives those lines; the signal handler writes them.
	Stderr *os.File
	// Scratch is the invocation directory removed on a signal. It is this program's
	// own, so no handover marker is needed: nothing outside the process can name it.
	Scratch string
}

// The ownership word: exactly one of the guard's accept and the publication's adoption
// moves it out of phaseChild.
const (
	phaseChild int32 = iota
	phaseSignalAccepted
	phaseTransaction
)

// Guard owns the process's one signal notification and, until a publication adopts
// it, the pre-publication outcome.
type Guard struct {
	options GuardOptions

	signals   chan os.Signal
	done      chan struct{}
	watchDone chan struct{}
	watching  bool
	phase     atomic.Int32

	// The publication's own state, created here so the two owners share one word.
	state       *atomic.Int32
	number      *atomic.Int32
	interrupted chan struct{}
	exited      chan struct{}
	decided     int

	// hook is the fixture build's seam before the adoption adjudication. It is nil in
	// every shipped run: only the `example_fixture` file sets it (seam_example_fixture.go).
	hook func()

	context context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	cond    *sync.Cond
	owner   *Transaction
	stopped bool
	ending  bool
	// terminating is set before the ownership word is adjudicated and cleared after
	// the groups are ended. A committing transaction waits for the clear, so a KILL
	// is never still pending when the process exits.
	terminating     bool
	terminationDone chan struct{}
	// scratchDirs are directories this lifecycle must remove on a signal besides the
	// invocation scratch: the publication's own work directory is created after the
	// guard starts, so it is registered rather than assumed to be inside the owner.
	scratchDirs []string
	// terminationHook is a test's seam at the start of the group grace: it is nil in
	// every production run, and it lets a case release a copy window exactly while the
	// handler is inside the kill.
	terminationHook func()
	// starting counts children between `Starting` and `Track`; the handler waits for
	// it to reach zero before it snapshots, so a just-started group is never missed.
	starting int
	// children are the process groups a signal must end. A group is dropped only when
	// `kill -pgid 0` says it is empty at that moment; see the residual risk stated at
	// Untrack.
	children map[int]struct{}

	removeAll func(string) error
	exit      func(int)
}

// StartGuard installs the process's one notification and returns its owner.
func StartGuard(options GuardOptions) *Guard {
	guard := newGuard(options)
	guard.install()
	return guard
}

// newGuard builds the state without touching the process's signal disposition, so a
// test can drive the pre-publication decision at a named moment instead of racing a
// delivered signal.
func newGuard(options GuardOptions) *Guard {
	guard := &Guard{
		options:     options,
		signals:     make(chan os.Signal, 1),
		done:        make(chan struct{}),
		watchDone:   make(chan struct{}),
		state:       new(atomic.Int32),
		number:      new(atomic.Int32),
		interrupted: make(chan struct{}),
		exited:      make(chan struct{}),
		children:    map[int]struct{}{},
		removeAll:   os.RemoveAll,
		exit:        os.Exit,
	}
	guard.cond = sync.NewCond(&guard.mu)
	guard.context, guard.cancel = context.WithCancel(context.Background())
	return guard
}

// install is the process's one `signal.Notify`. Nothing else in this program installs
// one; the publication adopts this channel rather than asking for a second.
func (g *Guard) install() {
	g.watching = true
	signal.Notify(g.signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go g.watch()
}

// Context is cancelled when a signal is accepted before publication. Every child is
// started with it, so ending the run does not depend on the writer noticing.
func (g *Guard) Context() context.Context { return g.context }

// SignalAccepted reports that the guard owns the outcome. A writer that sees it must
// not decide a status; it waits for Await.
func (g *Guard) SignalAccepted() bool { return g.phase.Load() == phaseSignalAccepted }

// Await waits for the owner's decision and returns its status. A guard that owns the
// outcome sets it before it closes `exited`; a transaction that owns it never reaches
// this call because its adoption succeeded.
func (g *Guard) Await() int {
	<-g.exited
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.decided
}

// Starting marks a child that is about to start. The returned function must be called
// once it is tracked (or once the start failed). A guard that has already accepted a
// signal refuses the start, so no child is created after the decision.
func (g *Guard) Starting() (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.phase.Load() != phaseChild || g.ending || g.owner != nil {
		return nil, false
	}
	g.starting++
	return func() {
		g.mu.Lock()
		g.starting--
		if g.starting == 0 {
			g.cond.Broadcast()
		}
		g.mu.Unlock()
	}, true
}

// NewScratch creates a directory and registers it for removal in one operation. A
// caller that created the directory first and registered it afterwards would leave an
// interval a guard-owned signal can remove the owner in while the new directory is
// still unknown; creation and registration happen under the same lock, so there is no
// such interval to schedule into.
func (g *Guard) NewScratch(parent, prefix string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	// A signal owns the run and its removal pass has already snapshotted the scratch
	// set; a directory created now would be orphaned. Refusing is the whole rule: there
	// is no second removal pass to add.
	if g.state.Load() != int32(stateRunning) {
		return "", fmt.Errorf("the run's signal already owns the outcome")
	}
	work, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", err
	}
	if absolute, err := filepath.Abs(work); err == nil {
		work = absolute
	}
	g.scratchDirs = append(g.scratchDirs, work)
	return work, nil
}

// beginTermination marks a kill in progress; waitTermination waits for it to finish.
func (g *Guard) beginTermination() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.terminating {
		return
	}
	g.terminating = true
	g.terminationDone = make(chan struct{})
}

// finishTermination releases a commit waiting on the kill.
func (g *Guard) finishTermination() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.terminating {
		return
	}
	g.terminating = false
	close(g.terminationDone)
	g.terminationDone = nil
}

// waitTermination waits for a kill that is in progress. It returns at once when no
// signal is being handled, so a normal commit does not wait for the writer's Stop.
func (g *Guard) waitTermination() {
	g.mu.Lock()
	done := g.terminationDone
	g.mu.Unlock()
	if done != nil {
		<-done
	}
}

// Track registers a child's process group so a signal ends it.
func (g *Guard) Track(group int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.children[group] = struct{}{}
}

// Untrack drops a child that has been reaped, but only when its group is empty at the
// probe: a leader can be reaped while a descendant still runs in its group, and that
// descendant must still be ended by a later signal. The probe cannot prove the id will
// not be reused after a later exit; that residual risk is stated at the package rule.
func (g *Guard) Untrack(group int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.children[group]; !ok {
		return
	}
	if err := syscall.Kill(-group, 0); err != nil {
		delete(g.children, group)
	}
}

// Stop releases the notification. The publication calls it after its commit; a
// writer that ends without publishing calls it before it returns. It is idempotent:
// the publication's own release and the writer's deferred stop both run on the paths
// where the process is not exited by the transaction.
func (g *Guard) Stop() {
	if !g.stopNotifications() {
		return
	}
	g.mu.Lock()
	g.owner = nil
	g.children = map[int]struct{}{}
	g.cond.Broadcast()
	g.mu.Unlock()
	g.cancel()
}

// stopNotifications is the one place delivery ends: a stopped guard receives no more
// signals and its watch goroutine is told to leave. It reports whether this call did
// the work.
func (g *Guard) stopNotifications() bool {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return false
	}
	g.stopped = true
	g.mu.Unlock()
	signal.Stop(g.signals)
	close(g.done)
	return true
}

// FinishBeforeExit ends delivery and drains one already-buffered signal before the
// process exits. There is no check that can be followed by a delivery: after
// signal.Stop no send occurs, the watch goroutine is joined, and a signal that was
// already buffered is handled synchronously here — it ends the groups and keeps the
// decided status. This is the one exit path for a committed publication, so a signal
// cannot slip into a snapshot and leave a group alive.
func (g *Guard) FinishBeforeExit() {
	g.stopNotifications()
	if g.watching {
		<-g.watchDone
	}
	select {
	case received := <-g.signals:
		g.handle(received)
	default:
	}
	g.waitTermination()
}

// watch reads the one notification channel. It is the only reader for the life of the
// process, so a signal is never handled twice and never dropped between owners.
func (g *Guard) watch() {
	defer close(g.watchDone)
	select {
	case received := <-g.signals:
		g.handle(received)
	case <-g.done:
	}
}

// handle adjudicates ownership and then either forwards the signal or decides it.
func (g *Guard) handle(received os.Signal) {
	number, ok := received.(syscall.Signal)
	if !ok {
		number = syscall.SIGINT
	}
	// The order is accept, stop work, decide. Marking a termination in progress first
	// means a commit that wins the ownership word still waits for the kill; recording
	// the transaction's signal before the kill means its commit must lose even while
	// the grace runs.
	g.beginTermination()
	if !g.phase.CompareAndSwap(phaseChild, phaseSignalAccepted) {
		g.mu.Lock()
		owner := g.owner
		g.mu.Unlock()
		recorded := false
		if owner != nil {
			recorded = owner.recordSignal(int(number))
		}
		// Earlier children may have exited leaving descendants in their groups (a
		// manager that spawned one and returned). The publication owns the outcome, but
		// ending those groups is still this lifecycle's job.
		g.endChildren()
		g.finishTermination()
		if recorded {
			owner.decideRecorded(int(number))
		}
		return
	}
	g.mu.Lock()
	if g.stopped {
		// The run committed and released the notification while this signal was in
		// flight. The decided outcome is the answer; there is nothing left to claim.
		g.mu.Unlock()
		return
	}
	g.ending = true
	for g.starting > 0 {
		g.cond.Wait()
	}
	g.mu.Unlock()
	g.number.CompareAndSwap(0, int32(number))
	close(g.interrupted)
	g.cancel()
	g.endChildren()
	g.finishTermination()
	g.diagnose("interrupted before publication; sources unchanged")
	g.removeScratch()
	g.mu.Lock()
	g.decided = 128 + int(number)
	g.mu.Unlock()
	close(g.exited)
	g.exit(128 + int(number))
}

// TerminationGrace is the room a group gets between TERM and KILL. It bounds the
// group, not one leader: a descendant that ignores TERM is killed when the grace
// expires, and a group that empties sooner is not waited on.
//
// It outlasts the composed helper's own escalation. `recipe-contract dsh-prepare-lock`
// runs its manager in a new group and gives that group its own TERM-to-KILL bound
// (`internal/dsh`'s cancelGrace = the envelope's 5 s backstop + 1 s). A shorter outer
// grace would kill the helper before it finished cleaning its own group, leaving the
// nested manager alive; eight seconds is that six plus the same margin again.
const TerminationGrace = 8 * time.Second

// terminationGrace is the value endChildren uses. It is a variable so a test can
// shorten the window it has to hold open; production never writes it.
var terminationGrace = TerminationGrace

// TerminateGroups ends every process group: TERM, wait until every group is empty or
// the grace expires, then KILL. Both the signal lifecycle and a writer's deadline use
// it, so "the group gets a grace" means one thing in this program.
func TerminateGroups(groups []int, grace time.Duration) {
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGTERM)
	}
	terminateGroupsAfterTerm(groups, grace)
}

// terminateGroupsAfterTerm is the wait-and-KILL half, shared with endChildren's own
// TERM (which has to happen under the lock before the hook).
func terminateGroupsAfterTerm(groups []int, grace time.Duration) {
	expiry := time.Now().Add(grace)
	for time.Now().Before(expiry) {
		if !anyGroupAlive(groups) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGKILL)
	}
}

// anyGroupAlive reports a group with a member at this moment. It is a probe, not an
// identity check; see the package rule.
func anyGroupAlive(groups []int) bool {
	for _, group := range groups {
		if syscall.Kill(-group, 0) == nil {
			return true
		}
	}
	return false
}

// endChildren ends every child process group, snapshotting and signalling under one
// lock so a group cannot be lost between the two. A group whose id cannot be signalled
// is gone.
func (g *Guard) endChildren() {
	g.mu.Lock()
	defer g.mu.Unlock()
	groups := make([]int, 0, len(g.children))
	for group := range g.children {
		groups = append(groups, group)
	}
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGTERM)
	}
	if g.terminationHook != nil {
		g.terminationHook()
	}
	terminateGroupsAfterTerm(groups, terminationGrace)
	g.children = map[int]struct{}{}
}

// removeScratch removes the invocation directory and names a removal that failed or
// reported success while the directory survived: a cleanup believed done is worse
// than one reported missing.
func (g *Guard) removeScratch() {
	g.mu.Lock()
	directories := []string{}
	if g.options.Scratch != "" {
		directories = append(directories, g.options.Scratch)
	}
	directories = append(directories, g.scratchDirs...)
	g.mu.Unlock()
	for _, directory := range directories {
		removeVerified(g.removeAll, directory, "invocation scratch", g.options.Prefix,
			g.options.Stderr)
	}
}

func (g *Guard) diagnose(format string, args ...any) {
	if g.options.Stderr == nil {
		return
	}
	_, _ = fmt.Fprintf(g.options.Stderr, g.options.Prefix+format+"\n", args...)
}

// Publish runs one publication that adopts this guard, so the notification installed
// before the first child is the one the transaction's windows use.
func (g *Guard) Publish(request Request) int { return request.publishWithGuard(g, nil) }

// adopt is the handover: the publication wins the ownership word and takes the handler
// slot. It reports false when a signal already owns the outcome; the caller then waits
// for that decision and writes nothing.
//
// The mutex is held across the comparison and the slot write, so a handler that loses
// the comparison waits here and then finds the slot filled rather than empty.
func (g *Guard) adopt(transaction *Transaction) (func(), bool) {
	if g.hook != nil {
		g.hook()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.phase.CompareAndSwap(phaseChild, phaseTransaction) {
		return func() {}, false
	}
	g.owner = transaction
	return g.Stop, true
}
