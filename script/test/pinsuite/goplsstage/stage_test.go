package goplsstage

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const (
	pinnedRelease = "v0.0.1"
	retaining     = "a graph change without a review retains a proposal"
	frozenTarget  = "<TARGET>"
)

var frozenTargetPattern = regexp.MustCompile(`\b(?:aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows)/(?:386|amd64|arm|arm64|loong64|mips|mips64|mips64le|mipsle|ppc64|ppc64le|riscv64|s390x|wasm)\b`)

var stageFamilies = []struct {
	name  string
	floor int
}{
	{"cases", 13}, {"accepted", 3}, {"refused", 10}, {"request decisions", 13},
	{"request rule control", 5}, {"deterministic files", 8}, {"frozen comparisons", 60},
}

type frozenStageEntry struct {
	Status        int
	RefusalLine   *string
	Tree          map[string][2]string
	ModuleObjects []string
}

type failures struct{ items []string }

func (f *failures) check(name string, condition bool, detail string) bool {
	if condition {
		return true
	}
	if detail != "" {
		f.items = append(f.items, name+": "+detail)
	} else {
		f.items = append(f.items, name)
	}
	return false
}

type stageCase struct {
	name            string
	release         string
	current         string
	review          *[2]string
	withhold        *[3]string
	outExists       bool
	ci              bool
	expect          string
	compiler        string
	expectForbidden bool
	requestDecided  int
}

func (c *stageCase) arguments(current, out string) []string {
	arguments := []string{"--gopls", c.release, "--go", c.compiler, "--current", current, "--out", out}
	if c.review != nil {
		arguments = append(arguments, "--review-determination", c.review[0], "--reviewer", c.review[1])
	}
	return arguments
}

func goEnvironment(goRoot string, ci bool) []string {
	values := map[string]string{
		"PATH": filepath.Join(goRoot, "bin") + ":/usr/bin:/bin",
		"HOME": envOr("HOME", "/tmp"), "LANG": "C", "TMPDIR": envOr("TMPDIR", "/tmp"),
	}
	if ci {
		values["GITHUB_ACTIONS"] = "true"
	}
	return goplsfixture.CleanEnv(values)
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func goStage(repoRoot string, binary string, fixture *goplsfixture.Fixture, goRoot string, arguments []string, ci, fixtureBuild bool) (int, string, string) {
	argv := append([]string{binary, "gopls", "stage"}, arguments...)
	if fixtureBuild && fixture != nil {
		argv = append(argv, "--fixture-proxy", fixture.Proxy.URL(), "--fixture-sumdb", "off")
	}
	result, err := goplsfixture.Run(argv, goplsfixture.Options{
		Dir: repoRoot, Env: goEnvironment(goRoot, ci), Timeout: 30 * time.Minute})
	if err != nil {
		panic(err)
	}
	return result.Status, result.Stdout, result.Stderr
}

func stagingForbidden(paths []string) []string {
	forbidden := []string{}
	for _, path := range paths {
		if strings.Contains(path, "/sumdb/") || strings.HasSuffix(path, "/@latest") ||
			strings.HasPrefix(path, "/golang.org/toolchain") {
			forbidden = append(forbidden, path)
		}
	}
	return forbidden
}

func moduleRequests(paths []string) []string {
	set := map[string]bool{}
	for _, path := range paths {
		if !strings.Contains(path, "/@v/") || strings.HasSuffix(path, "/@v/list") ||
			strings.HasSuffix(path, "/@latest") {
			continue
		}
		set[path] = true
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type treeEntry struct {
	bytes []byte
	mode  int
}

func observeTree(root string) map[string]treeEntry {
	found := map[string]treeEntry{}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return found
	}
	var walk func(string)
	walk = func(directory string) {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			path := filepath.Join(directory, entry.Name())
			relative, relErr := filepath.Rel(root, path)
			if relErr != nil {
				continue
			}
			relative = filepath.ToSlash(relative)
			info, infoErr := os.Lstat(path)
			if infoErr != nil {
				continue
			}
			mode := int(info.Mode().Perm())
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				target, _ := os.Readlink(path)
				found[relative] = treeEntry{[]byte("symlink:" + target), mode}
			case info.IsDir():
				found[relative+"/"] = treeEntry{[]byte{}, mode}
				walk(path)
			case info.Mode().IsRegular():
				body, _ := os.ReadFile(path)
				found[relative] = treeEntry{body, mode}
			}
		}
	}
	walk(root)
	return found
}

