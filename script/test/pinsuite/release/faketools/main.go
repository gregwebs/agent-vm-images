// Command faketools is the multi-call fixture external client for the release
// suite. It is invoked by generated shell launchers with an absolute config path
// and dispatches on the tool argument, never on argv[0].
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const renderedProbe = "echo fixture-rendered-probe\n"

var blobName = regexp.MustCompile(`^blobs/sha256/[0-9a-f]{64}$`)

type simpleConfig struct {
	Log      string `json:"log"`
	CurlMap  string `json:"curl_map"`
	Manifest string `json:"manifest"`
}

type curlEntry struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type draftState struct {
	ID              int64             `json:"id"`
	Draft           bool              `json:"draft"`
	TagName         string            `json:"tag_name"`
	TargetCommitish string            `json:"target_commitish"`
	Assets          []json.RawMessage `json:"assets"`
}

type remoteState struct {
	Registries   map[string]string `json:"registries,omitempty"`
	IndexCreated bool              `json:"index_created,omitempty"`
	Draft        *draftState       `json:"draft,omitempty"`
	Uploads      []string          `json:"uploads,omitempty"`
	Published    bool              `json:"published,omitempty"`
	Boots        int               `json:"boots,omitempty"`
	Removes      int               `json:"removes,omitempty"`
	VerifyRoot   string            `json:"verify_root,omitempty"`
}

type interfaceConfig struct {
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
	Mode        string            `json:"mode"`
	Failure     string            `json:"failure"`
	Context     json.RawMessage   `json:"context"`
	Plugins     json.RawMessage   `json:"plugins"`
	Daemon      json.RawMessage   `json:"daemon"`
}

type callRecord struct {
	Tool                string             `json:"tool"`
	Argv                []string           `json:"argv"`
	Env                 map[string]*string `json:"env"`
	CredentialVariables []string           `json:"credential_variables"`
}

type graphLayer struct {
	BlobDigest string `json:"blob_digest"`
	DiffID     string `json:"diff_id"`
	MediaType  string `json:"media_type"`
}

type graphConfig struct {
	Digest string `json:"digest"`
}

type msbGraph struct {
	Digest       string       `json:"digest"`
	Config       graphConfig  `json:"config"`
	OS           string       `json:"os"`
	Architecture string       `json:"architecture"`
	Layers       []graphLayer `json:"layers"`
}

type ociRoot struct {
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"mediaType"`
}

type ociIndex struct {
	Manifests []ociRoot `json:"manifests"`
}

type ociManifest struct {
	Config struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	} `json:"config"`
	Layers []struct {
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
		MediaType string `json:"mediaType"`
	} `json:"layers"`
}

type ociConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	RootFS       struct {
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

type indexManifest struct {
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
	Digest    string `json:"digest"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform,omitempty"`
}

type indexFile struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Manifests     []indexManifest `json:"manifests"`
}

type fakeSubject struct {
	Digest map[string]string `json:"digest"`
}

type fakeStatement struct {
	Subject       []fakeSubject   `json:"subject"`
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
}

type fakeCertificate struct {
	RunInvocationURI string `json:"runInvocationURI"`
}

type fakeSignature struct {
	Certificate fakeCertificate `json:"certificate"`
}

type fakeVerificationResult struct {
	VerifiedTimestamps []json.RawMessage `json:"verifiedTimestamps"`
	Statement          fakeStatement     `json:"statement"`
	Signature          fakeSignature     `json:"signature"`
}

type fakeEntry struct {
	VerificationResult fakeVerificationResult `json:"verificationResult"`
}

type fakeBundle struct {
	FakeVerified []fakeEntry `json:"fake_verified"`
}

