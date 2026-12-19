package goexample

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// InputDigests prints the digest of every input the go-dev layer's build steps
// read, then one aggregate over the newline-joined lines.
func InputDigests(root, example string, stdout, stderr io.Writer) int {
	layer := filepath.Join(root, example)
	required := []string{
		"Dockerfile", "install-gopls.sh", "verify-toolchain.sh",
		"data/gopls-closure/go.mod", "data/gopls-closure/go.sum",
		"data/gopls-closure/gopls.go.mod", "data/gopls-closure/pin.json",
		"data/gopls-closure/THIRD_PARTY_LICENSES",
		"helper/go.mod", "helper/go.sum", "helper/vendor/modules.txt",
		"helper/install/install.go", "helper/installed/installed.go",
		"helper/gotool/gotool.go", "helper/buildinfo/buildinfo.go",
	}
	paths := []string{
		filepath.Join(layer, "Dockerfile"),
		filepath.Join(layer, "install-gopls.sh"),
		filepath.Join(layer, "verify-toolchain.sh"),
	}
	closureDir := filepath.Join(layer, "data", "gopls-closure")
	entries, err := os.ReadDir(closureDir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "input_digests: %v\n", err)
		return 1
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			paths = append(paths, filepath.Join(closureDir, entry.Name()))
		}
	}
	helperDir := filepath.Join(layer, "helper")
	helperFiles := []string{}
	_ = filepath.WalkDir(helperDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.Type().IsRegular() {
			helperFiles = append(helperFiles, path)
		}
		return nil
	})
	sort.Strings(helperFiles)
	paths = append(paths, helperFiles...)
	missing := []string{}
	for _, name := range required {
		info, err := os.Stat(filepath.Join(layer, name))
		if err != nil || !info.Mode().IsRegular() {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		_, _ = fmt.Fprintf(stderr, "input_digests: missing required input(s): %s\n", strings.Join(missing, ", "))
		return 1
	}
	if len(paths) < 45 {
		_, _ = fmt.Fprintf(stderr, "input_digests: found %d inputs, want at least 45: the walk is not looking at the whole layer\n", len(paths))
		return 1
	}
	lines := make([]string, 0, len(paths))
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "input_digests: %v\n", err)
			return 1
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "input_digests: %v\n", err)
			return 1
		}
		sum := sha256.Sum256(body)
		lines = append(lines, fmt.Sprintf("%s  %s", hex.EncodeToString(sum[:]), filepath.ToSlash(relative)))
	}
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, "input", line)
	}
	aggregate := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	_, _ = fmt.Fprintln(stdout, "inputs-set", hex.EncodeToString(aggregate[:]))
	return 0
}

// MutateClosure rewrites one committed gopls-closure record so a build must reach
// Go's checksum.
func MutateClosure(data, target string, stdout, stderr io.Writer) int {
	module, version, ok := strings.Cut(target, "@")
	if !ok || module == "" || version == "" {
		_, _ = fmt.Fprintln(stderr, "mutate-closure: --wrong-zip-h1 takes MODULE@VERSION")
		return 1
	}
	pinPath := filepath.Join(data, "pin.json")
	goSumPath := filepath.Join(data, "go.sum")
	pinBody, err := os.ReadFile(pinPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %v\n", err)
		return 1
	}
	var document map[string]any
	if err := json.Unmarshal(pinBody, &document); err != nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %v\n", err)
		return 1
	}
	modules, _ := document["modules"].([]any)
	var selected map[string]any
	count := 0
	for _, item := range modules {
		moduleMap, ok := item.(map[string]any)
		if ok && moduleMap["path"] == module && moduleMap["version"] == version {
			selected = moduleMap
			count++
		}
	}
	if count != 1 || selected == nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %s@%s is not selected exactly once\n", module, version)
		return 1
	}
	digest := sha256.Sum256([]byte("wrong content for " + target))
	replacement := "h1:" + base64.StdEncoding.EncodeToString(digest[:])
	if selected["h1"] == replacement {
		_, _ = fmt.Fprintln(stderr, "mutate-closure: the replacement hash equals the committed one")
		return 1
	}
	sumBody, err := os.ReadFile(goSumPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %v\n", err)
		return 1
	}
	lines := splitKeepNewline(string(sumBody))
	matches := []int{}
	for index, line := range lines {
		if strings.HasPrefix(line, module+" "+version+" h1:") {
			matches = append(matches, index)
		}
	}
	if len(matches) != 1 {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: go.sum has %d zip h1 lines for %s@%s\n", len(matches), module, version)
		return 1
	}
	lines[matches[0]] = fmt.Sprintf("%s %s %s\n", module, version, replacement)
	rendered := strings.Join(lines, "")
	if err := os.WriteFile(goSumPath, []byte(rendered), 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %v\n", err)
		return 1
	}
	selected["h1"] = replacement
	sum := sha256.Sum256([]byte(rendered))
	sumDigest := hex.EncodeToString(sum[:])
	files, _ := document["files"].(map[string]any)
	files["go.sum"] = sumDigest
	auth, _ := document["authentication"].(map[string]any)
	scope, _ := auth["scope"].(map[string]any)
	scope["go.sum"] = sumDigest
	encoded, err := encodePin(document)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %v\n", err)
		return 1
	}
	if err := os.WriteFile(pinPath, encoded, 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "mutate-closure: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "mutate-closure: %s@%s zip h1 -> %s\n", module, version, replacement)
	_, _ = fmt.Fprintf(stdout, "mutate-closure: files[\"go.sum\"] and authentication.scope[\"go.sum\"] -> %s\n", sumDigest)
	return 0
}

func splitKeepNewline(text string) []string {
	lines := []string{}
	start := 0
	for index, char := range text {
		if char == '\n' {
			lines = append(lines, text[start:index+1])
			start = index + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

func encodePin(document map[string]any) ([]byte, error) {
	var buffer strings.Builder
	encoder := json.NewEncoder(stringWriter{&buffer})
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return []byte(buffer.String()), nil
}

type stringWriter struct{ builder *strings.Builder }

func (w stringWriter) Write(p []byte) (int, error) { return w.builder.Write(p) }
