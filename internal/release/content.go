package release

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	ManifestMediaType = "application/vnd.oci.image.manifest.v1+json"
	IndexMediaType    = "application/vnd.oci.image.index.v1+json"
	ConfigMediaType   = "application/vnd.oci.image.config.v1+json"
	SourceURL         = "https://github.com/gregwebs/agent-vm-images"
)

var LayerMediaTypes = map[string]bool{
	"application/vnd.oci.image.layer.v1.tar":      true,
	"application/vnd.oci.image.layer.v1.tar+gzip": true,
}

var SelectionNames = []string{
	"agy", "claude", "codex", "copilot", "dsh", "opencode", "opencode-claude", "pi",
	"pi-claude-bridge", "pnpm",
}

var (
	CompressedCap   int64 = 4 * 1024 * 1024 * 1024
	UncompressedCap int64 = 8 * 1024 * 1024 * 1024
	TARCap          int64 = CompressedCap + 64*1024*1024
)

var (
	versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	sha256Pattern  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	sha40Pattern   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	assetPattern   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	blobPattern    = regexp.MustCompile(`^blobs/sha256/[0-9a-f]{64}$`)
)

type Arch string

const (
	ArchAmd64 Arch = "amd64"
	ArchArm64 Arch = "arm64"
)

type ImageVersion string

func ParseArch(value string) (Arch, error) {
	switch Arch(value) {
	case ArchAmd64, ArchArm64:
		return Arch(value), nil
	default:
		return "", errors.New("architecture must be amd64 or arm64")
	}
}

func ParseVersion(text string) (ImageVersion, error) {
	if !versionPattern.MatchString(text) {
		return "", errors.New("invalid stable image version")
	}
	return ImageVersion(text), nil
}

func (v ImageVersion) String() string { return string(v) }

type Sha256 string

func ParseSha256(text string) (Sha256, error) {
	if !sha256Pattern.MatchString(text) {
		return "", errors.New("invalid SHA-256 identity")
	}
	return Sha256(text), nil
}

func (s Sha256) String() string { return string(s) }
func (s Sha256) Hex() string    { return strings.TrimPrefix(string(s), "sha256:") }

func hashStream(reader io.Reader, limit int64) (Sha256, int64, error) {
	digest := sha256.New()
	var size int64
	buffer := make([]byte, 1024*1024)
	for {
		read, err := reader.Read(buffer)
		if read > 0 {
			size += int64(read)
			if size > limit {
				return "", 0, errors.New("content exceeds committed resource cap")
			}
			_, _ = digest.Write(buffer[:read])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", 0, err
		}
	}
	return Sha256("sha256:" + hex.EncodeToString(digest.Sum(nil))), size, nil
}

func hashFile(path string, limit int64) (Sha256, int64, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("required regular file missing: %s", path)
	}
	handle, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("required regular file missing: %s", path)
	}
	defer func() { _ = handle.Close() }()
	return hashStream(handle, limit)
}

func sha256Bytes(data []byte) Sha256 {
	sum := sha256.Sum256(data)
	return Sha256("sha256:" + hex.EncodeToString(sum[:]))
}

type Descriptor struct {
	Digest    Sha256
	Size      int64
	MediaType string
}

func ParseDescriptor(value any, oci bool) (Descriptor, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return Descriptor{}, errors.New("descriptor object required")
	}
	var mediaKey string
	if !oci {
		if _, err := objectKeys(object, "digest", "size", "media_type"); err != nil {
			return Descriptor{}, err
		}
		mediaKey = "media_type"
	} else {
		for _, key := range []string{"digest", "size", "mediaType"} {
			if _, present := object[key]; !present {
				return Descriptor{}, errors.New("incomplete OCI descriptor")
			}
		}
		mediaKey = "mediaType"
	}
	digestText, err := stringValue(object["digest"], "descriptor digest")
	if err != nil {
		return Descriptor{}, errors.New("invalid SHA-256 identity")
	}
	digest, err := ParseSha256(digestText)
	if err != nil {
		return Descriptor{}, err
	}
	size, err := positive(object["size"])
	if err != nil {
		return Descriptor{}, err
	}
	mediaType, ok := object[mediaKey].(string)
	if !ok {
		return Descriptor{}, errors.New("descriptor media type must be a string")
	}
	return Descriptor{Digest: digest, Size: size, MediaType: mediaType}, nil
}

func (d Descriptor) JSON() any {
	return map[string]any{
		"digest":     d.Digest.String(),
		"size":       d.Size,
		"media_type": d.MediaType,
	}
}

func (d Descriptor) Blob(layout string) string {
	return filepath.Join(layout, "blobs", "sha256", d.Digest.Hex())
}

func (d Descriptor) verify(layout string) error {
	digest, size, err := hashFile(d.Blob(layout), CompressedCap)
	if err != nil {
		return err
	}
	if digest != d.Digest || size != d.Size {
		return fmt.Errorf("blob digest/size mismatch: %s", d.Digest)
	}
	return nil
}

