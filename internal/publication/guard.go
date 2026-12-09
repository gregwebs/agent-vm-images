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
// Every path out of the process runs one tail on one goroutine: child groups end
// first, the registered directories are removed while notifications are live, the
// watch goroutine is joined and one already-buffered signal is handled synchronously
// (it loses the ownership comparison and changes nothing), and only then does the
// process exit with the decided status.
//
// The order is the guarantee. Removal before the watch leaves means a signal during it
// is answered by the losing handler rather than by the default action, so the removal
// completes. The one `signal.Notify` installed before the first child stays installed
// through the exit: `signal.Stop` would restore the default action, and a signal after
// it kills the process over an outcome already decided (probe D: "killed by signal 15"
// over a decided 0 or 1, 5/5 on darwin and Linux), while `signal.Ignore` would set
// SIG_IGN, which cannot be undone in this process and is inherited by a child forked
// afterwards. A signal after the watch returns is delivered to a channel nothing reads,
// capacity one and sent without blocking, so it is dropped and the decided status stands.
//
// A commit is the one path that can race a signal at exit, and it does not snapshot a
// "terminating" flag. The commit's comparison in the tail's caller decides; a signal
// that lost only ends groups. The signals channel has capacity one and `os/signal`
// sends to it without blocking, so a second signal that arrives before the watch reads
// the first is dropped by the runtime, not queued and not a sender stall. The drain at
// exit therefore reads at most one.
//
// # Which owner decides is its own word
//
// The publication's outcome state adjudicates *what* the process reports; it cannot
// also adjudicate *who* reports it, because the loser must not act at all. A second
// word does that: a signal handler CompareAndSwaps `phaseChild → phaseSignalAccepted`,
// a writer's own decision `phaseChild → phaseDecided`, and a publication's adoption
// `phaseChild → phaseTransaction`, so exactly one wins. A handler that loses forwards
// the signal to the transaction's own handler and returns; it removes nothing, kills
// nothing and never exits. An adoption that loses waits for the handler's decision.
// Neither path reads the owner and then acts on it later: the atomic word is the
// decision, and the mutex only guards the owner slot and the child set.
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
	"strings"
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

