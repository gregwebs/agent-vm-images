package fixture

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

type CurlReply struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type simpleConfigFile struct {
	Log      string `json:"log"`
	CurlMap  string `json:"curl_map"`
	Manifest string `json:"manifest"`
}

type SimpleTools struct {
	reporter  harness.Reporter
	root      string
	bin       string
	log       string
	responses string
	manifest  string
	env       map[string]string
}

// FakeToolsBinary builds (once per test process) and returns the multi-call
// fake tools binary.
func FakeToolsBinary(r harness.Reporter) string {
	r.Helper()
	path := harness.Compile(r, "release-faketools", "./script/test/pinsuite/release/faketools")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		r.Fatalf("the fake tools binary at %s is not executable", path)
	}
	return path
}

func NewSimpleTools(r harness.Reporter, root string) *SimpleTools {
	r.Helper()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", bin, err)
	}
	log := filepath.Join(root, "calls.log")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		r.Fatalf("cannot initialize %s: %v", log, err)
	}
	responses := filepath.Join(root, "responses.json")
	manifest := filepath.Join(root, "manifest.json")
	configPath := filepath.Join(root, "simple-config.json")
	config := simpleConfigFile{Log: log, CurlMap: responses, Manifest: manifest}
	WriteJSONAtomic(r, configPath, config)
	binary := FakeToolsBinary(r)
	for _, tool := range []string{"docker", "skopeo", "curl"} {
		writeLauncher(r, filepath.Join(bin, tool), binary, "simple", tool, configPath)
	}
	env := map[string]string{
		"PATH":          bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"LOG":           log,
		"FAKE_CURL_MAP": responses,
		"FAKE_MANIFEST": manifest,
	}
	return &SimpleTools{reporter: r, root: root, bin: bin, log: log, responses: responses, manifest: manifest, env: env}
}

func writeLauncher(r harness.Reporter, path, binary, protocol, tool, configPath string) {
	r.Helper()
	content := "#!/bin/sh\nexec " + shellQuote(binary) + " " + shellQuote(protocol) + " " +
		shellQuote(tool) + " " + shellQuote(configPath) + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		r.Fatalf("cannot write launcher %s: %v", path, err)
	}
}

func (s *SimpleTools) WriteResponses(mapping map[string]CurlReply) {
	s.reporter.Helper()
	if mapping == nil {
		mapping = map[string]CurlReply{}
	}
	body, err := json.Marshal(mapping)
	if err != nil {
		s.reporter.Fatalf("cannot encode curl responses: %v", err)
	}
	if err := os.WriteFile(s.responses, body, 0o644); err != nil {
		s.reporter.Fatalf("cannot write curl responses: %v", err)
	}
}

func (s *SimpleTools) Calls() [][]string {
	s.reporter.Helper()
	body, err := os.ReadFile(s.log)
	if err != nil {
		s.reporter.Fatalf("cannot read call log: %v", err)
	}
	calls := make([][]string, 0)
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" {
			continue
		}
		calls = append(calls, strings.Split(line, "\t"))
	}
	return calls
}

func (s *SimpleTools) Env() map[string]string {
	result := make(map[string]string, len(s.env))
	for key, value := range s.env {
		result[key] = value
	}
	return result
}

func (s *SimpleTools) RootPath() string      { return s.root }
func (s *SimpleTools) BinPath() string       { return s.bin }
func (s *SimpleTools) LogPath() string       { return s.log }
func (s *SimpleTools) ResponsesPath() string { return s.responses }
func (s *SimpleTools) ManifestPath() string  { return s.manifest }

type Call struct {
	Tool                string             `json:"tool"`
	Argv                []string           `json:"argv"`
	Env                 map[string]*string `json:"env"`
	CredentialVariables []string           `json:"credential_variables"`
}

type DraftState struct {
	ID              int64             `json:"id"`
	Draft           bool              `json:"draft"`
	TagName         string            `json:"tag_name"`
	TargetCommitish string            `json:"target_commitish"`
	Assets          []json.RawMessage `json:"assets"`
}

