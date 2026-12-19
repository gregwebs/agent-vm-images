package goplspins

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const (
	wrapperModule = "agent-vm.invalid/go-dev/gopls-closure"
	pinnedGo      = "1.27.3"
	rootGoLang    = "1.26.0"
	rootModule    = "golang.org/x/tools/gopls"
	depModule     = "example.test/dep"
	leafModule    = "example.test/leaf"
	upperModule   = "example.test/UPPER"
	reviewedOn    = "2026-01-02"
	reviewer      = "fixture-reviewer"
	licenseFile   = "THIRD_PARTY_LICENSES"
	releaseLine   = "v0.0.1\n"
)

var fileKeys = []string{"go.mod", "go.sum", "gopls.go.mod", licenseFile}

type recordSet struct {
	files map[string][]byte
	pin   map[string]any
}

func decodeJSONAny(raw []byte) any {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		panic(err)
	}
	return value
}

func asObject(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	object, ok := value.(map[string]any)
	if !ok {
		panic(fmt.Sprintf("not an object: %T", value))
	}
	return object
}

func asArray(value any) []any {
	if value == nil {
		return []any{}
	}
	array, ok := value.([]any)
	if !ok {
		panic(fmt.Sprintf("not an array: %T", value))
	}
	return array
}

func cloneJSON(value any) any {
	raw, err := json.Marshal(value)
	must(err)
	return decodeJSONAny(raw)
}

func h1Of(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "h1:" + base64.StdEncoding.EncodeToString(sum[:])
}

func h1GoMod(raw []byte) string {
	sum := sha256.Sum256(raw)
	inner := fmt.Sprintf("%x", sum)
	return h1Of([]byte(inner + "  go.mod\n"))
}

func pinDocument(dir string) map[string]any {
	body, err := os.ReadFile(filepath.Join(dir, "pin.json"))
	must(err)
	return asObject(decodeJSONAny(body))
}

func reviewedAuthentication(repoRoot string) map[string]any {
	dir := filepath.Join(repoRoot, "examples", "layers", "go-dev", "data", "gopls-closure")
	return asObject(pinDocument(dir)["authentication"])
}

func renderWrapper(requires map[string]string) []byte {
	lines := []string{"module " + wrapperModule, "", "go " + rootGoLang, "",
		"tool " + rootModule, "", "require ("}
	paths := make([]string, 0, len(requires))
	for path := range requires {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		lines = append(lines, fmt.Sprintf("\t%s %s // indirect", path, requires[path]))
	}
	lines = append(lines, ")")
	return []byte(strings.Join(lines, "\n") + "\n")
}

func renderRootGoMod(requires map[string]string) []byte {
	lines := []string{"module " + rootModule, "", "go " + rootGoLang, "", "require ("}
	paths := make([]string, 0, len(requires))
	for path := range requires {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		lines = append(lines, fmt.Sprintf("\t%s %s", path, requires[path]))
	}
	lines = append(lines, ")")
	return []byte(strings.Join(lines, "\n") + "\n")
}

type sumEntry struct {
	path    string
	version string
	kind    int
	line    string
}

func parseVersionKey(version string) ([]int, int, string) {
	body := strings.TrimPrefix(version, "v")
	if plus := strings.Index(body, "+"); plus >= 0 {
		body = body[:plus]
	}
	core := body
	pre := ""
	if dash := strings.Index(body, "-"); dash >= 0 {
		core = body[:dash]
		pre = body[dash+1:]
	}
	numbers := []int{}
	for _, part := range strings.Split(core, ".") {
		value, _ := strconv.Atoi(part)
		numbers = append(numbers, value)
	}
	if pre == "" {
		return numbers, 1, ""
	}
	return numbers, 0, pre
}

func compareVersion(left, right string) int {
	leftNumbers, leftFlag, leftPre := parseVersionKey(left)
	rightNumbers, rightFlag, rightPre := parseVersionKey(right)
	for index := 0; index < len(leftNumbers) || index < len(rightNumbers); index++ {
		l, r := 0, 0
		if index < len(leftNumbers) {
			l = leftNumbers[index]
		}
		if index < len(rightNumbers) {
			r = rightNumbers[index]
		}
		if l != r {
			if l < r {
				return -1
			}
			return 1
		}
	}
	if leftFlag != rightFlag {
		if leftFlag < rightFlag {
			return -1
		}
		return 1
	}
	if leftPre != rightPre {
		if leftPre < rightPre {
			return -1
		}
		return 1
	}
	return 0
}

