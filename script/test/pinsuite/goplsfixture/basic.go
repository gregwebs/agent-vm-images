// Package goplsfixture is the shared fixture machinery for the gopls closure suites.
//
// The gopls closure suites ported from Python sit on pinsuite/harness for the
// OS exec boundary; this package holds the synthetic module proxy, the closure
// builder, the writer repository tree and the signal channel those suites share.
// Nothing here imports a package under internal: a suite must be able to fail
// because the product is wrong.
package goplsfixture

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// FrozenOn and VerifiedAt are the last run in which a second implementation still
// existed. Both are fixed on purpose: moving them would claim a comparison that
// can no longer happen.
const (
	FrozenOn   = "2026-12-10"
	VerifiedAt = "26c0950"
	FrozenLine = "frozen: claims about the Go programs, last compared with a second " +
		"implementation on " + FrozenOn + " (" + VerifiedAt + ")"
)

// RepositoryRoot finds the checkout root by walking up to the module file.
func RepositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above the working directory")
		}
		dir = parent
	}
}

// GoRoot resolves the selected Go toolchain root the same way contracts.sh does.
func GoRoot(repoRoot string) (string, error) {
	cmd := exec.Command("go", "env", "GOROOT")
	cmd.Dir = repoRoot
	cmd.Env = MergeEnv(map[string]string{"GOTOOLCHAIN": "auto"})
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go env GOROOT: %w", err)
	}
	root := strings.TrimSpace(string(out))
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("go env GOROOT returned a relative root %q", root)
	}
	if info, err := os.Stat(filepath.Join(root, "bin", "go")); err != nil || info.IsDir() {
		return "", fmt.Errorf("go root %s has no bin/go: %v", root, err)
	}
	return root, nil
}

// GoVersion returns a Go command's version line without the "go" prefix.
func GoVersion(goBinary string) string {
	cmd := exec.Command(goBinary, "env", "GOVERSION")
	cmd.Env = CleanEnv(map[string]string{"PATH": filepath.Dir(goBinary) + ":/usr/bin:/bin",
		"GOTOOLCHAIN": "local", "GOENV": "off", "GOWORK": "off"})
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "go")
}

// Options configures one child process.
type Options struct {
	Dir      string
	Env      []string
	Timeout  time.Duration
	Stdin    string
	Combined bool
	// UMask is applied in the child before exec when non-nil.
	UMask *int
	// Setsid starts the child in a session of its own (the supervisor's child).
	Setsid bool
}

// Result is one child's status and streams.
type Result struct {
	Argv   []string
	Status int
	Stdout string
	Stderr string
	Output string
}

func (r Result) Report() string {
	if r.Output != "" || (r.Stdout == "" && r.Stderr == "") {
		return fmt.Sprintf("command: %s\nstatus: %d\noutput:\n%s",
			strings.Join(r.Argv, " "), r.Status, strings.TrimRight(r.Output, "\n"))
	}
	return fmt.Sprintf("command: %s\nstatus: %d\nstdout:\n%s\nstderr:\n%s",
		strings.Join(r.Argv, " "), r.Status, strings.TrimRight(r.Stdout, "\n"),
		strings.TrimRight(r.Stderr, "\n"))
}