type RemoteState struct {
	Registries   map[string]string `json:"registries,omitempty"`
	IndexCreated bool              `json:"index_created,omitempty"`
	Draft        *DraftState       `json:"draft,omitempty"`
	Uploads      []string          `json:"uploads,omitempty"`
	Published    bool              `json:"published,omitempty"`
	Boots        int               `json:"boots,omitempty"`
	Removes      int               `json:"removes,omitempty"`
	VerifyRoot   string            `json:"verify_root,omitempty"`
}

type interfaceConfigFile struct {
	State       string            `json:"state"`
	Calls       string            `json:"calls"`
	Bin         string            `json:"bin"`
	Checkout    string            `json:"checkout"`
	Arch        string            `json:"arch"`
	SourceSHA   string            `json:"source_sha"`
	Layouts     map[string]string `json:"layouts"`
	Index       string            `json:"index"`
	IndexDigest string            `json:"index_digest"`
	Assets      string            `json:"assets"`
	Mode        string            `json:"mode,omitempty"`
	Failure     string            `json:"failure,omitempty"`
	Context     json.RawMessage   `json:"context,omitempty"`
	Plugins     json.RawMessage   `json:"plugins,omitempty"`
	Daemon      json.RawMessage   `json:"daemon,omitempty"`
}

type InterfaceTools struct {
	root          string
	checkout      string
	assets        string
	binaryDir     string
	remoteDir     string
	callsPath     string
	configPath    string
	firmware      string
	publisherAuth string
	arch          string
	sourceSHA     string
	indexPath     string
	indexDigest   string
	layout        ReleaseLayout
	config        interfaceConfigFile
	env           map[string]string
	ownedStates   map[string]bool
}

func NewInterfaceTools(r harness.Reporter, root, checkout, arch, sha string) *InterfaceTools {
	r.Helper()
	assets := filepath.Join(root, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", assets, err)
	}
	binaryDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binaryDir, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", binaryDir, err)
	}
	remoteDir := filepath.Join(root, "remote")
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", remoteDir, err)
	}
	callsPath := filepath.Join(root, "calls.jsonl")
	configPath := filepath.Join(root, "config.json")
	firmware := filepath.Join(root, "firmware")
	if err := os.WriteFile(firmware, []byte("fake firmware; not a real runtime"), 0o644); err != nil {
		r.Fatalf("cannot write firmware fixture: %v", err)
	}
	publisherAuth := filepath.Join(root, "publisher-auth")
	if err := os.MkdirAll(publisherAuth, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", publisherAuth, err)
	}
	if err := os.WriteFile(filepath.Join(publisherAuth, "config.json"), []byte(`{"auths":{}}`), 0o644); err != nil {
		r.Fatalf("cannot write publisher auth: %v", err)
	}
	fixtureBinary := BuildFixtureRelease(r)
	layout := MakeReleaseLayout(r, fixtureBinary, root, sha)
	binary := FakeToolsBinary(r)
	for _, tool := range []string{"docker", "buildx", "skopeo", "gh", "curl", "msb", "bash", "htpasswd", "otool", "ldd", "python3"} {
		writeLauncher(r, filepath.Join(binaryDir, tool), binary, "interface", tool, configPath)
	}
	config := interfaceConfigFile{
		State:       remoteDir,
		Calls:       callsPath,
		Bin:         binaryDir,
		Checkout:    checkout,
		Arch:        arch,
		SourceSHA:   sha,
		Layouts:     layout.Layouts,
		Index:       layout.IndexPath,
		IndexDigest: layout.IndexDigest,
		Assets:      layout.Assets,
	}
	env := map[string]string{
		"PATH":                         binaryDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"PYTHONDONTWRITEBYTECODE":      "1",
		"GITHUB_REPOSITORY":            "gregwebs/agent-vm-images",
		"GITHUB_REF":                   "refs/heads/main",
		"GITHUB_SHA":                   sha,
		"GITHUB_RUN_ID":                "264",
		"GITHUB_RUN_ATTEMPT":           "1",
		"GITHUB_TOKEN":                 "fixture-host-secret",
		"GITHUB_ACTOR":                 "fixture",
		"GITHUB_ACTIONS":               "true",
		"GH_TOKEN":                     "fixture-host-secret",
		"GHCR_PACKAGE_INVENTORY_TOKEN": "fixture-owner-secret",
		"MSB_LIBKRUNFW_PATH":           firmware,
		"MSB_LIBKRUN_VERSION":          "fake-runtime",
		"MSB_LIBKRUN_EMBEDDED":         "1",
		"RELEASE_VM_BACKING_PATH":      root,
		"DOCKER_CONFIG":                publisherAuth,
	}
	tools := &InterfaceTools{
		root: root, checkout: checkout, assets: layout.Assets,
		binaryDir: binaryDir, remoteDir: remoteDir, callsPath: callsPath, configPath: configPath,
		firmware: firmware, publisherAuth: publisherAuth, arch: arch, sourceSHA: sha,
		indexPath: layout.IndexPath, indexDigest: layout.IndexDigest, layout: layout,
		config: config, env: env, ownedStates: map[string]bool{},
	}
	tools.WriteConfig(r)
	r.Cleanup(tools.RemoveOwnedStates)
	return tools
}