func readGoSum(text string) (map[string]string, map[string]string) {
	zipSums := map[string]string{}
	modSums := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, " ")
		if len(fields) != 3 {
			panic("malformed go.sum line: " + line)
		}
		if strings.HasSuffix(fields[1], "/go.mod") {
			modSums[fields[0]] = fields[2]
		} else {
			zipSums[fields[0]] = fields[2]
		}
	}
	return zipSums, modSums
}

func renderGoSum(zipSums, modSums, versions map[string]string) []byte {
	entries := []sumEntry{}
	for path, digest := range zipSums {
		version := versions[path]
		entries = append(entries, sumEntry{path, version, 0, fmt.Sprintf("%s %s %s", path, version, digest)})
	}
	for path, digest := range modSums {
		version := versions[path]
		entries = append(entries, sumEntry{path, version, 1, fmt.Sprintf("%s %s/go.mod %s", path, version, digest)})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].path != entries[j].path {
			return entries[i].path < entries[j].path
		}
		if comparison := compareVersion(entries[i].version, entries[j].version); comparison != 0 {
			return comparison < 0
		}
		return entries[i].kind < entries[j].kind
	})
	var out strings.Builder
	for _, entry := range entries {
		out.WriteString(entry.line + "\n")
	}
	return []byte(out.String())
}

func noticeHeader(gopls string) []byte {
	return []byte(fmt.Sprintf("# Third-party license files for %s %s and its build closure.\n"+
		"# Generated by script/dev/upgrade-gopls.sh; verified against the module cache at build time.\n",
		rootModule, gopls))
}

func syntheticRecords(repoRoot, depVersion, gopls string, requires, rootRequires map[string]string) recordSet {
	if depVersion == "" {
		depVersion = "v1.0.0"
	}
	if gopls == "" {
		gopls = "v0.0.1"
	}
	if requires == nil {
		requires = map[string]string{depModule: depVersion, rootModule: gopls}
	}
	if rootRequires == nil {
		rootRequires = map[string]string{depModule: depVersion}
	}
	authentication := reviewedAuthentication(repoRoot)
	goMod := renderWrapper(requires)
	rootGoMod := renderRootGoMod(rootRequires)
	zipSums := map[string]string{}
	modSums := map[string]string{}
	for path, version := range requires {
		zipSums[path] = h1Of([]byte(fmt.Sprintf("zip %s %s", path, version)))
		if path == rootModule {
			modSums[path] = h1GoMod(rootGoMod)
		} else {
			modSums[path] = h1Of([]byte(fmt.Sprintf("mod %s %s", path, version)))
		}
	}
	goSum := renderGoSum(zipSums, modSums, requires)
	type noticeSpec struct{ path, version string }
	specs := []noticeSpec{}
	for path, version := range requires {
		specs = append(specs, noticeSpec{path, version})
	}
	sort.Slice(specs, func(i, j int) bool {
		if specs[i].path != specs[j].path {
			return specs[i].path < specs[j].path
		}
		return specs[i].version < specs[j].version
	})
	notices := []goplsfixture.Notice{}
	for _, spec := range specs {
		notices = append(notices, goplsfixture.Notice{
			Path: spec.path, Version: spec.version, Name: "LICENSE",
			Body: []byte(fmt.Sprintf("%s %s license text\n", spec.path, spec.version)),
		})
	}
	licenses := goplsfixture.FrameNotices(noticeHeader(gopls), notices)
	files := map[string][]byte{
		"go.mod": goMod, "go.sum": goSum, "gopls.go.mod": rootGoMod, licenseFile: licenses,
	}
	digests := map[string]any{}
	for name, raw := range files {
		digests[name] = goplsfixture.SHA256Hex(raw)
	}
	modulePaths := make([]string, 0, len(requires))
	for path := range requires {
		modulePaths = append(modulePaths, path)
	}
	sort.Strings(modulePaths)
	modules := []any{}
	for _, path := range modulePaths {
		version := requires[path]
		body := []byte(fmt.Sprintf("%s %s license text\n", path, version))
		modules = append(modules, map[string]any{
			"path": path, "version": version, "h1": zipSums[path],
			"go_mod_h1": modSums[path],
			"licenses": []any{map[string]any{
				"name": "LICENSE", "sha256": goplsfixture.SHA256Hex(body),
			}},
		})
	}
	proxy := authentication["proxy"].(string)
	pin := map[string]any{
		"schema": 1, "gopls": gopls, "go": pinnedGo, "module": wrapperModule,
		"files": digests, "modules": modules,
		"provenance": map[string]any{
			"authenticated": false,
			"source":        fmt.Sprintf("%s/%s/@v/%s.info", proxy, rootModule, gopls),
			"vcs":           "git", "url": "https://go.googlesource.com/tools", "subdir": "gopls",
			"ref":  fmt.Sprintf("refs/tags/gopls/%s", gopls),
			"hash": "014f87ff5c01915bc90f4f11a6bb8aea3e0edbd7",
		},
		"authentication": map[string]any{
			"method": authentication["method"], "sumdb": authentication["sumdb"],
			"proxy": proxy, "determination": authentication["determination"],
			"reviewed_on": reviewedOn, "reviewer": reviewer,
			"scope": map[string]any{
				"root":   fmt.Sprintf("%s@%s", rootModule, gopls),
				"go.mod": digests["go.mod"], "go.sum": digests["go.sum"],
			},
			"reason":               authentication["reason"],
			"vcs_signature_policy": authentication["vcs_signature_policy"],
			"known_vcs_signatures": []any{},
			"notice_policy":        authentication["notice_policy"],
			"follow_up":            authentication["follow_up"],
			"evidence":             []any{fmt.Sprintf("%s/%s/@v/%s.info", proxy, rootModule, gopls)},
			"reassess_when":        authentication["reassess_when"],
		},
	}
	return recordSet{files: files, pin: pin}
}