type ImageGraph struct {
	Arch              Arch
	Manifest          Descriptor
	Config            Descriptor
	Layers            []Descriptor
	DiffIDs           []Sha256
	UncompressedBytes int64
}

func (g ImageGraph) JSON() any {
	layers := make([]any, 0, len(g.Layers))
	for _, layer := range g.Layers {
		layers = append(layers, layer.JSON())
	}
	diffIDs := make([]any, 0, len(g.DiffIDs))
	for _, diffID := range g.DiffIDs {
		diffIDs = append(diffIDs, diffID.String())
	}
	return map[string]any{
		"os":                 "linux",
		"architecture":       string(g.Arch),
		"manifest":           g.Manifest.JSON(),
		"config":             g.Config.JSON(),
		"layers":             layers,
		"diff_ids":           diffIDs,
		"uncompressed_bytes": g.UncompressedBytes,
	}
}

func ParseImageGraph(value any) (ImageGraph, error) {
	object, err := objectKeys(value, "os", "architecture", "manifest", "config", "layers",
		"diff_ids", "uncompressed_bytes")
	if err != nil {
		return ImageGraph{}, err
	}
	if object["os"] != "linux" {
		return ImageGraph{}, errors.New("linux graph required")
	}
	archText, err := stringValue(object["architecture"], "architecture")
	if err != nil {
		return ImageGraph{}, errors.New("architecture must be amd64 or arm64")
	}
	arch, err := ParseArch(archText)
	if err != nil {
		return ImageGraph{}, err
	}
	manifest, err := ParseDescriptor(object["manifest"], false)
	if err != nil {
		return ImageGraph{}, err
	}
	config, err := ParseDescriptor(object["config"], false)
	if err != nil {
		return ImageGraph{}, err
	}
	rawLayers, err := sequence(object["layers"], "graph layers")
	if err != nil {
		return ImageGraph{}, err
	}
	layers := make([]Descriptor, 0, len(rawLayers))
	for _, raw := range rawLayers {
		layer, err := ParseDescriptor(raw, false)
		if err != nil {
			return ImageGraph{}, err
		}
		layers = append(layers, layer)
	}
	rawDiffIDs, err := sequence(object["diff_ids"], "graph diff IDs")
	if err != nil {
		return ImageGraph{}, err
	}
	diffIDs := make([]Sha256, 0, len(rawDiffIDs))
	for _, raw := range rawDiffIDs {
		text, err := stringValue(raw, "diff ID")
		if err != nil {
			return ImageGraph{}, errors.New("invalid SHA-256 identity")
		}
		diffID, err := ParseSha256(text)
		if err != nil {
			return ImageGraph{}, err
		}
		diffIDs = append(diffIDs, diffID)
	}
	uncompressed, err := positive(object["uncompressed_bytes"])
	if err != nil {
		return ImageGraph{}, err
	}
	graph := ImageGraph{Arch: arch, Manifest: manifest, Config: config, Layers: layers,
		DiffIDs: diffIDs, UncompressedBytes: uncompressed}
	if err := graph.Validate(); err != nil {
		return ImageGraph{}, err
	}
	return graph, nil
}

func (g ImageGraph) Validate() error {
	if g.Manifest.MediaType != ManifestMediaType || g.Config.MediaType != ConfigMediaType {
		return errors.New("unsupported manifest/config media type")
	}
	if len(g.Layers) == 0 || len(g.Layers) != len(g.DiffIDs) {
		return errors.New("ordered layer/diff_id length mismatch")
	}
	if g.UncompressedBytes > UncompressedCap {
		return errors.New("uncompressed graph exceeds cap")
	}
	descriptors := make([]Descriptor, 0, len(g.Layers)+2)
	descriptors = append(descriptors, g.Manifest, g.Config)
	descriptors = append(descriptors, g.Layers...)
	metadata := make(map[Sha256]Descriptor)
	unique := make([]Descriptor, 0, len(descriptors))
	seen := make(map[Sha256]bool)
	for _, descriptor := range descriptors {
		if previous, present := metadata[descriptor.Digest]; present {
			if previous != descriptor {
				return errors.New("conflicting descriptor metadata for repeated digest")
			}
		} else {
			metadata[descriptor.Digest] = descriptor
		}
		if !seen[descriptor.Digest] {
			seen[descriptor.Digest] = true
			unique = append(unique, descriptor)
		}
	}
	var compressed int64
	for _, descriptor := range unique {
		compressed += descriptor.Size
	}
	if compressed > CompressedCap {
		return errors.New("compressed graph exceeds cap")
	}
	for _, layer := range g.Layers {
		if !LayerMediaTypes[layer.MediaType] {
			return errors.New("unsupported layer media type")
		}
	}
	return nil
}

func (g ImageGraph) Equal(other ImageGraph) bool {
	if g.Arch != other.Arch || g.Manifest != other.Manifest || g.Config != other.Config ||
		g.UncompressedBytes != other.UncompressedBytes {
		return false
	}
	if len(g.Layers) != len(other.Layers) || len(g.DiffIDs) != len(other.DiffIDs) {
		return false
	}
	for index := range g.Layers {
		if g.Layers[index] != other.Layers[index] {
			return false
		}
	}
	for index := range g.DiffIDs {
		if g.DiffIDs[index] != other.DiffIDs[index] {
			return false
		}
	}
	return true
}

func resolveExistingPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		if absolute, err := filepath.Abs(resolved); err == nil {
			return absolute
		}
		return resolved
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

func InventoryLayout(path string, arch Arch, requirePlatform bool) (ImageGraph, error) {
	path = resolveExistingPath(path)
	layoutDoc, err := readJSON(filepath.Join(path, "oci-layout"))
	if err != nil {
		return ImageGraph{}, err
	}
	if len(layoutDoc) != 1 || layoutDoc["imageLayoutVersion"] != "1.0.0" {
		return ImageGraph{}, errors.New("unsupported OCI layout version")
	}
	index, err := readJSON(filepath.Join(path, "index.json"))
	if err != nil {
		return ImageGraph{}, err
	}
	if value, ok := index["schemaVersion"]; !ok || jsonCanonical(value) != "2" {
		return ImageGraph{}, errors.New("unsupported layout index")
	}
	mediaType := any(IndexMediaType)
	if value, present := index["mediaType"]; present {
		mediaType = value
	}
	if mediaType != IndexMediaType {
		return ImageGraph{}, errors.New("unsupported layout index")
	}
	rootsValue, ok := index["manifests"]
	if !ok {
		return ImageGraph{}, errors.New("exactly one runnable root image required")
	}
	roots, ok := rootsValue.([]any)
	if !ok || len(roots) != 1 {
		return ImageGraph{}, errors.New("exactly one runnable root image required")
	}
	rootObject, ok := roots[0].(map[string]any)
	if !ok {
		return ImageGraph{}, errors.New("descriptor object required")
	}
	manifest, err := ParseDescriptor(rootObject, true)
	if err != nil {
		return ImageGraph{}, err
	}
	if manifest.MediaType != ManifestMediaType {
		return ImageGraph{}, errors.New("root must describe a runnable OCI image manifest")
	}
	if err := manifest.verify(path); err != nil {
		return ImageGraph{}, err
	}
	rawManifest, err := readJSON(manifest.Blob(path))
	if err != nil {
		return ImageGraph{}, err
	}
	if value, ok := rawManifest["schemaVersion"]; !ok || jsonCanonical(value) != "2" ||
		rawManifest["mediaType"] != ManifestMediaType {
		return ImageGraph{}, errors.New("unsupported child manifest")
	}
	config, err := ParseDescriptor(rawManifest["config"], true)
	if err != nil {
		return ImageGraph{}, err
	}
	if config.MediaType != ConfigMediaType {
		return ImageGraph{}, errors.New("unsupported config")
	}
	if err := config.verify(path); err != nil {
		return ImageGraph{}, err
	}
	cfg, err := readJSON(config.Blob(path))
	if err != nil {
		return ImageGraph{}, err
	}
	if cfg["os"] != "linux" || cfg["architecture"] != string(arch) {
		return ImageGraph{}, errors.New("config/expected architecture mismatch")
	}
	if platformValue, present := rootObject["platform"]; present {
		platformObject, ok := platformValue.(map[string]any)
		if !ok || len(platformObject) != 2 || platformObject["os"] != "linux" ||
			platformObject["architecture"] != string(arch) {
			return ImageGraph{}, errors.New("root/config platform disagreement or missing archive platform")
		}
	} else if requirePlatform {
		return ImageGraph{}, errors.New("root/config platform disagreement or missing archive platform")
	}
	if requirePlatform {
		annotationsValue, present := rootObject["annotations"]
		if !present {
			annotationsValue = map[string]any{}
		}
		annotations, err := mapping(annotationsValue, "root annotations")
		if err != nil {
			return ImageGraph{}, err
		}
		if refName, ok := annotations["org.opencontainers.image.ref.name"]; !ok || !truthy(refName) {
			return ImageGraph{}, errors.New("archive root ref-name annotation required")
		}
	}
	rootfs, err := mapping(cfg["rootfs"], "config rootfs")
	if err != nil {
		return ImageGraph{}, err
	}
	diffIDsValue, ok := rootfs["diff_ids"]
	if rootfs["type"] != "layers" || !ok {
		return ImageGraph{}, errors.New("invalid config rootfs")
	}
	rawLayers, err := sequence(rawManifest["layers"], "manifest layers")
	if err != nil {
		return ImageGraph{}, err
	}
	layers := make([]Descriptor, 0, len(rawLayers))
	for _, raw := range rawLayers {
		layer, err := ParseDescriptor(raw, true)
		if err != nil {
			return ImageGraph{}, err
		}
		layers = append(layers, layer)
	}
	rawDiffIDs, err := sequence(diffIDsValue, "config rootfs")
	if err != nil {
		return ImageGraph{}, err
	}
	diffIDs := make([]Sha256, 0, len(rawDiffIDs))
	for _, raw := range rawDiffIDs {
		text, ok := raw.(string)
		if !ok {
			return ImageGraph{}, errors.New("invalid SHA-256 identity")
		}
		diffID, err := ParseSha256(text)
		if err != nil {
			return ImageGraph{}, err
		}
		diffIDs = append(diffIDs, diffID)
	}
	if len(layers) == 0 || len(layers) != len(diffIDs) {
		return ImageGraph{}, errors.New("ordered layer/diff_id count mismatch")
	}
	var uncompressed int64
	for index, layer := range layers {
		if !LayerMediaTypes[layer.MediaType] {
			return ImageGraph{}, errors.New("unsupported layer media type")
		}
		if err := layer.verify(path); err != nil {
			return ImageGraph{}, err
		}
		handle, err := os.Open(layer.Blob(path))
		if err != nil {
			return ImageGraph{}, err
		}
		var reader io.Reader = handle
		var gzipReader *gzip.Reader
		if strings.HasSuffix(layer.MediaType, "+gzip") {
			gzipReader, err = gzip.NewReader(handle)
			if err != nil {
				_ = handle.Close()
				return ImageGraph{}, err
			}
			reader = gzipReader
		}
		digest, size, readErr := hashStream(reader, UncompressedCap-uncompressed)
		if gzipReader != nil {
			closeErr := gzipReader.Close()
			if readErr == nil {
				readErr = closeErr
			}
		}
		closeErr := handle.Close()
		if readErr == nil {
			readErr = closeErr
		}
		if readErr != nil {
			return ImageGraph{}, readErr
		}
		if digest != diffIDs[index] {
			return ImageGraph{}, errors.New("ordered rootfs diff_id mismatch")
		}
		uncompressed += size
	}
	graph := ImageGraph{Arch: arch, Manifest: manifest, Config: config, Layers: layers,
		DiffIDs: diffIDs, UncompressedBytes: uncompressed}
	if err := graph.Validate(); err != nil {
		return ImageGraph{}, err
	}
	allowedFiles := map[string]bool{"oci-layout": true, "index.json": true}
	for _, descriptor := range append([]Descriptor{manifest, config}, layers...) {
		allowedFiles["blobs/sha256/"+descriptor.Digest.Hex()] = true
	}
	var members []string
	err = filepath.WalkDir(path, func(member string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if member == path {
			return nil
		}
		relative, err := filepath.Rel(path, member)
		if err != nil {
			return err
		}
		members = append(members, filepath.ToSlash(relative))
		info, err := entry.Info()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		isSymlink := entry.Type()&os.ModeSymlink != 0 || (info != nil && info.Mode()&os.ModeSymlink != 0)
		if isSymlink {
			return fmt.Errorf("unreferenced/unsafe layout member: %s", filepath.ToSlash(relative))
		}
		isDir := entry.IsDir()
		isRegular := entry.Type().IsRegular()
		if info != nil {
			isDir = info.IsDir()
			isRegular = info.Mode().IsRegular()
		}
		name := filepath.ToSlash(relative)
		if !isDir && (!isRegular || !allowedFiles[name]) {
			return fmt.Errorf("unreferenced/unsafe layout member: %s", name)
		}
		if isDir && name != "blobs" && name != "blobs/sha256" {
			if name != "ingest" {
				return errors.New("unexpected layout directory or incomplete ingest")
			}
			entries, err := os.ReadDir(member)
			if err != nil {
				return err
			}
			if len(entries) != 0 {
				return errors.New("unexpected layout directory or incomplete ingest")
			}
		}
		return nil
	})
	if err != nil {
		return ImageGraph{}, err
	}
	return graph, nil
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	case json.Number:
		number, err := typed.Float64()
		return err == nil && number != 0
	default:
		return true
	}
}

