// Command tools is the parent-pin fixture's multi-call fake for docker, gh and
// curl. It records every answered call and turns an invocation it does not
// recognise into a violation event, so a suite that reads the log after a run
// cannot mistake a fake defect for a product refusal.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const slsa = "https://slsa.dev/provenance/v1"

var tokenVars = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}

type fixtureState struct {
	Registry  map[string]string            `json:"registry"`
	Images    map[string]map[string]string `json:"images"`
	Downloads string                       `json:"downloads"`
	Attest    map[string]string            `json:"attest"`
	Failures  map[string][]string          `json:"failures"`
	Hooks     []hook                       `json:"hooks"`
}

type hook struct {
	AfterEvents int `json:"after_events"`
	Symlink     *struct {
		Path   string `json:"path"`
		Target string `json:"target"`
	} `json:"symlink,omitempty"`
	Rename *struct {
		Path string `json:"path"`
		To   string `json:"to"`
	} `json:"rename,omitempty"`
	Chmod *struct {
		Path string `json:"path"`
		Mode int    `json:"mode"`
	} `json:"chmod,omitempty"`
	Write *struct {
		Path string `json:"path"`
		Text string `json:"text"`
	} `json:"write,omitempty"`
	Unlink string `json:"unlink,omitempty"`
}

type container struct {
	Reference string `json:"reference"`
	Live      bool   `json:"live"`
}

type event struct {
	Kind  string `json:"kind"`
	Value any    `json:"value"`
}

var caseDir = findCaseDir()

