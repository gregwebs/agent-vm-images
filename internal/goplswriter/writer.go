// Package goplswriter is the policy of `avm-pin gopls-upgrade` (#253): the argv grammar,
// the CI gate, the preflight, the preimage snapshot, the in-process staging call, the
// supplied-proposal bind, the no-op decision, the publication request and the report.
//
// It replaces the body of script/dev/upgrade-gopls.sh. It publishes nothing itself: the
// only path into the checkout is `Guard.Publish`, which is `publication.Publish` with the
// guard this run started, so the signal windows, the backups, the recovery record and the
// restore are the shared transaction's and this package has no restore code. It imports no
// os/exec either: every child is `goplsstage.GuardRunner`, which starts the resolved `go`
// and refuses every other program (plan §4.4).
//
// The rules do not live here. What a candidate closure is belongs to the go-dev layer's
// `closure` package, the staging run to `internal/goplsstage`, the child boundary to that
// package's guard runner, and the publication to `internal/publication`. What is left here
// is the writer's own policy: which six destinations, which preflight, which order.
//
// The run resolves the root once (EvalSymlinks) and stands in it (chdir), so every path it
// hands a child or the transaction is absolute and a symlinked checkout cannot make two
// spellings of one destination look like two files.
//
// # Rule table
//
// `script/dev/upgrade-gopls.sh` at 3bf13cd is the oracle until #254; line ranges are that
// file's. Every rule names the test that fails when the rule is deleted, and each deletion
// mutation below was run in the #253 PR (step 6) with the failure quoted there.
//
//	rule                                                          oracle          witness
//	one version, each value option at most once, an option-looking
//	value refused                                                :150-168         TestParseRefusesMalformedInvocations
//	--check stands alone (D1)                                     :153-157         TestParseCheckStandsAlone
//	an inexact version or review date is status 2                 :169-179         TestParseRefusesMalformedInvocations
//	the review pair goes together                                 :175-179         TestParseRefusesMalformedInvocations
//	the CI gate is before the scratch, the guard and every child  :180-183         TestUpgradeRefusesInGitHubActionsBeforeTheGuard
//	--check is exempt from the CI gate (D13)                      :180-183         TestCheckIsExemptFromTheCIGate
//	one ARG line per slot, shared by the preflight and the rewrite :209-215        goplsstage: TestSlotRefusesAnAbsentOrDuplicatedLine
//	the pinned Go is the Dockerfile's GO_VERSION slot             :255-260         TestTheRunRefusesASecondDockerfileSlot
//	the only program a run starts is the pinned go (plan §4.4)    —               goplsstage: TestGuardRunnerRefusesEveryOtherProgram, TestResolveToolchainNamesThePinnedProgram; TestTheRunnerGetsThePinnedCompiler
//	every ancestor is a real directory; only owned dirs may miss  :265-287         TestPreflightRefusesASymlinkedAncestor, TestPreflightRefusesANonDirectoryAncestor, TestPreflightRefusesAMissingAncestorItDoesNotOwn, TestPreflightAllowsAMissingOwnedDirectory, TestPreflightRefusesASymlinkedDestination, TestPreflightRefusesAFileWhereTheClosureBelongs
//	a partial pinned state is refused                              :292-304         TestPreflightRefusesAPartialPinnedState
//	the preimage is presence, kind and bytes, and a change refuses :306-316, :464-468 TestTheSnapshotSeesEveryDestinationKindAndByte, TestAChangedDestinationDuringStagingRefuses
//	the bind precedes the no-op decision (D2)                     :455-459         TestABoundProposalIsComparedBeforeTheNoOpDecision
//	the no-op route publishes nothing and says so                 :439-453         TestAnUnchangedRunPublishesNothing
//	the stager's candidate is read from its own layout            :439-453         TestTheStagedLayoutIsTheCandidatesOwn
//	a renewal refusal retains the exact bytes and prints the rerun  :418-429        TestTheRunRetainsTheProposalTheStagerWrote
//	the scratch root resolves outside the checkout                :333-353         TestTheScratchBaseMustResolveOutsideTheCheckout
//	--check asserts both Dockerfile slots and prints the release  :229-251         TestCheckAssertsTheDockerfileSlots
//	the published report names the six destinations and Go gates  :506-521         TestTheReportNamesTheSixDestinations
//
// # What this table does not claim
//
// The run's ordering has no witness in this step: the guard before the first child, the
// owner created by `Guard.NewScratch`, `Out` and `ScratchRoot` inside that owner, and
// `Conclude`/`Await` as the only status paths. #253 step 7's parity suite drove them
// (rows R13f/R13g and the fixture children log); since #254 deleted the second writer
// the suite holds those observations frozen, and this package says so rather than
// asserting a green check over a mutation it cannot run.
//
// The toolchain resolution (`goplsstage.ResolveToolchain`) is the one child the program
// allowlist cannot cover, because it names that allowlist; it runs inside the guard, in
// the guard's group, and its own witness is `goplsstage`'s tests plus
// `TestTheRunnerGetsThePinnedCompiler`.
//
// The deleted shell writer's stager transcript (`stage.log`, cat'd to stdout) is the
// origin of this run's diagnostic line under `gopls-closure-update: `; the parity suite
// mapped the engine texts line by line (declared difference D15).
package goplswriter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/goplsstage"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// Guard is the pre-publication lifecycle a run shares with its publication: the child
// boundary of `publication.Lifecycle`, the writer's own decision, the wait a lost
// decision ends in, and the one directory-creating call. `*publication.Guard` is the only
// production implementation; the interface exists so a witness can drive a run to a named
// step without installing a signal handler or exiting the test binary.
type Guard interface {
	publication.Lifecycle
	NewScratch(parent, prefix string) (string, error)
	Publish(publication.Request) int
	Conclude(status int, keep []string, report func()) int
	Await() int
}

