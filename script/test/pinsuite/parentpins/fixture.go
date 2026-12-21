package parentpins

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	fixturesRelative   = "script/test/fixtures/parent-pins"
	publisherPath      = "script/dev/refresh-parent-pins.sh"
	stagerPath         = "script/dev/parent_pins.py"
	inventoryPath      = "images/parent-pins.json"
	layersReadme       = "examples/layers/README.md"
	baseDockerfile     = "images/Dockerfile"
	standardDockerfile = "images/standard/Dockerfile"
	baseManifest       = "images/base-inputs.sha256"
	extensionPath      = "examples/base-extension/Dockerfile"
	released           = "ghcr.io/gregwebs/agent-vm-standard"
	invocation         = "https://github.com/gregwebs/agent-vm-images/actions/runs/37775269427/attempts/1"
	sourceSHA          = "087f8bad3de624a5dad38f1669e7dea96996371a"
	releaseFixture     = "release/release.json"
	debianIndex        = "registry/debian-index.json"
	debianSource       = "https://github.com/debuerreotype/docker-debian-artifacts.git"
	debianRevision     = "9c4818e3bfd35139d3798b0420e9c46836658b2e"
	sourceKey          = "org.opencontainers.image.source"
	gapInstruction     = "RUN echo \"deb http://legacy.example stable main\" \\\n        > /etc/apt/sources.list.d/legacy.list \\\n && rm -rf /var/lib/apt/lists/*"
)

var (
	policyFiles  = []string{"images/apt-policy/debian.sources", "images/apt-policy/keyrings.sha256"}
	layerRecipes = []string{
		"examples/layers/chrome-devtools/Dockerfile",
		"examples/layers/go-dev/Dockerfile",
		"examples/layers/rust-dev/Dockerfile",
		"examples/layers/wirenboard-cpp/Dockerfile",
	}
	localIdentity         = []string{baseManifest, extensionPath}
	bootstrapDestinations = sortedStrings(concat([]string{inventoryPath}, policyFiles, []string{layersReadme, baseDockerfile}, localIdentity, layerRecipes))
	debianDestinations    = sortedStrings(concat([]string{inventoryPath}, policyFiles, []string{baseDockerfile}, localIdentity))
	releaseDestinations   = sortedStrings(concat([]string{inventoryPath, layersReadme}, layerRecipes))
)

func concat(groups ...[]string) []string {
	var out []string
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

var stagedFiles = map[string][]string{
	"": {"go.mod"},
	"images": {
		"Dockerfile", "standard/Dockerfile", ".dockerignore", "install-artifact.sh",
		"install-build-ca.sh", "install-pnpm.sh", "install-zellij.sh",
		"verify-base-inputs.sh", "base-inputs.sha256",
		"artifacts/node.json", "artifacts/gh.json",
		"artifacts/node-release-key.asc",
		"artifacts/gh-2.103.2-linux-amd64.bundle.jsonl",
		"artifacts/gh-2.103.2-linux-arm64.bundle.jsonl",
		"pnpm/pin.json", "pnpm/verify-pnpm.sh",
		"recipe-contract/run-install.sh", "recipe-contract/run-pnpm.sh",
		"recipe-contract/run-report.sh", "recipe-contract/download.sh",
		"recipe-contract/build.sh",
	},
	"examples": {
		"base-extension/Dockerfile", "base-extension/check-base-identity.sh",
		"layers/README.md",
		"layers/chrome-devtools/Dockerfile", "layers/go-dev/Dockerfile",
		"layers/rust-dev/Dockerfile", "layers/wirenboard-cpp/Dockerfile",
	},
	"script": {
		"dev/refresh-parent-pins.sh", "build/avm-pin.sh", "build/base-inputs.sh",
	},
}

var (
	avmPinFixturePath string
	avmReleasePath    string
	toolsBinaryPath   string
	suiteRepoRoot     string
	suiteRoot         string
)

type pinSpec struct {
	Tag        string
	Repository string
	Index      string
	Children   map[string]string
	Apt        map[string]string
}

type Case struct {
	t                 *testing.T
	root              string
	repo              string
	cwd               string
	fixtures          string
	tools             string
	specs             map[string]*pinSpec
	override          map[string]string
	goCommittedDigest string
	goPristine        string
	releaseJSON       string
	attest            map[string]string
	failures          map[string][]string
	hooks             []map[string]any
	before            map[string][]byte
	status            int
	output            string
}

func sha256Bytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func digestOf(path string, t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return "sha256:" + sha256Bytes(body)
}

func objValue(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, not an object", what, value)
	}
	return object
}