func frozenBytes(raw []byte, workspace string) []byte {
	prefixes := map[string]bool{workspace: true}
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		prefixes[resolved] = true
	}
	for prefix := range prefixes {
		if prefix != "" {
			raw = bytes.ReplaceAll(raw, []byte(prefix), []byte("<WS>"))
		}
	}
	return raw
}

func frozenLine(stderr, workspace string) *string {
	lines := strings.Split(stderr, "\n")
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		empty := ""
		return &empty
	}
	line := lines[0]
	prefixes := map[string]bool{workspace: true}
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		prefixes[resolved] = true
	}
	for prefix := range prefixes {
		if prefix != "" {
			line = strings.ReplaceAll(line, prefix, "<WS>")
		}
	}
	line = frozenTargetPattern.ReplaceAllString(line, frozenTarget)
	return &line
}

func frozenTree(root, workspace string) map[string][2]string {
	found := map[string][2]string{}
	for name, entry := range observeTree(root) {
		if name == "Dockerfile" {
			continue
		}
		digest := "dir"
		if !strings.HasSuffix(name, "/") {
			digest = goplsfixture.SHA256Hex(frozenBytes(entry.bytes, workspace))
		}
		found[name] = [2]string{digest, fmt.Sprintf("%04o", entry.mode)}
	}
	return found
}