// Run executes one child and treats a non-zero status as data.
func Run(argv []string, options Options) (Result, error) {
	if len(argv) == 0 {
		return Result{}, errors.New("cannot run an empty command")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return Result{Argv: argv}, err
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Dir = options.Dir
	if options.Env != nil {
		cmd.Env = options.Env
	}
	if options.Setsid {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if options.Stdin != "" {
		cmd.Stdin = strings.NewReader(options.Stdin)
	}
	var stdout, stderr bytes.Buffer
	var combined *os.File
	if options.Combined {
		combined, err = os.CreateTemp("", "gopls-fixture-combined.")
		if err != nil {
			return Result{Argv: argv}, err
		}
		defer func() { _ = combined.Close(); _ = os.Remove(combined.Name()) }()
		cmd.Stdout, cmd.Stderr = combined, combined
	} else {
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
	}
	if options.UMask != nil {
		old := syscall.Umask(*options.UMask)
		defer syscall.Umask(old)
	}
	if err := cmd.Start(); err != nil {
		return Result{Argv: argv}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	result := Result{Argv: argv}
	select {
	case err := <-done:
		if options.Combined {
			body, readErr := os.ReadFile(combined.Name())
			if readErr != nil {
				return result, readErr
			}
			result.Output = string(body)
		} else {
			result.Stdout, result.Stderr = stdout.String(), stderr.String()
		}
		if err == nil {
			return result, nil
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return result, err
		}
		result.Status = exit.ExitCode()
		return result, nil
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return result, fmt.Errorf("%s did not finish in %s", strings.Join(argv, " "), timeout)
	}
}

// Process is a running child whose streams are read while it runs.
type Process struct {
	command *exec.Cmd
	argv    []string
	mu      sync.Mutex
	stdout  strings.Builder
	stderr  strings.Builder
	done    chan error
	ended   chan struct{}
	waitErr error
}

// Start launches a child and drains both pipes into synchronized buffers.
func Start(argv []string, options Options) (*Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("cannot run an empty command")
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Dir = options.Dir
	if options.Env != nil {
		cmd.Env = options.Env
	}
	if options.Setsid {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if options.Stdin != "" {
		cmd.Stdin = strings.NewReader(options.Stdin)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if options.UMask != nil {
		old := syscall.Umask(*options.UMask)
		err = cmd.Start()
		syscall.Umask(old)
	} else {
		err = cmd.Start()
	}
	if err != nil {
		return nil, err
	}
	process := &Process{command: cmd, argv: argv, done: make(chan error, 1), ended: make(chan struct{})}
	var wg sync.WaitGroup
	drain := func(reader io.Reader, sink *strings.Builder) {
		defer wg.Done()
		buffer := make([]byte, 4096)
		for {
			n, readErr := reader.Read(buffer)
			if n > 0 {
				process.mu.Lock()
				sink.Write(buffer[:n])
				process.mu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}
	wg.Add(2)
	go drain(stdout, &process.stdout)
	go drain(stderr, &process.stderr)
	go func() {
		wg.Wait()
		waitErr := cmd.Wait()
		process.waitErr = waitErr
		process.done <- waitErr
		close(process.ended)
	}()
	return process, nil
}

func (p *Process) Pid() int { return p.command.Process.Pid }

// Running reports whether the child has not ended.
func (p *Process) Running() bool {
	select {
	case <-p.ended:
		return false
	default:
		return true
	}
}

// Signal sends one signal to the child process.
func (p *Process) Signal(signal os.Signal) error { return p.command.Process.Signal(signal) }

// Stdout and Stderr return the stream bytes observed so far.
func (p *Process) Stdout() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stdout.String()
}

func (p *Process) Stderr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.String()
}

// Wait waits for the child, returning the result and whether it finished in time.
func (p *Process) Wait(timeout time.Duration) (Result, bool) {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	result := Result{Argv: p.argv}
	select {
	case err := <-p.done:
		result.Stdout, result.Stderr = p.Stdout(), p.Stderr()
		if err == nil {
			return result, true
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			result.Status = exit.ExitCode()
			return result, true
		}
		return result, true
	case <-time.After(timeout):
		_ = p.command.Process.Kill()
		<-p.done
		result.Stdout, result.Stderr = p.Stdout(), p.Stderr()
		return result, false
	}
}

// Kill ends the child.
func (p *Process) Kill() error {
	if p.command.Process == nil {
		return nil
	}
	return p.command.Process.Kill()
}

// MergeEnv starts from the current environment, removes unset names and overrides
// with updates. It mirrors Python's os.environ copies.
func MergeEnv(updates map[string]string, unset ...string) []string {
	skip := map[string]bool{}
	for _, name := range unset {
		skip[name] = true
	}
	for name := range updates {
		skip[name] = true
	}
	env := make([]string, 0, len(os.Environ())+len(updates))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if skip[name] {
			continue
		}
		env = append(env, entry)
	}
	for name, value := range updates {
		env = append(env, name+"="+value)
	}
	return env
}

// CleanEnv builds an environment containing only the given map.
func CleanEnv(values map[string]string) []string {
	env := make([]string, 0, len(values))
	for name, value := range values {
		env = append(env, name+"="+value)
	}
	return env
}

// EnvironmentFrom returns a copy of the current environment with updates applied
// and named variables removed, preserving the exact inherited set.
func EnvironmentFrom(updates map[string]string, remove ...string) []string {
	return MergeEnv(updates, remove...)
}

// TempDir creates a resolved throwaway directory under the operating system's
// temporary root. The caller removes it.
func TempDir(prefix string) (string, error) {
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return resolved, nil
}

// ReadFile reads one file or fails with the path named.
func ReadFile(path string) ([]byte, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	return body, nil
}

// WriteFile writes one fixture file, creating its directory.
func WriteFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o644)
}

// SHA256Hex returns the lowercase hex digest.
func SHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// H1Of is Go's h1: base64 of sha256.
func H1Of(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "h1:" + base64.StdEncoding.EncodeToString(sum[:])
}

// H1GoMod is the go.sum hash of a root module's go.mod bytes.
func H1GoMod(raw []byte) string {
	inner := SHA256Hex(raw)
	return H1Of([]byte(inner + "  go.mod\n"))
}

// DigestTree maps every regular file under directory to its sha256.
func DigestTree(directory string) map[string]string {
	found := map[string]string{}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return found
	}
	_ = filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if entry.Type().IsRegular() {
			relative, relErr := filepath.Rel(directory, path)
			if relErr != nil {
				return nil
			}
			body, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil
			}
			found[filepath.ToSlash(relative)] = SHA256Hex(body)
		}
		return nil
	})
	return found
}

// SortedKeys returns map keys in lexical order.
func SortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// LinuxOrDarwin is the host name the helper builder takes.
func HostOS() string {
	if runtime.GOOS == "linux" {
		return "linux"
	}
	return "darwin"
}