func arrValue(t *testing.T, value any, what string) []any {
	t.Helper()
	array, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is %T, not an array", what, value)
	}
	return array
}

func decodeJSON(t *testing.T, raw []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("cannot decode fixture JSON: %v", err)
	}
	return value
}

func writeJSON(t *testing.T, path string, value any, indent int) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", strings.Repeat(" ", indent))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newCase(t *testing.T, parent, name string) *Case {
	t.Helper()
	root := filepath.Join(parent, name)
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("cannot clear case %s: %v", root, err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("cannot create case %s: %v", root, err)
	}
	repo := filepath.Join(root, "repo")
	cwd := filepath.Join(root, "cwd")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	repository := suiteRepoRoot
	if repository == "" {
		repository = harness.Repository(t)
	}
	c := &Case{
		t:        t,
		root:     root,
		repo:     repo,
		cwd:      cwd,
		fixtures: filepath.Join(root, "fixtures"),
		tools:    filepath.Join(root, "bin"),
		override: map[string]string{},
		attest:   map[string]string{},
		failures: map[string][]string{},
	}
	for directory, entries := range stagedFiles {
		for _, entry := range entries {
			source := filepath.Join(repository, directory, entry)
			if directory == "" {
				source = filepath.Join(repository, entry)
			}
			destination := filepath.Join(repo, directory, entry)
			if directory == "" {
				destination = filepath.Join(repo, entry)
			}
			harness.CopyFile(t, source, destination)
		}
	}
	harness.CopyTree(t, filepath.Join(repository, "script", "release"), filepath.Join(repo, "script", "release"))
	basePath := filepath.Join(repo, baseDockerfile)
	baseBody, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	basePattern := regexp.MustCompile(`FROM debian:13-slim@sha256:[0-9a-f]{64}`)
	if err := os.WriteFile(basePath, basePattern.ReplaceAll(baseBody, []byte("FROM debian:13-slim")), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureSource := filepath.Join(repository, fixturesRelative)
	for _, name := range []string{"registry", "apt", "release"} {
		harness.CopyTree(t, filepath.Join(fixtureSource, name), filepath.Join(c.fixtures, name))
	}
	if err := os.MkdirAll(c.tools, 0o755); err != nil {
		t.Fatal(err)
	}
	harness.CopyFile(t, toolsBinaryPath, filepath.Join(c.tools, "tools"))
	if err := os.Chmod(filepath.Join(c.tools, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"docker", "gh", "curl"} {
		if err := os.Symlink("tools", filepath.Join(c.tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	harness.CopyFile(t, avmPinFixturePath, filepath.Join(c.tools, "avm-pin"))
	if err := os.Chmod(filepath.Join(c.tools, "avm-pin"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.specs = map[string]*pinSpec{
		"debian": {
			Tag: "debian:13-slim", Repository: "debian", Index: debianIndex,
			Children: map[string]string{"amd64": "registry/debian-amd64.json", "arm64": "registry/debian-arm64.json"},
			Apt:      map[string]string{"amd64": "apt", "arm64": "apt"},
		},
		"golang": {
			Tag: "golang:1.27.3-trixie", Repository: "golang", Index: "registry/golang-index.json",
			Children: map[string]string{"amd64": "registry/golang-amd64.json", "arm64": "registry/golang-arm64.json"},
		},
		"standard": {
			Tag: released, Repository: released, Index: "registry/standard-index.json",
			Children: map[string]string{"amd64": "registry/standard-amd64.json", "arm64": "registry/standard-arm64.json"},
		},
	}
	rustDev, err := os.ReadFile(filepath.Join(repo, "examples", "layers", "rust-dev", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`golang:[^ ]+@sha256:[0-9a-f]{64}`).Find(rustDev)
	if match == nil {
		t.Fatal("the rust-dev Dockerfile carries no committed Go reference")
	}
	c.goCommittedDigest = "golang@sha256:" + string(match[strings.LastIndex(string(match), "@sha256:")+len("@sha256:"):])
	c.goPristine = filepath.Join(root, "registry-committed")
	if err := os.MkdirAll(c.goPristine, 0o755); err != nil {
		t.Fatal(err)
	}
	harness.CopyFile(t, filepath.Join(c.fixtures, "registry", "golang-index.json"), filepath.Join(c.goPristine, "golang-index.json"))
	c.releaseJSON = filepath.Join(c.fixtures, releaseFixture)
	releaseBytes, err := os.ReadFile(c.releaseJSON)
	if err != nil {
		t.Fatal(err)
	}
	standardIndex, err := os.ReadFile(filepath.Join(c.fixtures, "registry", "standard-index.json"))
	if err != nil {
		t.Fatal(err)
	}
	c.attest = map[string]string{
		"repository":          "gregwebs/agent-vm-images",
		"workflow":            "gregwebs/agent-vm-images/.github/workflows/release-standard.yml",
		"source_sha":          sourceSHA,
		"invocation":          invocation,
		"release_json_sha256": sha256Bytes(releaseBytes),
		"index_digest":        sha256Bytes(standardIndex),
	}
	c.writeState()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "fixture@example.invalid"},
		{"config", "user.name", "Fixture"},
		{"config", "core.fsmonitor", "false"},
		{"config", "commit.gpgsign", "false"},
		{"config", "maintenance.auto", "false"},
		{"config", "gc.auto", "0"},
		{"add", "-A"},
		{"commit", "-qm", "baseline"},
	} {
		result := c.git(args...)
		if result.Status != 0 {
			t.Fatalf("git %v failed: %s", args, result.Report())
		}
	}
	c.snapshot()
	return c
}

func (c *Case) fixture(relative string) string {
	return filepath.Join(c.fixtures, relative)
}

func (c *Case) writeState() {
	registry := map[string]string{}
	images := map[string]map[string]string{}
	for _, spec := range c.specs {
		index := c.fixture(spec.Index)
		registry[spec.Tag] = index
		registry[spec.Repository+"@"+digestOf(index, c.t)] = index
		raw, err := os.ReadFile(index)
		if err != nil {
			c.t.Fatal(err)
		}
		var parsed map[string]any
		if err := json.Unmarshal(raw, &parsed); err != nil {
			parsed = map[string]any{}
		}
		if manifests, ok := parsed["manifests"].([]any); ok {
			for _, entry := range manifests {
				descriptor, _ := entry.(map[string]any)
				platform, _ := descriptor["platform"].(map[string]any)
				if platform["os"] != "linux" {
					continue
				}
				architecture, _ := platform["architecture"].(string)
				if architecture != "amd64" && architecture != "arm64" {
					continue
				}
				child := c.fixture(spec.Children[architecture])
				key := spec.Repository + "@" + fmt.Sprint(descriptor["digest"])
				registry[key] = child
				if len(spec.Apt) > 0 {
					images[key] = map[string]string{
						"/etc/apt":            c.fixture(spec.Apt[architecture] + "/etc/apt"),
						"/usr/share/keyrings": c.fixture(spec.Apt[architecture] + "/usr/share/keyrings"),
					}
				}
			}
		}
	}
	for key, value := range c.override {
		registry[key] = value
	}
	if _, present := registry[c.goCommittedDigest]; !present {
		registry[c.goCommittedDigest] = filepath.Join(c.goPristine, "golang-index.json")
	}
	failures := map[string][]string{}
	for key, value := range c.failures {
		failures[key] = value
	}
	hooks := c.hooks
	if hooks == nil {
		hooks = []map[string]any{}
	}
	state := map[string]any{
		"registry":  registry,
		"images":    images,
		"downloads": c.fixture("release"),
		"attest":    c.attest,
		"failures":  failures,
		"hooks":     hooks,
	}
	writeJSON(c.t, filepath.Join(c.root, "state.json"), state, 1)
}

func (c *Case) mutate(relative string, transform func(path string)) string {
	path := c.fixture(relative)
	transform(path)
	c.writeState()
	return path
}

func (c *Case) editJSON(path string, transform func(value any)) {
	c.t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		c.t.Fatal(err)
	}
	value := decodeJSON(c.t, raw)
	transform(value)
	writeJSON(c.t, path, value, 1)
}

func (c *Case) replaceFile(path, old, replacement string) {
	c.t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		c.t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, old) {
		c.t.Fatalf("%s no longer contains %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(text, old, replacement, 1)), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) git(args ...string) harness.Result {
	c.t.Helper()
	return harness.Run(c.t, harness.Spec{
		Argv: append([]string{"git", "-C", c.repo}, args...),
	})
}

func (c *Case) commit(message string) {
	c.t.Helper()
	c.git("add", "-A")
	c.git("commit", "-qm", message)
	c.snapshot()
}

func (c *Case) environment(extra map[string]string) harness.Spec {
	env := map[string]string{
		"PATH":                     c.tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TMPDIR":                   c.root,
		"HOME":                     c.root,
		"AVM_RELEASE_BIN":          avmReleasePath,
		"PARENT_PINS_FIXTURE_CASE": c.root,
	}
	for key, value := range extra {
		env[key] = value
	}
	return harness.Spec{
		Clean:    false,
		Combined: true,
		Dir:      c.cwd,
		Env:      env,
		Unset: []string{
			"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
			"GH_CONFIG_DIR", "GITHUB_ACTIONS", "BASH_ENV", "GH_PROMPT_DISABLED",
			"GH_NO_UPDATE_NOTIFIER",
		},
	}
}

func (c *Case) prepareRun() {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.root, "events.count"), []byte("0"), 0o644); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.root, "events.jsonl"), nil, 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) run(arguments []string, env map[string]string) int {
	c.t.Helper()
	return c.runScript(filepath.Join(c.repo, publisherPath), arguments, env)
}

func (c *Case) runScript(script string, arguments []string, env map[string]string) int {
	c.t.Helper()
	c.prepareRun()
	spec := c.environment(env)
	spec.Argv = append([]string{"/bin/bash", script}, arguments...)
	if strings.Contains(env["AVM_PIN_FIXTURE_SEAMS"], "pause-at=") {
		process := harness.Start(c.t, spec)
		deadline := time.Now().Add(120 * time.Second)
		for {
			output := process.Output()
			if strings.Contains(output, "avm-pin-fixture: paused at ") {
				break
			}
			if !process.Running() {
				c.t.Fatalf("the refresh exited before reaching the seam:\n%s", output)
			}
			if time.Now().After(deadline) {
				c.t.Fatalf("the refresh never reached the seam:\n%s", output)
			}
			time.Sleep(10 * time.Millisecond)
		}
		process.Signal(syscall.SIGTERM)
		result := process.Wait(c.t)
		c.status, c.output = result.Status, result.Output
	} else {
		result := harness.Run(c.t, spec)
		c.status, c.output = result.Status, result.Output
	}
	if err := c.violations(); err != nil {
		c.t.Fatalf("the fixture recorded a violation: %v\n%s", err, c.output)
	}
	entries, err := os.ReadDir(c.cwd)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(entries) != 0 {
		c.t.Fatalf("the publisher wrote into the caller directory: %v", entries)
	}
	return c.status
}

func (c *Case) violations() error {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.root, "events.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var found []string
	for index, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry struct {
			Kind  string          `json:"kind"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return fmt.Errorf("event line %d is not JSON: %v", index+1, err)
		}
		if entry.Kind == "violation" {
			var message string
			if err := json.Unmarshal(entry.Value, &message); err != nil {
				message = string(entry.Value)
			}
			found = append(found, message)
		}
	}
	if len(found) > 0 {
		return fmt.Errorf("%s", strings.Join(found, "; "))
	}
	return nil
}

func (c *Case) filesErr() (map[string][]byte, error) {
	result := map[string][]byte{}
	err := filepath.WalkDir(c.repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(c.repo, path)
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
		return nil, err
	}
	return result, nil
}

func (c *Case) files() map[string][]byte {
	c.t.Helper()
	files, err := c.filesErr()
	if err != nil {
		c.t.Fatal(err)
	}
	return files
}

func (c *Case) snapshot() map[string][]byte {
	c.t.Helper()
	c.before = c.files()
	return c.before
}

func (c *Case) changedSetErr() (map[string]bool, error) {
	after, err := c.filesErr()
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	for name, body := range after {
		before, ok := c.before[name]
		if !ok || !bytes.Equal(before, body) {
			changed[name] = true
		}
	}
	for name := range c.before {
		if _, ok := after[name]; !ok {
			changed[name] = true
		}
	}
	return changed, nil
}

func sortedChanged(changed map[string]bool) []string {
	names := make([]string, 0, len(changed))
	for name := range changed {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (c *Case) publishedOnlyErr(expected []string) error {
	allowed := map[string]bool{}
	for _, name := range expected {
		allowed[name] = true
	}
	changed, err := c.changedSetErr()
	if err != nil {
		return err
	}
	var unexpected []string
	for name := range changed {
		if !allowed[name] {
			unexpected = append(unexpected, name)
		}
	}
	if len(unexpected) > 0 {
		sort.Strings(unexpected)
		return fmt.Errorf("unexpected change: %v\n%s", unexpected, c.output)
	}
	return nil
}

func (c *Case) publishedOnly(expected []string) {
	c.t.Helper()
	if err := c.publishedOnlyErr(expected); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) unchangedErr() error {
	testCensus.Add("unchanged", 1)
	changed, err := c.changedSetErr()
	if err != nil {
		return err
	}
	if len(changed) > 0 {
		return fmt.Errorf("sources changed: %v\n%s", sortedChanged(changed), c.output)
	}
	return nil
}

func (c *Case) unchanged() {
	c.t.Helper()
	if err := c.unchangedErr(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) noWorkErr(retained bool) error {
	entries, err := os.ReadDir(c.root)
	if err != nil {
		return err
	}
	var leftover []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "refresh-parent-pins.") {
			leftover = append(leftover, entry.Name())
		}
	}
	if retained {
		if len(leftover) == 0 {
			return fmt.Errorf("no recovery material was retained")
		}
	} else if len(leftover) > 0 {
		return fmt.Errorf("the work directory was not removed: %v", leftover)
	}
	lock := filepath.Join(c.repo, ".git", "parent-pins.lock")
	if _, err := os.Lstat(lock); err == nil {
		return fmt.Errorf("the serialization lock leaked")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (c *Case) noWork(retained bool) {
	c.t.Helper()
	if err := c.noWorkErr(retained); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) retained() string {
	c.t.Helper()
	path, err := c.retainedErr()
	if err != nil {
		c.t.Fatal(err)
	}
	return path
}

func (c *Case) retainedErr() (string, error) {
	const phrase = "recovery material retained at "
	var lines []string
	for _, line := range strings.Split(c.output, "\n") {
		if strings.Contains(line, phrase) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("no retention was reported:\n%s", c.output)
	}
	path := strings.TrimSpace(strings.SplitN(lines[0], phrase, 2)[1])
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("the retained path is not a directory: %s", path)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(c.root)
	if err != nil {
		return "", err
	}
	if parent != root {
		return "", fmt.Errorf("the retained path is not the invocation work dir")
	}
	return path, nil
}

func (c *Case) recoverPath() string {
	c.t.Helper()
	path, err := c.recoverPathErr()
	if err != nil {
		c.t.Fatal(err)
	}
	return path
}

func (c *Case) recoverPathErr() (string, error) {
	const phrase = "STOP: recover "
	for _, line := range strings.Split(c.output, "\n") {
		if strings.Contains(line, phrase) {
			fields := strings.Fields(strings.SplitN(line, phrase, 2)[1])
			if len(fields) == 0 {
				return "", fmt.Errorf("STOP instruction names no path:\n%s", c.output)
			}
			path := fields[0]
			info, err := os.Stat(path)
			if err != nil || !info.IsDir() {
				return "", fmt.Errorf("the recovered path is not a directory: %s", path)
			}
			parent, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			root, err := filepath.EvalSymlinks(c.root)
			if err != nil {
				return "", err
			}
			if parent != root {
				return "", fmt.Errorf("the recovered path is not the invocation work dir")
			}
			return path, nil
		}
	}
	return "", fmt.Errorf("no STOP instruction was printed:\n%s", c.output)
}

func (c *Case) containers() map[string]map[string]any {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.root, "containers.json"))
	if os.IsNotExist(err) {
		return map[string]map[string]any{}
	}
	if err != nil {
		c.t.Fatal(err)
	}
	var value map[string]map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		c.t.Fatal(err)
	}
	return value
}

func (c *Case) liveContainers() []string {
	c.t.Helper()
	var live []string
	for identifier, entry := range c.containers() {
		active, _ := entry["live"].(bool)
		if active {
			live = append(live, identifier)
		}
	}
	sort.Strings(live)
	return live
}

func (c *Case) inventory() map[string]any {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.repo, inventoryPath))
	if err != nil {
		c.t.Fatal(err)
	}
	return objValue(c.t, decodeJSON(c.t, raw), "inventory")
}

func (c *Case) bootstrapErr() error {
	if status := c.run([]string{"--bootstrap"}, nil); status != 0 {
		return fmt.Errorf("bootstrap status %d\n%s", status, c.output)
	}
	return c.publishedOnlyErr(bootstrapDestinations)
}

func (c *Case) bootstrap() {
	c.t.Helper()
	if err := c.bootstrapErr(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) adoptErr() error {
	if err := c.bootstrapErr(); err != nil {
		return err
	}
	c.commit("adopt parent pins")
	return c.unchangedErr()
}

func (c *Case) adopt() {
	c.t.Helper()
	if err := c.adoptErr(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Case) shiftDebian() {
	c.t.Helper()
	c.mutate(debianIndex, func(path string) {
		c.editJSON(path, func(value any) {
			root := objValue(c.t, value, "debian index")
			root["annotations"] = map[string]any{"fixture": "shifted"}
		})
	})
}

func (c *Case) tamperMarker(relative string, transform func(value map[string]any)) {
	c.t.Helper()
	if relative != releaseFixture {
		c.t.Fatalf("tamperMarker only edits %s, not %s", releaseFixture, relative)
	}
	raw, err := os.ReadFile(c.releaseJSON)
	if err != nil {
		c.t.Fatal(err)
	}
	value := objValue(c.t, decodeJSON(c.t, raw), "release metadata")
	transform(value)
	writeJSON(c.t, c.releaseJSON, value, 1)
	updated, err := os.ReadFile(c.releaseJSON)
	if err != nil {
		c.t.Fatal(err)
	}
	c.attest["release_json_sha256"] = sha256Bytes(updated)
	c.writeState()
}

func (c *Case) publishRelease(version string) string {
	c.t.Helper()
	index := c.mutate("registry/standard-index.json", func(path string) {
		c.editJSON(path, func(value any) {
			root := objValue(c.t, value, "standard index")
			root["annotations"] = map[string]any{"fixture": "v" + version}
		})
	})
	reference := released + "@" + digestOf(index, c.t)
	c.tamperMarker(releaseFixture, func(value map[string]any) {
		value["version"] = version
		value["release_tag"] = "v" + version
		value["index_digest"] = strings.SplitN(reference, "@", 2)[1]
	})
	indexRaw, err := os.ReadFile(index)
	if err != nil {
		c.t.Fatal(err)
	}
	c.attest["index_digest"] = sha256Bytes(indexRaw)
	c.writeState()
	return reference
}

func (c *Case) renderBaseInputs() {
	c.t.Helper()
	spec := c.environment(nil)
	spec.Dir = c.repo
	spec.Argv = []string{"/bin/bash", filepath.Join(c.repo, "script", "build", "base-inputs.sh"), "--write"}
	result := harness.Run(c.t, spec)
	if result.Status != 0 {
		c.t.Fatalf("base-inputs --write failed\n%s", result.Report())
	}
}

func (c *Case) refusedErr(status int, fragment string, frozen bool) error {
	testCensus.Add("refusals", 1)
	if status != 1 {
		return fmt.Errorf("expected a refusal, got status %d\n%s", status, c.output)
	}
	if !strings.Contains(c.output, fragment) {
		return fmt.Errorf("expected %q in:\n%s", fragment, c.output)
	}
	if frozen {
		return c.unchangedErr()
	}
	return nil
}

func (c *Case) refused(status int, fragment string, frozen bool) {
	c.t.Helper()
	if err := c.refusedErr(status, fragment, frozen); err != nil {
		c.t.Fatal(err)
	}
}

func refusedValue(status int, output, fragment string, frozen bool) error {
	testCensus.Add("refusals", 1)
	if status != 1 {
		return fmt.Errorf("expected a refusal, got status %d\n%s", status, output)
	}
	if !strings.Contains(output, fragment) {
		return fmt.Errorf("expected %q in:\n%s", fragment, output)
	}
	if frozen {
		testCensus.Add("unchanged", 1)
	}
	return nil
}

func newFakeClock(days ...string) func() string {
	copied := append([]string(nil), days...)
	return func() string {
		if len(copied) > 1 {
			next := copied[0]
			copied = copied[1:]
			return next
		}
		return copied[0]
	}
}

func stableUTCDate(what, root string, clock func() string, call func(attemptRoot, today string) error) (string, error) {
	note := ""
	for attempt := 1; attempt <= 2; attempt++ {
		today := clock()
		snapshot := testCensus.Snapshot()
		attemptRoot := filepath.Join(root, fmt.Sprintf("%s-attempt-%d", what, attempt))
		if err := os.RemoveAll(attemptRoot); err != nil {
			return "", err
		}
		if err := os.MkdirAll(attemptRoot, 0o755); err != nil {
			return "", err
		}
		failure := call(attemptRoot, today)
		if clock() == today {
			if failure != nil {
				return note, failure
			}
			return note, nil
		}
		testCensus.Restore(snapshot)
		note = "retried: the UTC date rolled over"
	}
	return "", fmt.Errorf("%s: the UTC date rolled over twice while this case ran", what)
}

func withStableUTCDate(t *testing.T, what, root string, clock func() string, call func(attemptRoot, today string) error) string {
	t.Helper()
	note, err := stableUTCDate(what, root, clock, call)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return note
}

func utcToday() string {
	return time.Now().UTC().Format("2006-01-02")
}
