// Package pnpmruntime is the in-image pnpm runtime harness, ported from the
// deleted script/test/pnpm-runtime.py (#211).
//
// It runs as an arbitrary numeric uid inside the built image, against the
// checkout mounted read-only at /source and a private HOME. The fixture
// registry, package archives and precedence assertions are implemented here so
// the harness binary mounts no recipe-contract helper and invokes no Python.
package pnpmruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is the exact pnpm selection the base image ships.
const Version = "11.11.0"

// scenario is one package record in script/test/fixtures/pnpm/packages.json.
type scenario struct {
	name     string
	versions []scenarioVersion
}

type scenarioVersion struct {
	version    string
	ageHours   *int
	dependency bool
	provenance bool
	corrupt    bool
}

var (
	packageNamePattern = regexp.MustCompile(`^(?:@[a-z-]+/)?[a-z-]+$`)
	versionPattern     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

// readScenarios validates the committed scenario list. The validation matches
// the Python fixture's rules: a malformed record is a fixture defect, never a
// policy result.
func readScenarios(path string) ([]scenario, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("scenario list has trailing JSON")
		}
		return nil, err
	}
	list, ok := document.([]any)
	if !ok || len(list) == 0 {
		return nil, errors.New("scenario list required")
	}
	names := map[string]bool{}
	result := make([]scenario, 0, len(list))
	for _, item := range list {
		record, ok := item.(map[string]any)
		if !ok || len(record) != 2 {
			return nil, errors.New("invalid package fields")
		}
		name, nameOK := record["name"].(string)
		rawVersions, versionsOK := record["versions"]
		if !nameOK || !versionsOK {
			return nil, errors.New("invalid package fields")
		}
		if !packageNamePattern.MatchString(name) || names[name] {
			return nil, errors.New("invalid/duplicate package name")
		}
		names[name] = true
		versionList, ok := rawVersions.([]any)
		if !ok || len(versionList) == 0 {
			return nil, errors.New("versions required")
		}
		seen := map[string]bool{}
		entry := scenario{name: name, versions: make([]scenarioVersion, 0, len(versionList))}
		for _, selection := range versionList {
			fields, ok := selection.(map[string]any)
			if !ok || len(fields) < 2 || len(fields) > 5 {
				return nil, errors.New("invalid version fields")
			}
			for key := range fields {
				switch key {
				case "version", "ageHours", "dependency", "provenance", "corrupt":
				default:
					return nil, errors.New("invalid version fields")
				}
			}
			version, versionOK := fields["version"].(string)
			ageRaw, ageOK := fields["ageHours"]
			if !versionOK || !ageOK {
				return nil, errors.New("invalid version fields")
			}
			if !versionPattern.MatchString(version) || seen[version] {
				return nil, errors.New("invalid/duplicate version")
			}
			seen[version] = true
			selectionValue := scenarioVersion{version: version}
			if ageRaw != nil {
				number, ok := ageRaw.(json.Number)
				if !ok {
					return nil, errors.New("invalid publication age")
				}
				text := number.String()
				if strings.ContainsAny(text, ".eE") {
					return nil, errors.New("invalid publication age")
				}
				age, err := strconv.Atoi(text)
				if err != nil || age < 0 {
					return nil, errors.New("invalid publication age")
				}
				selectionValue.ageHours = &age
			}
			for _, flag := range []struct {
				name string
				into *bool
			}{
				{"dependency", &selectionValue.dependency},
				{"provenance", &selectionValue.provenance},
				{"corrupt", &selectionValue.corrupt},
			} {
				value, present := fields[flag.name]
				if !present {
					continue
				}
				boolean, ok := value.(bool)
				if !ok {
					return nil, errors.New("invalid scenario flag")
				}
				*flag.into = boolean
			}
			entry.versions = append(entry.versions, selectionValue)
		}
		result = append(result, entry)
	}
	return result, nil
}

// lastSegment is the package's bin name: scoped packages still publish their
// final path component.
func lastSegment(name string) string {
	if index := strings.LastIndexByte(name, '/'); index >= 0 {
		return name[index+1:]
	}
	return name
}

