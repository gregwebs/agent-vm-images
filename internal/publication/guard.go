package publication

// The pre-publication lifecycle: one signal owner from before the first child to
// the exit (#263).
//
// A writer that stages through children and then publishes in-process runs for
// minutes before the transaction exists. The transaction's own windows begin at
// its first stage write, so a signal that arrives while a child is running has no
// owner — and a second `signal.Notify` in the writer would be two owners for one
// process. Guard is that earlier owner: it installs the process's one notification,
// kills every child process group and removes the invocation scratch on a signal
// (128+N, sources untouched), and hands the same state word, channel and handler
// slot to the Transaction when the publication begins.
//
// The handover is a slot, not a second notification: there is exactly one
// `signal.Notify` call in the program and exactly one goroutine reading it. The slot
// names who decides; a signal that arrives before the publication is decided by the
// Guard, and one that arrives after it by the Transaction, whose windows are
// documented in publishentry.go.

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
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

// Guard owns the process's one signal notification and, until a publication adopts
// it, the pre-publication outcome.
type Guard struct {
	options GuardOptions

	signals chan os.Signal
	done    chan struct{}

	// The publication's own state, created here so the two owners share one word.
	state       *atomic.Int32
	number      *atomic.Int32
	interrupted chan struct{}
	exited      chan struct{}

	context context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	owner   func(os.Signal)
	stopped bool
	// children are the process groups a signal must end. A child registers its own
	// group id before it can do any work and drops it once it is reaped.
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
	signals := make(chan os.Signal, 1)
	guard := &Guard{
		options:     options,
		signals:     signals,
		done:        make(chan struct{}),
		state:       new(atomic.Int32),
		number:      new(atomic.Int32),
		interrupted: make(chan struct{}),
		exited:      make(chan struct{}),
		children:    map[int]struct{}{},
		removeAll:   os.RemoveAll,
		exit:        os.Exit,
	}
	guard.context, guard.cancel = context.WithCancel(context.Background())
	return guard
}

// install is the process's one `signal.Notify`. Nothing else in this program installs
// one; the publication adopts this channel rather than asking for a second.
func (g *Guard) install() {
	signal.Notify(g.signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go g.watch()
}

// Context is cancelled when a signal is accepted before publication. Every child is
// started with it, so ending the run does not depend on the writer noticing.
func (g *Guard) Context() context.Context { return g.context }

// Track registers a child's process group so a signal ends it.
func (g *Guard) Track(group int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.children[group] = struct{}{}
}

// Untrack drops a child that has been reaped.
func (g *Guard) Untrack(group int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.children, group)
}

// Stop releases the notification. The publication calls it after its commit; a
// writer that ends without publishing calls it before it returns. It is idempotent:
// the publication's own release and the writer's deferred stop both run on the paths
// where the process is not exited by the transaction.
func (g *Guard) Stop() {
	g.mu.Lock()
	already := g.stopped
	g.stopped = true
	g.owner = nil
	g.mu.Unlock()
	if already {
		return
	}
	signal.Stop(g.signals)
	close(g.done)
	g.cancel()
}

// watch reads the one notification channel. It is the only reader for the life of the
// process, so a signal is never handled twice and never dropped between owners.
func (g *Guard) watch() {
	select {
	case received := <-g.signals:
		g.handle(received)
	case <-g.done:
	}
}

// handle gives the signal to the current owner, or decides it when nobody has adopted
// the process yet.
func (g *Guard) handle(received os.Signal) {
	g.mu.Lock()
	owner, stopped := g.owner, g.stopped
	g.mu.Unlock()
	if owner != nil {
		owner(received)
		return
	}
	if stopped {
		// The outcome is committed and the process is ending; there is no window left
		// for this signal to claim.
		return
	}
	number, ok := received.(syscall.Signal)
	if !ok {
		number = syscall.SIGINT
	}
	g.number.CompareAndSwap(0, int32(number))
	// The accept is this comparison, so it is the same adjudication the publication
	// performs: one owner decides, and a later commit cannot overwrite it.
	if !g.state.CompareAndSwap(int32(stateRunning), int32(stateSignalAccepted)) {
		return
	}
	close(g.interrupted)
	g.cancel()
	g.endChildren()
	g.diagnose("interrupted before publication; sources unchanged")
	g.removeScratch()
	g.exit(128 + int(number))
}

// endChildren ends every child process group. TERM first, so a manager can stop
// writing, then KILL, so nothing survives the run. Both are sent to the group: a
// manager's own children are in it, and a signal to the pid alone would leave them.
func (g *Guard) endChildren() {
	g.mu.Lock()
	groups := make([]int, 0, len(g.children))
	for group := range g.children {
		groups = append(groups, group)
	}
	g.mu.Unlock()
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGTERM)
	}
	for _, group := range groups {
		_ = syscall.Kill(-group, syscall.SIGKILL)
	}
}

// removeScratch removes the invocation directory and names a removal that failed or
// reported success while the directory survived: a cleanup believed done is worse
// than one reported missing.
func (g *Guard) removeScratch() {
	if g.options.Scratch == "" {
		return
	}
	removeVerified(g.removeAll, g.options.Scratch, "invocation scratch", g.options.Prefix,
		g.options.Stderr)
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

// adopt is the handover: the transaction takes the guard's state word, channel and
// handler slot, and the guard's pre-publication path is no longer reachable.
func (g *Guard) adopt(transaction *Transaction) func() {
	g.mu.Lock()
	if g.owner != nil || g.stopped || g.state.Load() != int32(stateRunning) {
		// A signal already decided the outcome (or this publication is over). The
		// publication still runs its commit, which loses the comparison and waits.
		g.mu.Unlock()
		return func() {}
	}
	g.owner = transaction.onSignal
	g.mu.Unlock()
	return g.Stop
}