func frozenTreeDifference(observed, frozen map[string][2]string) string {
	names := map[string]bool{}
	for name := range observed {
		names[name] = true
	}
	for name := range frozen {
		names[name] = true
	}
	keys := make([]string, 0, len(names))
	for name := range names {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	problems := []string{}
	for _, name := range keys {
		value, inObserved := observed[name]
		frozenValue, inFrozen := frozen[name]
		switch {
		case !inFrozen:
			problems = append(problems, name+" only in the run")
		case !inObserved:
			problems = append(problems, name+" only in frozen-stage.json")
		case value != frozenValue:
			problems = append(problems, fmt.Sprintf("%s: run %v frozen %v", name, value, frozenValue))
		}
		if len(problems) >= 6 {
			problems = append(problems, "...")
			break
		}
	}
	return strings.Join(problems, "; ")
}

func loadFrozenStage(path string, fail *failures) map[string]frozenStageEntry {
	document := map[string]frozenStageEntry{}
	body, err := os.ReadFile(path)
	if err != nil {
		fail.check("frozen-stage.json is an object of case observations", false, path)
		return document
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || len(raw) == 0 {
		fail.check("frozen-stage.json is an object of case observations", false, path)
		return document
	}
	fail.check("frozen-stage.json is an object of case observations", true, "")
	for name, entryRaw := range raw {
		entry, shape := decodeStageEntry(entryRaw)
		fail.check(fmt.Sprintf("frozen-stage.json entry %q has the frozen shape", name), shape,
			string(entryRaw))
		if shape {
			document[name] = entry
		}
	}
	return document
}

func decodeStageEntry(raw json.RawMessage) (frozenStageEntry, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return frozenStageEntry{}, false
	}
	statusRaw, hasStatus := fields["status"]
	refusalRaw, hasRefusal := fields["refusal_line"]
	treeRaw, hasTree := fields["tree"]
	modulesRaw, hasModules := fields["module_objects"]
	if !hasStatus || !hasRefusal || !hasTree || !hasModules {
		return frozenStageEntry{}, false
	}
	var status int
	if err := json.Unmarshal(statusRaw, &status); err != nil {
		return frozenStageEntry{}, false
	}
	var refusalLine *string
	if string(refusalRaw) != "null" {
		var value string
		if err := json.Unmarshal(refusalRaw, &value); err != nil {
			return frozenStageEntry{}, false
		}
		refusalLine = &value
	}
	var tree map[string][2]string
	if string(treeRaw) != "null" {
		if err := json.Unmarshal(treeRaw, &tree); err != nil {
			return frozenStageEntry{}, false
		}
		if tree == nil {
			return frozenStageEntry{}, false
		}
	}
	var modules []string
	if string(modulesRaw) != "null" {
		if err := json.Unmarshal(modulesRaw, &modules); err != nil {
			return frozenStageEntry{}, false
		}
	}
	return frozenStageEntry{Status: status, RefusalLine: refusalLine, Tree: tree, ModuleObjects: modules}, true
}

func assertFrozen(fail *failures, document map[string]frozenStageEntry, c *stageCase, workspace string,
	status int, stderr string, paths []string, out string) int {
	frozen, ok := document[c.name]
	if !fail.check(fmt.Sprintf("frozen-stage.json has no entry for %q", c.name), ok, "") {
		return 0
	}
	compared := 1
	fail.check(c.name+": the status is the frozen status", status == frozen.Status,
		fmt.Sprintf("%d, frozen %d", status, frozen.Status))
	compared++
	var observedLine *string
	if status != 0 {
		observedLine = frozenLine(stderr, workspace)
	}
	sameLine := (observedLine == nil && frozen.RefusalLine == nil) ||
		(observedLine != nil && frozen.RefusalLine != nil && *observedLine == *frozen.RefusalLine)
	fail.check(c.name+": the refusal line is the frozen line", sameLine,
		fmt.Sprintf("%v, frozen %v", observedLine, frozen.RefusalLine))
	if observedLine != nil && frozenTargetPattern.MatchString(stderr) {
		hasToken := frozen.RefusalLine != nil && strings.Contains(*frozen.RefusalLine, frozenTarget)
		fail.check(c.name+": the frozen refusal line carries the platform token", hasToken,
			fmt.Sprintf("%v", frozen.RefusalLine))
	}
	if frozen.Tree != nil {
		observed := frozenTree(out, workspace)
		fail.check(c.name+": the staged tree is the frozen tree",
			mapsEqual(observed, frozen.Tree), frozenTreeDifference(observed, frozen.Tree))
		compared += len(frozen.Tree)
	}
	if frozen.ModuleObjects != nil {
		observed := moduleRequests(paths)
		fail.check(c.name+": the module objects are the frozen objects",
			strings.Join(observed, "\n") == strings.Join(frozen.ModuleObjects, "\n"),
			fmt.Sprintf("%v, frozen %v", observed, frozen.ModuleObjects))
		compared++
	}
	return compared
}

func mapsEqual(a, b map[string][2]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func dockerfileExpectation(fail *failures, c *stageCase, out, repoRoot string) int {
	path := filepath.Join(out, "Dockerfile")
	staged, err := os.ReadFile(path)
	if err != nil {
		staged = nil
	}
	source, readErr := os.ReadFile(filepath.Join(repoRoot, "examples", "layers", "go-dev", "Dockerfile"))
	if readErr != nil {
		panic(readErr)
	}
	expectedLines := [][]byte{}
	for _, line := range bytes.Split(source, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("ARG GOPLS_VERSION=")) {
			expectedLines = append(expectedLines, []byte("ARG GOPLS_VERSION="+c.release))
		} else {
			expectedLines = append(expectedLines, line)
		}
	}
	expected := bytes.Join(expectedLines, []byte("\n"))
	size := "absent"
	if staged != nil {
		size = fmt.Sprintf("%dB", len(staged))
	}
	fail.check(fmt.Sprintf("%s: the staged Dockerfile is the input with only ARG GOPLS_VERSION=%s",
		c.name, c.release), bytes.Equal(staged, expected),
		fmt.Sprintf("staged %s, expected %dB", size, len(expected)))
	return 1
}

func copyTree(source, destination string) {
	entries, err := os.ReadDir(source)
	if err != nil {
		panic(err)
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		panic(err)
	}
	for _, entry := range entries {
		src := filepath.Join(source, entry.Name())
		dst := filepath.Join(destination, entry.Name())
		if entry.IsDir() {
			copyTree(src, dst)
			continue
		}
		body, err := os.ReadFile(src)
		if err != nil {
			panic(err)
		}
		info, _ := entry.Info()
		mode := os.FileMode(0o644)
		if info != nil {
			mode = info.Mode().Perm()
		}
		if err := os.WriteFile(dst, body, mode); err != nil {
			panic(err)
		}
	}
}

func runCase(fail *failures, document map[string]frozenStageEntry, repoRoot string, fixture *goplsfixture.Fixture,
	c *stageCase, goRoot, workspace string) (int, int) {
	slug := strings.NewReplacer(" ", "-", "/", "-").Replace(c.name)
	root := filepath.Join(workspace, "cases", slug)
	if err := os.MkdirAll(root, 0o755); err != nil {
		panic(err)
	}
	out := filepath.Join(root, "out")
	current := c.current
	if current == "" {
		current = filepath.Join(root, "no-current")
	}
	if c.outExists {
		_ = os.MkdirAll(out, 0o755)
	}
	arguments := c.arguments(current, out)
	fixture.Proxy.ClearRequests()
	if c.withhold != nil {
		fixture.Proxy.Withhold(c.withhold[0], c.withhold[1], c.withhold[2])
	}
	dockerfile := filepath.Join(repoRoot, "examples", "layers", "go-dev", "Dockerfile")
	goStatus, _, goStderr := goStage(repoRoot, fixture.Writer, fixture, goRoot,
		append(arguments, "--dockerfile", dockerfile), c.ci, true)
	goPaths := fixture.Proxy.RequestedPaths()
	goRequests := len(goPaths)
	if c.withhold != nil {
		fixture.Proxy.ClearFault(c.withhold[0], c.withhold[1], c.withhold[2])
	}
	compared := assertFrozen(fail, document, c, workspace, goStatus, goStderr, goPaths, out)
	if c.expect == "accept" {
		fail.check(c.name+": the stager accepted", goStatus == 0,
			fmt.Sprintf("go %d\ngo stderr:\n%s", goStatus, tail(goStderr, 900)))
		fail.check(c.name+": the stager made requests", goRequests > 0,
			"the recorder saw nothing: an empty request log is not evidence")
	}
	if c.expect == "refuse" {
		fail.check(c.name+": the stager refused non-zero", goStatus != 0, fmt.Sprintf("go %d", goStatus))
	}
	forbidden := stagingForbidden(goPaths)
	c.requestDecided++
	if c.expectForbidden {
		hasToolchain := false
		for _, path := range goPaths {
			if strings.HasPrefix(path, "/golang.org/toolchain") {
				hasToolchain = true
			}
		}
		fail.check(c.name+": the run asked for the toolchain module", hasToolchain, preview(goPaths))
		fail.check(c.name+": the toolchain request is on the forbidden list", len(forbidden) > 0, preview(goPaths))
	} else {
		for _, path := range forbidden {
			fail.check(c.name+": the run made a forbidden request", false, path)
		}
	}
	if c.expect == "ci" {
		fail.check(c.name+": CI is refused with status 2", goStatus == 2, fmt.Sprintf("%d", goStatus))
		fail.check(c.name+": the CI refusal made no request", goRequests == 0, fmt.Sprintf("%d", goRequests))
	}
	if c.outExists {
		fail.check(c.name+": nothing was written into the existing --out", len(observeTree(out)) == 0,
			"a run wrote into an existing --out")
	}
	if goStatus == 0 || c.name == retaining {
		compared += dockerfileExpectation(fail, c, out, repoRoot)
	}
	return compared, goStatus
}

func preview(paths []string) string {
	if len(paths) > 4 {
		return fmt.Sprintf("%v", paths[:4])
	}
	return fmt.Sprintf("%v", paths)
}

func tail(value string, count int) string {
	if len(value) <= count {
		return value
	}
	return value[len(value)-count:]
}

func requestRuleControl(fail *failures) int {
	expectations := []struct {
		path      string
		forbidden bool
	}{
		{"/sumdb/lookup/example.test/dep@v1.0.0", true},
		{"/golang.org/toolchain/@v/v0.0.1-go1.28.0.darwin-arm64.info", true},
		{"/example.test/dep/@latest", true},
		{"/example.test/dep/@v/list", false},
		{"/example.test/dep/@v/v1.0.0.zip", false},
	}
	for _, entry := range expectations {
		got := len(stagingForbidden([]string{entry.path})) > 0
		fail.check(fmt.Sprintf("the request rule reports %q correctly", entry.path), got == entry.forbidden, entry.path)
	}
	return len(expectations)
}

func corpus(repoRoot string, fixture *goplsfixture.Fixture, workspace string) []*stageCase {
	adopted, err := fixture.Stage(goplsfixture.StageOptions{Gopls: "v0.0.1", Name: "adopted"})
	if err != nil {
		panic(err)
	}
	partial := filepath.Join(workspace, "partial")
	copyTree(adopted, partial)
	_ = os.Remove(filepath.Join(partial, "pin.json"))
	review := func(on, reviewer string) *[2]string { return &[2]string{on, reviewer} }
	pinned := goplsfixture.PinnedGo
	return []*stageCase{
		{name: "first adoption with a dated review", release: "v0.0.1",
			review: review(goplsfixture.ReviewedOn, goplsfixture.Reviewer), compiler: pinned},
		{name: "a rerun of the committed release carries the review", release: "v0.0.1", current: adopted, compiler: pinned},
		{name: "a graph change without a review retains a proposal", release: "v0.0.3", current: adopted, expect: "refuse", compiler: pinned},
		{name: "a graph change with a dated review", release: "v0.0.3", current: adopted,
			review: review("2026-02-03", "second-reviewer"), compiler: pinned},
		{name: "the adoption restriction refuses an unknown leaf", release: "v0.0.2", current: adopted,
			review: review("2026-02-04", "second-reviewer"), expect: "refuse", compiler: pinned},
		{name: "a module without a root notice is an unreviewed layout", release: "v0.0.5", current: adopted,
			review: review("2026-02-05", "second-reviewer"), expect: "refuse", compiler: pinned},
		{name: "a module whose only notice is nested is an unreviewed layout", release: "v0.0.6", current: adopted,
			review: review("2026-02-05", "second-reviewer"), expect: "refuse", compiler: pinned},
		{name: "the signature inventory refuses a version it has not seen", release: "v0.0.7", current: adopted,
			review: review("2026-02-06", "second-reviewer"), expect: "refuse", compiler: pinned},
		{name: "a withheld module object fails resolution", release: "v0.0.3", current: adopted,
			review:   review("2026-02-03", "second-reviewer"),
			withhold: &[3]string{goplsfixture.Leaf, "v1.0.0", "zip"}, expect: "refuse", compiler: pinned},
		{name: "partial pinned state is refused", release: "v0.0.1", current: partial,
			review: review(goplsfixture.ReviewedOn, goplsfixture.Reviewer), expect: "refuse", compiler: pinned},
		{name: "an existing --out is refused", release: "v0.0.1", outExists: true,
			review: review(goplsfixture.ReviewedOn, goplsfixture.Reviewer), expect: "refuse", compiler: pinned},
		{name: "CI refuses before any child", release: "v0.0.1", ci: true, expect: "ci", compiler: pinned},
		{name: "a compiler the host does not have asks for its toolchain", release: "v0.0.1",
			compiler: "1.28.0", expect: "refuse", expectForbidden: true},
	}
}

func deterministicReproduction(fail *failures, repoRoot string, fixture *goplsfixture.Fixture,
	goRoot, workspace string) int {
	compared := 0
	trees := []map[string]treeEntry{}
	for _, run := range []string{"first", "second"} {
		out := filepath.Join(workspace, "deterministic", run)
		arguments := []string{"--gopls", "v0.0.1", "--go", goplsfixture.PinnedGo,
			"--current", filepath.Join(workspace, "no-current"), "--out", out,
			"--dockerfile", filepath.Join(repoRoot, "examples", "layers", "go-dev", "Dockerfile"),
			"--review-determination", goplsfixture.ReviewedOn, "--reviewer", goplsfixture.Reviewer}
		status, _, stderr := goStage(repoRoot, fixture.Writer, fixture, goRoot, arguments, false, true)
		fail.check("deterministic "+run+" run accepted", status == 0, tail(stderr, 600))
		trees = append(trees, observeTree(out))
	}
	first, second := trees[0], trees[1]
	fail.check("a deterministic reproduction wrote something", len(first) > 0, "nothing was written")
	names := map[string]bool{}
	for name := range first {
		names[name] = true
	}
	for name := range second {
		names[name] = true
	}
	keys := make([]string, 0, len(names))
	for name := range names {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		one, inFirst := first[name]
		two, inSecond := second[name]
		if !inFirst || !inSecond {
			fail.check("deterministic: "+name+" appears in only one run", false, name)
			continue
		}
		compared++
		fail.check("deterministic: "+name+" bytes differ between runs", bytes.Equal(one.bytes, two.bytes), "")
		fail.check("deterministic: "+name+" mode differs between runs", one.mode == two.mode, "")
	}
	for _, name := range []string{goModFileS, goSumFileS, rootEvidenceS, pinFileS, licenseFileS} {
		_, ok := first["gopls-closure/"+name]
		fail.check("deterministic: the staged set carries "+name, ok, "")
	}
	_, hasDockerfile := first["Dockerfile"]
	fail.check("deterministic: the staged set carries the Dockerfile", hasDockerfile, "")
	return compared
}

const (
	goModFileS    = "go.mod"
	goSumFileS    = "go.sum"
	rootEvidenceS = "gopls.go.mod"
	pinFileS      = "pin.json"
	licenseFileS  = "THIRD_PARTY_LICENSES"
)

func buildShipped(repoRoot, goRoot, workspace string) string {
	target := filepath.Join(workspace, "bin", "avm-pin")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		panic(err)
	}
	env := goplsfixture.MergeEnv(map[string]string{
		"GOFLAGS": "-mod=vendor", "GOPROXY": "off", "GOTOOLCHAIN": "auto",
		"CGO_ENABLED": "0",
	})
	result, err := goplsfixture.Run([]string{"go", "build", "-trimpath", "-buildvcs=false",
		"-o", target, "./cmd/avm-pin"}, goplsfixture.Options{
		Dir: repoRoot, Env: env, Timeout: 30 * time.Minute})
	if err != nil || result.Status != 0 {
		panic(fmt.Sprintf("cannot build shipped avm-pin: %v\n%s%s", err, result.Stderr, result.Stdout))
	}
	return target
}

