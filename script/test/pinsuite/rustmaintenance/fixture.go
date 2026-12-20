package rustmaintenance

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/rustfixture"
)

var (
	repoRoot      string
	gpgDir        string
	writerPath    string
	fixtureRoot   *Fixture
	fixtureSecond *Fixture
)

type Fixture struct {
	Dist   *rustfixture.Dist
	Pinned string
	Root   string
}

type WriterResult struct {
	Status int
	Stdout string
	Stderr string
	Output string
}

func (r WriterResult) Combined() string {
	if r.Output != "" {
		return r.Output
	}
	return r.Stdout + r.Stderr
}

type fileState struct {
	mode uint32
	sha  string
}

func sha256Bytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func runMain(m *testing.M) int {
	reporter := mainReporter{}
	harness.MustHaveTools(reporter, "gpg", "gpgconf", "go", "bash")
	repoRoot = harness.Repository(reporter)
	found, err := exec.LookPath("gpg")
	if err != nil {
		reporter.Fatalf("missing prerequisite: gpg")
	}
	gpgDir = filepath.Dir(found)
	boundary := harness.Run(reporter, harness.Spec{
		Argv: []string{"go", "test", "-count=1", "-run", "TestImportsAreReviewed", "."},
		Dir:  filepath.Join(repoRoot, "examples", "layers", "rust-dev", "helper"),
		Env:  map[string]string{"GOFLAGS": "-mod=vendor", "GOPROXY": "off"},
	})
	if boundary.Status != 0 {
		reporter.Fatalf("the writer import boundary is broken; refusing to run the writer:\n%s", boundary.Report())
	}
	root, err := os.MkdirTemp("", "rustmaintenance.")
	if err != nil {
		reporter.Fatalf("cannot create the suite root: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		reporter.Fatalf("cannot resolve the suite root: %v", err)
	}
	root = resolved
	defer func() { _ = os.RemoveAll(root) }()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		reporter.Fatalf("cannot create %s: %v", binDir, err)
	}
	writerPath = filepath.Join(binDir, "avm-pin")
	build := harness.Run(reporter, harness.Spec{
		Argv: []string{"go", "build", "-trimpath", "-buildvcs=false", "-tags", "example_fixture", "-o", writerPath, "./cmd/avm-pin"},
		Dir:  repoRoot,
		Env:  map[string]string{"GOFLAGS": "-mod=vendor", "GOPROXY": "off"},
	})
	if build.Status != 0 {
		reporter.Fatalf("cannot build the fixture avm-pin: %s", build.Report())
	}
	fixtureDir := filepath.Join(root, "fixture")
	dist := rustfixture.Build(reporter, fixtureDir)
	rustfixture.Save(reporter, fixtureDir, dist)
	defer func() { _ = os.RemoveAll(filepath.Dir(dist.Gnupg)) }()
	dockerfile := filepath.Join(fixtureDir, "Dockerfile")
	harness.WriteFile(reporter, dockerfile, []byte("ARG RUST_TOOLCHAIN="+rustfixture.Channel+"\nFROM fixture\n"))
	stage := harness.Run(reporter, harness.Spec{
		Argv: []string{writerPath, "rust-toolchain", "stage",
			"--channel", rustfixture.Channel, "--rustup", rustfixture.RustupVersion,
			"--key", dist.Key, "--current", filepath.Join(fixtureDir, "absent"),
			"--out", filepath.Join(fixtureDir, "pinned"), "--dockerfile", dockerfile,
			"--verify-bootstrap-exception", "2026-01-02", "--reviewer", "fixture-reviewer"},
		Dir: fixtureDir,
		Env: map[string]string{"FIXTURE_DIST": fixtureDir, "GITHUB_ACTIONS": ""},
	})
	if stage.Status != 0 {
		reporter.Fatalf("cannot stage the fixture pin: %s", stage.Report())
	}
	pinned := filepath.Join(fixtureDir, "pinned", "rust-toolchain")
	fixtureRoot = &Fixture{Dist: dist, Pinned: pinned, Root: fixtureDir}
	secondDir := filepath.Join(root, "fixture-second")
	secondDist := rustfixture.Respawn(reporter, dist, secondDir, "-second-upstream-build")
	rustfixture.Save(reporter, secondDir, secondDist)
	fixtureSecond = &Fixture{Dist: secondDist, Pinned: pinned, Root: secondDir}
	return finalizeRustMain(m)
}

