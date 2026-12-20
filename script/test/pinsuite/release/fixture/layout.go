package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

const (
	SourceURL = "https://github.com/gregwebs/agent-vm-images"
	Manifest  = "application/vnd.oci.image.manifest.v1+json"
	Index     = "application/vnd.oci.image.index.v1+json"
	Config    = "application/vnd.oci.image.config.v1+json"
	SLSA      = "https://slsa.dev/provenance/v1"
	SPDXBase  = "https://spdx.dev/Document"
)

type Descriptor struct {
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
}

type Graph struct {
	OS                string       `json:"os"`
	Architecture      string       `json:"architecture"`
	Manifest          Descriptor   `json:"manifest"`
	Config            Descriptor   `json:"config"`
	Layers            []Descriptor `json:"layers"`
	DiffIDs           []string     `json:"diff_ids"`
	UncompressedBytes int64        `json:"uncompressed_bytes"`
}

type Part struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type PlatformInventory struct {
	SchemaVersion    int               `json:"schema_version"`
	Product          string            `json:"product"`
	Version          string            `json:"version"`
	SourceSHA        string            `json:"source_sha"`
	SourceURL        string            `json:"source_url"`
	BuildRunID       string            `json:"build_run_id"`
	BuildRunAttempt  string            `json:"build_run_attempt"`
	InvocationURL    string            `json:"invocation_url"`
	Graph            Graph             `json:"graph"`
	Archive          Part              `json:"archive"`
	Parts            []Part            `json:"parts"`
	SBOM             Part              `json:"sbom"`
	Selections       map[string]string `json:"selections"`
	DockerReportedID string            `json:"docker_reported_id"`
	DockerDriver     string            `json:"docker_driver"`
	DockerVersion    string            `json:"docker_version"`
}

type ReleaseMetadata struct {
	SchemaVersion   int                 `json:"schema_version"`
	Product         string              `json:"product"`
	Version         string              `json:"version"`
	SourceSHA       string              `json:"source_sha"`
	SourceURL       string              `json:"source_url"`
	ReleaseTag      string              `json:"release_tag"`
	BuildRunID      string              `json:"build_run_id"`
	BuildRunAttempt string              `json:"build_run_attempt"`
	InvocationURL   string              `json:"invocation_url"`
	IndexDigest     string              `json:"index_digest"`
	Platforms       []PlatformInventory `json:"platforms"`
}

type indexPlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
}

type IndexManifest struct {
	MediaType string         `json:"mediaType"`
	Size      int64          `json:"size"`
	Digest    string         `json:"digest"`
	Platform  *indexPlatform `json:"platform,omitempty"`
}

type ReleaseIndex struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Manifests     []IndexManifest `json:"manifests"`
}

type Subject struct {
	Digest string
	Path   string
}

func DigestSubject(digest string) Subject { return Subject{Digest: digest} }
func FileSubject(path string) Subject     { return Subject{Path: path} }

type SPDXPackage struct {
	Name string `json:"name"`
}

type SPDXDocument struct {
	SPDXVersion string        `json:"spdxVersion"`
	Packages    []SPDXPackage `json:"packages"`
}

type BundlePredicate struct {
	SPDXVersion string        `json:"spdxVersion,omitempty"`
	Packages    []SPDXPackage `json:"packages,omitempty"`
	RunDetails  *struct {
		Metadata struct {
			InvocationID string `json:"invocationId"`
		} `json:"metadata"`
	} `json:"runDetails,omitempty"`
}

type VerificationSubject struct {
	Digest map[string]string `json:"digest"`
}

type VerificationStatement struct {
	Subject       []VerificationSubject `json:"subject"`
	PredicateType string                `json:"predicateType"`
	Predicate     BundlePredicate       `json:"predicate"`
}

type VerificationCertificate struct {
	RunInvocationURI string `json:"runInvocationURI"`
}

type VerificationSignature struct {
	Certificate VerificationCertificate `json:"certificate"`
}

type VerificationResult struct {
	VerifiedTimestamps []json.RawMessage     `json:"verifiedTimestamps"`
	Statement          VerificationStatement `json:"statement"`
	Signature          VerificationSignature `json:"signature"`
}

type BundleEntry struct {
	VerificationResult VerificationResult `json:"verificationResult"`
}

type BundleFile struct {
	FakeVerified []BundleEntry `json:"fake_verified"`
}

type ociDescriptor struct {
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
	Digest    string `json:"digest"`
}

