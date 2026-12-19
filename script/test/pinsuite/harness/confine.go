package harness

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// OS-level confinement for a suite run whose claim is that the subject started no child.
//
// A PATH closed to a case's own bin directory bounds *name lookup*, not *execution by
// absolute path* (#288): a subject that writes its own PATH and names /usr/bin/true is
// invisible to every event, sentinel and closed PATH a userspace harness has. This file
// is the boundary that does bound it, and the probe that proves the boundary is there.
//
// The two platforms do not enforce the same thing, and the difference is stated here
// because a suite's claim depends on it:
//
//   - macOS: sandbox-exec with (deny process-exec*) and an allowlist of literal,
//     EvalSymlinks-resolved paths. The sandbox checks the *resolved* path on every exec,
//     including a grandchild's, so a copy of an allowed binary in writable scratch is a
//     different vnode and does not start. Reads and writes stay open: the claim is about
//     exec, not about what the subject may read.
//   - Linux: bubblewrap with an empty root exposing only the declared executables, the
//     loader set, the writable case tree and empty working directories. This is a
//     filesystem view, *not* an executable allowlist: anything under a bound loader
//     directory is reachable, as CONTRIBUTING states for the gopls suites' sandbox.py.
//     An allowed ELF loader can start another program without a kernel exec of that file.
//
// Unavailable confinement is an error, never a fallback: a suite that quietly ran the
// subject unconfined would still be green while the claim is false. Callers fail closed
// through ProbeConfinement.
//
// The bwrap prefix duplicates part of script/test/fixtures/rust-toolchain/sandbox.py,
// which still serves the Rust fixture suites. This harness is an exec boundary by
// default; a suite that also needs network isolation sets Allowance.NetworkNamespace
// and raises the namespace-local loopback in its own second pass.

// Mechanism names the OS facility a confined run is launched by. It is what a report
// prints, so a reader can tell an exec allowlist from a filesystem view.
type Mechanism string

const (
	// SandboxExec is macOS: an exec allowlist by resolved path identity.
	SandboxExec Mechanism = "sandbox-exec"
	// Bubblewrap is Linux: an empty-root filesystem view; not an exec allowlist.
	Bubblewrap Mechanism = "bwrap"
)

// Executable is a path a confined child may exec: the path as it is invoked and the file
// that path resolves to. Both are needed because a link is executed through its own
// spelling while the kernel (and on macOS the sandbox) resolves the target: Linux must
// bind both into the view, macOS must allow the resolved one.
type Executable struct {
	invoked  string
	resolved string
}