func (t *InterfaceTools) Root() string          { return t.root }
func (t *InterfaceTools) Checkout() string      { return t.checkout }
func (t *InterfaceTools) Assets() string        { return t.assets }
func (t *InterfaceTools) BinaryDir() string     { return t.binaryDir }
func (t *InterfaceTools) RemoteDir() string     { return t.remoteDir }
func (t *InterfaceTools) CallsPath() string     { return t.callsPath }
func (t *InterfaceTools) ConfigPath() string    { return t.configPath }
func (t *InterfaceTools) Firmware() string      { return t.firmware }
func (t *InterfaceTools) PublisherAuth() string { return t.publisherAuth }
func (t *InterfaceTools) Arch() string          { return t.arch }
func (t *InterfaceTools) SourceSHA() string     { return t.sourceSHA }
func (t *InterfaceTools) IndexPath() string     { return t.indexPath }
func (t *InterfaceTools) IndexDigest() string   { return t.indexDigest }
func (t *InterfaceTools) ReleaseBin() string {
	return filepath.Join(t.checkout, "target", "avm-release-bin", "avm-release")
}
func (t *InterfaceTools) Platform(arch string) PlatformInventory {
	return t.layout.Inventories[arch]
}
func (t *InterfaceTools) Metadata() ReleaseMetadata { return t.layout.Metadata }
func (t *InterfaceTools) Assembled() string {
	return filepath.Join(t.root, "assembled")
}

func (t *InterfaceTools) Env() map[string]string {
	result := make(map[string]string, len(t.env))
	for key, value := range t.env {
		result[key] = value
	}
	return result
}

func (t *InterfaceTools) WriteConfig(r harness.Reporter) {
	r.Helper()
	WriteJSONAtomic(r, t.configPath, t.config)
}

func (t *InterfaceTools) SetConfigField(r harness.Reporter, name string, raw json.RawMessage) {
	r.Helper()
	switch name {
	case "context":
		t.config.Context = raw
	case "plugins":
		t.config.Plugins = raw
	case "daemon":
		t.config.Daemon = raw
	case "mode":
		if err := json.Unmarshal(raw, &t.config.Mode); err != nil {
			r.Fatalf("invalid mode config value: %v", err)
		}
	case "failure":
		if err := json.Unmarshal(raw, &t.config.Failure); err != nil {
			r.Fatalf("invalid failure config value: %v", err)
		}
	default:
		r.Fatalf("unknown config field %s", name)
	}
	t.WriteConfig(r)
}

func (t *InterfaceTools) SetContext(r harness.Reporter, raw string) {
	t.SetConfigField(r, "context", json.RawMessage(raw))
}
func (t *InterfaceTools) ClearContext(r harness.Reporter) {
	t.config.Context = nil
	t.WriteConfig(r)
}
func (t *InterfaceTools) SetPlugins(r harness.Reporter, raw string) {
	t.SetConfigField(r, "plugins", json.RawMessage(raw))
}
func (t *InterfaceTools) ClearPlugins(r harness.Reporter) {
	t.config.Plugins = nil
	t.WriteConfig(r)
}
func (t *InterfaceTools) SetDaemon(r harness.Reporter, raw string) {
	t.SetConfigField(r, "daemon", json.RawMessage(raw))
}
func (t *InterfaceTools) ClearDaemon(r harness.Reporter) {
	t.config.Daemon = nil
	t.WriteConfig(r)
}