type slsaPredicate struct {
	RunDetails struct {
		Metadata struct {
			InvocationID string `json:"invocationId"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

type draftPayload struct {
	TagName         string `json:"tag_name"`
	TargetCommitish string `json:"target_commitish"`
}

type interfaceTools struct {
	config  interfaceConfig
	state   remoteState
	roleArg []string
}

func failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(17)
}

func main() {
	if len(os.Args) < 4 {
		failf("usage: faketools PROTOCOL TOOL CONFIG [ARGS...]")
	}
	protocol, tool, configPath := os.Args[1], os.Args[2], os.Args[3]
	args := os.Args[4:]
	switch protocol {
	case "simple":
		runSimple(tool, configPath, args)
	case "interface":
		runInterface(tool, configPath, args)
	case "hold":
		runHold(configPath, args)
	default:
		failf("unknown protocol %s", protocol)
	}
}

func runHold(configPath string, args []string) {
	body, err := os.ReadFile(configPath)
	if err != nil {
		failf("cannot read hold config: %v", err)
	}
	var config struct {
		Marker string `json:"marker"`
	}
	if err := json.Unmarshal(body, &config); err != nil {
		failf("malformed hold config: %v", err)
	}
	index := -1
	for i, arg := range args {
		if arg == "--config" {
			index = i
			break
		}
	}
	if index < 0 || index+1 >= len(args) {
		return
	}
	if err := os.WriteFile(config.Marker, []byte(filepath.Dir(args[index+1])), 0o644); err != nil {
		failf("cannot write marker: %v", err)
	}
	time.Sleep(60 * time.Second)
}

func runSimple(tool, configPath string, args []string) {
	body, err := os.ReadFile(configPath)
	if err != nil {
		failf("cannot read simple config: %v", err)
	}
	var config simpleConfig
	if err := json.Unmarshal(body, &config); err != nil {
		failf("malformed simple config: %v", err)
	}
	switch tool {
	case "docker":
		appendLine(config.Log, "docker\t"+strings.Join(args, "\t"))
		os.Exit(0)
	case "skopeo":
		appendLine(config.Log, "skopeo\t"+strings.Join(args, "\t"))
		if contains(args, "inspect") && contains(args, "--raw") {
			manifest, err := os.ReadFile(config.Manifest)
			if err != nil {
				failf("cannot read manifest: %v", err)
			}
			_, _ = os.Stdout.Write(manifest)
			os.Exit(0)
		}
		if contains(args, "copy") {
			os.Exit(0)
		}
		os.Exit(99)
	case "curl":
		appendLine(config.Log, "curl\t"+strings.Join(args, "\t"))
		responsesBody, err := os.ReadFile(config.CurlMap)
		if err != nil {
			failf("cannot read curl map: %v", err)
		}
		var mapping map[string]curlEntry
		if err := json.Unmarshal(responsesBody, &mapping); err != nil {
			failf("malformed curl map: %v", err)
		}
		url := ""
		configured := false
		if value, ok := option(args, "--config"); ok {
			configured = true
			file, err := os.Open(value)
			if err != nil {
				failf("cannot read curl config: %v", err)
			}
			scanner := bufio.NewScanner(file)
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if strings.HasPrefix(line, `url = "`) {
					rest := strings.TrimPrefix(line, "url = ")
					if index := strings.LastIndex(rest, `"`); index > 0 {
						url = rest[1:index]
					}
				}
			}
			_ = file.Close()
			if err := scanner.Err(); err != nil {
				failf("cannot read curl config: %v", err)
			}
		} else {
			if len(args) == 0 {
				os.Exit(3)
			}
			url = args[len(args)-1]
		}
		entry, present := mapping[url]
		if !present {
			os.Exit(3)
		}
		if header, ok := option(args, "--dump-header"); ok {
			var builder bytes.Buffer
			fmt.Fprintf(&builder, "HTTP/1.1 %d\r\n", entry.Status)
			keys := make([]string, 0, len(entry.Headers))
			for key := range entry.Headers {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				fmt.Fprintf(&builder, "%s: %s\r\n", key, entry.Headers[key])
			}
			builder.WriteString("\r\n")
			if err := os.WriteFile(header, builder.Bytes(), 0o644); err != nil {
				failf("cannot write header: %v", err)
			}
		}
		output, hasOutput := option(args, "--output")
		if hasOutput && output != "" && output != "/dev/null" {
			if err := os.WriteFile(output, []byte(entry.Body), 0o644); err != nil {
				failf("cannot write output: %v", err)
			}
		} else if !hasOutput || output == "" {
			_, _ = os.Stdout.WriteString(entry.Body)
		}
		if configured {
			os.Exit(0)
		}
		if entry.Status >= 400 {
			os.Exit(22)
		}
		os.Exit(0)
	default:
		failf("unknown simple fake executable %s", tool)
	}
}

