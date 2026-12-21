package harness

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// WriteFileMode writes a fixture file with an explicit mode. Wrapper scripts
// and stagers need their executable bit before a child can execute them.
func WriteFileMode(r Reporter, path string, body []byte, mode os.FileMode) {
	r.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.Fatalf("cannot create the directory of %s: %v", path, err)
	}
	if err := os.WriteFile(path, body, mode); err != nil {
		r.Fatalf("cannot write %s: %v", path, err)
	}
}

// MustHaveTools fails the suite when a named prerequisite is absent. The
// black-box suites state their prerequisites instead of skipping.
func MustHaveTools(r Reporter, names ...string) {
	r.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			r.Fatalf("missing prerequisite: %s", name)
		}
	}
}

// BuildAVMPinFixture builds the fixture-tagged writer once per test process
// through the one build-line owner and returns the absolute path.
func BuildAVMPinFixture(r Reporter) string {
	r.Helper()
	return onceBuild(r, "avm-pin-fixture", func(root string) Spec {
		return Spec{Argv: []string{"bash", filepath.Join(root, "script", "build", "avm-pin.sh"), "--fixture"}, Dir: root}
	})
}

// BuildAVMRelease builds the release program once per test process through its
// stable locator and returns the absolute path.
func BuildAVMRelease(r Reporter) string {
	r.Helper()
	return onceBuild(r, "avm-release", func(root string) Spec {
		return Spec{Argv: []string{"bash", filepath.Join(root, "script", "release", "avm-release.sh"), "--print-binary"}, Dir: root}
	})
}

// BuildLocked runs build under the checkout's cross-process build lock and
// publishes the binary build printed as an immutable per-call copy.
//
// The build wrappers publish their shared output path by rename from a private
// stage under their own per-output lock (script/build/build-publication.sh), so
// a direct wrapper caller cannot expose a truncated file. This lock also
// serializes BuildLocked callers; the returned path is a fresh file published
// by rename inside its own directory, so it is never overwritten after it is
// returned even when a direct wrapper replaces the shared path.
func BuildLocked(root, name string, build func() (string, error)) (string, error) {
	lockDir := filepath.Join(root, "target", "pin-suite")
	if err := os.MkdirAll(lockDir, 0o755); err != nil {
		return "", fmt.Errorf("cannot create the build lock directory: %v", err)
	}
	lock, err := os.OpenFile(filepath.Join(lockDir, "once-build.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return "", fmt.Errorf("cannot open the build lock: %v", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		_ = lock.Close()
		return "", fmt.Errorf("cannot lock the build: %v", err)
	}
	defer func() {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}()
	source, err := build()
	if err != nil {
		return "", err
	}
	source = strings.TrimSpace(source)
	if !filepath.IsAbs(source) {
		return "", fmt.Errorf("the %s locator printed a relative path %q", name, source)
	}
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("the %s locator wrote no binary at %s", name, source)
	}
	body, err := os.ReadFile(source)
	if err != nil {
		return "", fmt.Errorf("cannot read the %s binary: %v", name, err)
	}
	parent := filepath.Join(lockDir, name)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("cannot create the %s directory: %v", name, err)
	}
	uniqueDir, err := os.MkdirTemp(parent, "run-")
	if err != nil {
		return "", fmt.Errorf("cannot create the %s copy directory: %v", name, err)
	}
	temporary, err := os.CreateTemp(uniqueDir, ".publish-")
	if err != nil {
		_ = os.RemoveAll(uniqueDir)
		return "", fmt.Errorf("cannot create the %s temporary copy: %v", name, err)
	}
	temporaryPath := temporary.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(temporaryPath)
			_ = os.RemoveAll(uniqueDir)
		}
	}()
	if _, err := temporary.Write(body); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("cannot write the %s copy: %v", name, err)
	}
	if err := temporary.Chmod(0o755); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("cannot mark the %s copy executable: %v", name, err)
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("cannot close the %s copy: %v", name, err)
	}
	final := filepath.Join(uniqueDir, filepath.Base(source))
	if err := os.Rename(temporaryPath, final); err != nil {
		return "", fmt.Errorf("cannot publish the %s copy: %v", name, err)
	}
	cleanup = false
	return final, nil
}

var oncePaths = struct {
	sync.Mutex
	paths map[string]string
}{paths: map[string]string{}}

func onceBuild(r Reporter, name string, spec func(root string) Spec) string {
	r.Helper()
	oncePaths.Lock()
	defer oncePaths.Unlock()
	if path, built := oncePaths.paths[name]; built {
		return path
	}
	root := Repository(r)
	unique, err := BuildLocked(root, name, func() (string, error) {
		result := Run(r, spec(root))
		if result.Status != 0 {
			return "", fmt.Errorf("cannot build %s\n%s", name, result.Report())
		}
		return strings.TrimSpace(result.Stdout), nil
	})
	if err != nil {
		r.Fatalf("%v", err)
	}
	oncePaths.paths[name] = unique
	return unique
}