func sameRelease(fail *failures, repoRoot, goRoot, workspace string) int {
	shipped := buildShipped(repoRoot, goRoot, workspace)
	dataDir := filepath.Join(repoRoot, "examples", "layers", "go-dev", "data", "gopls-closure")
	document := goplsfixture.ReadPinDocument(dataDir)
	release := document["gopls"].(string)
	compiler := document["go"].(string)
	root := filepath.Join(envOr("TMPDIR", "/tmp"), fmt.Sprintf("gopls-stage-same-release.%d", os.Getpid()))
	goplsfixture.RemoveTree(root)
	if err := os.MkdirAll(root, 0o755); err != nil {
		panic(err)
	}
	out := filepath.Join(root, "staged")
	dockerfile := filepath.Join(repoRoot, "examples", "layers", "go-dev", "Dockerfile")
	status, stdout, stderr := goStage(repoRoot, shipped, nil, goRoot,
		[]string{"--gopls", release, "--go", compiler, "--current", dataDir, "--out", out,
			"--dockerfile", dockerfile}, false, false)
	compared := 0
	fail.check("same release: accepted", status == 0, tail(stderr, 900))
	if status != 0 {
		return compared
	}
	for _, name := range []string{goModFileS, goSumFileS, rootEvidenceS, pinFileS, licenseFileS} {
		compared++
		staged, err := os.ReadFile(filepath.Join(out, "gopls-closure", name))
		committed, committedErr := os.ReadFile(filepath.Join(dataDir, name))
		fail.check(fmt.Sprintf("same release: %s differs from the committed bytes", name),
			err == nil && committedErr == nil && bytes.Equal(staged, committed), "")
	}
	compared++
	stagedDockerfile, err := os.ReadFile(filepath.Join(out, "Dockerfile"))
	committedDockerfile, committedErr := os.ReadFile(dockerfile)
	fail.check("same release: the Dockerfile differs from the committed file",
		err == nil && committedErr == nil && bytes.Equal(stagedDockerfile, committedDockerfile), "")
	fail.check("same release: the run carried the committed review",
		strings.Contains(stdout, "carried=True"), tail(stdout, 600))
	return compared
}