func NormalizeRoot(path string, graph ImageGraph) error {
	index, err := readJSON(filepath.Join(path, "index.json"))
	if err != nil {
		return err
	}
	roots, err := sequence(index["manifests"], "index manifests")
	if err != nil || len(roots) == 0 {
		if err != nil {
			return err
		}
		return errors.New("exactly one runnable root image required")
	}
	root, err := mapping(roots[0], "index descriptor")
	if err != nil {
		return err
	}
	root["platform"] = map[string]any{"os": "linux", "architecture": string(graph.Arch)}
	annotationsValue, present := root["annotations"]
	if !present {
		annotationsValue = map[string]any{}
	}
	annotations, err := mapping(annotationsValue, "root annotations")
	if err != nil {
		return err
	}
	annotations["org.opencontainers.image.ref.name"] = "standard"
	root["annotations"] = annotations
	return atomicJSON(filepath.Join(path, "index.json"), index)
}

func ExtractArchive(path, target string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	buffered := bufio.NewReaderSize(file, 64*1024)
	var reader io.Reader = buffered
	magic, _ := buffered.Peek(2)
	var gzipReader *gzip.Reader
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gzipReader, err = gzip.NewReader(buffered)
		if err != nil {
			return err
		}
		defer func() { _ = gzipReader.Close() }()
		reader = gzipReader
	}
	archive := tar.NewReader(reader)
	seen := make(map[string]bool)
	var total int64
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := header.Name
		isDir := header.Typeflag == tar.TypeDir
		if isDir {
			name = strings.TrimRight(name, "/")
		}
		if seen[name] {
			return errors.New("duplicate archive member")
		}
		seen[name] = true
		if isDir && (name == "blobs" || name == "blobs/sha256") {
			if err := os.MkdirAll(filepath.Join(target, filepath.FromSlash(name)), 0o777); err != nil {
				return err
			}
			continue
		}
		allowed := name == "oci-layout" || name == "index.json" ||
			(blobPattern.MatchString(name) && name != "blobs/sha256/link")
		isRegular := header.Typeflag == tar.TypeReg || header.Typeflag == 0
		if !allowed || !isRegular || header.Size <= 0 {
			return fmt.Errorf("unsafe archive member: %s", header.Name)
		}
		total += header.Size
		if total > CompressedCap+JSONCap {
			return errors.New("archive content exceeds resource cap")
		}
		free, err := freeBytes(target)
		if err != nil {
			return err
		}
		if header.Size > free {
			return errors.New("insufficient extraction capacity")
		}
		destination := filepath.Join(target, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(destination), 0o777); err != nil {
			return err
		}
		output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			return err
		}
		written, copyErr := io.Copy(output, io.LimitReader(archive, header.Size))
		closeErr := output.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if written != header.Size {
			return errors.New("truncated archive member")
		}
	}
	return nil
}

