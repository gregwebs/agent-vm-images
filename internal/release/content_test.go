package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func testDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func testBlob(t *testing.T, layout string, data []byte, media string) map[string]any {
	t.Helper()
	directory := filepath.Join(layout, "blobs", "sha256")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	digest := testDigest(data)
	if err := os.WriteFile(filepath.Join(directory, digest[7:]), data, 0o644); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"mediaType": media, "size": len(data), "digest": digest}
}

func testGzip(t *testing.T, data []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

type contentFixture struct {
	config     map[string]any
	manifest   map[string]any
	descriptor map[string]any
	graph      ImageGraph
}

func makeContentLayout(t *testing.T, layout string, arch Arch, repeated, rootPlatform bool) contentFixture {
	t.Helper()
	if err := os.Mkdir(layout, 0o755); err != nil {
		t.Fatal(err)
	}
	rawLayers := [][]byte{[]byte("first rootfs stream"), make([]byte, 1024)}
	if repeated {
		rawLayers = append(rawLayers, make([]byte, 1024), make([]byte, 1024))
	}
	layers := make([]any, 0, len(rawLayers))
	diffIDs := make([]string, 0, len(rawLayers))
	for _, raw := range rawLayers {
		layers = append(layers, testBlob(t, layout, testGzip(t, raw), "application/vnd.oci.image.layer.v1.tar+gzip"))
		diffIDs = append(diffIDs, testDigest(raw))
	}
	config := map[string]any{
		"os":           "linux",
		"architecture": string(arch),
		"rootfs":       map[string]any{"type": "layers", "diff_ids": toAnyStrings(diffIDs)},
		"config":       map[string]any{"User": "12345:23456", "Env": []any{"HOME=/tmp"}},
	}
	configData, _ := json.Marshal(config)
	configDesc := testBlob(t, layout, configData, ConfigMediaType)
	manifest := map[string]any{
		"schemaVersion": 2,
		"mediaType":     ManifestMediaType,
		"config":        configDesc,
		"layers":        layers,
	}
	manifestData, _ := json.Marshal(manifest)
	root := testBlob(t, layout, manifestData, ManifestMediaType)
	root["annotations"] = map[string]any{"org.opencontainers.image.ref.name": "standard"}
	if rootPlatform {
		root["platform"] = map[string]any{"os": "linux", "architecture": string(arch)}
	}
	index := map[string]any{"schemaVersion": 2, "mediaType": IndexMediaType, "manifests": []any{root}}
	writeJSONTest(t, filepath.Join(layout, "index.json"), index, false)
	writeJSONTest(t, filepath.Join(layout, "oci-layout"), map[string]any{"imageLayoutVersion": "1.0.0"}, false)
	graph, err := InventoryLayout(layout, arch, false)
	if err != nil {
		t.Fatalf("InventoryLayout: %v", err)
	}
	return contentFixture{config: config, manifest: manifest, descriptor: root, graph: graph}
}

func writeJSONTest(t *testing.T, path string, value any, indent bool) {
	t.Helper()
	var data []byte
	if indent {
		data, _ = json.MarshalIndent(value, "", "  ")
		data = append(data, '\n')
	} else {
		data, _ = json.Marshal(value)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func rewriteManifestTest(t *testing.T, layout string, manifest map[string]any) {
	t.Helper()
	manifestData, _ := json.Marshal(manifest)
	root := testBlob(t, layout, manifestData, ManifestMediaType)
	root["platform"] = map[string]any{"os": "linux", "architecture": "arm64"}
	root["annotations"] = map[string]any{"org.opencontainers.image.ref.name": "standard"}
	index := map[string]any{"schemaVersion": 2, "mediaType": IndexMediaType, "manifests": []any{root}}
	writeJSONTest(t, filepath.Join(layout, "index.json"), index, false)
	allowed := map[string]bool{root["digest"].(string): true,
		manifest["config"].(map[string]any)["digest"].(string): true}
	for _, layer := range manifest["layers"].([]any) {
		allowed[layer.(map[string]any)["digest"].(string)] = true
	}
	entries, err := os.ReadDir(filepath.Join(layout, "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !allowed["sha256:"+entry.Name()] {
			if err := os.Remove(filepath.Join(layout, "blobs", "sha256", entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func tarLayoutTest(t *testing.T, layout, output string, extraHeader *tar.Header, extraData []byte) {
	t.Helper()
	file, err := os.Create(output)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	var files []string
	err = filepath.Walk(layout, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(layout, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(relative))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(layout, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		header := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if extraHeader != nil {
		if err := writer.WriteHeader(extraHeader); err != nil {
			t.Fatal(err)
		}
		if len(extraData) > 0 {
			if _, err := writer.Write(extraData); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestParseVersionAndDigestValues(t *testing.T) {
	for _, value := range []string{"latest", "v0.1.0", "01.1.0", "0.1.0\n", "-1.0.0", "../x",
		"0.1.0;echo pwned", "0.1.0-rc.1", "0.1.0+build", " 0.1.0"} {
		if _, err := ParseVersion(value); err == nil {
			t.Errorf("ParseVersion(%q) accepted", value)
		}
	}
	for _, value := range []string{"sha512:" + strings.Repeat("0", 64), "sha256:" + strings.Repeat("A", 64), "sha256:../x"} {
		if _, err := ParseSha256(value); err == nil {
			t.Errorf("ParseSha256(%q) accepted", value)
		}
	}
}

func TestContentInventoryAndArchiveRoundtrip(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	fixture := makeContentLayout(t, layout, ArchArm64, false, true)
	archive := filepath.Join(root, "image.tar")
	tarLayoutTest(t, layout, archive, nil, nil)
	actual, err := VerifyArchive(archive, fixture.graph)
	if err != nil {
		t.Fatalf("VerifyArchive: %v", err)
	}
	if err := ComparePlatforms(context.Background(), fixture.graph, actual); err != nil {
		t.Fatalf("ComparePlatforms: %v", err)
	}
	manifestData, _ := json.Marshal(fixture.manifest)
	if fixture.graph.Manifest.Digest.String() != testDigest(manifestData) {
		t.Fatal("manifest digest differs")
	}
	archiveData, _ := os.ReadFile(archive)
	if testDigest(archiveData) == fixture.graph.Manifest.Digest.String() {
		t.Fatal("archive checksum equals manifest digest")
	}
	indexData, _ := os.ReadFile(filepath.Join(layout, "index.json"))
	if testDigest(indexData) == fixture.graph.Manifest.Digest.String() {
		t.Fatal("index checksum equals manifest digest")
	}
}

func TestContentRepeatedEmptyLayersAreOrdered(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "repeated")
	fixture := makeContentLayout(t, layout, ArchArm64, true, true)
	if len(fixture.graph.Layers) != 4 {
		t.Fatalf("layers=%d", len(fixture.graph.Layers))
	}
	if !reflect.DeepEqual(fixture.graph.Layers[1], fixture.graph.Layers[2]) ||
		fixture.graph.DiffIDs[1] != fixture.graph.DiffIDs[3] {
		t.Fatal("repeated layers/diff ids not ordered")
	}
	archive := filepath.Join(root, "repeated.tar")
	tarLayoutTest(t, layout, archive, nil, nil)
	if _, err := VerifyArchive(archive, fixture.graph); err != nil {
		t.Fatal(err)
	}
	value := fixture.graph.JSON().(map[string]any)
	diffIDs := value["diff_ids"].([]any)
	diffIDs[2] = fixture.graph.DiffIDs[0].String()
	mutated, err := ParseImageGraph(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := ComparePlatforms(context.Background(), fixture.graph, mutated); err == nil {
		t.Fatal("mutated diff ids accepted")
	}
}

func TestContentRegistryRootMayMissPlatformArchiveRequiresIt(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "registry")
	fixture := makeContentLayout(t, layout, ArchArm64, false, false)
	if _, err := InventoryLayout(layout, ArchArm64, false); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "missing-platform.tar")
	tarLayoutTest(t, layout, archive, nil, nil)
	if _, err := VerifyArchive(archive, fixture.graph); err == nil {
		t.Fatal("archive without platform accepted")
	}
	if err := NormalizeRoot(layout, fixture.graph); err != nil {
		t.Fatal(err)
	}
	tarLayoutTest(t, layout, archive, nil, nil)
	if _, err := VerifyArchive(archive, fixture.graph); err != nil {
		t.Fatal(err)
	}
}

func TestContentNestedWrongTypes(t *testing.T) {
	for _, value := range []any{[]any{}, nil} {
		root := t.TempDir()
		layout := filepath.Join(root, "layout")
		fixture := makeContentLayout(t, layout, ArchArm64, false, true)
		config := map[string]any{}
		for k, v := range fixture.config {
			config[k] = v
		}
		config["rootfs"] = value
		configData, _ := json.Marshal(config)
		manifest := map[string]any{}
		for k, v := range fixture.manifest {
			manifest[k] = v
		}
		manifest["config"] = testBlob(t, layout, configData, ConfigMediaType)
		rewriteManifestTest(t, layout, manifest)
		if _, err := InventoryLayout(layout, ArchArm64, false); err == nil {
			t.Fatalf("rootfs %#v accepted", value)
		}
	}
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	makeContentLayout(t, layout, ArchArm64, false, true)
	index, err := readJSON(filepath.Join(layout, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	index["manifests"].([]any)[0].(map[string]any)["annotations"] = []any{}
	writeJSONTest(t, filepath.Join(layout, "index.json"), index, false)
	if _, err := InventoryLayout(layout, ArchArm64, true); err == nil {
		t.Fatal("unexpected annotations accepted")
	}
}

func TestContentBlobFlipsAndManifestMutations(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	fixture := makeContentLayout(t, layout, ArchArm64, false, true)
	blobs, err := os.ReadDir(filepath.Join(layout, "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	for _, blob := range blobs {
		path := filepath.Join(layout, "blobs", "sha256", blob.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[0] ^= 1
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InventoryLayout(layout, ArchArm64, false); err == nil {
			t.Errorf("flipped blob %s accepted", blob.Name())
		}
		data[0] ^= 1
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = fixture
	for _, mutation := range []string{"size", "media", "order", "diff_id"} {
		t.Run(mutation, func(t *testing.T) {
			caseRoot := t.TempDir()
			caseLayout := filepath.Join(caseRoot, "layout")
			caseFixture := makeContentLayout(t, caseLayout, ArchArm64, false, true)
			manifest := map[string]any{}
			raw, _ := json.Marshal(caseFixture.manifest)
			_ = json.Unmarshal(raw, &manifest)
			layers := manifest["layers"].([]any)
			switch mutation {
			case "size":
				layer := layers[0].(map[string]any)
				layer["size"] = int(layer["size"].(float64)) + 1
			case "media":
				layers[0].(map[string]any)["mediaType"] = "application/zstd"
			case "order":
				for i, j := 0, len(layers)-1; i < j; i, j = i+1, j-1 {
					layers[i], layers[j] = layers[j], layers[i]
				}
			case "diff_id":
				config := map[string]any{}
				configRaw, _ := json.Marshal(caseFixture.config)
				_ = json.Unmarshal(configRaw, &config)
				config["rootfs"].(map[string]any)["diff_ids"].([]any)[0] = testDigest([]byte("wrong"))
				configData, _ := json.Marshal(config)
				manifest["config"] = testBlob(t, caseLayout, configData, ConfigMediaType)
			}
			rewriteManifestTest(t, caseLayout, manifest)
			if _, err := InventoryLayout(caseLayout, ArchArm64, false); err == nil {
				t.Fatalf("mutation %s accepted", mutation)
			}
		})
	}
}

func TestContentRecompressedSameRootfsFailsIdentity(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	fixture := makeContentLayout(t, layout, ArchArm64, false, true)
	manifest := map[string]any{}
	raw, _ := json.Marshal(fixture.manifest)
	_ = json.Unmarshal(raw, &manifest)
	layers := manifest["layers"].([]any)
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	writer.ModTime = time.Unix(1, 0)
	_, _ = writer.Write([]byte("first rootfs stream"))
	_ = writer.Close()
	layers[0] = testBlob(t, layout, buffer.Bytes(), "application/vnd.oci.image.layer.v1.tar+gzip")
	rewriteManifestTest(t, layout, manifest)
	actual, err := InventoryLayout(layout, ArchArm64, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fixture.graph.DiffIDs, actual.DiffIDs) {
		t.Fatal("diff ids differ")
	}
	if err := ComparePlatforms(context.Background(), fixture.graph, actual); err == nil {
		t.Fatal("recompressed layer accepted by identity comparison")
	}
}

func TestContentArchitectureAndLayoutMembers(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	makeContentLayout(t, layout, ArchArm64, false, true)
	if _, err := InventoryLayout(layout, ArchAmd64, false); err == nil {
		t.Fatal("architecture mismatch accepted")
	}
	graph, err := InventoryLayout(layout, ArchArm64, false)
	if err != nil {
		t.Fatal(err)
	}
	layerPath := graph.Layers[0].Blob(layout)
	saved, _ := os.ReadFile(layerPath)
	_ = os.Remove(layerPath)
	if _, err := InventoryLayout(layout, ArchArm64, false); err == nil {
		t.Fatal("missing blob accepted")
	}
	_ = os.WriteFile(layerPath, saved, 0o644)
	extra := filepath.Join(layout, "blobs", "sha256", strings.Repeat("f", 64))
	_ = os.WriteFile(extra, []byte("unreferenced"), 0o644)
	if _, err := InventoryLayout(layout, ArchArm64, false); err == nil {
		t.Fatal("unreferenced blob accepted")
	}
	_ = os.Remove(extra)
	if err := os.Mkdir(filepath.Join(layout, "ingest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InventoryLayout(layout, ArchArm64, false); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(layout, "ingest", "pending"), []byte("incomplete"), 0o644)
	if _, err := InventoryLayout(layout, ArchArm64, false); err == nil {
		t.Fatal("incomplete ingest accepted")
	}
}

func TestContentUnsafeArchiveMembersAndTruncation(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	fixture := makeContentLayout(t, layout, ArchArm64, false, true)
	archive := filepath.Join(root, "image.tar")
	tarLayoutTest(t, layout, archive, nil, nil)
	cases := []*tar.Header{
		{Name: "../escape", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
		{Name: "/absolute", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
		{Name: "blobs/sha256/link", Mode: 0o777, Size: 0, Typeflag: tar.TypeSymlink, Linkname: "/escape"},
		{Name: "index.json", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
		{Name: "manifest.json", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
		{Name: "._oci-layout", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg},
	}
	for _, header := range cases {
		data := []byte{}
		if header.Size > 0 {
			data = []byte("x")
		}
		tarLayoutTest(t, layout, archive, header, data)
		if _, err := VerifyArchive(archive, fixture.graph); err == nil {
			t.Errorf("unsafe member %q accepted", header.Name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "escape")); err == nil {
		t.Fatal("archive escaped target")
	}
	validArchive := filepath.Join(root, "valid.tar")
	tarLayoutTest(t, layout, validArchive, nil, nil)
	data, _ := os.ReadFile(validArchive)
	truncated := filepath.Join(root, "truncated.tar")
	_ = os.WriteFile(truncated, data[:100], 0o644)
	if _, err := VerifyArchive(truncated, fixture.graph); err == nil {
		t.Fatal("truncated archive accepted")
	}
}

func TestContentDuplicateJSONKeysAndCLIOutputPreservation(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	makeContentLayout(t, layout, ArchArm64, false, true)
	if err := os.WriteFile(filepath.Join(layout, "index.json"),
		[]byte(`{"schemaVersion":2,"schemaVersion":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InventoryLayout(layout, ArchArm64, false); err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
		t.Fatalf("duplicate key error = %v", err)
	}
}

func makeInventoryValue(t *testing.T, graph ImageGraph, run, attempt string, archiveSize int64, parts []int64) map[string]any {
	t.Helper()
	basename := "agent-vm-standard-v0.1.0-linux-" + string(graph.Arch)
	partValues := make([]any, 0, len(parts))
	for index, size := range parts {
		partValues = append(partValues, map[string]any{
			"name":   basename + ".oci.tar.part-" + pad3(index),
			"sha256": "sha256:" + strings.Repeat(string(rune('a'+index%6)), 64),
			"size":   size,
		})
	}
	selections := map[string]any{}
	for _, name := range SelectionNames {
		selections[name] = "1"
	}
	invocation := SourceURL + "/actions/runs/" + run + "/attempts/" + attempt
	return map[string]any{
		"schema_version": 1, "product": "standard", "version": "0.1.0",
		"source_sha": strings.Repeat("a", 40), "source_url": SourceURL,
		"build_run_id": run, "build_run_attempt": attempt, "invocation_url": invocation,
		"graph": graph.JSON(),
		"archive": map[string]any{"name": basename + ".oci.tar",
			"sha256": "sha256:" + strings.Repeat("b", 64), "size": archiveSize},
		"parts": partValues,
		"sbom": map[string]any{"name": basename + ".spdx.json",
			"sha256": "sha256:" + strings.Repeat("c", 64), "size": 10},
		"selections": selections, "docker_reported_id": "sha256:" + strings.Repeat("d", 64),
		"docker_driver": "[]", "docker_version": "1",
	}
}

func pad3(number int) string {
	digits := "000" + string(rune('0'+number))
	return digits[len(digits)-3:]
}

func TestContentArchivePartBoundaries(t *testing.T) {
	root := t.TempDir()
	layout := filepath.Join(root, "layout")
	fixture := makeContentLayout(t, layout, ArchArm64, false, true)
	const limit = int64(2_000_000_000)
	if _, err := ParsePlatformInventory(makeInventoryValue(t, fixture.graph, "1", "1", limit-1, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePlatformInventory(makeInventoryValue(t, fixture.graph, "1", "1", limit, nil)); err == nil {
		t.Fatal("large unsplit archive accepted")
	}
	if _, err := ParsePlatformInventory(makeInventoryValue(t, fixture.graph, "1", "1", limit,
		[]int64{1_000_000_000, 1_000_000_000})); err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePlatformInventory(makeInventoryValue(t, fixture.graph, "1", "1", limit+1,
		[]int64{1_000_000_000, 1_000_000_000, 1})); err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		size  int64
		parts []int64
	}{
		{limit + 1, []int64{1_000_000_000, 1_000_000_000, 2}},
		{limit, []int64{1_000_000_000, 500_000_000, 500_000_000}},
		{limit, []int64{1_000_000_001, 999_999_999}},
		{limit + 1, []int64{1_000_000_000, 1, 1_000_000_000}},
		{limit - 1, []int64{limit - 1}},
	}
	for _, item := range bad {
		if _, err := ParsePlatformInventory(makeInventoryValue(t, fixture.graph, "1", "1", item.size, item.parts)); err == nil {
			t.Errorf("bad parts %v size %d accepted", item.parts, item.size)
		}
	}
}

func TestContentReleaseMetadataRejectsForeignRunAndArch(t *testing.T) {
	root := t.TempDir()
	armLayout := filepath.Join(root, "arm")
	amdLayout := filepath.Join(root, "amd")
	armGraph := makeContentLayout(t, armLayout, ArchArm64, false, true).graph
	amdGraph := makeContentLayout(t, amdLayout, ArchAmd64, false, true).graph
	arm := makeInventoryValue(t, armGraph, "1", "1", 1024, nil)
	amd := makeInventoryValue(t, amdGraph, "1", "1", 1024, nil)
	releaseMetadata := func(platforms ...map[string]any) map[string]any {
		values := make([]any, 0, len(platforms))
		for _, platform := range platforms {
			values = append(values, platform)
		}
		first := platforms[0]
		return map[string]any{
			"schema_version": 1, "product": "standard", "version": "0.1.0",
			"source_sha": first["source_sha"], "source_url": SourceURL,
			"release_tag": "v0.1.0", "build_run_id": first["build_run_id"],
			"build_run_attempt": first["build_run_attempt"],
			"invocation_url":    first["invocation_url"], "index_digest": "sha256:" + strings.Repeat("e", 64),
			"platforms": values,
		}
	}
	if _, err := ParseReleaseMetadata(releaseMetadata(arm, amd)); err != nil {
		t.Fatal(err)
	}
	foreign := makeInventoryValue(t, amdGraph, "1", "2", 1024, nil)
	if _, err := ParseReleaseMetadata(releaseMetadata(arm, foreign)); err == nil {
		t.Fatal("foreign attempt accepted")
	}
	if _, err := ParseReleaseMetadata(releaseMetadata(amd, makeInventoryValue(t, amdGraph, "1", "1", 1024, nil))); err == nil {
		t.Fatal("missing arch accepted")
	}
	wrong := releaseMetadata(arm, amd)
	wrong["product"] = "base"
	if _, err := ParseReleaseMetadata(wrong); err == nil {
		t.Fatal("wrong product accepted")
	}
}