func newTree(t *testing.T, caseRoot string, fixture *Fixture) string {
	t.Helper()
	root := filepath.Join(caseRoot, "tree")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{
		"script/build/avm-pin.sh",
		"script/dev/upgrade-rust-toolchain.sh",
		"examples/layers/rust-dev/Dockerfile",
	} {
		harness.CopyFile(t, filepath.Join(repoRoot, relative), filepath.Join(root, relative))
	}
	harness.WriteFile(t, filepath.Join(root, "examples/layers/rust-dev/Dockerfile"),
		[]byte("ARG RUST_TOOLCHAIN="+rustfixture.Channel+"\nFROM fixture\n"))
	return root
}

func dataDirectory(treeRoot string) string {
	return filepath.Join(treeRoot, "examples", "layers", "rust-dev", "data", "rust-toolchain")
}

func environment(t *testing.T, caseRoot string, fixture *Fixture, treeRoot string, resetTmp bool) harness.Spec {
	t.Helper()
	tmp := filepath.Join(caseRoot, "tmp")
	if resetTmp {
		if err := os.RemoveAll(tmp); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/tmp"
	}
	entries := []string{filepath.Dir(writerPath), gpgDir, "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	return harness.Spec{
		Clean: true,
		Dir:   treeRoot,
		Env: map[string]string{
			"PATH":               strings.Join(entries, ":"),
			"HOME":               home,
			"TMPDIR":             tmp,
			"FIXTURE_DIST":       fixture.Dist.Root,
			"FIXTURE_REPOSITORY": repoRoot,
			"FIXTURE_TREE":       treeRoot,
			"LANG":               "C",
		},
	}
}

func runWriter(t *testing.T, caseRoot string, fixture *Fixture, treeRoot string, arguments []string, envExtra map[string]string) WriterResult {
	t.Helper()
	spec := environment(t, caseRoot, fixture, treeRoot, true)
	for key, value := range envExtra {
		spec.Env[key] = value
	}
	spec.Argv = append([]string{"/bin/bash", filepath.Join(treeRoot, "script/dev/upgrade-rust-toolchain.sh")}, arguments...)
	result := harness.Run(t, spec)
	return WriterResult{Status: result.Status, Stdout: result.Stdout, Stderr: result.Stderr}
}

func runWriterSeam(t *testing.T, caseRoot string, fixture *Fixture, treeRoot string, arguments []string, seams string) WriterResult {
	t.Helper()
	spec := environment(t, caseRoot, fixture, treeRoot, true)
	spec.Combined = true
	spec.Env["AVM_PIN_FIXTURE_SEAMS"] = seams
	spec.Env["AVM_PIN_FIXTURE_CAPTURE"] = filepath.Join(caseRoot, "capture")
	spec.Argv = append([]string{"/bin/bash", filepath.Join(treeRoot, "script/dev/upgrade-rust-toolchain.sh")}, arguments...)
	process := harness.Start(t, spec)
	deadline := time.Now().Add(120 * time.Second)
	paused := false
	for {
		output := process.Output()
		if strings.Contains(output, "avm-pin-fixture: paused at ") {
			paused = true
			break
		}
		if !process.Running() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the writer never reached the seam: %s", output)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if paused {
		process.Signal(syscall.SIGTERM)
	}
	result := process.Wait(t)
	return WriterResult{Status: result.Status, Output: result.Output}
}