func VerifyArchive(path string, expected ImageGraph) (ImageGraph, error) {
	info, err := os.Stat(path)
	if err != nil {
		return ImageGraph{}, err
	}
	if info.Size() > TARCap {
		return ImageGraph{}, errors.New("archive framing cap exceeded")
	}
	directory, err := os.MkdirTemp(filepath.Dir(path), "oci-check-")
	if err != nil {
		return ImageGraph{}, err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	if err := ExtractArchive(path, directory); err != nil {
		return ImageGraph{}, err
	}
	actual, err := InventoryLayout(directory, expected.Arch, true)
	if err != nil {
		return ImageGraph{}, err
	}
	if err := ComparePlatforms(context.Background(), actual, expected); err != nil {
		return ImageGraph{}, err
	}
	return actual, nil
}

func CheckMsbGraph(value any, graph ImageGraph) error {
	image, err := mapping(value, "msb inspection")
	if err != nil {
		return err
	}
	config, err := mapping(image["config"], "msb config")
	if err != nil {
		return err
	}
	rawLayers, err := sequence(image["layers"], "msb layers")
	if err != nil {
		return err
	}
	layers := make([]map[string]any, 0, len(rawLayers))
	for _, raw := range rawLayers {
		layer, err := mapping(raw, "msb layer")
		if err != nil {
			return err
		}
		layers = append(layers, layer)
	}
	if image["digest"] != graph.Manifest.Digest.String() || config["digest"] != graph.Config.Digest.String() ||
		image["os"] != "linux" || image["architecture"] != string(graph.Arch) || len(layers) != len(graph.Layers) {
		return errors.New("msb ordered graph identities mismatch")
	}
	for index, layer := range layers {
		if layer["blob_digest"] != graph.Layers[index].Digest.String() ||
			layer["diff_id"] != graph.DiffIDs[index].String() ||
			layer["media_type"] != graph.Layers[index].MediaType {
			return errors.New("msb ordered graph identities mismatch")
		}
	}
	return nil
}

func ComparePlatforms(ctx context.Context, registry, archive ImageGraph) error {
	if !registry.Equal(archive) {
		return errors.New("platform manifest/config/ordered compressed layers/diff_ids differ")
	}
	payload := map[string]any{"registry": registry.JSON(), "archive": archive.JSON()}
	emitTrace(ctx, []string{"compare-platforms"}, 0, encodeJSONCompact(payload), nil)
	return nil
}

type ArchivePart struct {
	Name   string
	Sha256 Sha256
	Size   int64
}

func ParseArchivePart(value any) (ArchivePart, error) {
	object, err := objectKeys(value, "name", "sha256", "size")
	if err != nil {
		return ArchivePart{}, err
	}
	nameValue, ok := object["name"].(string)
	if !ok || !assetPattern.MatchString(nameValue) {
		return ArchivePart{}, errors.New("unsafe asset filename")
	}
	digestText, ok := object["sha256"].(string)
	if !ok {
		return ArchivePart{}, errors.New("invalid SHA-256 identity")
	}
	digest, err := ParseSha256(digestText)
	if err != nil {
		return ArchivePart{}, err
	}
	size, err := positive(object["size"])
	if err != nil {
		return ArchivePart{}, err
	}
	return ArchivePart{Name: nameValue, Sha256: digest, Size: size}, nil
}

func (p ArchivePart) JSON() any {
	return map[string]any{"name": p.Name, "sha256": p.Sha256.String(), "size": p.Size}
}

func (p ArchivePart) Verify(directory string) error {
	digest, size, err := hashFile(filepath.Join(directory, p.Name), TARCap)
	if err != nil {
		return err
	}
	if digest != p.Sha256 || size != p.Size {
		return fmt.Errorf("asset checksum/size mismatch: %s", p.Name)
	}
	return nil
}

type PlatformInventory struct {
	Version          ImageVersion
	SourceSha        string
	RunID            string
	RunAttempt       string
	InvocationURL    string
	Graph            ImageGraph
	Archive          ArchivePart
	Parts            []ArchivePart
	SBOM             ArchivePart
	Selections       []SelectionEntry
	DockerReportedID Sha256
	DockerDriver     string
	DockerVersion    string
}

type SelectionEntry struct {
	Name  string
	Value string
}

func ParsePlatformInventory(value any) (PlatformInventory, error) {
	object, err := objectKeys(value, "schema_version", "product", "version", "source_sha", "source_url",
		"build_run_id", "build_run_attempt", "invocation_url", "graph", "archive",
		"parts", "sbom", "selections", "docker_reported_id", "docker_driver", "docker_version")
	if err != nil {
		return PlatformInventory{}, err
	}
	if schemaVersion, ok := integerValue(object["schema_version"]); !ok || schemaVersion != 1 ||
		object["product"] != "standard" || object["source_url"] != SourceURL {
		return PlatformInventory{}, errors.New("unsupported release product/schema/source")
	}
	sourceSha, ok := object["source_sha"].(string)
	if !ok || !sha40Pattern.MatchString(sourceSha) {
		return PlatformInventory{}, errors.New("full source SHA required")
	}
	run, okRun := object["build_run_id"].(string)
	attempt, okAttempt := object["build_run_attempt"].(string)
	runPattern := regexp.MustCompile(`^[1-9][0-9]*$`)
	if !okRun || !okAttempt || !runPattern.MatchString(run) || !runPattern.MatchString(attempt) {
		return PlatformInventory{}, errors.New("invalid run/attempt binding")
	}
	invocation := fmt.Sprintf("%s/actions/runs/%s/attempts/%s", SourceURL, run, attempt)
	if object["invocation_url"] != invocation {
		return PlatformInventory{}, errors.New("invocation URL/run/attempt mismatch")
	}
	selectionsObject, err := objectKeys(object["selections"], SelectionNames...)
	if err != nil {
		return PlatformInventory{}, err
	}
	selections := make([]SelectionEntry, 0, len(SelectionNames))
	for _, name := range SelectionNames {
		text, ok := selectionsObject[name].(string)
		if !ok || text == "" || len(text) > 128 {
			return PlatformInventory{}, errors.New("missing standard selection")
		}
		selections = append(selections, SelectionEntry{Name: name, Value: text})
	}
	graph, err := ParseImageGraph(object["graph"])
	if err != nil {
		return PlatformInventory{}, err
	}
	versionText, err := stringValue(object["version"], "version")
	if err != nil {
		return PlatformInventory{}, errors.New("invalid stable image version")
	}
	version, err := ParseVersion(versionText)
	if err != nil {
		return PlatformInventory{}, err
	}
	archive, err := ParseArchivePart(object["archive"])
	if err != nil {
		return PlatformInventory{}, err
	}
	basename := fmt.Sprintf("agent-vm-standard-v%s-linux-%s", version, graph.Arch)
	if archive.Name != basename+".oci.tar" || archive.Size > TARCap {
		return PlatformInventory{}, errors.New("wrong logical archive filename/size")
	}
	rawParts, err := sequence(object["parts"], "archive parts")
	if err != nil {
		return PlatformInventory{}, err
	}
	parts := make([]ArchivePart, 0, len(rawParts))
	for _, raw := range rawParts {
		part, err := ParseArchivePart(raw)
		if err != nil {
			return PlatformInventory{}, err
		}
		parts = append(parts, part)
	}
	if len(parts) > 0 {
		var total int64
		for _, part := range parts {
			total += part.Size
		}
		if total != archive.Size {
			return PlatformInventory{}, errors.New("archive part lengths do not sum to tar length")
		}
		for number, part := range parts {
			expectedName := fmt.Sprintf("%s.part-%03d", archive.Name, number)
			if part.Name != expectedName || part.Size > 1_000_000_000 ||
				(number < len(parts)-1 && part.Size != parts[0].Size) {
				return PlatformInventory{}, errors.New("invalid archive part order/size/name")
			}
		}
	} else if archive.Size >= 2_000_000_000 {
		return PlatformInventory{}, errors.New("large archive must be split")
	}
	sbom, err := ParseArchivePart(object["sbom"])
	if err != nil {
		return PlatformInventory{}, err
	}
	if sbom.Name != basename+".spdx.json" || sbom.Size > JSONCap {
		return PlatformInventory{}, errors.New("wrong/oversized SBOM asset")
	}
	driver, okDriver := object["docker_driver"].(string)
	dockerVersion, okVersion := object["docker_version"].(string)
	if !okDriver || driver == "" || !okVersion || dockerVersion == "" {
		return PlatformInventory{}, errors.New("docker audit metadata required")
	}
	reportedText, err := stringValue(object["docker_reported_id"], "docker reported id")
	if err != nil {
		return PlatformInventory{}, errors.New("invalid SHA-256 identity")
	}
	reported, err := ParseSha256(reportedText)
	if err != nil {
		return PlatformInventory{}, err
	}
	return PlatformInventory{Version: version, SourceSha: sourceSha, RunID: run, RunAttempt: attempt,
		InvocationURL: invocation, Graph: graph, Archive: archive, Parts: parts, SBOM: sbom,
		Selections: selections, DockerReportedID: reported, DockerDriver: driver,
		DockerVersion: dockerVersion}, nil
}

func (p PlatformInventory) JSON() any {
	parts := make([]any, 0, len(p.Parts))
	for _, part := range p.Parts {
		parts = append(parts, part.JSON())
	}
	selections := make(map[string]any, len(p.Selections))
	for _, entry := range p.Selections {
		selections[entry.Name] = entry.Value
	}
	return map[string]any{
		"schema_version":     1,
		"product":            "standard",
		"version":            p.Version.String(),
		"source_sha":         p.SourceSha,
		"source_url":         SourceURL,
		"build_run_id":       p.RunID,
		"build_run_attempt":  p.RunAttempt,
		"invocation_url":     p.InvocationURL,
		"graph":              p.Graph.JSON(),
		"archive":            p.Archive.JSON(),
		"parts":              parts,
		"sbom":               p.SBOM.JSON(),
		"selections":         selections,
		"docker_reported_id": p.DockerReportedID.String(),
		"docker_driver":      p.DockerDriver,
		"docker_version":     p.DockerVersion,
	}
}

func (p PlatformInventory) SelectionsMap() map[string]string {
	result := make(map[string]string, len(p.Selections))
	for _, entry := range p.Selections {
		result[entry.Name] = entry.Value
	}
	return result
}

type ReleaseMetadata struct {
	Version     ImageVersion
	SourceSha   string
	RunID       string
	RunAttempt  string
	IndexDigest Sha256
	Platforms   []PlatformInventory
}

func ParseReleaseMetadata(value any) (ReleaseMetadata, error) {
	object, err := objectKeys(value, "schema_version", "product", "version", "source_sha", "source_url",
		"release_tag", "build_run_id", "build_run_attempt", "invocation_url",
		"index_digest", "platforms")
	if err != nil {
		return ReleaseMetadata{}, err
	}
	rawPlatforms, err := sequence(object["platforms"], "release platforms")
	if err != nil {
		return ReleaseMetadata{}, err
	}
	platforms := make([]PlatformInventory, 0, len(rawPlatforms))
	for _, raw := range rawPlatforms {
		platform, err := ParsePlatformInventory(raw)
		if err != nil {
			return ReleaseMetadata{}, err
		}
		platforms = append(platforms, platform)
	}
	if len(platforms) != 2 {
		return ReleaseMetadata{}, errors.New("release requires exactly amd64 and arm64 standard platforms")
	}
	archs := map[Arch]bool{}
	for _, platform := range platforms {
		archs[platform.Graph.Arch] = true
	}
	if !archs[ArchAmd64] || !archs[ArchArm64] {
		return ReleaseMetadata{}, errors.New("release requires exactly amd64 and arm64 standard platforms")
	}
	versionText, err := stringValue(object["version"], "version")
	if err != nil {
		return ReleaseMetadata{}, errors.New("invalid stable image version")
	}
	version, err := ParseVersion(versionText)
	if err != nil {
		return ReleaseMetadata{}, err
	}
	first := platforms[0]
	schemaVersion, ok := integerValue(object["schema_version"])
	if !ok || schemaVersion != 1 || object["product"] != "standard" ||
		object["source_url"] != SourceURL || object["release_tag"] != "v"+version.String() ||
		object["invocation_url"] != first.InvocationURL {
		return ReleaseMetadata{}, errors.New("release product/schema/source/tag/invocation mismatch")
	}
	sourceSha, ok := object["source_sha"].(string)
	runID, okRun := object["build_run_id"].(string)
	runAttempt, okAttempt := object["build_run_attempt"].(string)
	if !ok || !okRun || !okAttempt {
		return ReleaseMetadata{}, errors.New("foreign source/version/run/attempt platform inventory")
	}
	for _, platform := range platforms {
		if platform.Version != version || platform.SourceSha != sourceSha ||
			platform.RunID != runID || platform.RunAttempt != runAttempt {
			return ReleaseMetadata{}, errors.New("foreign source/version/run/attempt platform inventory")
		}
	}
	indexText, err := stringValue(object["index_digest"], "index digest")
	if err != nil {
		return ReleaseMetadata{}, errors.New("invalid SHA-256 identity")
	}
	indexDigest, err := ParseSha256(indexText)
	if err != nil {
		return ReleaseMetadata{}, err
	}
	return ReleaseMetadata{Version: version, SourceSha: sourceSha, RunID: runID, RunAttempt: runAttempt,
		IndexDigest: indexDigest, Platforms: platforms}, nil
}

func (r ReleaseMetadata) Platform(arch Arch) (PlatformInventory, error) {
	for _, platform := range r.Platforms {
		if platform.Graph.Arch == arch {
			return platform, nil
		}
	}
	return PlatformInventory{}, fmt.Errorf("release has no %s platform", arch)
}

func (r ReleaseMetadata) JSON() any {
	platforms := make([]any, 0, len(r.Platforms))
	for _, platform := range r.Platforms {
		platforms = append(platforms, platform.JSON())
	}
	return map[string]any{
		"schema_version":    1,
		"product":           "standard",
		"version":           r.Version.String(),
		"source_sha":        r.SourceSha,
		"source_url":        SourceURL,
		"release_tag":       "v" + r.Version.String(),
		"build_run_id":      r.RunID,
		"build_run_attempt": r.RunAttempt,
		"invocation_url":    fmt.Sprintf("%s/actions/runs/%s/attempts/%s", SourceURL, r.RunID, r.RunAttempt),
		"index_digest":      r.IndexDigest.String(),
		"platforms":         platforms,
	}
}

func ParseRelease(path string) (ReleaseMetadata, error) {
	value, err := readJSON(path)
	if err != nil {
		return ReleaseMetadata{}, err
	}
	return ParseReleaseMetadata(value)
}

func CheckIndex(path string, platforms []PlatformInventory) (Sha256, error) {
	index, err := readJSON(path)
	if err != nil {
		return "", err
	}
	schemaVersion, ok := integerValue(index["schemaVersion"])
	if !ok || schemaVersion != 2 {
		return "", errors.New("unsupported registry index")
	}
	mediaType, ok := index["mediaType"].(string)
	if !ok || (mediaType != IndexMediaType &&
		mediaType != "application/vnd.docker.distribution.manifest.list.v2+json") {
		return "", errors.New("unsupported registry index")
	}
	rawRoots, err := sequence(index["manifests"], "index manifests")
	if err != nil {
		return "", errors.New("exactly two runnable platform descriptors required")
	}
	if len(rawRoots) != 2 {
		return "", errors.New("exactly two runnable platform descriptors required")
	}
	expected := make(map[Arch]Descriptor)
	for _, platform := range platforms {
		expected[platform.Graph.Arch] = platform.Graph.Manifest
	}
	seen := make(map[Arch]bool)
	for _, raw := range rawRoots {
		root, err := mapping(raw, "index descriptor")
		if err != nil {
			return "", err
		}
		platformObject, err := mapping(root["platform"], "index platform")
		if err != nil {
			return "", err
		}
		archText, ok := platformObject["architecture"].(string)
		if !ok {
			return "", errors.New("architecture must be amd64 or arm64")
		}
		arch, err := ParseArch(archText)
		if err != nil {
			return "", err
		}
		if len(platformObject) != 2 || platformObject["os"] != "linux" ||
			platformObject["architecture"] != string(arch) || seen[arch] {
			return "", errors.New("duplicate/unsupported runnable platform")
		}
		seen[arch] = true
		descriptor, err := ParseDescriptor(root, true)
		if err != nil {
			return "", err
		}
		if descriptor != expected[arch] {
			return "", errors.New("index child descriptor mismatch")
		}
	}
	digest, _, err := hashFile(path, JSONCap)
	return digest, err
}

func AssembleArchive(ctx context.Context, platform PlatformInventory, assets, output string) error {
	if _, err := os.Stat(output); err == nil {
		return errors.New("archive output must be unused")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := platform.SBOM.Verify(assets); err != nil {
		return err
	}
	files := platform.Parts
	if len(files) == 0 {
		files = []ArchivePart{platform.Archive}
	}
	for _, part := range files {
		if err := part.Verify(assets); err != nil {
			return err
		}
	}
	free, err := freeBytes(filepath.Dir(output))
	if err != nil {
		return err
	}
	if platform.Archive.Size > free {
		return errors.New("insufficient archive assembly capacity")
	}
	temporary, err := os.CreateTemp(filepath.Dir(output), ".assemble-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	for _, part := range files {
		source, err := os.Open(filepath.Join(assets, part.Name))
		if err != nil {
			_ = temporary.Close()
			return err
		}
		_, copyErr := io.Copy(temporary, source)
		closeErr := source.Close()
		if copyErr != nil {
			_ = temporary.Close()
			return copyErr
		}
		if closeErr != nil {
			_ = temporary.Close()
			return closeErr
		}
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	digest, size, err := hashFile(name, TARCap)
	if err != nil {
		return err
	}
	if digest != platform.Archive.Sha256 || size != platform.Archive.Size {
		return errors.New("full reconstructed tar checksum mismatch")
	}
	if _, err := VerifyArchive(name, platform.Graph); err != nil {
		return err
	}
	partJSON := make([]any, 0, len(files))
	for _, part := range files {
		partJSON = append(partJSON, part.JSON())
	}
	payload := map[string]any{"graph": platform.Graph.JSON(), "archive": platform.Archive.JSON(), "parts": partJSON}
	emitTrace(ctx, []string{"assemble-archive", output}, 0, encodeJSONCompact(payload), nil)
	if err := os.Rename(name, output); err != nil {
		return err
	}
	cleanup = false
	return nil
}
