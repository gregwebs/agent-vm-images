package goplswriter

// The run itself: the CI gate, the owner, the staging call, the bind/no-op order, the
// preimage revalidation, the retained proposal, the request and the publication. The guard
// and the stager are injected, so a case reaches a named step without a compiler, a
// network, a signal or an exit; what the run hands them is what is asserted.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/goplsstage"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// fakeGuard is the run's lifecycle as a referee: it creates the scratch directories a
// witness can read, records the decision and the publication, and never ends a process.
type fakeGuard struct {
	scratch       []string
	starts        int
	published     []publication.Request
	publishStatus int
	concluded     struct {
		taken   bool
		status  int
		keep    []string
		printed bool
	}
	awaited  bool
	accepted bool
}

func (g *fakeGuard) Context() context.Context { return context.Background() }
func (g *fakeGuard) SignalAccepted() bool     { return g.accepted }
func (g *fakeGuard) Track(int)                {}
func (g *fakeGuard) Untrack(int)              {}

func (g *fakeGuard) Starting() (func(), bool) {
	g.starts++
	return func() {}, true
}

func (g *fakeGuard) NewScratch(parent, prefix string) (string, error) {
	directory, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", err
	}
	g.scratch = append(g.scratch, directory)
	return directory, nil
}

func (g *fakeGuard) Publish(request publication.Request) int {
	g.published = append(g.published, request)
	return g.publishStatus
}

func (g *fakeGuard) Conclude(status int, keep []string, report func()) int {
	g.concluded.taken, g.concluded.status, g.concluded.keep = true, status, keep
	if report != nil {
		report()
		g.concluded.printed = true
	}
	return status
}

func (g *fakeGuard) Await() int {
	g.awaited = true
	return 131
}

// run is one invocation's fixture: a checkout, the referee, the streams, the stager's
// candidate bytes and the probes.
type run struct {
	root             string
	invocation       []string
	guard            *fakeGuard
	stdout           *bytes.Buffer
	stderr           *bytes.Buffer
	seams            Seams
	probes           Probes
	candidate        map[string]string
	stageErr         error
	proposal         bool
	mutate           func()
	stageReq         *goplsstage.Request
	stageDeps        *goplsstage.Dependencies
	runnerGuard      Guard
	runnerGo         string
	hostGo           string
	pinnedGo         string
	resolutionRunner gotool.Runner
	loaded           bool
}

// thePin is what goplsstage.ResolveToolchain answers with in a fixture: a program that is
// deliberately not the host `go`, so a run that forgot to resolve it is visible.
const thePin = "/opt/pinned/go1.27.3/bin/go"

func newRun(t *testing.T, arguments ...string) *run {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("GITHUB_ACTIONS", "")
	r := &run{
		root:      newRoot(t),
		guard:     &fakeGuard{},
		stdout:    &bytes.Buffer{},
		stderr:    &bytes.Buffer{},
		seams:     Seams{Environment: gotool.Install()},
		candidate: candidateBytes(),
	}
	// The candidate's record is a readable pin; a renewal-refusal fixture swaps it for a
	// proposal in the stager below.
	r.candidate[DataRelative+"/"+string(closure.FilePin)] = stagedDocument
	// The Dockerfile's staged bytes are the committed ones, so a no-op fixture can write
	// the candidate into the checkout without destroying the slots the run reads.
	r.candidate[DockerfileRelative] = rootDockerfile
	r.invocation = append([]string{"--root", r.root}, arguments...)
	r.probes = Probes{
		Start:     func(publication.GuardOptions) Guard { return r.guard },
		ResolveGo: func() (string, error) { return "/usr/local/go/bin/go", nil },
		ResolveToolchain: func(runner gotool.Runner, hostGo string,
			compiler closure.GoVersion) (string, error) {
			r.hostGo, r.pinnedGo = hostGo, thePin+":"+compiler.Toolchain()
			r.resolutionRunner = runner
			return thePin, nil
		},
		Load: func(directory string) (*closure.Data, error) {
			r.loaded = true
			return &closure.Data{}, nil
		},
		Stage: func(ctx context.Context, request goplsstage.Request,
			dependencies goplsstage.Dependencies) (*goplsstage.Proposal, error) {
			r.stageReq, r.stageDeps = &request, &dependencies
			for destination, raw := range r.candidate {
				if r.proposal && destination == DataRelative+"/"+string(closure.FilePin) {
					continue
				}
				writeFile(t, stagedPath(request.Out, destination), raw)
			}
			if r.proposal {
				writeFile(t, filepath.Join(request.Out, "gopls-closure", ProposalFile),
					proposalDocument)
			}
			writeFile(t, filepath.Join(request.Out, "summary.txt"), "summary\n")
			if r.mutate != nil {
				r.mutate()
			}
			if r.stageErr != nil {
				return nil, r.stageErr
			}
			return &goplsstage.Proposal{Out: request.Out, Release: request.Release,
				Compiler: request.Compiler, Summary: "summary"}, nil
		},
		Runner: func(guard Guard, goBinary string) gotool.Runner {
			r.runnerGuard, r.runnerGo = guard, goBinary
			return nil
		},
	}
	// The writer stands in the resolved root; a case must leave the test process where it
	// found it.
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(working) })
	return r
}