// Seams are the suite-only substitutions a fixture build installs (ADR 0017, D1). The
// zero value is a shipped run: the reviewed proxy and verifier key, the reviewed transport
// passthrough, and the guard's own publication. Nothing here is read from an environment
// variable by a shipped build.
type Seams struct {
	// Environment is the origin the pinned `go` child resolves through.
	Environment gotool.Environment
	// Transport is the reviewed transport passthrough; a fixture build carries none.
	Transport map[string]string
	// Publish is the publication entry point. A fixture build installs the publication's
	// window seams here; a shipped build leaves it nil and the guard publishes.
	Publish func(guard Guard, request publication.Request) int
	// WrapRunner wraps the guarded child runner. A fixture build records every child the
	// run asks for (the children log, plan §4.4); a shipped build leaves it nil and the
	// guarded runner is used as it is.
	WrapRunner func(gotool.Runner) gotool.Runner
}

// Probes are the process boundary, injected so a witness can drive the policy without a
// compiler, a network, a signal or an exit. Every nil field is the production value.
type Probes struct {
	Start     func(publication.GuardOptions) Guard
	ResolveGo func() (string, error)
	// ResolveToolchain names the pinned compiler the run starts, given the runner it runs
	// the host `go` through, that `go` and the Dockerfile's version. Production is
	// goplsstage.ResolveToolchain.
	ResolveToolchain func(gotool.Runner, string, closure.GoVersion) (string, error)
	Load             loadDirectory
	Stage            func(context.Context, goplsstage.Request,
		goplsstage.Dependencies) (*goplsstage.Proposal, error)
	Runner func(Guard, string) gotool.Runner
}

func (probes Probes) start() func(publication.GuardOptions) Guard {
	if probes.Start != nil {
		return probes.Start
	}
	return func(options publication.GuardOptions) Guard { return publication.StartGuard(options) }
}

func (probes Probes) resolveGo() func() (string, error) {
	if probes.ResolveGo != nil {
		return probes.ResolveGo
	}
	return goplsstage.ResolveGo
}

func (probes Probes) resolveToolchain() func(gotool.Runner, string,
	closure.GoVersion) (string, error) {
	if probes.ResolveToolchain != nil {
		return probes.ResolveToolchain
	}
	return goplsstage.ResolveToolchain
}

