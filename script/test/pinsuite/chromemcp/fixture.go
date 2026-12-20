package chromemcp

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	exampleDir   = "examples/layers/chrome-devtools"
	inputsDir    = exampleDir + "/data/chrome-devtools-mcp"
	bundleRel    = exampleDir + "/data/chrome-devtools-mcp.sigstore.json"
	updaterPath  = "script/dev/upgrade-chrome-devtools-mcp.sh"
	registryBase = "https://registry.npmjs.org"
	nextVersion  = "9.9.9"
)

var (
	sources      = []string{updaterPath, "script/build/avm-pin.sh", "script/build/chrome-mcp-provenance.sh"}
	destinations = []string{
		inputsDir + "/package.json",
		inputsDir + "/pnpm-lock.yaml",
		inputsDir + "/pnpm-workspace.yaml",
		inputsDir + "/pnpm-inputs.sha256",
		bundleRel,
	}
	repoRoot      string
	suiteRoot     string
	avmPinFixture string
	toolsBinary   string
)

const lockTemplate = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: false
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      chrome-devtools-mcp:
        specifier: %s
        version: %s

packages:

  chrome-devtools-mcp@%s:
    resolution: {integrity: sha512-%s}
    engines: {node: ^20.19.0 || ^22.12.0 || >=23}
    hasBin: true

snapshots:

  chrome-devtools-mcp@%s: {}