func (r *run) upgrade() int {
	return Upgrade(Request{
		Invocation: Invocation{Root: r.root, Arguments: parseOrFailForTest(r.invocation)},
		Seams:      r.seams, Stdout: r.stdout, Stderr: r.stderr, probes: r.probes,
	})
}

// parseOrFailForTest parses a fixture's grammar, since the fixture also states the
// arguments Parse produced.
func parseOrFailForTest(args []string) Arguments {
	invocation, err := Parse(args)
	if err != nil {
		panic("the fixture's grammar does not parse: " + err.Error())
	}
	return invocation.Arguments
}

func (r *run) resolvedRoot(t *testing.T) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(r.root)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestTheRunStagesIntoTheOwnerUnderTheGuard(t *testing.T) {
	r := newRun(t, "v1.2.3")
	if status := r.upgrade(); status != 0 {
		t.Fatalf("the publication's status is %d:\n%s", status, r.stderr)
	}
	if len(r.guard.scratch) != 1 {
		t.Fatalf("the run created %d scratch directories, want the owner", len(r.guard.scratch))
	}
	owner := r.guard.scratch[0]
	if !strings.HasPrefix(filepath.Base(owner), "upgrade-gopls.") {
		t.Fatalf("the owner is %s, not an upgrade-gopls directory", owner)
	}
	if r.stageReq == nil || r.stageDeps == nil {
		t.Fatal("the run did not call the stager")
	}
	request := *r.stageReq
	if request.Out != filepath.Join(owner, "stage") ||
		r.stageDeps.ScratchRoot != owner {
		t.Fatalf("the candidate is not inside the owner: Out=%s ScratchRoot=%s owner=%s",
			request.Out, r.stageDeps.ScratchRoot, owner)
	}
	if request.Go != thePin || r.runnerGo != request.Go {
		t.Fatalf("the run starts %q and the runner's is %q", request.Go, r.runnerGo)
	}
	if r.runnerGuard != Guard(r.guard) {
		t.Fatal("the child runner was not built over the run's own guard")
	}
	if request.Current != filepath.Join(r.resolvedRoot(t), DataRelative) ||
		request.Dockerfile != filepath.Join(r.resolvedRoot(t), DockerfileRelative) {
		t.Fatalf("the stager was given %+v", request)
	}
	if request.Release != "v1.2.3" || request.Compiler != "1.27.3" {
		t.Fatalf("the selection is %s/%s", request.Release, request.Compiler)
	}
	if r.stageDeps.Environment.Proxy() != gotool.Install().Proxy() {
		t.Fatalf("the staging origin is %q", r.stageDeps.Environment.Proxy())
	}
	// The run publishes through the guard, not through anything of its own.
	if len(r.guard.published) != 1 {
		t.Fatalf("the run published %d times through the guard", len(r.guard.published))
	}
}