// resolutionRunner is the runner the toolchain resolution starts the host `go` through: the
// guarded child runner without a program allowlist, because this call is what names that
// allowlist. A fixture build wraps it too, so the resolution appears in the children log
// (plan §4.4 rule 4) like every other child.
func (probes Probes) resolutionRunner(seams Seams) func(Guard) gotool.Runner {
	inner := func(guard Guard) gotool.Runner {
		return goplsstage.NewChildProgramRunner(guard)
	}
	if seams.WrapRunner == nil {
		return inner
	}
	wrap := seams.WrapRunner
	return func(guard Guard) gotool.Runner { return wrap(inner(guard)) }
}

func (probes Probes) load() loadDirectory {
	if probes.Load != nil {
		return probes.Load
	}
	return loadCommitted
}

func (probes Probes) stage() func(context.Context, goplsstage.Request,
	goplsstage.Dependencies) (*goplsstage.Proposal, error) {
	if probes.Stage != nil {
		return probes.Stage
	}
	return goplsstage.Stage
}

func (probes Probes) runner(seams Seams) func(Guard, string) gotool.Runner {
	inner := probes.Runner
	if inner == nil {
		inner = func(guard Guard, goBinary string) gotool.Runner {
			return goplsstage.NewGuardRunner(guard, goBinary)
		}
	}
	if seams.WrapRunner == nil {
		return inner
	}
	wrap := seams.WrapRunner
	return func(guard Guard, goBinary string) gotool.Runner {
		return wrap(inner(guard, goBinary))
	}
}

// Request is one invocation.
type Request struct {
	Invocation Invocation
	Seams      Seams
	Stdout     io.Writer
	Stderr     io.Writer
	// StderrFile is the same stream as a file, which the guard's handler and the
	// publication need to write to after a signal.
	StderrFile *os.File
	probes     Probes
}

// Upgrade runs the policy and returns the process status. In production the guard's tail
// ends the process with the decided status, so a return here is a decision made before the
// guard existed or a witness's substituted decision.
func Upgrade(request Request) int { return (&writer{request: request, probes: request.probes}).run() }

// writer is one run's state.
type writer struct {
	request   Request
	probes    Probes
	arguments Arguments
	root      string
	base      string
	owner     string
}

func (w *writer) stdout() io.Writer {
	if w.request.Stdout == nil {
		return io.Discard
	}
	return w.request.Stdout
}

func (w *writer) stderr() io.Writer {
	if w.request.Stderr == nil {
		return io.Discard
	}
	return w.request.Stderr
}

// report is what a decided status prints. It travels into the guard's decision, so a
// signal that owns the outcome prints nothing.
type report struct {
	out string
	err string
}

func (lines report) print(w *writer) {
	w.printOut(lines.out)
	if lines.err != "" {
		_, _ = io.WriteString(w.stderr(), lines.err)
	}
}

func (w *writer) run() int {
	w.arguments = w.request.Invocation.Arguments
	if err := w.resolveRoot(); err != nil {
		return Report(w.stderr(), err)
	}
	if w.arguments.Check {
		return w.check()
	}
	// The CI gate is settled before a compiler is resolved, a directory inspected or a
	// scratch created; --check is exempt because it writes nothing (D13).
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return Report(w.stderr(), &Refusal{Status: 2, Message: "GitHub Actions; pin " +
			"maintenance is maintainer-host work"})
	}
	hostGo, err := w.probes.resolveGo()()
	if err != nil {
		return Report(w.stderr(), err)
	}
	compiler, err := w.compiler()
	if err != nil {
		return Report(w.stderr(), err)
	}
	// The offline refusals come first: a partial pinned state is a maintainer's problem
	// before it is a reason to reach for a toolchain.
	if err := preflight(w.root, w.probes.load()); err != nil {
		return Report(w.stderr(), err)
	}
	before, err := takeSnapshot(w.root)
	if err != nil {
		return Report(w.stderr(), err)
	}
	base, err := scratchBase(w.root)
	if err != nil {
		return Report(w.stderr(), err)
	}
	w.base = base
	guard := w.probes.start()(publication.GuardOptions{Stderr: w.request.StderrFile})
	// One program, resolved before the staging children exist: the pinned compiler, not
	// whatever `go` the host happens to have on PATH. `GOTOOLCHAIN=go<version>` on the host
	// `go` makes it re-exec the toolchain's own binary, and a run that started two programs
	// would be a run the guard runner refuses (plan §4.4 rule 1). The resolution child is
	// the one child outside the allowlist -- it names it -- and it still runs in the guard's
	// group.
	goBinary, err := w.probes.resolveToolchain()(w.probes.resolutionRunner(w.request.Seams)(guard),
		hostGo, compiler)
	if err != nil {
		// A refusal caused by an accepted signal prints nothing; the guard's tail disposes
		// of everything it registered.
		return w.conclude(guard, 1, nil, report{err: Prefix + ": " + err.Error() + "\n"})
	}
	owner, err := guard.NewScratch(base, "upgrade-gopls.")
	if err != nil {
		// A refusal caused by an accepted signal prints nothing; the guard's tail disposes
		// of everything it registered and ends the process with its own status.
		return w.conclude(guard, 1, nil, report{err: Prefix + ": cannot create the " +
			"invocation scratch (" + err.Error() + ")\n"})
	}
	w.owner = owner
	return w.stageAndPublish(guard, goBinary, compiler, before)
}