func appendLine(path, line string) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		failf("cannot open log: %v", err)
	}
	_, writeErr := file.WriteString(line + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		failf("cannot write log: %v", errors.Join(writeErr, closeErr))
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func option(args []string, flag string) (string, bool) {
	for index, arg := range args {
		if arg == flag && index+1 < len(args) {
			return args[index+1], true
		}
	}
	return "", false
}

func runInterface(tool, configPath string, args []string) {
	body, err := os.ReadFile(configPath)
	if err != nil {
		failf("cannot read interface config: %v", err)
	}
	var config interfaceConfig
	if err := json.Unmarshal(body, &config); err != nil {
		failf("malformed interface config: %v", err)
	}
	tools := &interfaceTools{config: config, roleArg: args}
	tools.loadState()
	tools.logCall(tool, args)
	tools.rememberVerifyRoot()
	if err := tools.dispatch(tool); err != nil {
		tools.save()
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(17)
	}
	tools.save()
}

func (t *interfaceTools) statePath() string {
	return filepath.Join(t.config.State, "remote.json")
}

func (t *interfaceTools) loadState() {
	body, err := os.ReadFile(t.statePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.state = remoteState{}
			return
		}
		failf("cannot read remote state: %v", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		t.state = remoteState{}
		return
	}
	if err := json.Unmarshal(body, &t.state); err != nil {
		failf("malformed remote state: %v", err)
	}
	if t.state.Draft != nil && t.state.Draft.Assets == nil {
		t.state.Draft.Assets = []json.RawMessage{}
	}
}

func (t *interfaceTools) save() {
	body, err := json.Marshal(t.state)
	if err != nil {
		failf("cannot encode remote state: %v", err)
	}
	if err := os.MkdirAll(t.config.State, 0o755); err != nil {
		failf("cannot create remote state directory: %v", err)
	}
	if err := os.WriteFile(t.statePath(), body, 0o644); err != nil {
		failf("cannot write remote state: %v", err)
	}
}

func (t *interfaceTools) logCall(tool string, args []string) {
	envNames := []string{"HOME", "PATH", "DOCKER_CONFIG", "DOCKER_HOST", "REGISTRY_AUTH_FILE", "MSB_HOME", "MSB_CONFIG_PATH"}
	env := make(map[string]*string, len(envNames))
	for _, name := range envNames {
		if value, present := os.LookupEnv(name); present {
			value := value
			env[name] = &value
		} else {
			env[name] = nil
		}
	}
	credentialNames := []string{"GITHUB_TOKEN", "GH_TOKEN", "PUBLISH_TOKEN", "GHCR_PACKAGE_INVENTORY_TOKEN"}
	credentials := make([]string, 0)
	for _, name := range credentialNames {
		if os.Getenv(name) != "" {
			credentials = append(credentials, name)
		}
	}
	record := callRecord{Tool: tool, Argv: args, Env: env, CredentialVariables: credentials}
	line, err := json.Marshal(record)
	if err != nil {
		failf("cannot encode call record: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(t.config.Calls), 0o755); err != nil {
		failf("cannot create calls directory: %v", err)
	}
	appendLine(t.config.Calls, string(line))
}

func (t *interfaceTools) rememberVerifyRoot() {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/nonexistent"
	}
	if filepath.Base(home) == "home" && strings.HasPrefix(filepath.Base(filepath.Dir(home)), "verify-") {
		t.state.VerifyRoot = filepath.Dir(home)
	}
}

func (t *interfaceTools) dispatch(tool string) error {
	switch tool {
	case "docker":
		return t.docker()
	case "skopeo":
		return t.skopeo()
	case "gh":
		return t.gh()
	case "curl":
		return t.curl()
	case "msb":
		return t.msb()
	case "bash":
		return t.bash()
	case "htpasswd":
		fmt.Println("fixture:fake-test-only-hash")
		return nil
	case "otool", "ldd":
		fmt.Println("fake embedded runtime linkage fixture")
		return nil
	case "buildx":
		fmt.Println("fake tool interface version")
		return nil
	case "python3":
		return t.python()
	default:
		return fmt.Errorf("unknown fake executable %s", tool)
	}
}

func (t *interfaceTools) emit(value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(body)
	return err
}

func (t *interfaceTools) emitRaw(raw []byte) error {
	_, err := os.Stdout.Write(raw)
	return err
}

func (t *interfaceTools) docker() error {
	args := t.roleArg
	if len(args) >= 2 && args[0] == "context" && args[1] == "inspect" {
		if len(t.config.Context) > 0 {
			return t.emitRaw(t.config.Context)
		}
		return t.emit([]any{map[string]any{"Endpoints": map[string]any{"docker": map[string]any{"Host": "unix:///fixture-only.sock"}}}})
	}
	if len(args) >= 2 && args[0] == "context" && args[1] == "show" {
		fmt.Println("fixture-builder")
		return nil
	}
	if len(args) > 0 && args[0] == "info" {
		format, _ := option(args, "--format")
		if strings.Contains(format, "Plugins") {
			if len(t.config.Plugins) > 0 {
				return t.emitRaw(t.config.Plugins)
			}
			return t.emit([]map[string]any{
				{"Name": "not-buildx", "Path": filepath.Join(t.config.Bin, "docker")},
				{"Name": "buildx", "Path": filepath.Join(t.config.Bin, "buildx")},
			})
		}
		if len(t.config.Daemon) > 0 {
			return t.emitRaw(t.config.Daemon)
		}
		return t.emit(map[string]any{
			"DriverStatus":  [][]string{{"driver-type", "io.containerd.snapshotter.v1"}},
			"DockerRootDir": "/fixture/docker",
			"Containerd":    map[string]any{"Address": "/run/containerd/containerd.sock"},
			"ID":            "fixture",
		})
	}
	if len(args) >= 2 && args[0] == "buildx" && args[1] == "inspect" {
		fmt.Println("Driver: docker")
		return nil
	}
	if len(args) >= 3 && args[0] == "buildx" && args[1] == "imagetools" && args[2] == "create" {
		if t.config.Failure == "index" {
			return errors.New("injected index creation failure")
		}
		t.state.IndexCreated = true
		return nil
	}
	if len(args) >= 2 && args[0] == "network" && args[1] == "create" {
		if len(args) > 0 {
			fmt.Println(args[len(args)-1])
		}
		return nil
	}
	if len(args) > 0 && args[0] == "create" {
		name, _ := option(args, "--name")
		port := "5001"
		if strings.Contains(name, "-private") {
			port = "5002"
		}
		if t.state.Registries == nil {
			t.state.Registries = map[string]string{}
		}
		t.state.Registries["127.0.0.1:"+port] = name
		fmt.Println(name)
		return nil
	}
	if len(args) > 0 && args[0] == "port" {
		if len(args) < 2 {
			return errors.New("malformed docker port invocation")
		}
		port := "5001"
		if strings.Contains(args[1], "-private") {
			port = "5002"
		}
		fmt.Println("127.0.0.1:" + port)
		return nil
	}
	if len(args) > 0 && args[0] == "cp" {
		return t.dockerCP(args)
	}
	if len(args) > 0 && args[0] == "run" {
		if strings.Contains(args[len(args)-1], "/probe/0") {
			fmt.Print(strings.Repeat("1\nfixture 999999999 1 100000000 1% /probe\n", 3))
		} else {
			fmt.Println("fake Docker guest output; not a real container")
		}
		return nil
	}
	if contains(args, "build") {
		return errors.New("verifier/publisher attempted forbidden build")
	}
	if (len(args) >= 2 && args[0] == "buildx" && args[1] == "version") ||
		(len(args) > 0 && args[0] == "version") {
		fmt.Println("fake Docker/buildx interface version")
		return nil
	}
	if len(args) > 0 {
		switch args[0] {
		case "start", "stop", "rm", "pull", "image", "network":
			return nil
		}
	}
	return errors.New("unsupported fake Docker operation")
}

func (t *interfaceTools) dockerCP(args []string) error {
	if len(args) != 3 {
		return errors.New("malformed docker cp invocation")
	}
	source, destination := args[1], args[2]
	if strings.Contains(source, ":") {
		container, remote, _ := strings.Cut(source, ":")
		parts := strings.Split(remote, "/")
		if len(parts) < 2 {
			return errors.New("malformed container asset path")
		}
		digest := parts[len(parts)-2]
		blob := filepath.Join(t.config.State, "registry-"+container, "blobs", "sha256", digest)
		return copyFile(blob, destination)
	}
	if strings.Contains(destination, "/var/lib/registry/") && strings.Contains(destination, ":") {
		container, remote, _ := strings.Cut(destination, ":")
		parts := strings.Split(remote, "/")
		if len(parts) < 2 {
			return errors.New("malformed registry asset path")
		}
		digest := parts[len(parts)-2]
		blob := filepath.Join(t.config.State, "registry-"+container, "blobs", "sha256", digest)
		return copyFile(source, blob)
	}
	return nil
}

func copyFile(source, destination string) error {
	body, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	return os.WriteFile(destination, body, 0o644)
}

func (t *interfaceTools) registryPath(ref string) string {
	endpoint := strings.Split(ref, "/")[0]
	name := t.state.Registries[endpoint]
	if name == "" {
		return ""
	}
	return filepath.Join(t.config.State, "registry-"+name)
}

func (t *interfaceTools) sourceLayout(ref string) (string, error) {
	if local := t.registryPath(ref); local != "" {
		return local, nil
	}
	arch := t.config.Arch
	if value, ok := option(t.roleArg, "--override-arch"); ok {
		arch = value
	}
	if index := strings.LastIndex(ref, "@sha256:"); index >= 0 {
		digest := ref[index+1:]
		keys := make([]string, 0, len(t.config.Layouts))
		for key := range t.config.Layouts {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			candidate := t.config.Layouts[key]
			graph, err := loadGraph(candidate, "")
			if err != nil {
				return "", err
			}
			if graph.Digest == digest {
				return candidate, nil
			}
		}
	} else if strings.HasSuffix(ref, "-amd64") || strings.HasSuffix(ref, "-arm64") {
		index := strings.LastIndex(ref, "-")
		arch = ref[index+1:]
	}
	layout, ok := t.config.Layouts[arch]
	if !ok {
		return "", fmt.Errorf("no fixture layout for architecture %s", arch)
	}
	return layout, nil
}

func loadGraph(layout, arch string) (msbGraph, error) {
	indexBody, err := os.ReadFile(filepath.Join(layout, "index.json"))
	if err != nil {
		return msbGraph{}, err
	}
	var index ociIndex
	if err := json.Unmarshal(indexBody, &index); err != nil {
		return msbGraph{}, err
	}
	if len(index.Manifests) == 0 {
		return msbGraph{}, errors.New("empty fixture layout index")
	}
	root := index.Manifests[0]
	read := func(digest string, size int64) ([]byte, error) {
		if !strings.HasPrefix(digest, "sha256:") {
			return nil, errors.New("invalid digest " + digest)
		}
		body, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")))
		if err != nil {
			return nil, err
		}
		if int64(len(body)) != size || "sha256:"+sha256Hex(body) != digest {
			return nil, errors.New("Digest did not match, expected " + digest)
		}
		return body, nil
	}
	manifestBody, err := read(root.Digest, root.Size)
	if err != nil {
		return msbGraph{}, err
	}
	var manifest ociManifest
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		return msbGraph{}, err
	}
	configBody, err := read(manifest.Config.Digest, manifest.Config.Size)
	if err != nil {
		return msbGraph{}, err
	}
	var config ociConfig
	if err := json.Unmarshal(configBody, &config); err != nil {
		return msbGraph{}, err
	}
	if arch != "" && config.Architecture != arch {
		return msbGraph{}, errors.New("wrong host architecture")
	}
	if len(manifest.Layers) != len(config.RootFS.DiffIDs) {
		return msbGraph{}, errors.New("layer/diff_id length mismatch")
	}
	layers := make([]graphLayer, 0, len(manifest.Layers))
	for i, layer := range manifest.Layers {
		body, err := read(layer.Digest, layer.Size)
		if err != nil {
			return msbGraph{}, err
		}
		raw := body
		if strings.HasSuffix(layer.MediaType, "+gzip") {
			reader, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				return msbGraph{}, err
			}
			raw, err = io.ReadAll(reader)
			_ = reader.Close()
			if err != nil {
				return msbGraph{}, err
			}
		}
		if "sha256:"+sha256Hex(raw) != config.RootFS.DiffIDs[i] {
			return msbGraph{}, errors.New("diff_id mismatch")
		}
		layers = append(layers, graphLayer{BlobDigest: layer.Digest, DiffID: config.RootFS.DiffIDs[i], MediaType: layer.MediaType})
	}
	return msbGraph{
		Digest:       root.Digest,
		Config:       graphConfig{Digest: manifest.Config.Digest},
		OS:           config.OS,
		Architecture: config.Architecture,
		Layers:       layers,
	}, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (t *interfaceTools) skopeo() error {
	args := t.roleArg
	if contains(args, "--version") {
		fmt.Println("fake skopeo interface version")
		return nil
	}
	if contains(args, "inspect") {
		if len(args) == 0 {
			return errors.New("malformed skopeo inspect")
		}
		ref := strings.TrimPrefix(args[len(args)-1], "docker://")
		local := t.registryPath(ref)
		if local != "" && strings.Contains(local, "-private") && !contains(args, "--authfile") {
			return errors.New("UNAUTHORIZED")
		}
		if strings.HasSuffix(ref, ":absent") {
			return errors.New("MANIFEST_UNKNOWN")
		}
		if strings.HasSuffix(ref, "-"+t.config.Arch) && t.config.Failure == "platform-tag-deleted" {
			return errors.New("MANIFEST_UNKNOWN platform tag")
		}
		if strings.HasSuffix(ref, "-"+t.config.Arch) && t.config.Failure == "platform-tag-changed" {
			other := "arm64"
			if t.config.Arch == "arm64" {
				other = "amd64"
			}
			layout := t.config.Layouts[other]
			graph, err := loadGraph(layout, "")
			if err != nil {
				return err
			}
			body, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(graph.Digest, "sha256:")))
			if err != nil {
				return err
			}
			return t.emitRaw(body)
		}
		if strings.HasSuffix(ref, ":v0.1.0") || strings.HasSuffix(ref, "@"+t.config.IndexDigest) {
			if t.config.Mode == "prepare" && !t.state.IndexCreated {
				return errors.New("MANIFEST_UNKNOWN index")
			}
			raw, err := os.ReadFile(t.config.Index)
			if err != nil {
				return err
			}
			if t.config.Failure == "index-changed" {
				var index indexFile
				if err := json.Unmarshal(raw, &index); err != nil {
					return err
				}
				if len(index.Manifests) == 0 {
					return errors.New("empty fixture index")
				}
				index.Manifests[0].Digest = "sha256:" + strings.Repeat("0", 64)
				raw, err = json.Marshal(index)
				if err != nil {
					return err
				}
			}
			return t.emitRaw(raw)
		}
		layout, err := t.sourceLayout(ref)
		if err != nil {
			return err
		}
		graph, err := loadGraph(layout, "")
		if err != nil {
			return err
		}
		body, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(graph.Digest, "sha256:")))
		if err != nil {
			return err
		}
		return t.emitRaw(body)
	}
	if contains(args, "copy") {
		if len(args) < 2 {
			return errors.New("malformed skopeo copy")
		}
		source, destination := args[len(args)-2], args[len(args)-1]
		if !contains(args, "--preserve-digests") {
			return errors.New("missing preserve-digests")
		}
		var layout string
		if strings.HasPrefix(source, "oci:") {
			ref := strings.TrimPrefix(source, "oci:")
			index := strings.LastIndex(ref, ":")
			if index < 0 {
				return errors.New("malformed oci source")
			}
			layout = ref[:index]
		} else {
			var err error
			layout, err = t.sourceLayout(strings.TrimPrefix(source, "docker://"))
			if err != nil {
				return err
			}
		}
		if _, err := loadGraph(layout, ""); err != nil {
			return err
		}
		var target string
		if strings.HasPrefix(destination, "oci:") {
			if strings.HasPrefix(source, "docker://") && !contains(args, "--src-no-creds") {
				return errors.New("missing anonymous source flag")
			}
			ref := strings.TrimPrefix(destination, "oci:")
			index := strings.LastIndex(ref, ":")
			if index < 0 {
				return errors.New("malformed oci destination")
			}
			target = ref[:index]
		} else {
			target = t.registryPath(strings.TrimPrefix(destination, "docker://"))
		}
		if target == "" {
			return errors.New("unknown fixture registry")
		}
		if _, err := os.Stat(target); err == nil {
			if err := os.RemoveAll(target); err != nil {
				return err
			}
		}
		return copyTree(layout, target)
	}
	return errors.New("unsupported fake skopeo operation")
}