// TestTheRunnerGetsThePinnedCompiler is the witness for one program: the run resolves the
// Dockerfile's compiler through the host `go` and hands the runner *that* path, so a host
// whose `go` is not the pinned version never makes the run start the toolchain's binary as
// a second program (the guard runner allows one, plan §4.4 rule 1).
//
// Mutation: delete the ResolveToolchain call and pass `hostGo` to stageAndPublish -- this
// case reddens with `the run starts "/usr/local/go/bin/go"`, and the maintenance suite's
// "a layer pin the fixture cannot provide" row is the end-to-end shape of the same defect.
func TestTheRunnerGetsThePinnedCompiler(t *testing.T) {
	r := newRun(t, "v1.2.3")
	if status := r.upgrade(); status != 0 {
		t.Fatalf("the publication's status is %d:\n%s", status, r.stderr)
	}
	if r.hostGo != "/usr/local/go/bin/go" {
		t.Fatalf("the resolution was given %q as the host go", r.hostGo)
	}
	// The resolution runs through the guarded child runner, not through the staging
	// allowlist: it is what names that allowlist.
	if _, ok := r.resolutionRunner.(*goplsstage.ChildProgramRunner); !ok {
		t.Fatalf("the resolution ran through %T", r.resolutionRunner)
	}
	if r.pinnedGo != thePin+":go1.27.3" {
		t.Fatalf("the resolution was asked for %q, want the Dockerfile's go1.27.3", r.pinnedGo)
	}
	if r.stageReq == nil || r.stageReq.Go != thePin || r.runnerGo != thePin {
		t.Fatalf("the stager runs %q and the runner's is %q", r.stageReq.Go, r.runnerGo)
	}
	// Nothing but the pinned compiler is ever named: the host `go` exists only to be asked
	// where the pin stands.
	if r.runnerGo == r.hostGo {
		t.Fatalf("the runner got the host go %q", r.runnerGo)
	}
}

func TestTheRunRefusesAnUnresolvableCompiler(t *testing.T) {
	r := newRun(t, "v1.2.3")
	r.probes.ResolveToolchain = func(gotool.Runner, string,
		closure.GoVersion) (string, error) {
		return "", errors.New("cannot resolve the maintenance compiler go1.27.3")
	}
	if status := r.upgrade(); status != 1 {
		t.Fatalf("an unresolvable compiler exited %d:\n%s", status, r.stderr)
	}
	if !strings.Contains(r.stderr.String(), "cannot resolve the maintenance compiler") {
		t.Fatalf("the refusal is %q", r.stderr)
	}
	if r.stageReq != nil {
		t.Fatal("an unresolvable compiler staged something")
	}
	if len(r.guard.scratch) != 0 {
		t.Fatal("an unresolvable compiler created a scratch")
	}
}

func TestTheRunPublishesTheSixDestinations(t *testing.T) {
	r := newRun(t, "v1.2.3")
	if status := r.upgrade(); status != 0 {
		t.Fatalf("the publication's status is %d:\n%s", status, r.stderr)
	}
	if len(r.guard.published) != 1 {
		t.Fatalf("the run published %d times, want one", len(r.guard.published))
	}
	request := r.guard.published[0]
	if request.Root != r.resolvedRoot(t) || request.Owner != r.guard.scratch[0] {
		t.Fatalf("the request names %s / %s", request.Root, request.Owner)
	}
	if request.TempPrefix != "upgrade-gopls.publish." {
		t.Fatalf("the publication work directory is named %q", request.TempPrefix)
	}
	if len(request.Files) != len(destinations()) {
		t.Fatalf("the request carries %d files, want %d", len(request.Files),
			len(destinations()))
	}
	for index, staged := range request.Files {
		if staged.Path != destinations()[index] {
			t.Fatalf("file %d is %s, want %s", index, staged.Path, destinations()[index])
		}
		if string(staged.Raw) != r.candidate[staged.Path] {
			t.Fatalf("%s carries %q", staged.Path, staged.Raw)
		}
	}
	if request.Report.To != r.stdout {
		t.Fatal("the report does not go to the run's stdout")
	}
	if len(request.Report.Lines) == 0 ||
		!strings.Contains(request.Report.Lines[0], "published (v1.2.3)") {
		t.Fatalf("the report is %q", request.Report.Lines)
	}
	// The maintainer reads the proposal before anything is published.
	if !strings.Contains(r.stdout.String(), "Publishing does not approve anything") ||
		!strings.Contains(r.stdout.String(), "git diff -- "+DataRelative) {
		t.Fatalf("the run did not print the proposal:\n%s", r.stdout)
	}
}