// The ownership word: exactly one of the guard's accept, the writer's own decision and
// the publication's adoption moves it out of phaseChild.
const (
	phaseChild int32 = iota
	phaseSignalAccepted
	phaseTransaction
	// phaseDecided is the writer's own decision: it finished its work and chose a
	// status. A signal from then on may end groups but cannot choose a status or remove
	// a directory, because the writer's cleanup is already running on its goroutine.
	phaseDecided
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

	mu   sync.Mutex
	cond *sync.Cond
	// exitOnce closes `exited` once: the guard's decision closes it so a writer waiting
	// in Await can run the tail, and the tail closes it for every other path.
	exitOnce sync.Once
	owner    *Transaction
	stopped  bool
	// terminating is set before the ownership word is adjudicated and cleared after
	// the groups are ended. A committing transaction waits for the clear, so a KILL
	// is never still pending when the process exits.
	terminating     bool
	terminationDone chan struct{}
	// terminationSeen is closed by the first termination, before the ownership word is
	// adjudicated. Production never reads it: it exists because a run whose outcome is
	// already committed cannot see a signal in any word it owns, and the fixture build's
	// decided-cleanup seam has to release on the signal's arrival rather than on a timer.
	terminationSeen chan struct{}
	terminationOnce sync.Once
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
		options:         options,
		signals:         make(chan os.Signal, 1),
		done:            make(chan struct{}),
		watchDone:       make(chan struct{}),
		state:           new(atomic.Int32),
		number:          new(atomic.Int32),
		interrupted:     make(chan struct{}),
		exited:          make(chan struct{}),
		terminationSeen: make(chan struct{}),
		children:        map[int]struct{}{},
		removeAll:       removeTree,
		exit:            os.Exit,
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

// Await waits for the guard's decision and then runs the tail with it. A guard that
// owns the outcome records 128+N and closes `exited`; the writer goroutine, which is the
// only one left with work to dispose of, is the one that runs the tail. In production the
// tail ends the process; a test's substituted exit returns the status here.
func (g *Guard) Await() int {
	<-g.exited
	g.mu.Lock()
	decided := g.decided
	g.mu.Unlock()
	return g.tail(g.exit, decided, nil, true)
}

// closeExited is the one close of the exit channel: a guard's decision and a tail both
// reach it, and whichever runs first is the one a waiter sees.
func (g *Guard) closeExited() { g.exitOnce.Do(func() { close(g.exited) }) }

// Starting marks a child that is about to start. The returned function must be called
// once it is tracked (or once the start failed). The ownership word is the only check: a
// child cannot start after a signal accepted, a writer decided, or a publication adopted,
// because none of those states has anything left for a new child to do.
func (g *Guard) Starting() (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.phase.Load() != phaseChild {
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
	// The ownership word is the rule, not the outcome state: a guard-owned accept moves
	// the phase and leaves the state word at running (probe B), so a state check would
	// create a directory a signal already owns an outcome for. Once a signal, a writer's
	// decision or an adoption owns the run, there is no second removal pass to add.
	if g.phase.Load() != phaseChild {
		return "", fmt.Errorf("the run's signal already owns the outcome")
	}
	work, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", err
	}
	if absolute, err := filepath.Abs(work); err == nil {
		work = absolute
	}
	g.registerScratchLocked(work)
	return work, nil
}

// registerScratch adds a directory to the set the tail removes, once: a transaction
// that adopts the guard registers its work directory here even when it was not created
// through NewScratch, and a second registration of one path would make a failed removal
// print twice.
func (g *Guard) registerScratch(work string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.registerScratchLocked(work)
}

// registerScratchLocked is registerScratch for a caller already holding g.mu.
func (g *Guard) registerScratchLocked(work string) {
	if work == "" {
		return
	}
	for _, existing := range g.scratchDirs {
		if existing == work {
			return
		}
	}
	g.scratchDirs = append(g.scratchDirs, work)
}

// beginTermination marks a kill in progress. It is set before the ownership word is
// adjudicated and cleared after the groups are ended, so a path that wins the word can
// see that a termination is in flight.
func (g *Guard) beginTermination() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.terminating {
		return
	}
	g.terminating = true
	g.terminationDone = make(chan struct{})
	if g.terminationSeen != nil {
		g.terminationOnce.Do(func() { close(g.terminationSeen) })
	}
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

// endChildren and the tail's own endChildren take the same mutex, so a handler's
// termination has finished or is waiting for the tail to release it before the tail's
// removal begins: nothing can be left pending at the exit.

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

// Stop releases the notification without deciding anything. A writer that ends without
// publishing calls it before it returns; the publication's own release and the writer's
// deferred stop both run on the paths where the process is not exited by the
// transaction, so it is idempotent and unexported.
func (g *Guard) stop() {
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

// stopNotifications is the one place the guard stops listening: the watch goroutine is
// told to leave and the guard is marked stopped. It reports whether this call did the
// work.
//
// It does not call signal.Stop or signal.Ignore. Stop restores the default action, and a
// signal that arrives after it kills the process over an outcome already decided (probe D:
// "killed by signal 15" over a decided 0 or 1, 5/5 on darwin and Linux). Ignore would avoid
// that, but it sets SIG_IGN, which cannot be undone in this process -- signal.Reset restores
// the disposition Ignore replaced, i.e. SIG_IGN -- and a child forked afterwards inherits
// it. Leaving the one Notify installed is enough: os/signal sends to the channel without
// blocking, the channel has capacity one and nothing reads it after the watch returns, so a
// later signal is dropped and the decided status stands.
func (g *Guard) stopNotifications() bool {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return false
	}
	g.stopped = true
	g.mu.Unlock()
	close(g.done)
	return true
}

// Conclude is the writer's own decision. The ownership word moves to phaseDecided under
// the mutex before any cleanup runs, so a signal that arrives during that cleanup keeps
// the decided status (previously it reported 143 over a decided 1). The report callback
// runs only when this call won the decision, so a writer that lost to a signal prints
// nothing, and the tail disposes of everything except the directories named as kept.
//
// It returns only through a test's substituted exit: in production the tail ends the
// process with `status`.
func (g *Guard) Conclude(status int, keep []string, report func()) int {
	g.mu.Lock()
	won := g.phase.CompareAndSwap(phaseChild, phaseDecided)
	if won {
		g.decided = status
	}
	g.mu.Unlock()
	if !won {
		// A signal owns the outcome. In production it has already exited the process; a
		// test's substituted exit returns its decision here.
		return g.Await()
	}
	if report != nil {
		report()
	}
	return g.tail(g.exit, status, keep, true)
}

// tail is the one exit path: it completes every side effect that must finish before
// delivery ends, ends delivery, and exits the process. It never returns except through
// a test's substituted exit.
//
//  1. Child groups end first (S1), so no child is still writing into a directory about
//     to be removed.
//  2. The registered directories are removed (S2) while notifications are live, so a
//     signal during the removal is answered by the losing handler and the removal
//     completes.
//  3. The watch retires: `close(done)`, with the one Notify left installed (see
//     stopNotifications for why neither Stop nor Ignore is called).
//  4. The watch goroutine is joined, unless this is that goroutine, and one buffered
//     signal is handled synchronously: it lost the ownership comparison, so it ends
//     groups and changes nothing.
//  5. The process exits with the decided status.
//
// `joined` is false on the watch goroutine's own path (a forwarded signal): the tail
// runs there, so waiting for the watch to finish would wait for itself.
func (g *Guard) tail(exit func(int), status int, keep []string, joined bool) int {
	g.endChildren()
	g.removeScratchExcept(keep)
	g.stopNotifications()
	if joined && g.watching {
		<-g.watchDone
	}
	select {
	case received := <-g.signals:
		g.handle(received)
	default:
	}
	g.mu.Lock()
	g.decided = status
	g.mu.Unlock()
	g.closeExited()
	exit(status)
	// Only a test's substituted exit returns here. The notification is still installed and
	// a signal sent now is dropped, so a surviving process (a test binary running many
	// lifecycles) inherits no SIG_IGN and a child forked later takes TERM normally.
	return status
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
	// The accept is a comparison under the same mutex the adoption takes: exactly one of
	// a signal, a writer's decision and a publication hands the ownership word on, and
	// the loser reads the winner's slot rather than an empty one.
	g.mu.Lock()
	accepted := g.phase.Load() == phaseChild && !g.stopped
	if accepted {
		g.phase.Store(phaseSignalAccepted)
	}
	owner := g.owner
	g.mu.Unlock()
	if !accepted {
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
	// Accept, record, stop work. This goroutine owns no directory and calls no exit: the
	// writer goroutine is the only remover and the only exiter, so the handler cannot
	// race a writer that is still inside an in-process segment (probe E2). It closes
	// `exited` so the writer's next guard call, or its Await, wakes and runs the tail.
	g.mu.Lock()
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
	g.mu.Lock()
	g.decided = 128 + int(number)
	g.mu.Unlock()
	g.closeExited()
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
	// The hook is the start of the grace for a group that is actually being signalled: a
	// call with nothing to end (a second exit path finding the set already cleared) is
	// not a grace at all.
	if len(groups) > 0 && g.terminationHook != nil {
		g.terminationHook()
	}
	terminateGroupsAfterTerm(groups, terminationGrace)
	g.children = map[int]struct{}{}
}

// removeScratchExcept removes every registered directory except the ones a retained
// outcome keeps. A registered directory inside a kept one is kept with it: removing a
// stage directory from under the owner that was just named as the way back would
// destroy the material the retained lines promise.
func (g *Guard) removeScratchExcept(keep []string) {
	g.mu.Lock()
	directories := []string{}
	seen := map[string]bool{}
	for _, directory := range append([]string{g.options.Scratch}, g.scratchDirs...) {
		if directory == "" || seen[directory] {
			continue
		}
		seen[directory] = true
		directories = append(directories, directory)
	}
	g.mu.Unlock()
	for _, directory := range directories {
		if keptDirectory(directory, keep) {
			continue
		}
		// The labels are the publication's contract text: the writer's invocation
		// scratch is the "owner scratch" and a registered work directory is the "work
		// directory". The suites read those lines, and a removal that moved from the
		// transaction to this tail must not rename what it is removing.
		label := "work directory"
		if directory == g.options.Scratch {
			label = "owner scratch"
		}
		removeVerified(g.removeAll, directory, label, g.options.Prefix, g.options.Stderr)
	}
}

// keptDirectory reports that a directory is a kept one or lies inside one.
func keptDirectory(directory string, keep []string) bool {
	for _, path := range keep {
		if path == "" {
			continue
		}
		if directory == path || strings.HasPrefix(directory, path+string(filepath.Separator)) {
			return true
		}
	}
	return false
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
	return g.stop, true
}