func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return errors.New("unsupported non-regular fixture layout member")
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, body, info.Mode().Perm())
	})
}

func (t *interfaceTools) gh() error {
	args := t.roleArg
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("fake gh verifier interface version")
		return nil
	}
	if len(args) >= 2 && args[0] == "attestation" && args[1] == "verify" {
		return t.ghAttestation(args)
	}
	if len(args) > 0 && args[0] == "api" {
		found := false
		for _, arg := range args {
			if strings.HasPrefix(arg, "repos/") {
				found = true
				break
			}
		}
		if !found {
			return errors.New("missing gh api endpoint")
		}
		if contains(args, "--method") {
			body, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			var payload draftPayload
			if err := json.Unmarshal(body, &payload); err != nil {
				return err
			}
			if t.config.Failure == "draft" {
				return errors.New("injected draft creation failure")
			}
			t.state.Draft = &draftState{ID: 264, Draft: true, TagName: payload.TagName,
				TargetCommitish: payload.TargetCommitish, Assets: []json.RawMessage{}}
			return t.emit(t.state.Draft)
		}
		if t.state.Draft != nil {
			return t.emit(t.state.Draft)
		}
		return t.emit(draftState{ID: 264, Draft: true, TagName: "v0.1.0",
			TargetCommitish: t.config.SourceSHA, Assets: []json.RawMessage{}})
	}
	if len(args) >= 2 && args[0] == "release" && args[1] == "upload" {
		if t.config.Failure == "upload" {
			return errors.New("injected upload failure")
		}
		if len(args) < 4 {
			return errors.New("malformed gh release upload")
		}
		t.state.Uploads = append(t.state.Uploads, args[3])
		return nil
	}
	if len(args) >= 2 && args[0] == "release" && args[1] == "edit" {
		t.state.Published = true
		return nil
	}
	return errors.New("unsupported fake gh operation")
}