func encodePinJSON(pin map[string]any) []byte {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	must(encoder.Encode(pin))
	return buffer.Bytes()
}

func writeRecords(directory string, records recordSet) string {
	must(os.MkdirAll(directory, 0o755))
	for name, raw := range records.files {
		must(os.WriteFile(filepath.Join(directory, name), raw, 0o644))
	}
	must(os.WriteFile(filepath.Join(directory, "pin.json"), encodePinJSON(records.pin), 0o644))
	return directory
}

func freshRecords(repoRoot, root, name string, depVersion, gopls string, requires, rootRequires map[string]string) string {
	return writeRecords(filepath.Join(root, name), syntheticRecords(repoRoot, depVersion, gopls, requires, rootRequires))
}

func editPinDir(directory string, edit func(map[string]any)) {
	pin := pinDocument(directory)
	edit(pin)
	must(os.WriteFile(filepath.Join(directory, "pin.json"), encodePinJSON(pin), 0o644))
}

func repinDir(directory string) {
	pin := pinDocument(directory)
	files := asObject(pin["files"])
	for _, name := range fileKeys {
		body, err := os.ReadFile(filepath.Join(directory, name))
		must(err)
		files[name] = goplsfixture.SHA256Hex(body)
	}
	scope := asObject(asObject(pin["authentication"])["scope"])
	scope["go.mod"] = files["go.mod"]
	scope["go.sum"] = files["go.sum"]
	must(os.WriteFile(filepath.Join(directory, "pin.json"), encodePinJSON(pin), 0o644))
}

type sumUpdate struct {
	zipH1 *string
	modH1 *string
}

func bindGoSum(directory string, entries map[string]sumUpdate) {
	pin := pinDocument(directory)
	versions := map[string]string{}
	for _, item := range asArray(pin["modules"]) {
		module := asObject(item)
		versions[module["path"].(string)] = module["version"].(string)
	}
	body, err := os.ReadFile(filepath.Join(directory, "go.sum"))
	must(err)
	zipSums, modSums := readGoSum(string(body))
	for path, update := range entries {
		if update.zipH1 == nil {
			delete(zipSums, path)
		} else {
			zipSums[path] = *update.zipH1
		}
		if update.modH1 == nil {
			delete(modSums, path)
		} else {
			modSums[path] = *update.modH1
		}
	}
	rendered := renderGoSum(zipSums, modSums, versions)
	must(os.WriteFile(filepath.Join(directory, "go.sum"), rendered, 0o644))
	files := asObject(pin["files"])
	files["go.sum"] = goplsfixture.SHA256Hex(rendered)
	asObject(asObject(pin["authentication"])["scope"])["go.sum"] = files["go.sum"]
	must(os.WriteFile(filepath.Join(directory, "pin.json"), encodePinJSON(pin), 0o644))
}

func repinModuleGoMod(directory, path string, raw []byte) {
	body, err := os.ReadFile(filepath.Join(directory, "go.sum"))
	must(err)
	zipSums, _ := readGoSum(string(body))
	digest := h1GoMod(raw)
	var existing *string
	if value, ok := zipSums[path]; ok {
		copy := value
		existing = &copy
	}
	bindGoSum(directory, map[string]sumUpdate{path: {zipH1: existing, modH1: &digest}})
	pin := pinDocument(directory)
	for _, item := range asArray(pin["modules"]) {
		module := asObject(item)
		if module["path"] == path {
			module["go_mod_h1"] = digest
		}
	}
	must(os.WriteFile(filepath.Join(directory, "pin.json"), encodePinJSON(pin), 0o644))
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
