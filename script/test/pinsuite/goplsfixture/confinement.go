package goplsfixture

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	SandboxedEnv   = "FIXTURE_SANDBOXED"
	SandboxRootEnv = "FIXTURE_SANDBOX_ROOT"
	RecordedNetns  = "supervisor-netns.txt"
	NetnsPath      = "/proc/self/ns/net"
	ForgedMarker   = "the boundary could not be demonstrated (forged marker)"
)

// Refusal reports that the boundary could not be demonstrated.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

// Identity returns the network namespace inode behind a /proc/.../ns/net path.
func Identity(netns string) (string, bool) {
	info, err := os.Stat(netns)
	if err != nil {
		return "", false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return strconv.FormatUint(uint64(stat.Ino), 10), true
}

// RecordSupervisor records this process's network namespace for its children.
func RecordSupervisor(root string) error {
	identity, _ := Identity(NetnsPath)
	return os.WriteFile(filepath.Join(root, RecordedNetns), []byte(identity+"\n"), 0o644)
}

// SecondPassWitnessed reports whether an independent witness says this process is a
// genuine second pass.
func SecondPassWitnessed(root string, platform string, netns string) bool {
	if !strings.HasPrefix(platform, "linux") {
		return false
	}
	recorded := ""
	if body, err := os.ReadFile(filepath.Join(root, RecordedNetns)); err == nil {
		recorded = strings.TrimSpace(string(body))
	}
	current, _ := Identity(netns)
	return recorded != "" && current != "" && recorded != current
}

// AllowanceFrom resolves a list of executable paths into a harness allowance.
func AllowanceFrom(executables, writable, present, readable []string) (harness.Allowance, error) {
	both := func(paths []string) []string {
		seen := map[string]bool{}
		out := []string{}
		add := func(path string) {
			if path != "" && !seen[path] {
				seen[path] = true
				out = append(out, path)
			}
		}
		for _, path := range paths {
			add(path)
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				add(resolved)
			}
		}
		return out
	}
	allow := harness.Allowance{
		Writable: both(writable),
		Present:  append([]string(nil), present...),
		Readable: both(readable),
	}
	seen := map[string]bool{}
	for _, path := range executables {
		if seen[path] {
			continue
		}
		seen[path] = true
		executable, err := harness.ResolveExecutable(path)
		if err != nil {
			return harness.Allowance{}, err
		}
		allow.Executables = append(allow.Executables, executable)
	}
	return allow, nil
}

// Reexec replaces this process with the same argv inside the OS boundary. It returns
// only on error.
func Reexec(scratch string, allow harness.Allowance, markerEnv, root string, extra map[string]string) error {
	confinement, err := harness.ProbeConfinement(scratch)
	if err != nil {
		return &Refusal{Reason: err.Error()}
	}
	updates := map[string]string{markerEnv: "1"}
	if root != "" {
		updates[SandboxRootEnv] = root
	}
	for key, value := range extra {
		updates[key] = value
	}
	env := MergeEnv(updates)
	spec := harness.Spec{Argv: append([]string(nil), os.Args...), Env: updates}
	allow.NetworkNamespace = true
	wrapped := confinement.Wrap(spec, allow)
	if len(wrapped.Argv) == 0 {
		return fmt.Errorf("the confinement produced no argv")
	}
	return syscall.Exec(wrapped.Argv[0], wrapped.Argv, env)
}

// Boundary is the configuration a child needs to enter the OS boundary and prove it
// from inside.
type Boundary struct {
	Scratch     string
	Executables []string
	Writable    []string
	Present     []string
	Readable    []string
	Root        string
	MarkerEnv   string
	EnvExtra    map[string]string
	Witness     func(root string) bool
	SecondPass  func()
}

// Enter proves the boundary from inside it, re-execing into it when necessary.
func (b Boundary) Enter(prove func() string) error {
	markerEnv := b.MarkerEnv
	if markerEnv == "" {
		markerEnv = SandboxedEnv
	}
	witness := b.Witness
	if witness == nil {
		witness = func(root string) bool {
			return SecondPassWitnessed(root, runtime.GOOS, NetnsPath)
		}
	}
	refusal := prove()
	if refusal == "" {
		return nil
	}
	marker := os.Getenv(markerEnv) == "1"
	if marker && !witness(b.Root) {
		return &Refusal{Reason: fmt.Sprintf("%s: %s", ForgedMarker, refusal)}
	}
	if !marker {
		allow, err := AllowanceFrom(b.Executables, b.Writable, b.Present, b.Readable)
		if err != nil {
			return &Refusal{Reason: err.Error()}
		}
		if err := Reexec(b.Scratch, allow, markerEnv, b.Root, b.EnvExtra); err != nil {
			return err
		}
		return nil
	}
	if err := PrepareSecondPass(b.Executables); err != nil {
		return &Refusal{Reason: err.Error()}
	}
	if b.SecondPass != nil {
		b.SecondPass()
	}
	if refusal = prove(); refusal != "" {
		return &Refusal{Reason: "the boundary could not be demonstrated: " + refusal}
	}
	return nil
}