func (t *interfaceTools) ghAttestation(args []string) error {
	bundlePath, ok := option(args, "--bundle")
	if !ok {
		return errors.New("missing bundle")
	}
	body, err := os.ReadFile(bundlePath)
	if err != nil {
		return err
	}
	var bundle fakeBundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		return err
	}
	if value, present := option(args, "--source-digest"); present && value != t.config.SourceSHA {
		return errors.New("source digest disagreement")
	}
	for _, flag := range []string{"--deny-self-hosted-runners", "--source-ref", "--predicate-type", "--format", "--signer-workflow"} {
		if !contains(args, flag) {
			return errors.New("missing verifier trust policy")
		}
	}
	if len(args) < 3 {
		return errors.New("missing attestation subject")
	}
	subject := args[2]
	var digest string
	if strings.HasPrefix(subject, "oci://") {
		index := strings.LastIndex(subject, "@sha256:")
		if index < 0 {
			return errors.New("malformed oci subject")
		}
		digest = subject[index+len("@sha256:"):]
	} else {
		fileBody, err := os.ReadFile(subject)
		if err != nil {
			return err
		}
		digest = sha256Hex(fileBody)
	}
	predicateType, _ := option(args, "--predicate-type")
	matches := make([]fakeEntry, 0)
	for _, entry := range bundle.FakeVerified {
		statement := entry.VerificationResult.Statement
		if statement.PredicateType != predicateType {
			continue
		}
		for _, subjectEntry := range statement.Subject {
			if subjectEntry.Digest["sha256"] == digest {
				matches = append(matches, entry)
				break
			}
		}
	}
	if len(matches) == 0 {
		return errors.New("signed subject mismatch")
	}
	if t.config.Failure == "signature" && strings.HasPrefix(predicateType, "https://spdx.dev/Document") {
		matches[0].VerificationResult.Signature.Certificate.RunInvocationURI += "9"
	}
	if t.config.Failure == "publish-signature" && filepath.Base(subject) == "SHA256SUMS" {
		var predicate slsaPredicate
		if err := json.Unmarshal(matches[0].VerificationResult.Statement.Predicate, &predicate); err != nil {
			return err
		}
		predicate.RunDetails.Metadata.InvocationID += "9"
		updated, err := json.Marshal(predicate)
		if err != nil {
			return err
		}
		matches[0].VerificationResult.Statement.Predicate = updated
	}
	return t.emit(matches)
}

