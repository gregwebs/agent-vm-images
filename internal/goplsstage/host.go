package goplsstage

// Resolving the compiler. Two steps, and only these two programs are ever named:
//
//  1. ResolveGo finds the maintainer's `go` on PATH. It starts nothing, which is why the
//     writer can do it without a child and without a program-start capability.
//  2. ResolveToolchain asks that `go` where the pinned toolchain stands and returns
//     <root>/bin/go, the one program every later child is. Without this step a host `go`
//     that is not the pinned version re-execs the toolchain binary on the first child, and
//     the guard runner -- which allows exactly one program (plan §4.4 rule 1) -- refuses
//     it: a maintainer whose PATH `go` is not the pin could not run the writer at all.
//
// ResolveToolchain is the one child the program allowlist cannot cover, because its job is
// to name that allowlist: it runs through ChildProgramRunner -- the same guarded child
// runner with no allowlist -- so a signal ends it with everything else, and it writes
// nothing. A fixture build wraps that runner with its recorder, so the resolution is in the
// children log like every other child.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/gotool"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// ResolveGo is the maintainer host's `go`: the first executable `go` on this process's
// PATH, made absolute. An empty PATH entry is skipped rather than read as the current
// directory, because a writer that ran `go` out of whatever directory it was started in
// would be a different program than the one a maintainer selected.
func ResolveGo() (string, error) {
	for _, entry := range strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)) {
		if entry == "" {
			continue
		}
		candidate := filepath.Join(entry, "go")
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		if filepath.IsAbs(candidate) {
			return candidate, nil
		}
		working, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("cannot resolve %s: %v", candidate, err)
		}
		return filepath.Join(working, candidate), nil
	}
	return "", fmt.Errorf("missing prerequisite: go")
}

// ResolveToolchain names the one program a run may start: the pinned compiler.
//
// The host `go` answers `go env GOROOT` with GOTOOLCHAIN=go<version> selected, which is
// how the go command selects (and, on a first run, downloads) that toolchain; the root it
// reports is where the pinned compiler stands, so <root>/bin/go is the program the
// resolution, the staging and both cross-builds run as. Asking the host `go` to run
// anything else under that selection is what made it re-exec a second binary, so the
// selection is consumed here, once, and no later child carries it.
//
// GOTOOLCHAIN is the only key overridden. Where a toolchain may be fetched from is the
// maintainer's own configuration (GOPROXY, GOSUMDB, GOENV): the point of this step is to
// use the toolchain installation the host `go` would use, not to impose the run's closed
// child environment on a download that precedes the run. There is no timer: a first run may
// have to download a toolchain, and the guard's group termination is what bounds it.
func ResolveToolchain(runner gotool.Runner, hostGo string,
	compiler closure.GoVersion) (string, error) {
	if !filepath.IsAbs(hostGo) {
		return "", fmt.Errorf("cannot resolve the maintenance compiler %s: %q is not an "+
			"absolute path", compiler.Toolchain(), hostGo)
	}
	outcome, err := runner.Run(gotool.Child{
		Program: hostGo, Argv: []string{"env", "GOROOT"},
		Env: toolchainEnvironment(os.Environ(), compiler.Toolchain())})
	if err != nil {
		return "", fmt.Errorf("cannot resolve the maintenance compiler %s with %s: %v",
			compiler.Toolchain(), hostGo, err)
	}
	if outcome.Status != 0 {
		detail := strings.TrimSpace(outcome.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(outcome.Stdout)
		}
		if detail == "" {
			detail = fmt.Sprintf("status %d", outcome.Status)
		}
		return "", fmt.Errorf("cannot resolve the maintenance compiler %s with %s: %s",
			compiler.Toolchain(), hostGo, detail)
	}
	root := strings.TrimSpace(outcome.Stdout)
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("cannot resolve the maintenance compiler %s: %s reported the "+
			"GOROOT %q, which is not an absolute path", compiler.Toolchain(), hostGo, root)
	}
	binary := filepath.Join(root, "bin", "go")
	info, err := os.Stat(binary)
	if err != nil {
		return "", fmt.Errorf("cannot resolve the maintenance compiler %s: %s (%v)",
			compiler.Toolchain(), binary, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("cannot resolve the maintenance compiler %s: %s is not an "+
			"executable program", compiler.Toolchain(), binary)
	}
	return binary, nil
}

// toolchainEnvironment is this process's environment with the pin in force: GOTOOLCHAIN is
// set to the pin and GOFLAGS is dropped, because a caller's `-mod=vendor` is not an input
// to a toolchain selection and must not be read as one.
func toolchainEnvironment(environ []string, toolchain string) []string {
	kept := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		name, _, found := strings.Cut(entry, "=")
		if found && (name == "GOTOOLCHAIN" || name == "GOFLAGS") {
			continue
		}
		kept = append(kept, entry)
	}
	return append(kept, "GOTOOLCHAIN="+toolchain)
}

// ChildProgramRunner is the guarded child runner with no program allowlist. It exists for
// exactly one caller: ResolveToolchain, whose job is to name the program the allowlist
// (GuardRunner) then holds the run to. Every other child goes through GuardRunner.
type ChildProgramRunner struct {
	Children *publication.ChildRunner
}

// NewChildProgramRunner wraps a lifecycle: one group, one grace, one wait delay.
func NewChildProgramRunner(lifecycle publication.Lifecycle) *ChildProgramRunner {
	return &ChildProgramRunner{Children: publication.NewChildRunner(lifecycle)}
}

// Run starts the child the caller named, keeping its stderr for the refusal that reads it.
// The caller is ResolveToolchain.
func (r *ChildProgramRunner) Run(child gotool.Child) (gotool.Result, error) {
	var stderr bytes.Buffer
	outcome, err := r.Children.Run(publication.ChildCommand{
		Argv: append([]string{child.Program}, child.Argv...), Directory: child.Dir,
		Environment: child.Env, Stderr: &stderr})
	if err != nil {
		return gotool.Result{}, err
	}
	return gotool.Result{Stdout: outcome.Stdout, Stderr: stderr.String(),
		Status: outcome.Status}, nil
}