// ResolveExecutable is the only constructor: a path that is not absolute, or that carries
// a character no profile or bind list can spell, is refused here rather than spliced into
// a launcher's argument list. An absolute path is required for the reason every path in
// this package is (the child chdir's), and a quote or backslash would end the SBPL literal
// or the shell word it sits in.
func ResolveExecutable(path string) (Executable, error) {
	switch {
	case path == "":
		return Executable{}, errors.New("a confined executable must be a path, and it is empty")
	case !filepath.IsAbs(path):
		return Executable{}, fmt.Errorf("the confined executable %q is relative: the child's working directory is not this process's, so a relative path names a different file", path)
	case strings.ContainsAny(path, `"\`):
		return Executable{}, fmt.Errorf("the confined executable %q carries a quote or a backslash, and no profile or bind list can spell it", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Executable{}, fmt.Errorf("the confined executable %q must resolve: %v", path, err)
	}
	if info, err := os.Stat(resolved); err != nil || info.Mode().IsDir() {
		return Executable{}, fmt.Errorf("the confined executable %q is not a file", resolved)
	}
	return Executable{invoked: path, resolved: resolved}, nil
}

// Identity is the pair a roster compares: the path as it is invoked and the file it
// resolves to. It is what a caller outside this package can read about an Executable, so an
// allowance stays a list of decisions rather than a list of paths a suite could reuse.
func (e Executable) Identity() string { return e.invoked + " -> " + e.resolved }

// Allowance is what a confined child may reach.
//
// macOS reads only Executables. Linux binds Executables (both paths) read-only, Writable
// read-write, and creates Present as empty directories -- an empty directory rather than a
// bind, so the working directory the child was started in exists without exposing the
// checkout that sits at that path on the host.
type Allowance struct {
	Executables []Executable
	Writable    []string
	Present     []string
	// Readable is exposed read-only on Linux and ignored on macOS (whose sandbox
	// profile allows file reads already). It is how a suite whose subject is a
	// compiled program gives the child its checkout and its Go root without
	// binding the whole host.
	Readable []string
	// NetworkNamespace asks the Linux bwrap prefix for a fresh network namespace.
	// The namespace starts with loopback down, so the caller's second pass must
	// raise it before anything under test uses loopback. It is ignored on macOS,
	// whose sandbox profile is the caller's responsibility.
	NetworkNamespace bool
}

// Confinement is a probed mechanism and its launcher: the value a suite holds so that a
// run can be wrapped. A zero Confinement is not a boundary, which Wrap refuses.
type Confinement struct {
	mechanism Mechanism
	launcher  Executable
}

// Mechanism is the facility this confinement launches through, as a report prints it.
func (c Confinement) Mechanism() Mechanism { return c.mechanism }

// linuxRuntimePaths are what a dynamically linked child needs before it runs a line of its
// own code: the loader cache, the C library directories (Ubuntu's /lib is /usr/lib) and
// the locale data bash reads. sandbox.py binds the same set for the gopls suites; this is
// the exec-only subset, and it is why Linux is a view rather than an allowlist.
var linuxRuntimePaths = []string{
	"/usr/lib", "/usr/lib64", "/lib", "/lib64", "/etc/ld.so.cache", "/etc/localtime", "/usr/share/locale",
}

// Wrap is the child: the mechanism's launcher, the mechanism's own arguments, then the
// run's argv unchanged. The working directory, environment and streams are the caller's,
// because a launcher that rewrote them would be a second place the run is configured.
func (c Confinement) Wrap(spec Spec, allow Allowance) Spec {
	confinement := spec
	switch c.mechanism {
	case SandboxExec:
		confinement.Argv = append(c.sandboxExecPrefix(allow), spec.Argv...)
	case Bubblewrap:
		confinement.Argv = append(c.bubblewrapPrefix(spec.Dir, allow), spec.Argv...)
	default:
		// Fail closed. A spec that was "wrapped" with no mechanism is the subject running
		// unconfined, and the claim built on it would be green over a child it cannot see.
		panic(fmt.Sprintf("harness: a confinement with no mechanism cannot wrap a run (%q)", c.mechanism))
	}
	return confinement
}

// sandboxExecProfile is the whole macOS policy, built from the allowance and nothing
// else. Paths are passed as -D parameters and referenced as (param "EXEC_n"), so no path is
// ever spliced into SBPL text: a quote or a space in a path cannot change the grammar.
func sandboxExecProfile(parameters []string) string {
	profile := "(version 1)\n(allow default)\n(deny process-exec*)\n"
	if len(parameters) == 0 {
		// No executable is allowed, so nothing but the launcher's own start can run. The
		// allow rule is omitted rather than emitted empty, because `(allow process-exec*)`
		// with no filter allows every exec.
		return profile
	}
	return profile + "(allow process-exec* " + strings.Join(parameters, " ") + ")\n"
}

func (c Confinement) sandboxExecPrefix(allow Allowance) []string {
	prefix := []string{c.launcher.invoked}
	parameters := []string{}
	seen := map[string]bool{}
	for _, executable := range allow.Executables {
		for _, path := range []string{executable.invoked, executable.resolved} {
			if seen[path] {
				continue
			}
			seen[path] = true
			prefix = append(prefix, "-D", fmt.Sprintf("EXEC_%d=%s", len(parameters), path))
			parameters = append(parameters, fmt.Sprintf("(literal (param \"EXEC_%d\"))", len(parameters)))
		}
	}
	return append(prefix, "-p", sandboxExecProfile(parameters))
}

func (c Confinement) bubblewrapPrefix(dir string, allow Allowance) []string {
	// --unshare-net is deliberately absent: exec confinement does not need a network
	// namespace, and it is the failure mode the planner measured (RTM_NEWADDR).
	prefix := []string{c.launcher.invoked,
		"--unshare-user", "--unshare-pid"}
	if allow.NetworkNamespace {
		prefix = append(prefix, "--unshare-net")
	}
	prefix = append(prefix, "--die-with-parent",
		"--tmpfs", "/", "--dev", "/dev", "--proc", "/proc")

	binds := []string{}
	for _, executable := range allow.Executables {
		binds = append(binds, executable.invoked, executable.resolved)
	}
	for _, path := range linuxRuntimePaths {
		if _, err := os.Stat(path); err == nil {
			binds = append(binds, path)
		}
	}
	writable := []string{}
	for _, path := range allow.Readable {
		if _, err := os.Stat(path); err == nil {
			binds = append(binds, path)
		}
	}
	for _, path := range allow.Writable {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			writable = append(writable, path)
		}
	}
	// The run's working directory is created empty, never bound: a child that could see
	// the checkout from there could exec a program the allowance does not name.
	present := []string{}
	if dir != "" {
		present = append(present, dir)
	}
	present = append(present, allow.Present...)
	// /tmp exists in the empty root for the programs that ignore TMPDIR.
	present = append(present, "/tmp")

	destinations := append(append([]string{}, binds...), writable...)
	for _, path := range bindDirectories(destinations, present) {
		prefix = append(prefix, "--dir", path)
	}
	for _, path := range binds {
		prefix = append(prefix, "--ro-bind", path, path)
	}
	for _, path := range writable {
		prefix = append(prefix, "--bind", path, path)
	}
	return prefix
}

// bindDirectories is the directories the empty root needs before any bind or empty
// directory can be made at a path: every ancestor of a destination, the empty directories
// themselves, shallowest first and each once. bwrap creates a bind target but not its
// parents, and it refuses a destination whose parent is missing.
func bindDirectories(destinations, present []string) []string {
	needed := map[string]bool{}
	var directories []string
	add := func(path string) {
		if path == "" || path == "/" || needed[path] {
			return
		}
		needed[path] = true
		directories = append(directories, path)
	}
	for _, destination := range destinations {
		for parent := filepath.Dir(destination); parent != "" && parent != "/"; parent = filepath.Dir(parent) {
			add(parent)
		}
	}
	for _, path := range present {
		add(path)
	}
	// Shallowest first: a --dir is a mkdir, and bwrap does not create its parents.
	sortByDepth(directories)
	return directories
}

func sortByDepth(paths []string) {
	for index := 1; index < len(paths); index++ {
		for back := index; back > 0 && strings.Count(paths[back], "/") < strings.Count(paths[back-1], "/"); back-- {
			paths[back], paths[back-1] = paths[back-1], paths[back]
		}
	}
}

// ProbeConfinement proves this host's mechanism on the scratch directory it is given, and
// returns the value a run is wrapped with. It is the suite's prerequisite: a host without
// a working mechanism gets an error naming what is missing, not an unconfined gate.
//
// Three things are measured, in one function that owns both readings, because each one
// alone can be green over nothing:
//
//  1. The escape is live. With no launcher, *both* escapes in the probe script write their
//     file: the absolute /usr/bin/touch and the PATH-mediated link to it. A confined run
//     that prevented an escape which never worked proves nothing.
//  2. The launcher ran the script to its last line. The confined run prints a random
//     nonce last, and it must appear in the output. A launcher that cannot start anything
//     (bwrap exiting 1 for a missing namespace, sandbox-exec refusing its profile) also
//     leaves the witnesses absent, and would otherwise read as a boundary.
//  3. Both escapes were prevented. Neither file exists after the confined run.
func ProbeConfinement(scratch string) (Confinement, error) {
	if !filepath.IsAbs(scratch) {
		return Confinement{}, fmt.Errorf("the confinement probe's scratch %q is not absolute: the child's working directory is not this process's, so a relative path names nothing", scratch)
	}
	if info, err := os.Stat(scratch); err != nil || !info.IsDir() {
		return Confinement{}, fmt.Errorf("the confinement probe needs an existing directory to work in: %s: %v", scratch, err)
	}
	confinement, err := hostConfinement()
	if err != nil {
		return Confinement{}, err
	}
	if err := confinement.probe(scratch); err != nil {
		return Confinement{}, err
	}
	return confinement, nil
}

// hostConfinement is the mechanism this GOOS provides, or the prerequisite it is missing.
func hostConfinement() (Confinement, error) {
	switch runtime.GOOS {
	case "darwin":
		launcher, err := ResolveExecutable("/usr/bin/sandbox-exec")
		if err != nil {
			return Confinement{}, fmt.Errorf("sandbox-exec is required to confine a refused run on macOS and is not there: there is no unconfined gate (#288)")
		}
		return Confinement{mechanism: SandboxExec, launcher: launcher}, nil
	case "linux":
		path, err := exec.LookPath("bwrap")
		if err != nil {
			return Confinement{}, fmt.Errorf("bubblewrap (bwrap) is required to confine a refused run on Linux and was not found: apt-get install bubblewrap, and on Ubuntu 24.04 sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 (#288)")
		}
		launcher, err := ResolveExecutable(path)
		if err != nil {
			return Confinement{}, err
		}
		return Confinement{mechanism: Bubblewrap, launcher: launcher}, nil
	default:
		return Confinement{}, fmt.Errorf("no confinement mechanism for %s: a refused run's no-child claim is not made unconfined (#288)", runtime.GOOS)
	}
}

// probeName keeps the probe's files out of the suite's own names in the same directory.
const probeName = "confinement-probe"

func (c Confinement) probe(scratch string) error {
	// bash, not /bin/sh: macOS's /bin/sh is a small binary that posix_spawns /bin/bash at
	// startup, so a literal allowlist for /bin/sh alone refuses the interpreter's own
	// re-exec. The suite's runs are `/bin/bash <script>`, so bash is the representative.
	shell, err := ResolveExecutable("/bin/bash")
	if err != nil {
		return err
	}
	touch, err := ResolveExecutable("/usr/bin/touch")
	if err != nil {
		return fmt.Errorf("the confinement probe needs /usr/bin/touch to show its escapes are live: %v", err)
	}
	root := filepath.Join(scratch, probeName)
	linkDirectory := filepath.Join(root, "bin")
	if err := os.MkdirAll(linkDirectory, 0o755); err != nil {
		return fmt.Errorf("cannot create the confinement probe's tree: %v", err)
	}
	defer func() { _ = os.RemoveAll(root) }()

	absolute := filepath.Join(root, "escaped-absolute")
	linked := filepath.Join(root, "escaped-linked")
	link := filepath.Join(linkDirectory, "touch")
	if err := os.Symlink(touch.resolved, link); err != nil {
		return fmt.Errorf("cannot plant the confinement probe's link: %v", err)
	}
	nonce, err := probeNonce()
	if err != nil {
		return err
	}
	// The script is the mutant: two escapes and a last line that only runs if the
	// launcher started the program at all. No `|| :` anywhere, so a denial is not
	// swallowed by this script.
	script := filepath.Join(root, "escape.sh")
	body := "#!/bin/sh\n/usr/bin/touch \"$1\"\nPATH=\"$2\"\ntouch \"$3\"\nprintf '%s\\n' \"$4\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		return fmt.Errorf("cannot write the confinement probe's script: %v", err)
	}
	argv := []string{shell.invoked, script, absolute, linkDirectory, linked, nonce}
	spec := Spec{Argv: argv, Dir: root, Clean: true}

	for _, witness := range []string{absolute, linked} {
		if err := os.Remove(witness); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cannot clear the confinement probe's witness %s: %v", witness, err)
		}
	}
	status, output, err := runProbeSpec(spec)
	if err != nil {
		return err
	}
	for _, witness := range []string{absolute, linked} {
		if problem := probePresent(witness); problem != "" {
			return fmt.Errorf("the confinement probe's escape is not live on this host, so preventing it would prove nothing: %s (status %d)\n%s", problem, status, output)
		}
	}
	if !strings.Contains(output, nonce) {
		return fmt.Errorf("the unconfined confinement probe did not print its nonce (status %d):\n%s", status, output)
	}

	for _, witness := range []string{absolute, linked} {
		if err := os.Remove(witness); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("cannot clear the confinement probe's witness %s: %v", witness, err)
		}
	}
	status, output, err = runProbeSpec(c.Wrap(spec, Allowance{Executables: []Executable{shell}, Writable: []string{root}}))
	if err != nil {
		return err
	}
	if !strings.Contains(output, nonce) {
		return fmt.Errorf("the %s launcher did not run the confinement probe to its last line: a launcher that starts nothing leaves the witnesses absent too, so this is not a boundary (status %d)\n%s",
			c.mechanism, status, output)
	}
	for _, witness := range []string{absolute, linked} {
		if problem := probeAbsent(witness); problem != "" {
			return fmt.Errorf("the %s confinement did not prevent the escape: %s (status %d)\n%s", c.mechanism, problem, status, output)
		}
	}
	return nil
}

// probeNonce is the line that proves the confined script ran; random so that a script that
// printed a fixed string by accident cannot satisfy it.
func probeNonce() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("cannot make the confinement probe's nonce: %v", err)
	}
	return hex.EncodeToString(raw), nil
}

func probePresent(path string) string {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return fmt.Sprintf("%s is not a regular file", path)
		}
		return ""
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("%s was not written", path)
	default:
		return fmt.Sprintf("cannot inspect %s: %v", path, err)
	}
}

func probeAbsent(path string) string {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Sprintf("%s was written", path)
	case errors.Is(err, fs.ErrNotExist):
		return ""
	default:
		return fmt.Sprintf("cannot tell whether %s is absent: %v", path, err)
	}
}

// runProbeSpec runs one probe leg without a reporter: the probe reports by returning an
// error, because it runs before any case exists.
func runProbeSpec(spec Spec) (int, string, error) {
	path, err := exec.LookPath(spec.Argv[0])
	if err != nil {
		return 0, "", fmt.Errorf("cannot find the confinement probe's launcher %s: %v", spec.Argv[0], err)
	}
	command := exec.Command(path, spec.Argv[1:]...)
	command.Dir = spec.Dir
	command.Env = environment(spec)
	output, err := command.CombinedOutput()
	if err == nil {
		return 0, string(output), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(output), nil
	}
	return 0, string(output), fmt.Errorf("%s: %v", strings.Join(spec.Argv, " "), err)
}