func (t *interfaceTools) curl() error {
	args := t.roleArg
	if len(args) == 0 {
		return errors.New("malformed curl invocation")
	}
	url := args[len(args)-1]
	if configPath, ok := option(args, "--config"); ok {
		body, err := os.ReadFile(configPath)
		if err != nil {
			return err
		}
		found := false
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, `url = "`) {
				rest := strings.TrimPrefix(line, "url = ")
				if index := strings.LastIndex(rest, `"`); index > 0 {
					url = rest[1:index]
					found = true
				}
			}
		}
		if !found {
			return errors.New("missing url in curl config")
		}
	}
	if strings.HasPrefix(url, "http://127.0.0.1:") &&
		!strings.Contains(url, ":5001/") && !strings.Contains(url, ":5002/") {
		t.save()
		argv := append([]string{"/usr/bin/curl"}, args...)
		if err := syscall.Exec("/usr/bin/curl", argv, os.Environ()); err != nil {
			return err
		}
		return nil
	}
	status := 200
	var body []byte
	headers := map[string]string{}
	switch {
	case strings.Contains(url, "/releases/download/"):
		name := url[strings.LastIndex(url, "/")+1:]
		if strings.HasSuffix(name, ".missing-control") {
			status = 404
		} else {
			asset := filepath.Join(t.config.Assets, name)
			if info, err := os.Stat(asset); err == nil && info.Mode().IsRegular() {
				body, err = os.ReadFile(asset)
				if err != nil {
					return err
				}
			} else {
				status = 404
			}
		}
	case strings.HasSuffix(url, "/v2/"):
		if strings.Contains(url, ":5002/") {
			status = 401
		}
	case strings.Contains(url, ":5002/v2/"):
		user, ok := option(args, "--user")
		if !ok || !strings.Contains(user, ":") {
			return errors.New("missing private registry password")
		}
		password := strings.SplitN(user, ":", 2)[1]
		switch {
		case password == "wrong":
			status = 401
			body = []byte("{}")
		case strings.HasSuffix(url, "/absent"):
			status = 404
			body = []byte(`{"errors": [{"code": "MANIFEST_UNKNOWN"}]}`)
		default:
			body = []byte("{}")
		}
	case strings.HasSuffix(url, "/user"):
		body = []byte(`{"login":"gregwebs"}`)
		headers["x-oauth-scopes"] = "read:packages"
	case strings.Contains(url, "/packages?"):
		body = []byte(`[{"name":"agent-vm-standard","package_type":"container","visibility":"public"}]`)
	case strings.Contains(url, "/packages/container/"):
		body = []byte(`{"name":"agent-vm-standard","package_type":"container","visibility":"public"}`)
	case strings.HasPrefix(url, "https://ghcr.io/token"):
		body = []byte(`{"token":"nonsecret-fixture"}`)
	case strings.Contains(url, "/manifests/"):
		ref := url[strings.LastIndex(url, "/")+1:]
		if ref == "v0.1.0" && !t.state.IndexCreated {
			status = 404
			body = []byte(`{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`)
		} else {
			index := strings.LastIndex(ref, "-")
			if index < 0 {
				return errors.New("malformed fixture manifest reference")
			}
			arch := ref[index+1:]
			layout, ok := t.config.Layouts[arch]
			if !ok {
				return fmt.Errorf("no fixture layout for architecture %s", arch)
			}
			graph, err := loadGraph(layout, "")
			if err != nil {
				return err
			}
			body, err = os.ReadFile(filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(graph.Digest, "sha256:")))
			if err != nil {
				return err
			}
			headers["docker-content-digest"] = "sha256:" + sha256Hex(body)
		}
	case strings.Contains(url, "/releases?"):
		body = []byte("[]")
	case strings.Contains(url, "/releases/tags/") || strings.Contains(url, "/git/ref/tags/"):
		status = 404
		body = []byte(`{"message":"Not Found"}`)
	default:
		body = []byte(`{"full_name":"gregwebs/agent-vm-images"}`)
	}
	if headerPath, ok := option(args, "--dump-header"); ok {
		var builder bytes.Buffer
		fmt.Fprintf(&builder, "HTTP/1.1 %d\n", status)
		keys := make([]string, 0, len(headers))
		for key := range headers {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(&builder, "%s: %s\n", key, headers[key])
		}
		builder.WriteString("\n")
		if err := os.WriteFile(headerPath, builder.Bytes(), 0o644); err != nil {
			return err
		}
	}
	if contains(args, "--fail") && status >= 400 {
		return fmt.Errorf("HTTP %d", status)
	}
	output, hasOutput := option(args, "--output")
	if hasOutput && output != "" && output != "/dev/null" {
		if err := os.WriteFile(output, body, 0o644); err != nil {
			return err
		}
	} else if !hasOutput || output == "" {
		if _, err := os.Stdout.Write(body); err != nil {
			return err
		}
	}
	if contains(args, "--write-out") {
		fmt.Print(strconv.Itoa(status))
	}
	return nil
}

