package baseinputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	generatorPath  = "script/build/base-inputs.sh"
	verifierPath   = "images/verify-base-inputs.sh"
	extensionCheck = "examples/base-extension/check-base-identity.sh"
	manifestPath   = "images/base-inputs.sha256"
	extensionPath  = "examples/base-extension/Dockerfile"
	identityArg    = "AGENT_VM_BASE_IDENTITY"
	driftMessage   = "base-inputs: inputs/default drift; run: bash script/build/base-inputs.sh --write"
	placeholder    = "sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"
	emptyBlob      = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
)

var (
	repoRoot      string
	avmPinFixture string
	suiteRoot     string
	roots         = []string{".dockerignore", "Dockerfile", "apt-policy", "artifacts", "install-artifact.sh",
		"install-build-ca.sh", "install-pnpm.sh", "install-zellij.sh", "pnpm",
		"recipe-contract", "verify-base-inputs.sh"}
	fixtureFiles = map[string]string{
		"images/.dockerignore":                  "**/*.log\n**/node_modules\n",
		"images/Dockerfile":                     "FROM debian:13-slim\nCMD [\"/bin/bash\"]\n",
		"images/apt-policy/debian.sources":      "Types: deb\nURIs: http://deb.debian.org/debian\n",
		"images/artifacts/gh.json":              "{\"version\": \"0.0.0\"}\n",
		"images/artifacts/node.json":            "{\"version\": \"0.0.0\"}\n",
		"images/artifacts/node-release-key.asc": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n",
		"images/install-artifact.sh":            "#!/bin/sh\nset -eu\n",
		"images/install-build-ca.sh":            "#!/bin/sh\nset -eu\n",
		"images/install-pnpm.sh":                "#!/bin/sh\nset -eu\n",
		"images/install-zellij.sh":              "#!/bin/sh\nset -eu\n",
		"images/pnpm/pin.json":                  "{\"version\": \"11.11.0\"}\n",
		"images/pnpm/verify-pnpm.sh":            "#!/bin/sh\nset -eu\n",
		"images/recipe-contract/run-pnpm.sh":    "#!/bin/sh\nset -eu\n",
	}
	extensionFixture = "ARG BASE_IMAGE=agent-vm-base:local\n" +
		"ARG " + identityArg + "=" + placeholder + "\n" +
		"FROM ${BASE_IMAGE}\n" +
		"ARG " + identityArg + "\n" +
		"RUN --mount=type=bind,source=check-base-identity.sh,target=/tmp/check-base-identity.sh,ro \\\n" +
		"    sh /tmp/check-base-identity.sh \"$" + identityArg + "\"\n" +
		"CMD [\"true\"]\n"
)

func sha256Bytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func isHex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return true
}

type Repo struct {
	t    *testing.T
	root string
	repo string
	bin  string
}