`

const bundleText = `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"fixture":"chrome-mcp-upgrade"},"dsseEnvelope":{"payload":"fixture"}}` + "\n"

func tarballBytes(version, mode string) []byte {
	if mode == "bad" {
		return []byte("fixture tarball chrome-devtools-mcp@" + version + " (not the published bytes)\n")
	}
	return []byte("fixture tarball chrome-devtools-mcp@" + version + "\n")
}

func integrityValue(version string) string {
	sum := sha512.Sum512(tarballBytes(version, "ok"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func lockText(version, integrity, extra string) string {
	if integrity == "" {
		integrity = integrityValue(version)
	}
	text := fmt.Sprintf(lockTemplate, version, version, version, integrity, version)
	if extra != "" {
		text = strings.Replace(text, "packages:\n\n", "packages:\n\n  "+extra+"@1.0.0:\n    resolution: {integrity: sha512-Zml4dHVyZQ==}\n", 1)
		text = strings.Replace(text, "snapshots:\n\n", "snapshots:\n\n  "+extra+"@1.0.0: {}\n", 1)
	}
	return text
}

func pinsFor(feeds map[string][]byte) string {
	names := make([]string, 0, len(feeds))
	for name := range feeds {
		names = append(names, name)
	}
	sort.Strings(names)
	var builder strings.Builder
	for _, name := range names {
		builder.WriteString(sha256Hex(feeds[name]))
		builder.WriteString("  ")
		builder.WriteString(name)
		builder.WriteString("\n")
	}
	return builder.String()
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type targetContent struct {
	exists bool
	body   []byte
}

type Case struct {
	t           *testing.T
	root        string
	repo        string
	inputs      string
	selected    string
	workspace   []byte
	manifestRaw []byte
	targets     []string
	files       map[string][]byte
	before      []targetContent
	tools       string
	log         string
	stateFile   string
	baseEnv     map[string]string
	runs        int
	status      int
	output      string
}

func newCase(t *testing.T, parent, name, state string) *Case {
	t.Helper()
	root := harness.TempDir(t, name+".")
	repo := filepath.Join(root, "repo")
	for _, source := range sources {
		harness.CopyFile(t, filepath.Join(repoRoot, source), filepath.Join(repo, source))
	}
	harness.CopyTree(t, filepath.Join(repoRoot, exampleDir), filepath.Join(repo, exampleDir))
	inputs := filepath.Join(repo, inputsDir)
	manifestRaw := harness.ReadFile(t, filepath.Join(inputs, "package.json"))
	var manifest map[string]any
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	dependencies, _ := manifest["dependencies"].(map[string]any)
	selected, _ := dependencies["chrome-devtools-mcp"].(string)
	if selected == "" {
		t.Fatal("the committed manifest has no chrome-devtools-mcp selection")
	}
	workspace := harness.ReadFile(t, filepath.Join(inputs, "pnpm-workspace.yaml"))
	c := &Case{
		t:           t,
		root:        root,
		repo:        repo,
		inputs:      inputs,
		selected:    selected,
		workspace:   workspace,
		manifestRaw: manifestRaw,
		tools:       filepath.Join(root, "bin"),
		log:         filepath.Join(root, "events.jsonl"),
		stateFile:   filepath.Join(root, "docker.json"),
	}
	c.writeCommittedState(state)
	for _, relative := range destinations {
		c.targets = append(c.targets, filepath.Join(repo, relative))
	}
	c.files = c.snapshot()
	c.before = c.bytes()
	if err := os.MkdirAll(c.tools, 0o755); err != nil {
		t.Fatal(err)
	}
	harness.CopyFile(t, toolsBinary, filepath.Join(c.tools, "tools"))
	if err := os.Chmod(filepath.Join(c.tools, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"docker", "gh", "curl"} {
		if err := os.Symlink("tools", filepath.Join(c.tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	harness.CopyFile(t, avmPinFixture, filepath.Join(c.tools, "avm-pin"))
	if err := os.Chmod(filepath.Join(c.tools, "avm-pin"), 0o755); err != nil {
		t.Fatal(err)
	}
	targetsJSON, err := json.Marshal(c.targets)
	if err != nil {
		t.Fatal(err)
	}
	c.baseEnv = map[string]string{
		"PATH":                  c.tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TMPDIR":                root,
		"AVM_CHROME_ROOT":       repo,
		"AVM_CHROME_LOG":        c.log,
		"AVM_CHROME_STATE":      c.stateFile,
		"AVM_CHROME_CONTAINERS": filepath.Join(root, "containers"),
		"AVM_CHROME_WORK_ROOT":  root,
		"AVM_CHROME_VERSION":    nextVersion,
		"AVM_CHROME_TARGETS":    string(targetsJSON),
	}
	return c
}

func (c *Case) writeCommittedState(state string) {
	lock := filepath.Join(c.inputs, "pnpm-lock.yaml")
	pins := filepath.Join(c.inputs, "pnpm-inputs.sha256")
	bundle := filepath.Join(c.repo, bundleRel)
	switch state {
	case "existing":
		harness.WriteFile(c.t, lock, []byte(lockText(c.selected, "", "")))
		harness.WriteFile(c.t, pins, []byte(pinsFor(c.feeds(c.selected))))
		harness.WriteFile(c.t, bundle, []byte(bundleText))
	case "first":
		for _, path := range []string{lock, pins, bundle} {
			if err := os.Remove(path); err != nil {
				c.t.Fatal(err)
			}
		}
	default:
		c.t.Fatalf("unknown committed state %q", state)
	}
}

func (c *Case) packageJSON(version string) []byte {
	c.t.Helper()
	old := `"chrome-devtools-mcp": "` + c.selected + `"`
	if !bytes.Contains(c.manifestRaw, []byte(old)) {
		c.t.Fatalf("the committed manifest does not carry %s", old)
	}
	replacement := `"chrome-devtools-mcp": "` + version + `"`
	updated := bytes.Replace(c.manifestRaw, []byte(old), []byte(replacement), 1)
	var parsed map[string]any
	if err := json.Unmarshal(updated, &parsed); err != nil {
		c.t.Fatal(err)
	}
	return updated
}

func (c *Case) feeds(version string) map[string][]byte {
	return map[string][]byte{
		"package.json":        c.packageJSON(version),
		"pnpm-lock.yaml":      []byte(lockText(version, "", "")),
		"pnpm-workspace.yaml": c.workspace,
	}
}

func (c *Case) unsetVars() []string {
	return []string{
		"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
		"GH_HOST", "GITHUB_ACTIONS", "BASH_ENV", "GH_CONFIG_DIR", "GH_PROMPT_DISABLED",
		"GH_NO_UPDATE_NOTIFIER",
	}
}

func (c *Case) prepare(settings, extra map[string]string) (harness.Spec, string) {
	c.t.Helper()
	harness.WriteFile(c.t, c.log, nil)
	harness.WriteFile(c.t, c.stateFile, []byte(`{"containers": {}}`))
	env := map[string]string{}
	for key, value := range c.baseEnv {
		env[key] = value
	}
	for key, value := range extra {
		env[key] = value
	}
	for _, key := range []string{"version", "lock", "start", "tarball", "attestations", "gh"} {
		if value, present := settings[key]; present {
			env["AVM_CHROME_"+strings.ToUpper(key)] = value
		}
	}
	var seams []string
	if value, present := settings["publish"]; present {
		seams = append(seams, "fail-write="+value)
	}
	if value, present := settings["rollback"]; present {
		seams = append(seams, "fail-restore="+value)
	}
	if len(seams) > 0 {
		env["AVM_PIN_FIXTURE_SEAMS"] = strings.Join(seams, ",")
	}
	env["AVM_PIN_FIXTURE_CAPTURE"] = filepath.Join(c.root, "capture")
	c.runs++
	cwd := filepath.Join(c.root, fmt.Sprintf("cwd%d", c.runs))
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		c.t.Fatal(err)
	}
	spec := harness.Spec{
		Clean:    false,
		Combined: true,
		Dir:      cwd,
		Env:      env,
		Unset:    c.unsetVars(),
	}
	spec.Argv = append([]string{"/bin/bash", filepath.Join(c.repo, updaterPath)}, []string{}...)
	return spec, cwd
}

func (c *Case) settle(cwd string) {
	c.t.Helper()
	entries, err := os.ReadDir(cwd)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(entries) != 0 {
		c.t.Fatalf("the updater wrote into the caller working directory: %v", entries)
	}
	if err := c.violations(); err != nil {
		c.t.Fatalf("the fixture recorded a violation: %v\n%s", err, c.output)
	}
}

func (c *Case) rawEvents() ([]byte, error) {
	raw, err := os.ReadFile(c.log)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		if index := bytes.LastIndexByte(raw, '\n'); index >= 0 {
			raw = raw[:index+1]
		} else {
			raw = nil
		}
	}
	return raw, nil
}

func (c *Case) violations() error {
	c.t.Helper()
	raw, err := c.rawEvents()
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

func (c *Case) events() []chromeEvent {
	c.t.Helper()
	raw, err := c.rawEvents()
	if err != nil {
		c.t.Fatal(err)
	}
	var events []chromeEvent
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry chromeEvent
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			c.t.Fatal(err)
		}
		events = append(events, entry)
	}
	return events
}

type chromeEvent struct {
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}

func (c *Case) run(args []string, extra, settings map[string]string) int {
	c.t.Helper()
	spec, cwd := c.prepare(settings, extra)
	spec.Argv = append([]string{"/bin/bash", filepath.Join(c.repo, updaterPath)}, args...)
	result := harness.Run(c.t, spec)
	c.status, c.output = result.Status, result.Output
	c.settle(cwd)
	return c.status
}

func (c *Case) goSeam(args []string, seams string, number os.Signal, extra, settings map[string]string) int {
	c.t.Helper()
	spec, cwd := c.prepare(settings, extra)
	spec.Env["AVM_PIN_FIXTURE_SEAMS"] = seams
	spec.Argv = append([]string{"/bin/bash", filepath.Join(c.repo, updaterPath)}, args...)
	process := harness.Start(c.t, spec)
	deadline := time.Now().Add(120 * time.Second)
	for {
		output := process.Output()
		if strings.Contains(output, "avm-pin-fixture: paused at ") {
			break
		}
		if !process.Running() {
			c.t.Fatalf("the updater exited before reaching the seam:\n%s", output)
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("the updater never reached the seam:\n%s", output)
		}
		time.Sleep(10 * time.Millisecond)
	}
	process.Signal(number)
	result := process.Wait(c.t)
	c.status, c.output = result.Status, result.Output
	c.settle(cwd)
	return c.status
}

func (c *Case) signalled(args []string, block string, number os.Signal, extra, settings map[string]string) int {
	c.t.Helper()
	if strings.HasPrefix(block, "publish:") || strings.HasPrefix(block, "backup:") {
		return c.goSeam(args, "pause-at="+block, number, extra, settings)
	}
	spec, cwd := c.prepare(settings, extra)
	witness := filepath.Join(c.root, "block-resolve")
	release := filepath.Join(c.root, "block-go")
	_ = os.Remove(witness)
	_ = os.Remove(release)
	spec.Env["AVM_CHROME_BLOCK"] = block
	spec.Env["AVM_CHROME_BLOCK_WITNESS"] = witness
	spec.Env["AVM_CHROME_BLOCK_GO"] = release
	spec.Argv = append([]string{"/bin/bash", filepath.Join(c.repo, updaterPath)}, args...)
	process := harness.Start(c.t, spec)
	deadline := time.Now().Add(120 * time.Second)
	for {
		if _, err := os.Stat(witness); err == nil {
			break
		}
		if !process.Running() {
			c.t.Fatalf("the run never reached the signal point:\n%s", process.Output())
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("the run never reached the signal point:\n%s", process.Output())
		}
		time.Sleep(10 * time.Millisecond)
	}
	process.Signal(number)
	harness.WriteFile(c.t, release, []byte("go"))
	result := process.Wait(c.t)
	c.status, c.output = result.Status, result.Output
	c.settle(cwd)
	return c.status
}

func (c *Case) containers() map[string]map[string]any {
	c.t.Helper()
	raw, err := os.ReadFile(c.stateFile)
	if os.IsNotExist(err) {
		return map[string]map[string]any{}
	}
	if err != nil {
		c.t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		c.t.Fatal(err)
	}
	result := map[string]map[string]any{}
	if containers, ok := document["containers"].(map[string]any); ok {
		for key, value := range containers {
			if entry, ok := value.(map[string]any); ok {
				result[key] = entry
			}
		}
	}
	return result
}

func (c *Case) snapshot() map[string][]byte {
	c.t.Helper()
	result := map[string][]byte{}
	err := filepath.WalkDir(c.repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(c.repo, path)
		if err != nil {
			return err
		}
		if relative == "." || entry.IsDir() {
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
		c.t.Fatal(err)
	}
	return result
}

func (c *Case) bytes() []targetContent {
	c.t.Helper()
	result := make([]targetContent, 0, len(c.targets))
	for _, target := range c.targets {
		body, err := os.ReadFile(target)
		if os.IsNotExist(err) {
			result = append(result, targetContent{})
			continue
		}
		if err != nil {
			c.t.Fatal(err)
		}
		result = append(result, targetContent{exists: true, body: body})
	}
	return result
}

func (c *Case) changedSet() map[string]bool {
	c.t.Helper()
	after := c.snapshot()
	changed := map[string]bool{}
	for name, body := range after {
		before, ok := c.files[name]
		if !ok || !bytes.Equal(before, body) {
			changed[name] = true
		}
	}
	for name := range c.files {
		if _, ok := after[name]; !ok {
			changed[name] = true
		}
	}
	return changed
}

func sortedNames(changed map[string]bool) []string {
	names := make([]string, 0, len(changed))
	for name := range changed {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (c *Case) remove(names ...string) {
	c.t.Helper()
	for _, name := range names {
		if err := os.Remove(filepath.Join(c.repo, name)); err != nil {
			c.t.Fatal(err)
		}
	}
	c.files = c.snapshot()
	c.before = c.bytes()
}

func (c *Case) dockerCalls(verbs ...string) [][]any {
	c.t.Helper()
	var calls [][]any
	for _, entry := range c.events() {
		if entry.Kind != "docker" {
			continue
		}
		var value []any
		if err := json.Unmarshal(entry.Value, &value); err != nil {
			c.t.Fatal(err)
		}
		if len(verbs) > 0 {
			if len(value) < len(verbs) {
				continue
			}
			matches := true
			for index, verb := range verbs {
				text, _ := value[index].(string)
				if text != verb {
					matches = false
					break
				}
			}
			if !matches {
				continue
			}
		}
		calls = append(calls, value)
	}
	return calls
}

func (c *Case) curlURLs() []string {
	c.t.Helper()
	var urls []string
	for _, entry := range c.events() {
		if entry.Kind != "curl" {
			continue
		}
		var value []any
		if err := json.Unmarshal(entry.Value, &value); err != nil {
			c.t.Fatal(err)
		}
		if len(value) == 0 {
			continue
		}
		if url, ok := value[len(value)-1].(string); ok {
			urls = append(urls, url)
		}
	}
	return urls
}

func (c *Case) publishedOnly() {
	c.t.Helper()
	allowed := map[string]bool{}
	for _, name := range destinations {
		allowed[name] = true
	}
	changed := c.changedSet()
	var unexpected []string
	for name := range changed {
		if !allowed[name] {
			unexpected = append(unexpected, name)
		}
	}
	if len(unexpected) > 0 {
		sort.Strings(unexpected)
		c.t.Fatalf("unexpected change: %v\n%s", unexpected, c.output)
	}
}

func (c *Case) unchanged() {
	c.t.Helper()
	changed := c.changedSet()
	if len(changed) != 0 {
		c.t.Fatalf("sources changed: %v\n%s", sortedNames(changed), c.output)
	}
}

func (c *Case) assertPublished(version string) {
	c.t.Helper()
	feeds := c.feeds(version)
	names := []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"}
	for index, name := range names {
		if !bytes.Equal(harness.ReadFile(c.t, c.targets[index]), feeds[name]) {
			c.t.Fatalf("%s differs from the expected feed\n%s", name, c.output)
		}
	}
	if got := string(harness.ReadFile(c.t, c.targets[3])); got != pinsFor(feeds) {
		c.t.Fatalf("pins differ:\n%s\nwant:\n%s", got, pinsFor(feeds))
	}
	if got := string(harness.ReadFile(c.t, c.targets[4])); got != bundleText {
		c.t.Fatalf("bundle differs: %q", got)
	}
	c.publishedOnly()
}

func (c *Case) check(directory string) harness.Result {
	c.t.Helper()
	if directory == "" {
		directory = c.inputs
	}
	env := map[string]string{}
	for key, value := range c.baseEnv {
		env[key] = value
	}
	return harness.Run(c.t, harness.Spec{
		Clean:    false,
		Combined: false,
		Dir:      c.root,
		Env:      env,
		Unset:    c.unsetVars(),
		Argv:     []string{"/bin/sh", filepath.Join(c.repo, exampleDir, "chrome-devtools-mcp.sh"), "check", directory},
	})
}

func (c *Case) noWork() {
	c.t.Helper()
	entries, err := os.ReadDir(c.root)
	if err != nil {
		c.t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "chrome-mcp-upgrade.") {
			left = append(left, entry.Name())
		}
	}
	if len(left) != 0 {
		c.t.Fatalf("the recovery directory was not removed: %v", left)
	}
}

func (c *Case) retained() string {
	c.t.Helper()
	const phrase = "recovery material retained at "
	var lines []string
	for _, line := range strings.Split(c.output, "\n") {
		if strings.Contains(line, phrase) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		c.t.Fatalf("no recovery material was reported:\n%s", c.output)
	}
	path := strings.TrimSpace(strings.SplitN(lines[0], phrase, 2)[1])
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		c.t.Fatalf("retained path is not a directory: %s", path)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		c.t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(c.root)
	if err != nil {
		c.t.Fatal(err)
	}
	if parent != root {
		c.t.Fatalf("retained path is not the invocation work dir: %s", path)
	}
	return path
}

func (c *Case) clean() {
	c.t.Helper()
	var live []string
	for cid, entry := range c.containers() {
		active, _ := entry["live"].(bool)
		if active {
			live = append(live, cid)
		}
	}
	if len(live) != 0 {
		sort.Strings(live)
		c.t.Fatalf("a fake container is still running: %v", live)
	}
}

func (c *Case) restores() []int {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.root, "capture", "copies.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		c.t.Fatal(err)
	}
	var result []int
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if !strings.HasPrefix(line, "restore ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.Atoi(fields[1])
		if err != nil {
			c.t.Fatal(err)
		}
		result = append(result, value)
	}
	return result
}

func retainedBackups(c *Case, path string) {
	c.t.Helper()
	backup := filepath.Join(path, "backup")
	complete := filepath.Join(backup, ".complete")
	info, err := os.Lstat(complete)
	if err != nil || !info.Mode().IsRegular() {
		c.t.Fatalf("the backup set is not marked complete: %s", complete)
	}
	for index, original := range c.before {
		entry := filepath.Join(backup, strconv.Itoa(index))
		if !original.exists {
			if _, err := os.Lstat(entry); err == nil {
				c.t.Fatalf("a backup was taken of an originally absent file: %d", index)
			}
			continue
		}
		if !bytes.Equal(harness.ReadFile(c.t, entry), original.body) {
			c.t.Fatalf("backup %d differs", index)
		}
	}
}

func assertLockTemplate(r harness.Reporter) {
	r.Helper()
	committed := string(harness.ReadFile(r, filepath.Join(repoRoot, inputsDir, "pnpm-lock.yaml")))
	var manifest map[string]any
	if err := json.Unmarshal(harness.ReadFile(r, filepath.Join(repoRoot, inputsDir, "package.json")), &manifest); err != nil {
		r.Fatalf("cannot parse the committed manifest: %v", err)
	}
	dependencies, _ := manifest["dependencies"].(map[string]any)
	selected, _ := dependencies["chrome-devtools-mcp"].(string)
	match := regexp.MustCompile(`integrity: sha512-([A-Za-z0-9+/=]+)`).FindStringSubmatch(committed)
	if match == nil {
		r.Fatalf("the committed lock carries no integrity")
	}
	if lockText(selected, match[1], "") != committed {
		r.Fatalf("the fixture lock template no longer matches the committed lock")
	}
}