func TestAnUnchangedRunPublishesNothing(t *testing.T) {
	r := newRun(t, "v1.2.3")
	committedTree(t, r.root, r.candidate)
	if status := r.upgrade(); status != 0 {
		t.Fatalf("the no-op route's status is %d:\n%s", status, r.stderr)
	}
	if len(r.guard.published) != 0 {
		t.Fatalf("the no-op route published %d times", len(r.guard.published))
	}
	if !r.guard.concluded.taken || r.guard.concluded.status != 0 {
		t.Fatalf("the no-op route concluded %+v", r.guard.concluded)
	}
	if !strings.Contains(r.stdout.String(), "unchanged (v1.2.3); nothing published") {
		t.Fatalf("the no-op route did not say so:\n%s", r.stdout)
	}
}

// TestABoundProposalIsComparedBeforeTheNoOpDecision is D2. A renewal whose proposal has
// drifted and whose staged bytes publish nothing used to report success, because the shell
// writer compared the proposal only on the publishing route.
func TestABoundProposalIsComparedBeforeTheNoOpDecision(t *testing.T) {
	r := newRun(t, "v1.2.3")
	committedTree(t, r.root, r.candidate)
	proposal, _ := proposalTree(t, r.candidate)
	// The proposal's go.sum is the reviewed one; the candidate the run stages is not.
	writeFile(t, filepath.Join(proposal, "gopls-closure", string(closure.FileGoSum)),
		"reviewed\n")
	r.invocation = append(r.invocation, "--proposal", proposal)
	if status := r.upgrade(); status != 1 {
		t.Fatalf("a drifted proposal on the no-op route exited %d:\n%s\n%s", status,
			r.stdout, r.stderr)
	}
	if len(r.guard.published) != 0 {
		t.Fatalf("a drifted proposal published %d times", len(r.guard.published))
	}
	if !strings.Contains(r.stderr.String(),
		"the reviewed proposal changed since it was retained: go.sum") {
		t.Fatalf("the bind did not name the drifted file:\n%s", r.stderr)
	}
	if strings.Contains(r.stdout.String(), "nothing published") {
		t.Fatalf("the run claimed the no-op route:\n%s", r.stdout)
	}
}

func TestAChangedDestinationDuringStagingRefuses(t *testing.T) {
	r := newRun(t, "v1.2.3")
	r.mutate = func() {
		writeFile(t, filepath.Join(r.root, DockerfileRelative), "ARG GO_VERSION=1.27.4\n")
	}
	if status := r.upgrade(); status != 1 {
		t.Fatalf("a destination changed during staging exited %d:\n%s", status, r.stderr)
	}
	if len(r.guard.published) != 0 {
		t.Fatalf("a changed destination published %d times", len(r.guard.published))
	}
	if !strings.Contains(r.stderr.String(),
		"a destination changed during staging; rerun the upgrade") {
		t.Fatalf("the run did not name the change:\n%s", r.stderr)
	}
}

func TestTheRunRetainsTheProposalTheStagerWrote(t *testing.T) {
	r := newRun(t, "v1.2.3")
	r.proposal = true
	r.stageErr = &goplsstage.Refusal{Message: "the reviewed scope changed"}
	if status := r.upgrade(); status != 1 {
		t.Fatalf("a renewal refusal exited %d:\n%s", status, r.stderr)
	}
	if len(r.guard.published) != 0 {
		t.Fatalf("a renewal refusal published %d times", len(r.guard.published))
	}
	if len(r.guard.concluded.keep) != 1 {
		t.Fatalf("the decision kept %q, want the retained proposal", r.guard.concluded.keep)
	}
	kept := r.guard.concluded.keep[0]
	if !strings.HasPrefix(filepath.Base(kept), "gopls-closure-proposal.") {
		t.Fatalf("the retained directory is %s", kept)
	}
	for _, path := range []string{
		filepath.Join(kept, "gopls-closure", ProposalFile),
		filepath.Join(kept, "Dockerfile"),
		filepath.Join(kept, "proposal.txt"),
	} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("the retained proposal is missing %s: %v", path, err)
		}
	}
	if !strings.Contains(r.stdout.String(), "gopls-closure-update: the reviewed scope changed") {
		t.Fatalf("the stager's refusal was not printed:\n%s", r.stdout)
	}
	if !strings.Contains(r.stderr.String(), "gopls-closure: proposal retained at "+kept) {
		t.Fatalf("the retained directory was not named:\n%s", r.stderr)
	}
}