func findCaseDir() string {
	if value := os.Getenv("PARENT_PINS_FIXTURE_CASE"); value != "" {
		return value
	}
	executable, err := os.Executable()
	if err != nil {
		executable = os.Args[0]
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return filepath.Dir(filepath.Dir(executable))
}

func statePath() string      { return filepath.Join(caseDir, "state.json") }
func containersPath() string { return filepath.Join(caseDir, "containers.json") }
func logPath() string        { return filepath.Join(caseDir, "events.jsonl") }

func readState() (fixtureState, error) {
	raw, err := os.ReadFile(statePath())
	if err != nil {
		return fixtureState{}, err
	}
	var value fixtureState
	if err := json.Unmarshal(raw, &value); err != nil {
		return fixtureState{}, err
	}
	if value.Failures == nil {
		value.Failures = map[string][]string{}
	}
	return value, nil
}

func readContainers() (map[string]container, error) {
	raw, err := os.ReadFile(containersPath())
	if os.IsNotExist(err) {
		return map[string]container{}, nil
	}
	if err != nil {
		return nil, err
	}
	var value map[string]container
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return value, nil
}

func saveContainers(value map[string]container) error {
	body, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(containersPath(), append(body, '\n'), 0o644)
}

func appendEvent(value event) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	handle, err := os.OpenFile(logPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	_, err = handle.Write(append(line, '\n'))
	return err
}

func violate(message string) {
	_ = appendEvent(event{Kind: "violation", Value: message})
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func record(kind string, value any) {
	if err := appendEvent(event{Kind: kind, Value: value}); err != nil {
		fail(err.Error())
	}
	if err := runHooks(); err != nil {
		violate(err.Error())
	}
}

func runHooks() error {
	counterPath := filepath.Join(caseDir, "events.count")
	seen := 1
	if raw, err := os.ReadFile(counterPath); err == nil {
		if parsed, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			seen = parsed + 1
		}
	}
	if err := os.WriteFile(counterPath, []byte(strconv.Itoa(seen)), 0o644); err != nil {
		return err
	}
	value, err := readState()
	if err != nil {
		return err
	}
	for _, entry := range value.Hooks {
		if entry.AfterEvents != seen {
			continue
		}
		switch {
		case entry.Symlink != nil:
			if err := os.Symlink(entry.Symlink.Target, entry.Symlink.Path); err != nil {
				return err
			}
		case entry.Rename != nil:
			if err := os.Rename(entry.Rename.Path, entry.Rename.To); err != nil {
				return err
			}
		case entry.Chmod != nil:
			if err := os.Chmod(entry.Chmod.Path, os.FileMode(entry.Chmod.Mode)); err != nil {
				return err
			}
		case entry.Write != nil:
			if err := os.WriteFile(entry.Write.Path, []byte(entry.Write.Text), 0o644); err != nil {
				return err
			}
		case entry.Unlink != "":
			if err := os.Remove(entry.Unlink); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown hook: %+v", entry)
		}
	}
	return nil
}

func indexOf(argv []string, name string) int {
	for index, argument := range argv {
		if argument == name {
			return index
		}
	}
	return -1
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func docker(argv []string) int {
	value, err := readState()
	if err != nil {
		fail(err.Error())
	}
	if len(argv) >= 2 && argv[0] == "buildx" && argv[1] == "version" {
		fmt.Println("github.com/docker/buildx v0.0.0-fixture")
		return 0
	}
	if len(argv) >= 1 && argv[0] == "info" {
		fmt.Println("Server Version: fixture")
		return 0
	}
	if len(argv) >= 3 && argv[0] == "buildx" && argv[1] == "imagetools" && argv[2] == "inspect" {
		raw := indexOf(argv, "--raw")
		if raw < 0 || raw+1 >= len(argv) {
			violate(fmt.Sprintf("unsupported docker argv: %q", argv))
		}
		reference := argv[raw+1]
		record("docker", []string{"inspect", reference})
		for _, failed := range value.Failures["registry"] {
			if reference == failed {
				fail("manifest unknown: " + reference)
			}
		}
		fixture, ok := value.Registry[reference]
		if !ok {
			fail("no such manifest: " + reference)
		}
		body, err := os.ReadFile(fixture)
		if err != nil {
			fail(err.Error())
		}
		_, _ = os.Stdout.Write(body)
		return 0
	}
	if len(argv) >= 1 && argv[0] == "pull" {
		reference := argv[len(argv)-1]
		platformIndex := indexOf(argv, "--platform")
		if platformIndex < 0 || platformIndex+1 >= len(argv) {
			violate(fmt.Sprintf("unsupported docker argv: %q", argv))
		}
		record("docker", []string{"pull", argv[platformIndex+1], reference})
		for _, failed := range value.Failures["images"] {
			if reference == failed {
				fail("pull access denied: " + reference)
			}
		}
		return 0
	}
	if len(argv) >= 1 && argv[0] == "create" {
		reference := argv[len(argv)-1]
		platformIndex := indexOf(argv, "--platform")
		if platformIndex < 0 || platformIndex+1 >= len(argv) {
			violate(fmt.Sprintf("unsupported docker argv: %q", argv))
		}
		record("docker", []string{"create", argv[platformIndex+1], reference})
		live, err := readContainers()
		if err != nil {
			fail(err.Error())
		}
		identifier := fmt.Sprintf("c%04d", len(live)+1)
		live[identifier] = container{Reference: reference, Live: true}
		if err := saveContainers(live); err != nil {
			fail(err.Error())
		}
		fmt.Println(identifier)
		return 0
	}
	if len(argv) >= 1 && argv[0] == "cp" {
		if len(argv) < 3 {
			violate(fmt.Sprintf("unsupported docker argv: %q", argv))
		}
		source, destination := argv[1], argv[2]
		identifier, path, _ := strings.Cut(source, ":")
		record("docker", []string{"cp", source, destination})
		live, err := readContainers()
		if err != nil {
			fail(err.Error())
		}
		entry, ok := live[identifier]
		if !ok {
			fail("no such container: " + identifier)
		}
		image := value.Images[entry.Reference]
		directory, ok := image[path]
		if !ok {
			fail("no such path in container: " + source)
		}
		if err := copyTree(directory, destination); err != nil {
			fail(err.Error())
		}
		return 0
	}
	if len(argv) >= 1 && argv[0] == "rm" {
		identifier := argv[len(argv)-1]
		record("docker", []string{"rm", identifier})
		live, err := readContainers()
		if err != nil {
			fail(err.Error())
		}
		entry, ok := live[identifier]
		if !ok {
			fail("no such container: " + identifier)
		}
		entry.Live = false
		live[identifier] = entry
		if err := saveContainers(live); err != nil {
			fail(err.Error())
		}
		return 0
	}
	violate(fmt.Sprintf("unsupported docker argv: %q", argv))
	return 1
}

func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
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

func attestationDigest(subject string) string {
	if strings.HasPrefix(subject, "oci://") {
		reference := subject
		if _, after, found := strings.Cut(subject, "@"); found {
			reference = after
		}
		_, digest, _ := strings.Cut(reference, ":")
		return digest
	}
	info, err := os.Stat(subject)
	if err != nil || !info.Mode().IsRegular() {
		fail("attestation subject is not a file: " + subject)
	}
	body, err := os.ReadFile(subject)
	if err != nil {
		fail(err.Error())
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func gh(argv []string) int {
	if len(argv) == 3 && argv[0] == "attestation" && argv[1] == "verify" && argv[2] == "--help" {
		fmt.Println("USAGE fixture: gh attestation verify")
		return 0
	}
	value, err := readState()
	if err != nil {
		fail(err.Error())
	}
	if len(argv) < 2 || argv[0] != "attestation" || argv[1] != "verify" {
		violate(fmt.Sprintf("unsupported gh argv: %q", argv))
	}
	for _, token := range tokenVars {
		if os.Getenv(token) != "" {
			fail("attestation verification must run without a token: " + token)
		}
	}
	if os.Getenv("GH_CONFIG_DIR") != "" {
		fail("attestation verification must run without a gh config directory")
	}
	if len(argv) < 3 {
		violate(fmt.Sprintf("unsupported gh argv: %q", argv))
	}
	subject := argv[2]
	options := map[string]string{}
	flags := map[string]bool{}
	index := 3
	for index < len(argv) {
		argument := argv[index]
		if argument == "--deny-self-hosted-runners" {
			flags[argument] = true
			index++
			continue
		}
		if !strings.HasPrefix(argument, "--") {
			violate("unexpected gh argument: " + argument)
		}
		if index+1 >= len(argv) {
			violate("missing value for gh argument: " + argument)
		}
		options[argument] = argv[index+1]
		index += 2
	}
	bundlePath, ok := options["--bundle"]
	if !ok {
		violate("missing gh argument: --bundle")
	}
	bundle := filepath.Base(bundlePath)
	keys := make([]string, 0, len(options)+len(flags))
	for key := range options {
		keys = append(keys, key)
	}
	for key := range flags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	record("gh", []any{"verify", subject, bundle, keys})
	for _, failed := range value.Failures["attestation"] {
		if bundle == failed {
			fail("no matching attestations found in " + bundle)
		}
	}
	expected := map[string]string{
		"--repo":            value.Attest["repository"],
		"--signer-workflow": value.Attest["workflow"],
		"--source-ref":      "refs/heads/main",
		"--predicate-type":  slsa,
		"--format":          "json",
	}
	for key, wanted := range expected {
		if options[key] != wanted {
			fail(fmt.Sprintf("wrong %s: %q, expected %q", key, options[key], wanted))
		}
	}
	if !flags["--deny-self-hosted-runners"] {
		fail("self-hosted runners must be denied")
	}
	if sourceDigest, present := options["--source-digest"]; present && sourceDigest != value.Attest["source_sha"] {
		fail(fmt.Sprintf("wrong --source-digest: %q", sourceDigest))
	}
	digest := attestationDigest(subject)
	bound := map[string]string{
		"release-metadata.sigstore.json": value.Attest["release_json_sha256"],
		"release-index.sigstore.json":    value.Attest["index_digest"],
	}
	if wanted, ok := bound[bundle]; ok && digest != wanted {
		fail(fmt.Sprintf("attestation subject %s does not match the signed subject", subject))
	}
	statement := map[string]any{
		"verificationResult": map[string]any{
			"verifiedTimestamps": []any{map[string]any{"type": "transparency-log", "uri": "fixture"}},
			"statement": map[string]any{
				"predicateType": slsa,
				"subject": []any{map[string]any{
					"name": subject, "digest": map[string]any{"sha256": digest},
				}},
				"predicate": map[string]any{
					"runDetails": map[string]any{
						"metadata": map[string]any{"invocationId": value.Attest["invocation"]},
					},
				},
			},
			"signature": map[string]any{
				"certificate": map[string]any{"runInvocationURI": value.Attest["invocation"]},
			},
		},
	}
	body, err := json.Marshal([]any{statement})
	if err != nil {
		fail(err.Error())
	}
	fmt.Println(string(body))
	return 0
}

func curl(argv []string) int {
	value, err := readState()
	if err != nil {
		fail(err.Error())
	}
	if len(argv) == 0 {
		violate("unsupported curl argv: []")
	}
	url := argv[len(argv)-1]
	parts := strings.Split(url, "/")
	name := parts[len(parts)-1]
	flags := []string{}
	for _, argument := range argv {
		if strings.HasPrefix(argument, "--") {
			flags = append(flags, argument)
		}
	}
	record("curl", []any{name, flags})
	if !contains(argv, "=https") {
		fail("public download must pin the https protocol")
	}
	for _, failed := range value.Failures["downloads"] {
		if name == failed {
			fail("HTTP 404 for " + url)
		}
	}
	path := filepath.Join(value.Downloads, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		fail("no fixture download for " + name)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		fail(err.Error())
	}
	_, _ = os.Stdout.Write(body)
	return 0
}

func main() {
	name := filepath.Base(os.Args[0])
	argv := os.Args[1:]
	switch name {
	case "docker":
		os.Exit(docker(argv))
	case "gh":
		os.Exit(gh(argv))
	case "curl":
		os.Exit(curl(argv))
	default:
		violate("unknown fixture tool: " + name)
	}
}