// resolveRoot canonicalises the checkout once and stands in it: the run's paths are
// absolute, and a chdir is what makes the oracle's `cd "$ROOT"` children (now in-process)
// read the repository the caller named.
func (w *writer) resolveRoot() error {
	resolved, err := filepath.EvalSymlinks(w.request.Invocation.Root)
	if err != nil {
		return refusal("cannot resolve the repository root: %v", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return refusal("the repository root is not a directory: %s",
			w.request.Invocation.Root)
	}
	if err := os.Chdir(resolved); err != nil {
		return refusal("cannot enter the repository root: %v", err)
	}
	w.root = resolved
	return nil
}

// compiler is the Dockerfile's pinned Go, never an ambient default.
func (w *writer) compiler() (closure.GoVersion, error) {
	value, err := goplsstage.SlotFile(filepath.Join(w.root, DockerfileRelative), "GO_VERSION")
	if err != nil {
		return "", refusal("%v in %s", err, DockerfileRelative)
	}
	compiler, err := closure.ParseGoVersion(value, "GO_VERSION")
	if err != nil {
		return "", refusal("Dockerfile ARG GO_VERSION=%s is not a Go version", value)
	}
	return compiler, nil
}

// check is `--check`: one load of the committed bytes, the two Dockerfile slot assertions,
// and the two lines the suites read. It writes nothing and starts no child.
func (w *writer) check() int {
	data := filepath.Join(w.root, DataRelative)
	if info, err := os.Lstat(data); err != nil || !info.IsDir() {
		return Report(w.stderr(), refusal(
			"to continue without committed gopls closure data at %s", DataRelative))
	}
	loaded, err := w.probes.load()(data)
	if err != nil {
		return Report(w.stderr(), err)
	}
	if err := w.assertSlots(loaded); err != nil {
		return Report(w.stderr(), err)
	}
	_, _ = fmt.Fprintf(w.stdout(), "%s: committed closure verified\ngopls=%s\ngo=%s\n",
		Prefix, loaded.Pin.Gopls, loaded.Pin.Go)
	return 0
}

// assertSlots holds the committed record to the Dockerfile's two slots: the release this
// closure names is the one the image asserts, and so is the compiler.
func (w *writer) assertSlots(loaded *closure.Data) error {
	raw, err := os.ReadFile(filepath.Join(w.root, DockerfileRelative))
	if err != nil {
		return refusal("cannot read the Dockerfile: %v", err)
	}
	goplsValue, err := goplsstage.Slot(raw, "GOPLS_VERSION")
	if err != nil {
		return refusal("%v in %s", err, DockerfileRelative)
	}
	if goplsValue != string(loaded.Pin.Gopls) {
		return refusal("Dockerfile ARG GOPLS_VERSION=%s does not equal the pinned %s",
			goplsValue, loaded.Pin.Gopls)
	}
	goValue, err := goplsstage.Slot(raw, "GO_VERSION")
	if err != nil {
		return refusal("%v in %s", err, DockerfileRelative)
	}
	if goValue != string(loaded.Pin.Go) {
		return refusal("Dockerfile ARG GO_VERSION=%s does not equal the pinned pin %s", goValue,
			loaded.Pin.Go)
	}
	return nil
}

// stageAndPublish is the policy once the owner exists: stage, bind, decide, report,
// revalidate, publish.
func (w *writer) stageAndPublish(guard Guard, goBinary string, compiler closure.GoVersion,
	before snapshot) int {
	staged := filepath.Join(w.owner, "stage")
	proposal, err := w.probes.stage()(guard.Context(), goplsstage.Request{
		Release: w.arguments.Release, Compiler: compiler,
		Current:    filepath.Join(w.root, DataRelative),
		Out:        staged,
		Dockerfile: filepath.Join(w.root, DockerfileRelative),
		ReviewedOn: w.arguments.ReviewedOn, Reviewer: w.arguments.Reviewer,
		Go: goBinary,
	}, goplsstage.Dependencies{
		Environment: w.request.Seams.Environment,
		Transport:   w.request.Seams.Transport,
		Runner:      w.probes.runner(w.request.Seams)(guard, goBinary),
		ScratchRoot: w.owner,
	})
	if guard.SignalAccepted() {
		return guard.Await()
	}
	transcript := ""
	switch {
	case err != nil:
		transcript = goplsstage.Prefix + ": " + trimNewlines(err.Error()) + "\n"
	case proposal != nil && proposal.Summary != "":
		transcript = proposal.Summary + "\n"
	}
	transcript = w.writeTranscript(transcript)
	w.printOut(transcript)
	if err != nil {
		// A renewal refusal wrote its proposal under Out: retain those exact bytes before
		// the owner goes away, and name the way back.
		kept, retainErr := w.retainProposal(guard, staged)
		if retainErr != nil {
			return w.conclude(guard, 1, nil, report{err: refusalLine(retainErr)})
		}
		if kept == "" {
			return w.conclude(guard, 1, nil, report{})
		}
		return w.conclude(guard, 1, []string{kept}, report{err: retainedHint(kept)})
	}
	unchanged, err := w.decide(staged)
	if err != nil {
		return w.conclude(guard, 1, nil, report{err: refusalLine(err)})
	}
	if unchanged {
		return w.conclude(guard, 0, nil, report{out: unchangedLine(w.arguments.Release)})
	}
	block, err := proposalBlock(staged)
	if err != nil {
		return w.conclude(guard, 1, nil, report{err: refusalLine(err)})
	}
	w.printOut(block)
	// Nothing may change while the proposal is reviewed: revalidate the committed set and
	// the exact bytes seen before staging, then publish.
	if err := preflight(w.root, w.probes.load()); err != nil {
		return w.conclude(guard, 1, nil, report{err: refusalLine(err)})
	}
	after, err := takeSnapshot(w.root)
	if err != nil {
		return w.conclude(guard, 1, nil, report{err: refusalLine(err)})
	}
	if !before.Equal(after) {
		return w.conclude(guard, 1, nil, report{err: Prefix + ": refusing a destination " +
			"changed during staging; rerun the upgrade\n"})
	}
	request, err := w.publicationRequest(staged)
	if err != nil {
		return w.conclude(guard, 1, nil, report{err: refusalLine(err)})
	}
	if w.request.Seams.Publish != nil {
		return w.request.Seams.Publish(guard, request)
	}
	return guard.Publish(request)
}

// conclude is the writer's own decision once the guard exists: the ownership word decides
// whether the lines are printed, and the tail disposes of the owner. A decision already
// lost to a signal waits for that decision instead of choosing a second one.
func (w *writer) conclude(guard Guard, status int, keep []string, lines report) int {
	if guard.SignalAccepted() {
		return guard.Await()
	}
	return guard.Conclude(status, keep, func() { lines.print(w) })
}

// refusalLine is one refusal as a printed line.
func refusalLine(err error) string {
	var decision *Refusal
	if errors.As(err, &decision) {
		return Prefix + ": refusing " + decision.Message + "\n"
	}
	return Prefix + ": " + trimNewlines(err.Error()) + "\n"
}