func (t *InterfaceTools) Invoke(r harness.Reporter, mode, failure string, envOverrides map[string]string) harness.Result {
	r.Helper()
	t.config.Mode = mode
	t.config.Failure = failure
	t.WriteConfig(r)
	var script string
	var args []string
	switch mode {
	case "verify":
		script = "verify-release.sh"
		args = []string{"--version", "0.1.0", "--arch", t.arch, "--assets-dir", t.assets,
			"--msb-bin", filepath.Join(t.binaryDir, "msb"), "--boot"}
	case "prepare":
		script = "release-standard.sh"
		args = []string{"prepare", "--version", "0.1.0", "--source-sha", t.sourceSHA,
			"--run-id", "264", "--run-attempt", "1",
			"--platform-dir", t.layout.Folders[0], "--platform-dir", t.layout.Folders[1],
			"--out", t.Assembled()}
	default:
		script = "release-standard.sh"
		args = []string{"publish", "--state", filepath.Join(t.assets, "state.json")}
	}
	result := t.runWrapper(r, script, args, envOverrides)
	t.rememberOwnedStates(r)
	return result
}

func (t *InterfaceTools) PublishAssembled(r harness.Reporter, statePath string) harness.Result {
	r.Helper()
	t.config.Mode = "publish"
	t.config.Failure = ""
	t.WriteConfig(r)
	result := t.runWrapper(r, "release-standard.sh", []string{"publish", "--state", statePath}, nil)
	t.rememberOwnedStates(r)
	return result
}

func (t *InterfaceTools) runWrapper(r harness.Reporter, script string, args []string, envOverrides map[string]string) harness.Result {
	r.Helper()
	argv := append([]string{"/bin/bash", filepath.Join(t.checkout, "script", "release", script)}, args...)
	env := t.Env()
	for key, value := range envOverrides {
		env[key] = value
	}
	return harness.Run(r, harness.Spec{Argv: argv, Dir: harness.Repository(r), Env: env})
}

// Calls reads the call log and reports failures through the active reporter
// (the subtest's *testing.T when called from a subtest).
func (t *InterfaceTools) Calls(r harness.Reporter) []Call {
	r.Helper()
	body, err := os.ReadFile(t.callsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Call{}
		}
		r.Fatalf("cannot read calls log: %v", err)
	}
	calls := make([]Call, 0)
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" {
			continue
		}
		var call Call
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			r.Fatalf("malformed call record: %v", err)
		}
		calls = append(calls, call)
	}
	return calls
}

// RemoteState reads the fake remote state through the active reporter.
func (t *InterfaceTools) RemoteState(r harness.Reporter) RemoteState {
	r.Helper()
	path := filepath.Join(t.remoteDir, "remote.json")
	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RemoteState{}
		}
		r.Fatalf("cannot read remote state: %v", err)
	}
	var state RemoteState
	if err := json.Unmarshal(body, &state); err != nil {
		r.Fatalf("malformed remote state: %v", err)
	}
	return state
}

func (t *InterfaceTools) SeedRemote(r harness.Reporter, draft DraftState) {
	r.Helper()
	if draft.Assets == nil {
		draft.Assets = []json.RawMessage{}
	}
	if err := os.MkdirAll(t.remoteDir, 0o755); err != nil {
		r.Fatalf("cannot create remote directory: %v", err)
	}
	WriteJSONAtomic(r, filepath.Join(t.remoteDir, "remote.json"), RemoteState{Draft: &draft})
}

func (t *InterfaceTools) ResetCase(r harness.Reporter) {
	r.Helper()
	for _, path := range []string{t.callsPath, filepath.Join(t.remoteDir, "remote.json")} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.Fatalf("cannot reset %s: %v", path, err)
		}
	}
}

func (t *InterfaceTools) rememberOwnedStates(r harness.Reporter) {
	for _, call := range t.Calls(r) {
		value, present := call.Env["MSB_HOME"]
		if !present || value == nil || *value == "" {
			continue
		}
		parent := filepath.Dir(*value)
		base := filepath.Base(parent)
		if filepath.Dir(parent) == "/tmp" && (strings.HasPrefix(base, "av264-") || strings.HasPrefix(base, "a264-")) {
			t.ownedStates[parent] = true
		}
	}
}

func (t *InterfaceTools) RemoveOwnedStates() {
	for parent := range t.ownedStates {
		_ = os.RemoveAll(parent)
	}
}