// makePackage renders one deterministic fixture tarball. The member modes and
// contents are what pnpm's lifecycle and bin checks observe.
func makePackage(name, version string, dependency bool, hook, bin []byte) ([]byte, error) {
	metadata := map[string]any{
		"name":    name,
		"version": version,
		"bin":     map[string]string{lastSegment(name): "bin.js"},
		"scripts": map[string]string{"postinstall": "node hook.js"},
	}
	if dependency {
		metadata["dependencies"] = map[string]string{"fixture-dependency": "1.0.0"}
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	files := []struct {
		name string
		body []byte
		mode int64
	}{
		{"package/bin.js", bin, 0o755},
		{"package/hook.js", hook, 0o644},
		{"package/package.json", metadataJSON, 0o644},
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(compressed)
	for _, file := range files {
		header := &tar.Header{
			Name:     file.name,
			Mode:     file.mode,
			Size:     int64(len(file.body)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Unix(0, 0),
		}
		if err := archive.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := archive.Write(file.body); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := compressed.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// Registry is the loopback npm registry the runtime matrix installs from.
type Registry struct {
	URL       string
	documents map[string][]byte
	tarballs  map[string][]byte

	mu       sync.Mutex
	requests []string

	server   *http.Server
	listener net.Listener
	done     chan struct{}
}

// NewRegistry builds the fixture metadata and tarballs from packages.json and
// starts serving them on a loopback port.
func NewRegistry(fixturesDir string) (*Registry, error) {
	scenarios, err := readScenarios(filepath.Join(fixturesDir, "packages.json"))
	if err != nil {
		return nil, err
	}
	hook, err := os.ReadFile(filepath.Join(fixturesDir, "package-hook.js"))
	if err != nil {
		return nil, err
	}
	bin, err := os.ReadFile(filepath.Join(fixturesDir, "package-bin.js"))
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	registry := &Registry{
		URL:       "http://" + listener.Addr().String(),
		documents: map[string][]byte{},
		tarballs:  map[string][]byte{},
		listener:  listener,
		done:      make(chan struct{}),
	}
	now := time.Now().UTC()
	for _, item := range scenarios {
		versions := map[string]any{}
		times := map[string]string{}
		latest := ""
		for _, selection := range item.versions {
			archive, err := makePackage(item.name, selection.version, selection.dependency, hook, bin)
			if err != nil {
				_ = listener.Close()
				return nil, err
			}
			tarballPath := item.name + "/-/" + item.name + "-" + selection.version + ".tgz"
			digest := sha512.Sum512(archive)
			dist := map[string]any{
				"tarball":   registry.URL + "/" + tarballPath,
				"integrity": "sha512-" + base64.StdEncoding.EncodeToString(digest[:]),
			}
			if selection.provenance {
				dist["attestations"] = map[string]any{
					"provenance": map[string]any{"predicateType": "https://slsa.dev/provenance/v1"},
				}
			}
			metadata := map[string]any{
				"name":    item.name,
				"version": selection.version,
				"dist":    dist,
				"bin":     map[string]string{lastSegment(item.name): "bin.js"},
				"scripts": map[string]string{"postinstall": "node hook.js"},
			}
			if selection.dependency {
				metadata["dependencies"] = map[string]string{"fixture-dependency": "1.0.0"}
			}
			versions[selection.version] = metadata
			if selection.ageHours != nil {
				times[selection.version] = now.Add(-time.Duration(*selection.ageHours) * time.Hour).Format(time.RFC3339Nano)
			}
			if selection.corrupt {
				archive = append(append([]byte(nil), archive...), []byte("corrupt")...)
			}
			registry.tarballs[tarballPath] = archive
			latest = selection.version
		}
		document := map[string]any{
			"name":      item.name,
			"versions":  versions,
			"dist-tags": map[string]string{"latest": latest},
		}
		if len(times) > 0 {
			document["time"] = times
		}
		encoded, err := json.Marshal(document)
		if err != nil {
			_ = listener.Close()
			return nil, err
		}
		registry.documents[item.name] = encoded
	}
	registry.server = &http.Server{Handler: http.HandlerFunc(registry.handle)}
	go func() {
		_ = registry.server.Serve(listener)
		close(registry.done)
	}()
	return registry, nil
}

func (r *Registry) handle(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	target := request.URL.RequestURI()
	if index := strings.IndexByte(target, '?'); index >= 0 {
		target = target[:index]
	}
	path, err := url.PathUnescape(target)
	if err != nil {
		http.NotFound(writer, request)
		return
	}
	path = strings.TrimPrefix(path, "/")
	r.mu.Lock()
	r.requests = append(r.requests, path)
	body := r.tarballs[path]
	if body == nil {
		body = r.documents[path]
	}
	r.mu.Unlock()
	if body == nil {
		http.NotFound(writer, request)
		return
	}
	contentType := "application/json"
	if strings.HasSuffix(path, ".tgz") {
		contentType = "application/octet-stream"
	}
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = writer.Write(body)
}

// Requests returns the unescaped paths served so far.
func (r *Registry) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

// CheckSeed proves a request reaches this registry before any policy evidence
// is read: a startup or transport failure is a fixture error, not a refusal.
func (r *Registry) CheckSeed() error {
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(r.URL + "/fixture-package")
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("fixture registry answered %d for fixture-package", response.StatusCode)
	}
	return nil
}

// Close stops the server and waits for its goroutine.
func (r *Registry) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.server.Shutdown(ctx)
	if err != nil {
		_ = r.server.Close()
	}
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		return errors.New("fixture registry shutdown failed")
	}
	return err
}
