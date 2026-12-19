package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelectionsAndVersionPolicy(t *testing.T) {
	savedRoot := Root
	defer func() { Root = savedRoot }()
	Root = t.TempDir()
	for _, directory := range []string{"images/standard", "images/tools/dsh", "images/tools/pi",
		"images/tools/pi/bridge", "images/tools/opencode/plugins", "images/pnpm"} {
		if err := os.MkdirAll(filepath.Join(Root, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dockerfile := "FROM base\n" +
		"ARG AGENT_VERSION_CODEX=1.0.0\nARG AGENT_VERSION_OPENCODE=1.0.0\n" +
		"ARG AGENT_VERSION_CLAUDE=1.0.0\nARG AGENT_VERSION_COPILOT=1.0.0\nARG AGENT_VERSION_AGY=1.0.0\n"
	if err := os.WriteFile(filepath.Join(Root, "images/standard/Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	packages := map[string]any{
		"images/tools/dsh/package.json":              map[string]any{"dependencies": map[string]any{"@deepseek-ai/dsh": "1.0.0"}},
		"images/tools/pi/package.json":               map[string]any{"dependencies": map[string]any{"@earendil-works/pi-coding-agent": "1.0.0"}},
		"images/tools/pi/bridge/package.json":        map[string]any{"dependencies": map[string]any{"pi-claude-bridge": "1.0.0"}},
		"images/tools/opencode/plugins/package.json": map[string]any{"dependencies": map[string]any{"@openchamber/opencode-claude": "1.0.0"}},
	}
	for path, value := range packages {
		writeJSONTest(t, filepath.Join(Root, path), value, true)
	}
	writeJSONTest(t, filepath.Join(Root, "images/pnpm/pin.json"), map[string]any{"version": "11.11.0"}, true)
	selected, err := Selections()
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != len(SelectionNames) {
		t.Fatalf("selections=%v", selected)
	}
	for _, bad := range []any{"latest", "01.2.3", "1.2.3\n", nil, 11} {
		writeJSONTest(t, filepath.Join(Root, "images/pnpm/pin.json"), map[string]any{"version": bad}, true)
		if _, err := Selections(); err == nil {
			t.Errorf("pnpm version %#v accepted", bad)
		}
	}
}

func TestPublicBuildAndTrustRefuseBuildMaterial(t *testing.T) {
	if err := PublicTrust(map[string]any{BuildCALabel: ""}); err != nil {
		t.Fatal(err)
	}
	for _, labels := range []any{nil, []any{}, "x", []any{[]any{"k", "v"}}, map[string]any{},
		map[string]any{BuildCALabel: nil}, map[string]any{BuildCALabel: 1.0}, map[string]any{"k": 1.0}} {
		if err := PublicTrust(labels); err == nil {
			t.Errorf("labels %#v accepted", labels)
		}
	}
	if err := PublicTrust(map[string]any{}); err == nil || !strings.Contains(err.Error(), "the build-CA label is required") {
		t.Fatalf("absent label error=%v", err)
	}
	if err := PublicTrust(map[string]any{BuildCALabel: strings.Repeat("a", 64)}); err == nil ||
		!strings.Contains(err.Error(), "public release base carries build trust material") {
		t.Fatalf("trust label error=%v", err)
	}
	dockerfile := mustReadFile(t, filepath.Join(Root, "images", "Dockerfile"))
	if !strings.Contains(string(dockerfile), "LABEL "+BuildCALabel+"=\"${BUILD_CA_SHA256}\"") {
		t.Fatal("Dockerfile does not declare the release refusal label")
	}
	allowed := [][]string{
		{"python3", "/tmp/host-watchdog.py", "10800", "docker", "build", "-t", "local", "."},
		{"docker", "buildx", "build", "--build-arg", "BASE_IMAGE=local", "-f", "Dockerfile", "."},
		{"docker", "build", "--label", "org.opencontainers.image.version=0.1.0", "."},
		{"docker", "build", "--label=org.opencontainers.image.source=fixture", "."},
	}
	refused := [][]string{
		{"docker", "build", "--secret", "id=hostca,src=ca.crt", "."},
		{"docker", "build", "--secret=id=hostca,src=ca.crt", "."},
		{"docker", "build", "--build-arg", "BUILD_CA_SHA256=" + strings.Repeat("a", 64), "."},
		{"docker", "build", "--build-arg=BUILD_CA_SHA256=" + strings.Repeat("a", 64), "."},
		{"docker", "build", "--build-arg", "BUILD_CA_SHA256", "."},
		{"docker", "build", "--build-arg=BUILD_CA_SHA256", "."},
		{"docker", "buildx", "build", "--build-arg", "CA_SHIM_CACHEBUST=" + strings.Repeat("a", 64), "."},
		{"docker", "buildx", "build", "--build-arg=CA_SHIM_CACHEBUST", "."},
		{"python3", "watchdog.py", "60", "docker", "build", "--build-arg", "BUILD_CA_SHA256=", "."},
		{"docker", "build", "--label", BuildCALabel + "=" + strings.Repeat("a", 64), "."},
		{"docker", "build", "--label=" + BuildCALabel + "=" + strings.Repeat("a", 64), "."},
		{"docker", "build", "--label", BuildCALabel + "=", "."},
		{"docker", "buildx", "build", "--label=" + BuildCALabel, "."},
		{"python3", "watchdog.py", "60", "docker", "build", "--label", BuildCALabel + "=none", "."},
		{"docker", "image", "inspect", "local"},
		{"bash", "script/release/build-standard.sh"},
	}
	savedRun := runCommand
	var calls int
	runCommand = func(ctx context.Context, argv []string, options RunOptions) ([]byte, error) {
		calls++
		return []byte("ok"), nil
	}
	defer func() { runCommand = savedRun }()
	for _, argv := range allowed {
		if _, err := PublicBuild(context.Background(), argv, RunOptions{}); err != nil {
			t.Errorf("allowed %v refused: %v", argv, err)
		}
	}
	if calls != len(allowed) {
		t.Fatalf("run calls=%d want %d", calls, len(allowed))
	}
	calls = 0
	for _, argv := range refused {
		if _, err := PublicBuild(context.Background(), argv, RunOptions{}); err == nil {
			t.Errorf("refused %v accepted", argv)
		}
	}
	if calls != 0 {
		t.Fatalf("refused builds ran %d commands", calls)
	}
}

func TestDockerEndpointAndBuildxPluginClassification(t *testing.T) {
	for _, contextValue := range []any{
		[]any{}, []any{nil}, []any{map[string]any{}}, []any{map[string]any{"Endpoints": []any{}}},
		[]any{map[string]any{"Endpoints": map[string]any{"docker": []any{}}}},
		[]any{map[string]any{"Endpoints": map[string]any{"docker": map[string]any{"Host": []any{}}}}},
	} {
		if _, err := DockerEndpoint(contextValue); err == nil {
			t.Errorf("context %#v accepted", contextValue)
		}
	}
	good := []any{map[string]any{"Endpoints": map[string]any{"docker": map[string]any{"Host": "unix:///fixture.sock"}}}}
	if host, err := DockerEndpoint(good); err != nil || host != "unix:///fixture.sock" {
		t.Fatalf("host=%s err=%v", host, err)
	}
	dir := t.TempDir()
	buildx := filepath.Join(dir, "buildx")
	_ = os.WriteFile(buildx, []byte("#!/bin/sh\n"), 0o755)
	plugins := []any{map[string]any{"Name": "unrelated", "Path": buildx},
		map[string]any{"Name": "buildx", "Path": buildx}}
	resolvedBuildx, _ := filepath.EvalSymlinks(buildx)
	resolvedBuildx, _ = filepath.Abs(resolvedBuildx)
	if got, err := BuildxPlugin(plugins); err != nil || got != resolvedBuildx {
		t.Fatalf("buildx=%s err=%v", got, err)
	}
	for _, bad := range []any{
		[]any{map[string]any{"Name": "unrelated", "Path": buildx}},
		[]any{},
		[]any{map[string]any{"Name": "buildx", "Path": buildx}, map[string]any{"Name": "buildx", "Path": buildx}},
		[]any{map[string]any{"Name": "buildx", "Path": ""}},
	} {
		if _, err := BuildxPlugin(bad); err == nil {
			t.Errorf("plugins %#v accepted", bad)
		}
	}
}

func TestTrustedAndRehearsalRunIdentity(t *testing.T) {
	setEnv := func(values map[string]string) {
		for key, value := range values {
			if value == "<unset>" {
				_ = os.Unsetenv(key)
			} else {
				_ = os.Setenv(key, value)
			}
		}
	}
	sha := strings.Repeat("a", 40)
	setEnv(map[string]string{"GITHUB_REPOSITORY": PackageRepo, "GITHUB_REF": RehearsalRefPrefix + "try",
		"GITHUB_SHA": sha, "GITHUB_RUN_ID": "264", "GITHUB_RUN_ATTEMPT": "1"})
	if _, _, _, err := RehearsalRun(sha); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/feature/x", "refs/heads/test/release",
		"refs/heads/test/release-standard", "refs/heads/test/release-standard/"} {
		_ = os.Setenv("GITHUB_REF", ref)
		if _, _, _, err := RehearsalRun(sha); err == nil {
			t.Errorf("ref %s accepted", ref)
		}
	}
	for _, overrides := range []map[string]string{
		{"GITHUB_REPOSITORY": "other/repo"},
		{"GITHUB_SHA": strings.Repeat("b", 40)},
		{"GITHUB_RUN_ID": "0"},
		{"GITHUB_RUN_ATTEMPT": "x"},
	} {
		setEnv(map[string]string{"GITHUB_REPOSITORY": PackageRepo, "GITHUB_REF": RehearsalRefPrefix + "try",
			"GITHUB_SHA": sha, "GITHUB_RUN_ID": "264", "GITHUB_RUN_ATTEMPT": "1"})
		setEnv(overrides)
		if _, _, _, err := RehearsalRun(sha); err == nil {
			t.Errorf("overrides %v accepted", overrides)
		}
	}
	setEnv(map[string]string{"GITHUB_REF": "refs/heads/main", "GITHUB_REPOSITORY": PackageRepo,
		"GITHUB_SHA": sha, "GITHUB_RUN_ID": "264", "GITHUB_RUN_ATTEMPT": "1"})
	if runID, attempt, invocation, err := TrustedRun(sha); err != nil || runID != "264" || attempt != "1" ||
		invocation != SourceURL+"/actions/runs/264/attempts/1" {
		t.Fatalf("trusted run=%s/%s/%s err=%v", runID, attempt, invocation, err)
	}
}

func TestVerifyPlatformHandoffBindsSignedPayloads(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	graph := makeContentLayout(t, layout, ArchArm64, false, true).graph
	basename := "agent-vm-standard-v0.1.0-linux-arm64"
	archive := filepath.Join(root, basename+".oci.tar")
	tarLayoutTest(t, layout, archive, nil, nil)
	sbom := filepath.Join(root, basename+".spdx.json")
	spdx := map[string]any{"spdxVersion": "SPDX-2.3", "packages": []any{map[string]any{"name": "standard"}}}
	spdxData, _ := json.Marshal(spdx)
	if err := os.WriteFile(sbom, spdxData, 0o644); err != nil {
		t.Fatal(err)
	}
	archivePart, err := Asset(archive)
	if err != nil {
		t.Fatal(err)
	}
	sbomPart, err := Asset(sbom)
	if err != nil {
		t.Fatal(err)
	}
	inventory := makeInventoryValue(t, graph, "264", "1", archivePart.Size, nil)
	inventory["archive"] = archivePart.JSON()
	inventory["sbom"] = sbomPart.JSON()
	inventory["selections"] = map[string]any{}
	for _, name := range SelectionNames {
		inventory["selections"].(map[string]any)[name] = "1.0.0"
	}
	metadata := filepath.Join(root, "platform.json")
	if err := atomicJSON(metadata, inventory); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(root, "platform-arm64-files.sigstore.json")
	for _, name := range []string{"platform-arm64-files.sigstore.json",
		"platform-arm64-image.sigstore.json", "platform-arm64-sbom.sigstore.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = bundle
	invocation := SourceURL + "/actions/runs/264/attempts/1"
	signed := make(map[string]string)
	for _, path := range []string{metadata, archive, sbom} {
		digest, _, _ := hashFile(path, TARCap)
		signed[path] = digest.Hex()
	}
	savedAttest := runAttestation
	runAttestation = func(ctx context.Context, argv []string, timeout time.Duration) (attestationResult, error) {
		subject := argv[3]
		predicate := argv[indexOf(argv, "--predicate-type")+1]
		digest := ""
		if strings.HasPrefix(subject, "oci://") {
			digest = graph.Manifest.Digest.Hex()
		} else if value, present := signed[subject]; present {
			digest = value
		} else {
			return attestationResult{Status: 1, Stderr: []byte("unknown subject")}, nil
		}
		predicateValue := any(map[string]any{"runDetails": map[string]any{
			"metadata": map[string]any{"invocationId": invocation}}})
		if predicate != SLSA {
			predicateValue = spdx
		}
		statement := map[string]any{
			"subject":       []any{map[string]any{"digest": map[string]any{"sha256": digest}}},
			"predicateType": predicate,
			"predicate":     predicateValue,
		}
		value := []any{map[string]any{"verificationResult": map[string]any{
			"verifiedTimestamps": []any{},
			"statement":          statement,
			"signature":          map[string]any{"certificate": map[string]any{"runInvocationURI": invocation}},
		}}}
		encoded, _ := json.Marshal(value)
		return attestationResult{Status: 0, Stdout: encoded}, nil
	}
	defer func() { runAttestation = savedAttest }()
	actual, err := VerifyPlatformHandoff(context.Background(), root, strings.Repeat("a", 40), "0.1.0", "264", "1")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := ParsePlatformInventory(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if actual.SourceSha != expected.SourceSha || actual.Graph.Manifest.Digest != expected.Graph.Manifest.Digest {
		t.Fatal("handoff inventory differs")
	}
	for _, path := range []string{metadata, archive, sbom} {
		original, _ := os.ReadFile(path)
		_ = os.WriteFile(path, append(original, []byte("changed-after-signing")...), 0o644)
		if _, err := VerifyPlatformHandoff(context.Background(), root, strings.Repeat("a", 40), "0.1.0", "264", "1"); err == nil {
			t.Errorf("mutated %s accepted", filepath.Base(path))
		}
		_ = os.WriteFile(path, original, 0o644)
	}
}

func indexOf(values []string, target string) int {
	for index, value := range values {
		if value == target {
			return index
		}
	}
	return -1
}

func TestRealSplitAndReassemblyRejectsMissingOrSwappedParts(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	graph := makeContentLayout(t, layout, ArchArm64, false, true).graph
	archive := filepath.Join(root, "agent-vm-standard-v0.1.0-linux-arm64.oci.tar")
	tarLayoutTest(t, layout, archive, nil, nil)
	assets := filepath.Join(root, "assets")
	if err := os.Mkdir(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	parts, err := SplitArchive(context.Background(), archive, assets, 1024, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) <= 2 {
		t.Fatalf("parts=%d", len(parts))
	}
	sbom := filepath.Join(assets, "agent-vm-standard-v0.1.0-linux-arm64.spdx.json")
	_ = os.WriteFile(sbom, []byte(`{"spdxVersion":"SPDX-2.3"}`), 0o644)
	sbomPart, _ := Asset(sbom)
	archivePart, _ := Asset(archive)
	inventory := PlatformInventory{Version: "0.1.0", SourceSha: strings.Repeat("a", 40), RunID: "264",
		RunAttempt: "1", InvocationURL: SourceURL + "/actions/runs/264/attempts/1", Graph: graph,
		Archive: archivePart, Parts: parts, SBOM: sbomPart,
		Selections: func() []SelectionEntry {
			result := make([]SelectionEntry, 0)
			for _, name := range SelectionNames {
				result = append(result, SelectionEntry{Name: name, Value: "1.0.0"})
			}
			return result
		}(), DockerReportedID: Sha256("sha256:" + strings.Repeat("d", 64)), DockerDriver: "[]", DockerVersion: "1"}
	output := filepath.Join(root, "assembled.tar")
	if err := AssembleArchive(context.Background(), inventory, assets, output); err != nil {
		t.Fatal(err)
	}
	outputBytes, _ := os.ReadFile(output)
	originalBytes, _ := os.ReadFile(archive)
	if string(outputBytes) != string(originalBytes) {
		t.Fatal("reassembled archive differs")
	}
	_ = os.Remove(output)
	first := filepath.Join(assets, parts[0].Name)
	second := filepath.Join(assets, parts[1].Name)
	a, _ := os.ReadFile(first)
	b, _ := os.ReadFile(second)
	_ = os.WriteFile(first, b, 0o644)
	_ = os.WriteFile(second, a, 0o644)
	if err := AssembleArchive(context.Background(), inventory, assets, output); err == nil {
		t.Fatal("swapped parts accepted")
	}
	if _, err := os.Stat(output); err == nil {
		t.Fatal("swapped parts left output")
	}
	_ = os.WriteFile(first, a, 0o644)
	_ = os.Remove(second)
	if err := AssembleArchive(context.Background(), inventory, assets, output); err == nil {
		t.Fatal("missing part accepted")
	}
}

var _ = errors.New
var _ = sha256.New
var _ = hex.EncodeToString