func TestUpgradeRefusesInGitHubActionsBeforeTheGuard(t *testing.T) {
	r := newRun(t, "v1.2.3")
	t.Setenv("GITHUB_ACTIONS", "true")
	if status := r.upgrade(); status != 2 {
		t.Fatalf("CI was not refused with status 2: %d\n%s", status, r.stderr)
	}
	if !strings.Contains(r.stderr.String(),
		"gopls-closure: refusing GitHub Actions; pin maintenance is maintainer-host work") {
		t.Fatalf("the CI refusal does not carry the frozen prefix:\n%s", r.stderr)
	}
	if len(r.guard.scratch) != 0 || r.stageReq != nil || r.loaded {
		t.Fatal("the CI refusal created a scratch, staged or loaded anything")
	}
}

func TestCheckIsExemptFromTheCIGate(t *testing.T) {
	r := newRun(t, "--check")
	t.Setenv("GITHUB_ACTIONS", "true")
	if status := r.upgrade(); status != 1 {
		t.Fatalf("--check under CI exited %d, want the missing-data refusal:\n%s", status,
			r.stderr)
	}
	if !strings.Contains(r.stderr.String(),
		"gopls-closure: refusing to continue without committed gopls closure data at "+
			DataRelative) {
		t.Fatalf("--check did not name the missing data:\n%s", r.stderr)
	}
}

func TestTheRunRefusesASecondDockerfileSlot(t *testing.T) {
	r := newRun(t, "v1.2.3")
	writeFile(t, filepath.Join(r.root, DockerfileRelative),
		"ARG GOPLS_VERSION=v1.2.3\nARG GO_VERSION=1.27.3\nARG GO_VERSION=1.27.4\n")
	if status := r.upgrade(); status != 1 {
		t.Fatalf("a duplicated slot exited %d:\n%s", status, r.stderr)
	}
	if !strings.Contains(r.stderr.String(),
		"gopls-closure: refusing expected exactly one ARG GO_VERSION line in "+
			DockerfileRelative) {
		t.Fatalf("the slot refusal does not name the line:\n%s", r.stderr)
	}
	if r.stageReq != nil {
		t.Fatal("a duplicated slot reached the stager")
	}
}

func TestCheckAssertsTheDockerfileSlots(t *testing.T) {
	r := newRun(t, "--check")
	writeFile(t, filepath.Join(r.root, DataRelative+"/go.mod"), "committed\n")
	r.probes.Load = func(string) (*closure.Data, error) {
		return &closure.Data{Pin: closure.Pin{Gopls: "v1.2.3", Go: "1.27.3"}}, nil
	}
	if status := r.upgrade(); status != 0 {
		t.Fatalf("a matching --check exited %d:\n%s", status, r.stderr)
	}
	for _, line := range []string{"gopls-closure: committed closure verified",
		"gopls=v1.2.3", "go=1.27.3"} {
		if !strings.Contains(r.stdout.String(), line) {
			t.Fatalf("--check did not print %q:\n%s", line, r.stdout)
		}
	}
	// Each slot, one at a time.
	for _, test := range []struct {
		pin  closure.Pin
		want string
	}{
		{closure.Pin{Gopls: "v9.9.9", Go: "1.27.3"},
			"Dockerfile ARG GOPLS_VERSION=v1.2.3 does not equal the pinned v9.9.9"},
		{closure.Pin{Gopls: "v1.2.3", Go: "1.28.0"},
			"Dockerfile ARG GO_VERSION=1.27.3 does not equal the pinned pin 1.28.0"},
	} {
		r := newRun(t, "--check")
		writeFile(t, filepath.Join(r.root, DataRelative+"/go.mod"), "committed\n")
		pin := test.pin
		r.probes.Load = func(string) (*closure.Data, error) {
			return &closure.Data{Pin: pin}, nil
		}
		if status := r.upgrade(); status != 1 || !strings.Contains(r.stderr.String(), test.want) {
			t.Fatalf("--check exited %d with %q, want %q", status, r.stderr, test.want)
		}
	}
}

func TestTheRunRefusesAMissingGo(t *testing.T) {
	r := newRun(t, "v1.2.3")
	r.probes.ResolveGo = func() (string, error) { return "", errors.New("missing prerequisite: go") }
	if status := r.upgrade(); status != 1 {
		t.Fatalf("a missing go exited %d:\n%s", status, r.stderr)
	}
	if !strings.Contains(r.stderr.String(), "missing prerequisite: go") {
		t.Fatalf("the refusal is %q", r.stderr)
	}
	if len(r.guard.scratch) != 0 {
		t.Fatal("a missing go created a scratch")
	}
}