func (t *interfaceTools) msb() error {
	args := t.roleArg
	if len(args) == 0 {
		return errors.New("malformed msb invocation")
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("fake msb interface version")
		return nil
	}
	switch args[0] {
	case "doctor", "ping", "stop":
		fmt.Println("fake runtime response, not a native VM")
		return nil
	case "image":
		if len(args) >= 2 && (args[1] == "load" || args[1] == "pull") {
			return t.msbImage(args)
		}
		if len(args) >= 2 && args[1] == "inspect" {
			path := filepath.Join(os.Getenv("MSB_HOME"), "fake-images.json")
			images := map[string]json.RawMessage{}
			if body, err := os.ReadFile(path); err == nil {
				if err := json.Unmarshal(body, &images); err != nil {
					return err
				}
			}
			ref := args[len(args)-1]
			image, ok := images[ref]
			if !ok {
				return errors.New("image not registered")
			}
			return t.emitRaw(image)
		}
		return errors.New("unsupported fake msb operation")
	case "create":
		t.state.Boots++
		return nil
	case "exec":
		command, ok := option(args, "-c")
		if !ok {
			return errors.New("missing guest probe command")
		}
		shell := ""
		for index, arg := range args {
			if arg == "-c" && index > 0 {
				shell = args[index-1]
				break
			}
		}
		const fixtureBootProbe = `set -eu; test "$(id -u)" = 12345; test "$(id -g)" = 23456; echo native > "$HOME/probe"`
		if (shell == "bash" && command != renderedProbe) || (shell == "sh" && command != fixtureBootProbe) ||
			(shell != "bash" && shell != "sh") {
			return errors.New("unexpected guest probe command")
		}
		fmt.Println("FAKE guest probe output; interface sequencing only, no actual guest boot")
		return nil
	case "remove":
		t.state.Removes++
		if t.config.Failure == "evidence-write" && t.state.Removes == 7 {
			if t.state.VerifyRoot == "" {
				return errors.New("missing verify root")
			}
			path := filepath.Join(t.state.VerifyRoot, "verification-"+t.config.Arch+".json")
			if err := os.Mkdir(path, 0o755); err != nil {
				return err
			}
		}
		return nil
	default:
		return errors.New("unsupported fake msb operation")
	}
}