func newRepo(t *testing.T, parent, name string) *Repo {
	t.Helper()
	root := harness.TempDir(t, name+".")
	repo := filepath.Join(root, name)
	bin := filepath.Join(root, name+"-bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, relative := range []string{generatorPath, "script/build/avm-pin.sh", verifierPath, extensionCheck} {
		harness.CopyFile(t, filepath.Join(repoRoot, relative), filepath.Join(repo, relative))
	}
	for relative, text := range fixtureFiles {
		destination := filepath.Join(repo, relative)
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, extensionPath), []byte(extensionFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("images/pnpm/*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "fixture@example.invalid"},
		{"config", "user.name", "Fixture"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.fsmonitor", "false"},
		{"config", "maintenance.auto", "false"},
		{"config", "gc.auto", "0"},
		{"add", "-A"},
		{"commit", "-qm", "baseline"},
	} {
		result := runGit(t, repo, args...)
		if result.Status != 0 {
			t.Fatalf("git %v failed: %s", args, result.Report())
		}
	}
	harness.CopyFile(t, avmPinFixture, filepath.Join(bin, "avm-pin"))
	if err := os.Chmod(filepath.Join(bin, "avm-pin"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Repo{t: t, root: root, repo: repo, bin: bin}
}

func runGit(t *testing.T, repo string, args ...string) harness.Result {
	t.Helper()
	return harness.Run(t, harness.Spec{Argv: append([]string{"git", "-C", repo}, args...)})
}

func (r *Repo) git(args ...string) harness.Result {
	r.t.Helper()
	return runGit(r.t, r.repo, args...)
}

func (r *Repo) environment(extra map[string]string) harness.Spec {
	env := map[string]string{
		"TMPDIR":                  r.root,
		"GIT_CEILING_DIRECTORIES": r.root,
		"PATH":                    r.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	for key, value := range extra {
		env[key] = value
	}
	return harness.Spec{
		Clean:    false,
		Combined: true,
		Dir:      r.repo,
		Env:      env,
		Unset:    []string{"GIT_INDEX_FILE", "FAKE_CP_RULE", "AGENT_VM_BASE_STAMP"},
	}
}

func (r *Repo) run(path, shell string, extraEnv map[string]string, arguments ...string) (int, string) {
	r.t.Helper()
	spec := r.environment(extraEnv)
	spec.Argv = append([]string{shell, path}, arguments...)
	if strings.Contains(extraEnv["AVM_PIN_FIXTURE_SEAMS"], "pause-at=") {
		process := harness.Start(r.t, spec)
		deadline := time.Now().Add(120 * time.Second)
		for {
			output := process.Output()
			if strings.Contains(output, "avm-pin-fixture: paused at ") {
				break
			}
			if !process.Running() {
				r.t.Fatalf("the writer exited before the pause:\n%s", output)
			}
			if time.Now().After(deadline) {
				r.t.Fatalf("the writer never reached the pause:\n%s", output)
			}
			time.Sleep(10 * time.Millisecond)
		}
		process.Signal(syscall.SIGTERM)
		result := process.Wait(r.t)
		return result.Status, result.Output
	}
	result := harness.Run(r.t, spec)
	return result.Status, result.Output
}

func (r *Repo) generator(arguments []string, extraEnv map[string]string) (int, string) {
	r.t.Helper()
	testCensus.Add("runs", 1)
	return r.run(filepath.Join(r.repo, generatorPath), "/bin/bash", extraEnv, arguments...)
}

func (r *Repo) verify(arguments []string, extraEnv map[string]string) (int, string) {
	r.t.Helper()
	return r.run(filepath.Join(r.repo, verifierPath), "/bin/sh", extraEnv, arguments...)
}

func (r *Repo) extensionCheck(arguments []string, extraEnv map[string]string) (int, string) {
	r.t.Helper()
	return r.run(filepath.Join(r.repo, extensionCheck), "/bin/sh", extraEnv, arguments...)
}

func (r *Repo) write() string {
	r.t.Helper()
	status, output := r.generator([]string{"--write"}, nil)
	if status != 0 {
		r.t.Fatalf("write failed:\n%s", output)
	}
	return output
}

func (r *Repo) check() (int, string) {
	r.t.Helper()
	return r.generator([]string{"--check"}, nil)
}

func (r *Repo) manifest() string {
	r.t.Helper()
	return string(harness.ReadFile(r.t, filepath.Join(r.repo, manifestPath)))
}

func (r *Repo) entries() [][2]string {
	r.t.Helper()
	var result [][2]string
	for _, line := range strings.Split(strings.TrimRight(r.manifest(), "\n"), "\n") {
		parts := strings.SplitN(line, "  ", 2)
		if len(parts) != 2 {
			r.t.Fatalf("manifest line malformed: %q", line)
		}
		result = append(result, [2]string{parts[0], parts[1]})
	}
	return result
}

func (r *Repo) identity() string {
	r.t.Helper()
	return "sha256:" + sha256Bytes(harness.ReadFile(r.t, filepath.Join(r.repo, manifestPath)))
}

func (r *Repo) extensionDefault() string {
	r.t.Helper()
	for _, line := range strings.Split(string(harness.ReadFile(r.t, filepath.Join(r.repo, extensionPath))), "\n") {
		if strings.HasPrefix(line, "ARG "+identityArg+"=") {
			return strings.SplitN(line, "=", 2)[1]
		}
	}
	r.t.Fatal("the fixture extension lost its default")
	return ""
}

func (r *Repo) snapshot() map[string][]byte {
	r.t.Helper()
	result := map[string][]byte{}
	err := filepath.WalkDir(r.repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(r.repo, path)
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(relative), "/")
		for _, part := range parts {
			if part == ".git" {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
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
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		result[filepath.ToSlash(relative)] = body
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return result
}

func (r *Repo) add(relative, text string) {
	r.t.Helper()
	path := filepath.Join(r.repo, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", relative)
}

func (r *Repo) refusal(status int, output, fragment string) {
	r.t.Helper()
	testCensus.Add("refusals", 1)
	if status != 1 {
		r.t.Fatalf("expected status 1, got %d:\n%s", status, output)
	}
	if !strings.Contains(output, fragment) {
		r.t.Fatalf("expected %q in:\n%s", fragment, output)
	}
}

func retainedWork(t *testing.T, output string) string {
	t.Helper()
	const phrase = "recovery material retained at "
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, phrase) {
			return strings.TrimSpace(strings.SplitN(line, phrase, 2)[1])
		}
	}
	t.Fatalf("no retention was reported:\n%s", output)
	return ""
}

func mapsEqual(left, right map[string][]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for name, body := range left {
		other, ok := right[name]
		if !ok || !bytes.Equal(body, other) {
			return false
		}
	}
	return true
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