type ociConfigDocument struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	RootFS       struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
	Config struct {
		User string   `json:"User"`
		Env  []string `json:"Env"`
	} `json:"config"`
}

type ociManifestDocument struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	Config        ociDescriptor   `json:"config"`
	Layers        []ociDescriptor `json:"layers"`
}

type ociRootDescriptor struct {
	MediaType   string            `json:"mediaType"`
	Size        int64             `json:"size"`
	Digest      string            `json:"digest"`
	Platform    *indexPlatform    `json:"platform,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type ociIndexDocument struct {
	SchemaVersion int                 `json:"schemaVersion"`
	MediaType     string              `json:"mediaType"`
	Manifests     []ociRootDescriptor `json:"manifests"`
}

type layoutConfigView struct {
	Architecture string `json:"architecture"`
	RootFS       struct {
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

type layoutManifestView struct {
	Config ociDescriptor   `json:"config"`
	Layers []ociDescriptor `json:"layers"`
}

func WriteJSONAtomic(r harness.Reporter, path string, value any) {
	r.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		r.Fatalf("cannot encode %s: %v", path, err)
	}
	body = append(body, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.Fatalf("cannot create the directory of %s: %v", path, err)
	}
	temporary := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(temporary, body, 0o644); err != nil {
		r.Fatalf("cannot write %s: %v", temporary, err)
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		r.Fatalf("cannot install %s: %v", path, err)
	}
}

func ReadJSON(r harness.Reporter, path string, target any) {
	r.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("cannot read %s: %v", path, err)
	}
	if err := json.Unmarshal(body, target); err != nil {
		r.Fatalf("cannot parse %s: %v", path, err)
	}
}

func HashFile(r harness.Reporter, path string) (string, int64) {
	r.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("cannot read %s: %v", path, err)
	}
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:]), int64(len(body))
}

func SPDXPredicateType(spdx SPDXDocument) (string, error) {
	parts := strings.Split(spdx.SPDXVersion, "-")
	if len(parts) != 2 || parts[0] != "SPDX" || parts[1] == "" {
		return "", errors.New("SPDX document must declare spdxVersion as SPDX-<version>")
	}
	return SPDXBase + "/v" + parts[1], nil
}

func MakeLayout(r harness.Reporter, fixtureBinary, layoutDir, arch string) Graph {
	r.Helper()
	if err := os.MkdirAll(filepath.Join(layoutDir, "blobs", "sha256"), 0o755); err != nil {
		r.Fatalf("cannot create layout %s: %v", layoutDir, err)
	}
	blob := func(data []byte, media string) ociDescriptor {
		sum := sha256.Sum256(data)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(layoutDir, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")), data, 0o644); err != nil {
			r.Fatalf("cannot write layout blob: %v", err)
		}
		return ociDescriptor{MediaType: media, Size: int64(len(data)), Digest: digest}
	}
	raw := []byte("rootfs-one")
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(raw); err != nil {
		r.Fatalf("cannot gzip layer: %v", err)
	}
	if err := writer.Close(); err != nil {
		r.Fatalf("cannot close gzip layer: %v", err)
	}
	layers := []ociDescriptor{blob(compressed.Bytes(), "application/vnd.oci.image.layer.v1.tar+gzip")}
	var configDocument ociConfigDocument
	configDocument.OS = "linux"
	configDocument.Architecture = arch
	configDocument.RootFS.Type = "layers"
	sum := sha256.Sum256(raw)
	configDocument.RootFS.DiffIDs = []string{"sha256:" + hex.EncodeToString(sum[:])}
	configDocument.Config.User = "12345:23456"
	configDocument.Config.Env = []string{"HOME=/tmp"}
	configRaw, err := json.Marshal(configDocument)
	if err != nil {
		r.Fatalf("cannot encode config: %v", err)
	}
	configDescriptor := blob(configRaw, Config)
	manifestDocument := ociManifestDocument{SchemaVersion: 2, MediaType: Manifest, Config: configDescriptor, Layers: layers}
	manifestRaw, err := json.Marshal(manifestDocument)
	if err != nil {
		r.Fatalf("cannot encode manifest: %v", err)
	}
	root := blob(manifestRaw, Manifest)
	rootDescriptor := ociRootDescriptor{
		MediaType:   root.MediaType,
		Size:        root.Size,
		Digest:      root.Digest,
		Platform:    &indexPlatform{OS: "linux", Architecture: arch},
		Annotations: map[string]string{"org.opencontainers.image.ref.name": "standard"},
	}
	indexBody, err := json.Marshal(ociIndexDocument{SchemaVersion: 2, MediaType: Index, Manifests: []ociRootDescriptor{rootDescriptor}})
	if err != nil {
		r.Fatalf("cannot encode index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(layoutDir, "index.json"), indexBody, 0o644); err != nil {
		r.Fatalf("cannot write index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(layoutDir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		r.Fatalf("cannot write oci-layout: %v", err)
	}
	graphPath := filepath.Join(filepath.Dir(layoutDir), filepath.Base(layoutDir)+"-graph.json")
	result := harness.Run(r, harness.Spec{
		Argv: []string{fixtureBinary, "content", "inventory", "--layout", layoutDir, "--arch", arch, "--output", graphPath},
		Dir:  harness.Repository(r),
	})
	if result.Status != 0 {
		r.Fatalf("content inventory failed\n%s", result.Report())
	}
	var graph Graph
	ReadJSON(r, graphPath, &graph)
	if err := os.Remove(graphPath); err != nil {
		r.Fatalf("cannot remove %s: %v", graphPath, err)
	}
	verifyLayoutGraph(r, layoutDir, graph)
	return graph
}

func verifyLayoutGraph(r harness.Reporter, layoutDir string, graph Graph) {
	r.Helper()
	indexBody, err := os.ReadFile(filepath.Join(layoutDir, "index.json"))
	if err != nil {
		r.Fatalf("cannot read layout index: %v", err)
	}
	var index ociIndexDocument
	if err := json.Unmarshal(indexBody, &index); err != nil {
		r.Fatalf("cannot parse layout index: %v", err)
	}
	if len(index.Manifests) != 1 {
		r.Fatalf("fixture layout index has %d manifests", len(index.Manifests))
	}
	root := index.Manifests[0]
	readBlob := func(descriptor ociDescriptor) []byte {
		body, err := os.ReadFile(filepath.Join(layoutDir, "blobs", "sha256", strings.TrimPrefix(descriptor.Digest, "sha256:")))
		if err != nil {
			r.Fatalf("cannot read fixture blob %s: %v", descriptor.Digest, err)
		}
		sum := sha256.Sum256(body)
		if descriptor.Digest != "sha256:"+hex.EncodeToString(sum[:]) || descriptor.Size != int64(len(body)) {
			r.Fatalf("fixture blob %s does not match its descriptor", descriptor.Digest)
		}
		return body
	}
	rootBody := readBlob(ociDescriptor{MediaType: root.MediaType, Size: root.Size, Digest: root.Digest})
	var manifest layoutManifestView
	if err := json.Unmarshal(rootBody, &manifest); err != nil {
		r.Fatalf("cannot parse fixture manifest: %v", err)
	}
	configBody := readBlob(manifest.Config)
	var config layoutConfigView
	if err := json.Unmarshal(configBody, &config); err != nil {
		r.Fatalf("cannot parse fixture config: %v", err)
	}
	if graph.OS != "linux" || graph.Architecture != config.Architecture ||
		graph.Manifest.Digest != root.Digest || graph.Manifest.Size != root.Size || graph.Manifest.MediaType != root.MediaType ||
		graph.Config.Digest != manifest.Config.Digest || graph.Config.Size != manifest.Config.Size || graph.Config.MediaType != manifest.Config.MediaType {
		r.Fatalf("fixture layout graph disagrees with the written blobs")
	}
	if len(graph.Layers) != len(manifest.Layers) || len(graph.DiffIDs) != len(config.RootFS.DiffIDs) {
		r.Fatalf("fixture layout graph layer count disagrees with the written blobs")
	}
	var uncompressed int64
	for i, layer := range manifest.Layers {
		body := readBlob(layer)
		if graph.Layers[i].Digest != layer.Digest || graph.Layers[i].Size != layer.Size || graph.Layers[i].MediaType != layer.MediaType {
			r.Fatalf("fixture layout graph layer %d disagrees with the written blob", i)
		}
		raw := body
		if strings.HasSuffix(layer.MediaType, "+gzip") {
			reader, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				r.Fatalf("cannot decompress fixture layer: %v", err)
			}
			raw, err = readAll(reader)
			_ = reader.Close()
			if err != nil {
				r.Fatalf("cannot decompress fixture layer: %v", err)
			}
		}
		sum := sha256.Sum256(raw)
		if graph.DiffIDs[i] != "sha256:"+hex.EncodeToString(sum[:]) || config.RootFS.DiffIDs[i] != graph.DiffIDs[i] {
			r.Fatalf("fixture layout graph diff_id %d disagrees with the written blob", i)
		}
		uncompressed += int64(len(raw))
	}
	if graph.UncompressedBytes != uncompressed {
		r.Fatalf("fixture layout graph uncompressed_bytes %d disagrees with %d", graph.UncompressedBytes, uncompressed)
	}
}

func readAll(reader interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var buffer bytes.Buffer
	_, err := buffer.ReadFrom(reader)
	return buffer.Bytes(), err
}

func MakeInventory(graph Graph, arch, run, attempt string) PlatformInventory {
	version := "0.1.0"
	basename := "agent-vm-standard-v" + version + "-linux-" + arch
	selections := map[string]string{
		"agy": "1.0.0", "claude": "1.0.0", "codex": "1.0.0", "copilot": "1.0.0", "dsh": "1.0.0",
		"opencode": "1.0.0", "opencode-claude": "1.0.0", "pi": "1.0.0", "pi-claude-bridge": "1.0.0", "pnpm": "1.0.0",
	}
	return PlatformInventory{
		SchemaVersion:    1,
		Product:          "standard",
		Version:          version,
		SourceSHA:        strings.Repeat("a", 40),
		SourceURL:        SourceURL,
		BuildRunID:       run,
		BuildRunAttempt:  attempt,
		InvocationURL:    SourceURL + "/actions/runs/" + run + "/attempts/" + attempt,
		Graph:            graph,
		Archive:          Part{Name: basename + ".oci.tar", SHA256: "sha256:" + strings.Repeat("b", 64), Size: 1024},
		Parts:            []Part{},
		SBOM:             Part{Name: basename + ".spdx.json", SHA256: "sha256:" + strings.Repeat("c", 64), Size: 1024},
		Selections:       selections,
		DockerReportedID: "sha256:" + strings.Repeat("d", 64),
		DockerDriver:     "[]",
		DockerVersion:    "29.5.2",
	}
}

func Selections(r harness.Reporter, fixtureBinary string) map[string]string {
	r.Helper()
	result := harness.Run(r, harness.Spec{Argv: []string{fixtureBinary, "selections"}, Dir: harness.Repository(r)})
	if result.Status != 0 {
		r.Fatalf("selections failed\n%s", result.Report())
	}
	selections := map[string]string{}
	if err := json.Unmarshal([]byte(result.Stdout), &selections); err != nil {
		r.Fatalf("cannot parse selections: %v", err)
	}
	return selections
}

func Asset(r harness.Reporter, path string) Part {
	r.Helper()
	digest, size := HashFile(r, path)
	return Part{Name: filepath.Base(path), SHA256: digest, Size: size}
}

func Checksums(r harness.Reporter, outDir string, names []string, filename string) {
	r.Helper()
	var builder strings.Builder
	for _, name := range names {
		digest, _ := HashFile(r, filepath.Join(outDir, name))
		builder.WriteString(strings.TrimPrefix(digest, "sha256:") + "  " + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(outDir, filename), []byte(builder.String()), 0o644); err != nil {
		r.Fatalf("cannot write checksums: %v", err)
	}
}

func TarOCILayout(r harness.Reporter, layout, output string) {
	r.Helper()
	file, err := os.Create(output)
	if err != nil {
		r.Fatalf("cannot create %s: %v", output, err)
	}
	writer := tar.NewWriter(file)
	addDirectory := func(name string) {
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
			r.Fatalf("cannot write tar directory %s: %v", name, err)
		}
	}
	addFile := func(name, source string) {
		body, err := os.ReadFile(source)
		if err != nil {
			r.Fatalf("cannot read %s: %v", source, err)
		}
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			r.Fatalf("cannot write tar member %s: %v", name, err)
		}
		if _, err := writer.Write(body); err != nil {
			r.Fatalf("cannot write tar member %s: %v", name, err)
		}
	}
	addFile("oci-layout", filepath.Join(layout, "oci-layout"))
	addFile("index.json", filepath.Join(layout, "index.json"))
	addDirectory("blobs/")
	addDirectory("blobs/sha256/")
	entries, err := os.ReadDir(filepath.Join(layout, "blobs", "sha256"))
	if err != nil {
		r.Fatalf("cannot read layout blobs: %v", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		addFile("blobs/sha256/"+entry.Name(), filepath.Join(layout, "blobs", "sha256", entry.Name()))
	}
	if err := writer.Close(); err != nil {
		r.Fatalf("cannot close %s: %v", output, err)
	}
	if err := file.Close(); err != nil {
		r.Fatalf("cannot close %s: %v", output, err)
	}
}

func Bundle(r harness.Reporter, assetsDir, name string, subjects []Subject, spdx *SPDXDocument) {
	r.Helper()
	invocation := SourceURL + "/actions/runs/264/attempts/1"
	bundle := BundleFile{FakeVerified: make([]BundleEntry, 0, len(subjects))}
	for _, subject := range subjects {
		digest := subject.Digest
		if subject.Path != "" {
			digest, _ = HashFile(r, subject.Path)
		}
		if !strings.HasPrefix(digest, "sha256:") {
			r.Fatalf("bundle subject digest must be sha256: %s", digest)
		}
		var predicate BundlePredicate
		predicateType := SLSA
		if spdx != nil {
			value, err := SPDXPredicateType(*spdx)
			if err != nil {
				r.Fatalf("invalid SPDX document: %v", err)
			}
			predicateType = value
			predicate.SPDXVersion = spdx.SPDXVersion
			predicate.Packages = spdx.Packages
		} else {
			predicate.RunDetails = &struct {
				Metadata struct {
					InvocationID string `json:"invocationId"`
				} `json:"metadata"`
			}{}
			predicate.RunDetails.Metadata.InvocationID = invocation
		}
		bundle.FakeVerified = append(bundle.FakeVerified, BundleEntry{VerificationResult: VerificationResult{
			VerifiedTimestamps: []json.RawMessage{},
			Statement: VerificationStatement{
				Subject:       []VerificationSubject{{Digest: map[string]string{"sha256": strings.TrimPrefix(digest, "sha256:")}}},
				PredicateType: predicateType,
				Predicate:     predicate,
			},
			Signature: VerificationSignature{Certificate: VerificationCertificate{RunInvocationURI: invocation}},
		}})
	}
	WriteJSONAtomic(r, filepath.Join(assetsDir, name), bundle)
}

func WriteReleaseIndex(r harness.Reporter, path string, inventories []PlatformInventory) {
	r.Helper()
	index := ReleaseIndex{SchemaVersion: 2, MediaType: Index, Manifests: make([]IndexManifest, 0, len(inventories))}
	for _, inventory := range inventories {
		platform := &indexPlatform{OS: "linux", Architecture: inventory.Graph.Architecture}
		index.Manifests = append(index.Manifests, IndexManifest{
			MediaType: inventory.Graph.Manifest.MediaType,
			Size:      inventory.Graph.Manifest.Size,
			Digest:    inventory.Graph.Manifest.Digest,
			Platform:  platform,
		})
	}
	WriteJSONAtomic(r, path, index)
}

func ReleaseMetadataJSON(r harness.Reporter, release ReleaseMetadata) []byte {
	r.Helper()
	body, err := json.MarshalIndent(release, "", "  ")
	if err != nil {
		r.Fatalf("cannot encode release metadata: %v", err)
	}
	return append(body, '\n')
}

func copyFixtureFile(r harness.Reporter, source, destination string) {
	r.Helper()
	body, err := os.ReadFile(source)
	if err != nil {
		r.Fatalf("cannot read %s: %v", source, err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		r.Fatalf("cannot create the directory of %s: %v", destination, err)
	}
	if err := os.WriteFile(destination, body, 0o644); err != nil {
		r.Fatalf("cannot write %s: %v", destination, err)
	}
}

type ReleaseLayout struct {
	Assets      string
	Folders     []string
	Layouts     map[string]string
	Inventories map[string]PlatformInventory
	IndexPath   string
	IndexDigest string
	Metadata    ReleaseMetadata
}

func MakeReleaseLayout(r harness.Reporter, fixtureBinary, root, sha string) ReleaseLayout {
	r.Helper()
	assets := filepath.Join(root, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", assets, err)
	}
	layouts := map[string]string{}
	folders := make([]string, 0, 2)
	inventories := map[string]PlatformInventory{}
	ordered := []string{"amd64", "arm64"}
	productSelections := Selections(r, fixtureBinary)
	for _, arch := range ordered {
		folder := filepath.Join(root, arch)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			r.Fatalf("cannot create %s: %v", folder, err)
		}
		folders = append(folders, folder)
		layout := filepath.Join(folder, "layout")
		graph := MakeLayout(r, fixtureBinary, layout, arch)
		layouts[arch] = layout
		archive := filepath.Join(assets, "agent-vm-standard-v0.1.0-linux-"+arch+".oci.tar")
		TarOCILayout(r, layout, archive)
		sbom := filepath.Join(assets, "agent-vm-standard-v0.1.0-linux-"+arch+".spdx.json")
		if err := os.WriteFile(sbom, []byte(`{"spdxVersion":"SPDX-2.3","packages":[{"name":"standard"}]}`), 0o644); err != nil {
			r.Fatalf("cannot write sbom: %v", err)
		}
		inventory := MakeInventory(graph, arch, "264", "1")
		inventory.SourceSHA = sha
		inventory.Selections = productSelections
		inventory.Archive = Asset(r, archive)
		inventory.SBOM = Asset(r, sbom)
		inventories[arch] = inventory
		metadata := filepath.Join(assets, "platform-"+arch+".json")
		WriteJSONAtomic(r, metadata, inventory)
		Bundle(r, assets, "platform-"+arch+"-files.sigstore.json",
			[]Subject{FileSubject(metadata), FileSubject(archive), FileSubject(sbom)}, nil)
		Bundle(r, assets, "platform-"+arch+"-image.sigstore.json",
			[]Subject{DigestSubject(graph.Manifest.Digest)}, nil)
		var spdx SPDXDocument
		ReadJSON(r, sbom, &spdx)
		Bundle(r, assets, "platform-"+arch+"-sbom.sigstore.json",
			[]Subject{DigestSubject(graph.Manifest.Digest)}, &spdx)
		copyFixtureFile(r, metadata, filepath.Join(folder, "platform.json"))
		copyFixtureFile(r, archive, filepath.Join(folder, filepath.Base(archive)))
		copyFixtureFile(r, sbom, filepath.Join(folder, filepath.Base(sbom)))
		matches, err := filepath.Glob(filepath.Join(assets, "platform-"+arch+"-*.sigstore.json"))
		if err != nil {
			r.Fatalf("cannot list bundles: %v", err)
		}
		sort.Strings(matches)
		for _, match := range matches {
			copyFixtureFile(r, match, filepath.Join(folder, filepath.Base(match)))
		}
	}
	indexPath := filepath.Join(root, "index.json")
	WriteReleaseIndex(r, indexPath, []PlatformInventory{inventories["amd64"], inventories["arm64"]})
	indexDigest, _ := HashFile(r, indexPath)
	metadata := ReleaseMetadata{
		SchemaVersion:   1,
		Product:         "standard",
		Version:         "0.1.0",
		SourceSHA:       sha,
		SourceURL:       SourceURL,
		ReleaseTag:      "v0.1.0",
		BuildRunID:      "264",
		BuildRunAttempt: "1",
		InvocationURL:   SourceURL + "/actions/runs/264/attempts/1",
		IndexDigest:     indexDigest,
		Platforms:       []PlatformInventory{inventories["amd64"], inventories["arm64"]},
	}
	releasePath := filepath.Join(assets, "release.json")
	WriteJSONAtomic(r, releasePath, metadata)
	Checksums(r, assets, []string{
		"release.json",
		"agent-vm-standard-v0.1.0-linux-amd64.oci.tar",
		"agent-vm-standard-v0.1.0-linux-amd64.spdx.json",
		"agent-vm-standard-v0.1.0-linux-arm64.oci.tar",
		"agent-vm-standard-v0.1.0-linux-arm64.spdx.json",
	}, "SHA256SUMS")
	Bundle(r, assets, "release-metadata.sigstore.json",
		[]Subject{FileSubject(releasePath), FileSubject(filepath.Join(assets, "SHA256SUMS"))}, nil)
	Bundle(r, assets, "release-index.sigstore.json", []Subject{DigestSubject(indexDigest)}, nil)
	releaseSubject, _ := HashFile(r, releasePath)
	state := struct {
		ReleaseID      int      `json:"release_id"`
		Version        string   `json:"version"`
		SourceSHA      string   `json:"source_sha"`
		ReleaseSubject string   `json:"release_subject"`
		IndexDigest    string   `json:"index_digest"`
		Files          []string `json:"files"`
	}{264, "0.1.0", sha, releaseSubject, indexDigest, []string{"release.json", "SHA256SUMS"}}
	WriteJSONAtomic(r, filepath.Join(assets, "state.json"), state)
	return ReleaseLayout{
		Assets:      assets,
		Folders:     folders,
		Layouts:     layouts,
		Inventories: inventories,
		IndexPath:   indexPath,
		IndexDigest: indexDigest,
		Metadata:    metadata,
	}
}