func (t *interfaceTools) msbImage(args []string) error {
	home := os.Getenv("MSB_HOME")
	imagesPath := filepath.Join(home, "fake-images.json")
	images := map[string]json.RawMessage{}
	if body, err := os.ReadFile(imagesPath); err == nil {
		if err := json.Unmarshal(body, &images); err != nil {
			return err
		}
	}
	var ref string
	if args[1] == "load" {
		value, ok := option(args, "--tag")
		if !ok {
			return errors.New("missing load tag")
		}
		ref = value
	} else {
		ref = args[len(args)-1]
	}
	if t.config.Failure == "import" && ref == "av264-standard:archive" {
		return errors.New("injected late archive import failure")
	}
	var layout string
	if args[1] == "load" {
		layout = filepath.Join(home, "fake-load-layout")
		if err := os.MkdirAll(layout, 0o755); err != nil {
			return err
		}
		input, ok := option(args, "--input")
		if !ok {
			return errors.New("missing load input")
		}
		if err := extractFixtureArchive(input, layout); err != nil {
			return err
		}
	} else {
		var err error
		layout, err = t.sourceLayout(ref)
		if err != nil {
			return err
		}
	}
	graph, err := loadGraph(layout, t.config.Arch)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(graph)
	if err != nil {
		return err
	}
	images[ref] = encoded
	body, err := json.Marshal(images)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	return os.WriteFile(imagesPath, body, 0o644)
}

func extractFixtureArchive(path, layout string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	archive := tar.NewReader(file)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return errors.New("unsafe fixture archive")
		}
		if header.Name != "index.json" && header.Name != "oci-layout" && !blobName.MatchString(header.Name) {
			return errors.New("unsafe fixture archive")
		}
		body, err := io.ReadAll(archive)
		if err != nil {
			return err
		}
		target := filepath.Join(layout, filepath.FromSlash(header.Name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, body, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (t *interfaceTools) bash() error {
	args := t.roleArg
	if len(args) == 0 {
		return errors.New("malformed bash invocation")
	}
	if filepath.Base(args[0]) == "standard-image.sh" {
		if !contains(args, "--artifact") {
			return errors.New("source audit/build requested in verifier")
		}
		fmt.Println("FAKE Docker standard artifact oracle output; not image-health acceptance")
		return nil
	}
	t.save()
	argv := append([]string{"/bin/bash"}, args...)
	if err := syscall.Exec("/bin/bash", argv, os.Environ()); err != nil {
		return err
	}
	return nil
}

func (t *interfaceTools) python() error {
	args := t.roleArg
	expected := filepath.Join(t.config.Checkout, "script", "test", "render-released-agent-probe.py")
	if len(args) != 1 || args[0] != expected {
		return errors.New("unexpected python3 invocation")
	}
	if info, err := os.Stat(expected); err != nil || !info.Mode().IsRegular() {
		return errors.New("renderer script missing")
	}
	fmt.Print(renderedProbe)
	return nil
}