func runWriterSignalledAfter(t *testing.T, caseRoot string, fixture *Fixture, treeRoot string, arguments []string) WriterResult {
	t.Helper()
	spec := environment(t, caseRoot, fixture, treeRoot, true)
	fetchLog := filepath.Join(caseRoot, "fetch.log")
	_ = os.Remove(fetchLog)
	spec.Env["FIXTURE_FAULT"] = "slow-manifest"
	spec.Env["FIXTURE_FETCH_LOG"] = fetchLog
	spec.Combined = true
	spec.Argv = append([]string{"/bin/bash", filepath.Join(treeRoot, "script/dev/upgrade-rust-toolchain.sh")}, arguments...)
	process := harness.Start(t, spec)
	deadline := time.Now().Add(120 * time.Second)
	for {
		if raw, err := os.ReadFile(fetchLog); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasSuffix(strings.TrimSpace(line), ".toml") {
					process.Signal(syscall.SIGTERM)
					result := process.Wait(t)
					return WriterResult{Status: result.Status, Output: result.Output}
				}
			}
		}
		if !process.Running() {
			t.Fatalf("the writer exited before fetching the manifest:\n%s", process.Output())
		}
		if time.Now().After(deadline) {
			t.Fatalf("the writer never fetched the manifest:\n%s", process.Output())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func writerCheck(t *testing.T, caseRoot string, fixture *Fixture, treeRoot string) bool {
	t.Helper()
	spec := environment(t, caseRoot, fixture, treeRoot, false)
	spec.Argv = []string{"/bin/bash", filepath.Join(treeRoot, "script/dev/upgrade-rust-toolchain.sh"), "--check"}
	return harness.Run(t, spec).Status == 0
}

func snapshotTree(t *testing.T, directory string) map[string]string {
	t.Helper()
	result := map[string]string{}
	if _, err := os.Stat(directory); os.IsNotExist(err) {
		return result
	}
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		result[filepath.ToSlash(relative)] = sha256Bytes(body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func fullSnapshot(t *testing.T, directory string) map[string]fileState {
	t.Helper()
	result := map[string]fileState{}
	if _, err := os.Stat(directory); os.IsNotExist(err) {
		return result
	}
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		result[filepath.ToSlash(relative)] = fileState{mode: uint32(info.Mode().Perm()), sha: sha256Bytes(body)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func equalSnapshots(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func equalFullSnapshots(left, right map[string]fileState) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func snapshotDifference(before, after map[string]fileState) string {
	keys := map[string]bool{}
	for key := range before {
		keys[key] = true
	}
	for key := range after {
		keys[key] = true
	}
	var changed []string
	for key := range keys {
		if before[key] != after[key] {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	preview := changed
	if len(preview) > 4 {
		preview = preview[:4]
	}
	return fmt.Sprintf("%d differ: %v", len(changed), preview)
}

func changedFiles(first, second map[string][]byte) int {
	keys := map[string]bool{}
	for key := range first {
		keys[key] = true
	}
	for key := range second {
		keys[key] = true
	}
	count := 0
	for key := range keys {
		a, aok := first[key]
		b, bok := second[key]
		if !aok || !bok || string(a) != string(b) {
			count++
		}
	}
	return count
}

func retainedPaths(result WriterResult) []string {
	var paths []string
	seen := map[string]bool{}
	for _, line := range strings.Split(result.Combined(), "\n") {
		var path string
		if strings.HasPrefix(line, "STOP: recover ") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				path = fields[2]
			}
		} else if index := strings.Index(line, "owner scratch retained at "); index >= 0 {
			path = strings.TrimSpace(line[index+len("owner scratch retained at "):])
		}
		if path != "" && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	return paths
}

func retainedWork(result WriterResult) string {
	for _, line := range strings.Split(result.Combined(), "\n") {
		if strings.HasPrefix(line, "STOP: recover ") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				return fields[2]
			}
		}
	}
	return ""
}

func cleanupRetained(result WriterResult) {
	for _, path := range retainedPaths(result) {
		_ = os.RemoveAll(path)
	}
}

func copyPin(t *testing.T, source, destination string) {
	t.Helper()
	if err := os.RemoveAll(destination); err != nil {
		t.Fatal(err)
	}
	harness.CopyTree(t, source, destination)
}