func TestStageParity(t *testing.T) {
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	goRoot, err := goplsfixture.GoRoot(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(goplsfixture.FrozenLine)
	fail := &failures{}
	frozenPath := filepath.Join(repoRoot, "script", "test", "fixtures", "gopls-closure", "frozen-stage.json")
	document := loadFrozenStage(frozenPath, fail)

	// Owner ruling G2: the import register runs before any fixture child is built.
	register, regErr := goplsfixture.Run(
		[]string{"go", "test", "-count=1", "-run", "TestImportsAreReviewed|TestImportBoundaryControls", "."},
		goplsfixture.Options{Dir: filepath.Join(repoRoot, "examples", "layers", "rust-dev", "helper"),
			Env:     goplsfixture.MergeEnv(map[string]string{"GOFLAGS": "-mod=vendor", "GOPROXY": "off", "GOTOOLCHAIN": "auto"}),
			Timeout: 10 * time.Minute})
	if regErr != nil || register.Status != 0 {
		t.Fatalf("gopls-stage-parity: the guarded-import register refused this tree; no fixture child was built:\n%s%s",
			register.Stdout, register.Stderr)
	}

	workspace := filepath.Join(envOr("TMPDIR", "/tmp"), fmt.Sprintf("gopls-stage-parity.%d", os.Getpid()))
	goplsfixture.RemoveTree(workspace)
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := envOr("GOPLS_STAGE_KEEP", "") != ""
	if !keep {
		defer goplsfixture.RemoveTree(workspace)
	}
	writer, err := goplsfixture.BuildFixtureWriter(goRoot)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := goplsfixture.Build(filepath.Join(workspace, "fixture"), goRoot, writer)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Proxy.Close()
	if envOr("GOPLS_STAGE_SAME_RELEASE", "") == "1" {
		sameRelease(fail, repoRoot, goRoot, workspace)
	}

	comparisons := 0
	counts := map[string]int{}
	cases := corpus(repoRoot, fixture, workspace)
	declared := map[string]bool{}
	for _, c := range cases {
		if declared[c.name] {
			t.Fatalf("duplicate stage case name: %s", c.name)
		}
		declared[c.name] = true
	}
	counts["cases"] = len(cases)
	frozenNames := map[string]bool{}
	for name := range document {
		frozenNames[name] = true
	}
	for name := range frozenNames {
		if !declared[name] {
			fail.check("every frozen entry is a declared case", false, name)
		}
	}
	for name := range declared {
		if !frozenNames[name] {
			fail.check("every declared case has a frozen entry", false, name)
		}
	}
	for _, c := range cases {
		compared, status := runCase(fail, document, repoRoot, fixture, c, goRoot, workspace)
		comparisons += compared
		if status == 0 {
			counts["accepted"]++
		} else {
			counts["refused"]++
		}
	}
	counts["request rule control"] = requestRuleControl(fail)
	decisions := 0
	for _, c := range cases {
		decisions += c.requestDecided
	}
	counts["request decisions"] = decisions
	fail.check("the request rule was decided once per case", decisions == len(cases),
		fmt.Sprintf("%d decisions for %d cases", decisions, len(cases)))
	counts["deterministic files"] = deterministicReproduction(fail, repoRoot, fixture, goRoot, workspace)
	counts["frozen comparisons"] = comparisons

	for _, family := range stageFamilies {
		line := fmt.Sprintf("family '%s': %d, floor %d", family.name, counts[family.name], family.floor)
		fmt.Println(line)
		if counts[family.name] < family.floor || counts[family.name] == 0 {
			fail.items = append(fail.items, line)
		}
	}
	if len(fail.items) > 0 {
		for _, failure := range fail.items {
			fmt.Fprintln(os.Stderr, "gopls-stage-parity: "+failure)
		}
		t.Fatalf("gopls-stage-parity: %d failure(s)", len(fail.items))
	}
	fmt.Printf("gopls-stage-parity: %d cases, %d accepted, %d refused, %d frozen comparisons, all closed\n",
		len(cases), counts["accepted"], counts["refused"], comparisons)
}

const partialRunAcknowledgement = "AGENT_VM_GOPLS_STAGE_ALLOW_PARTIAL_RUN"

func TestMain(m *testing.M) {
	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		filtered = selected.Value.String() != "" && selected.Value.String() != ".*"
	}
	if filtered && os.Getenv(partialRunAcknowledgement) != "1" {
		fmt.Fprintf(os.Stderr,
			"goplsstage: -run selected a subset, so the case floor was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			partialRunAcknowledgement)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
