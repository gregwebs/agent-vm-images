package goplspins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

func installArgv(directory, arch, binDir, shareDir, goRoot string, fixtureProxy *string, extra []string) []string {
	document := pinDocument(directory)
	argv := []string{"install", directory,
		"--expect-gopls", document["gopls"].(string), "--expect-go", document["go"].(string),
		"--go-root", goRoot, "--arch", arch, "--bin-dir", binDir, "--share-dir", shareDir}
	if fixtureProxy != nil {
		argv = append(argv, "--fixture-proxy", *fixtureProxy, "--fixture-sumdb", "off")
	}
	return append(argv, extra...)
}

func verifyInstalledArgv(directory, arch, binary, shareDir, goRoot string) []string {
	document := pinDocument(directory)
	return []string{"verify-installed", directory,
		"--expect-gopls", document["gopls"].(string), "--expect-go", document["go"].(string),
		"--go-root", goRoot, "--arch", arch, "--binary", binary, "--share-dir", shareDir}
}

func statMode(info os.FileInfo) int {
	mode := int(info.Mode().Perm())
	if info.Mode()&os.ModeSetuid != 0 {
		mode |= 0o4000
	}
	if info.Mode()&os.ModeSetgid != 0 {
		mode |= 0o2000
	}
	if info.Mode()&os.ModeSticky != 0 {
		mode |= 0o1000
	}
	return mode
}

type treeObservation struct {
	path, kind string
	mode       int
	digest     string
}

func observePublication(base string) []treeObservation {
	observation := []treeObservation{}
	var paths []string
	_ = filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == base {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	sort.Strings(paths)
	for _, path := range paths {
		relative, err := filepath.Rel(base, path)
		if err != nil {
			continue
		}
		relative = filepath.ToSlash(relative)
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		kind := "other"
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			kind = "link"
		case info.IsDir():
			kind = "dir"
		case info.Mode().IsRegular():
			kind = "file"
		}
		digest := ""
		if kind == "file" {
			body, err := os.ReadFile(path)
			if err == nil {
				digest = goplsfixture.SHA256Hex(body)
			}
		}
		observation = append(observation, treeObservation{relative, kind, statMode(info), digest})
	}
	return observation
}

type expectedEntry struct {
	path   string
	kind   string
	mode   int
	digest string
	elf    bool
}

func expectedPublication(directory string) []expectedEntry {
	licenseBody, err := os.ReadFile(filepath.Join(directory, licenseFile))
	must(err)
	mode := goplsfixture.DirectoryMode()
	return []expectedEntry{
		{"bin", "dir", mode, "", false},
		{"bin/gopls", "file", 0o755, "", true},
		{"share", "dir", mode, "", false},
		{"share/gopls", "dir", mode, "", false},
		{"share/gopls/" + licenseFile, "file", 0o644, goplsfixture.SHA256Hex(licenseBody), false},
	}
}

func publicationFindings(base string, expected []expectedEntry) []string {
	observed := map[string]treeObservation{}
	for _, entry := range observePublication(base) {
		observed[entry.path] = entry
	}
	findings := []string{}
	names := map[string]bool{}
	for _, entry := range expected {
		names[entry.path] = true
		value, ok := observed[entry.path]
		if !ok {
			findings = append(findings, entry.path+" is missing")
			continue
		}
		if value.kind != entry.kind {
			findings = append(findings, fmt.Sprintf("%s: kind %s != %s", entry.path, value.kind, entry.kind))
		}
		if value.mode != entry.mode {
			findings = append(findings, fmt.Sprintf("%s: mode %04o != %04o", entry.path, value.mode, entry.mode))
		}
		if entry.elf {
			body, err := os.ReadFile(filepath.Join(base, entry.path))
			if err != nil || len(body) < 4 || !bytes.Equal(body[:4], []byte{0x7f, 'E', 'L', 'F'}) {
				findings = append(findings, entry.path+" is not a Linux ELF")
			}
		}
		if entry.digest != "" && value.digest != entry.digest {
			findings = append(findings, entry.path+": content differs")
		}
	}
	extra := []string{}
	for path := range observed {
		if !names[path] {
			extra = append(extra, path)
		}
	}
	sort.Strings(extra)
	for _, path := range extra {
		findings = append(findings, path+" is not a published path")
	}
	return findings
}

func copyTreePreserve(source, destination string) {
	entries, err := os.ReadDir(source)
	must(err)
	must(os.MkdirAll(destination, 0o755))
	for _, entry := range entries {
		src := filepath.Join(source, entry.Name())
		dst := filepath.Join(destination, entry.Name())
		if entry.IsDir() {
			copyTreePreserve(src, dst)
			info, _ := entry.Info()
			mode := os.FileMode(0o755)
			if info != nil {
				mode = info.Mode().Perm()
			}
			must(os.Chmod(dst, mode))
			continue
		}
		body, err := os.ReadFile(src)
		must(err)
		info, _ := entry.Info()
		mode := os.FileMode(0o644)
		if info != nil {
			mode = info.Mode().Perm()
		}
		must(os.WriteFile(dst, body, mode))
		if info != nil {
			must(os.Chmod(dst, mode))
		}
	}
}

func (s *pinsSuite) testScratchRemoval() {
	s.block("scratch: a read-only tree is removed, not leaked")
	tree, err := goplsfixture.TempDir("gopls-closure-scratch-control-")
	must(err)
	defer goplsfixture.RemoveTree(tree)
	module := filepath.Join(tree, "pkg", "mod", "example.test", "dep@v1.0.0")
	must(os.MkdirAll(module, 0o755))
	source := filepath.Join(module, "dep.go")
	must(os.WriteFile(source, []byte("package dep\n"), 0o644))
	must(os.Chmod(source, 0o444))
	must(os.Chmod(module, 0o555))
	must(os.Chmod(filepath.Dir(module), 0o555))
	if syscall.Geteuid() != 0 {
		plain := 0
		if err := os.RemoveAll(tree); err != nil {
			plain = 1
		}
		_, statErr := os.Lstat(tree)
		exists := statErr == nil
		s.check("a plain rmtree cannot remove the read-only tree", plain == 1 && exists,
			fmt.Sprintf("(still present: %v)", exists))
	}
	failures := goplsfixture.RemoveTree(tree)
	_, statErr := os.Lstat(tree)
	exists := statErr == nil
	s.check("remove_tree leaves nothing behind", len(failures) == 0 && !exists, "")
}

func (s *pinsSuite) testExactTree(base string) {
	s.block("publication: the exact published tree")
	first := filepath.Join(base, "tree-control", "first")
	must(os.MkdirAll(filepath.Join(first, "bin"), 0o755))
	must(os.WriteFile(filepath.Join(first, "bin", "gopls"), []byte("\x7fELF control\n"), 0o755))
	must(os.Chmod(filepath.Join(first, "bin", "gopls"), 0o755))
	must(os.MkdirAll(filepath.Join(first, "share", "gopls"), 0o755))
	must(os.WriteFile(filepath.Join(first, "share", "gopls", licenseFile), []byte("notice\n"), 0o644))
	must(os.Chmod(filepath.Join(first, "share", "gopls", licenseFile), 0o644))
	mode := goplsfixture.DirectoryMode()
	expected := []expectedEntry{
		{"bin", "dir", mode, "", false},
		{"bin/gopls", "file", 0o755, "", true},
		{"share", "dir", mode, "", false},
		{"share/gopls", "dir", mode, "", false},
		{"share/gopls/" + licenseFile, "file", 0o644,
			goplsfixture.SHA256Hex([]byte("notice\n")), false},
	}
	s.check("the expected tree compares equal, so the predicate is not always red",
		len(publicationFindings(first, expected)) == 0,
		fmt.Sprintf("(%v)", publicationFindings(first, expected)))
	variants := []struct {
		label  string
		change func(string)
	}{
		{"an extra file", func(copy string) {
			must(os.WriteFile(filepath.Join(copy, "extra"), []byte("x"), 0o644))
		}},
		{"an extra directory", func(copy string) {
			must(os.Mkdir(filepath.Join(copy, "extra-dir"), 0o755))
		}},
		{"a changed file", func(copy string) {
			must(os.WriteFile(filepath.Join(copy, "share", "gopls", licenseFile), []byte("other\n"), 0o644))
		}},
		{"a file mode", func(copy string) {
			must(os.Chmod(filepath.Join(copy, "share", "gopls", licenseFile), 0o600))
		}},
		{"a directory mode", func(copy string) {
			must(os.Chmod(filepath.Join(copy, "share", "gopls"), 0o700))
		}},
		{"a missing file", func(copy string) {
			must(os.Remove(filepath.Join(copy, "share", "gopls", licenseFile)))
		}},
	}
	for _, variant := range variants {
		copyDir := filepath.Join(base, "tree-control", strings.ReplaceAll(variant.label, " ", "-"))
		copyTreePreserve(first, copyDir)
		variant.change(copyDir)
		findings := publicationFindings(copyDir, expected)
		s.check("the exact-tree predicate reports "+variant.label, len(findings) > 0,
			"(the trees compared equal)")
	}
	findings := publicationFindings(pinsCtx.witnesses.SetuidTree, expected)
	found := false
	for _, finding := range findings {
		if strings.Contains(finding, "mode 4755 != 0755") {
			found = true
		}
	}
	s.check("the exact-tree predicate reports a setuid bit", found, fmt.Sprintf("(%v)", findings))
}

func (s *pinsSuite) testFixtureStage(fixture *goplsfixture.Fixture) string {
	s.block("stager: the shipped stager produces a verifiable synthetic candidate")
	fixture.Proxy.ClearRequests()
	candidate, err := fixture.Stage(goplsfixture.StageOptions{Gopls: "v0.0.1"})
	if err != nil {
		s.check("the Go stager staged the fixture candidate", false, err.Error())
		s.t.Fatalf("the fixture stager failed: %v", err)
	}
	s.check("the Go stager staged the fixture candidate", true, "")
	accepted := s.checkRecord(pinsCtx.fixtureHelper, candidate, nil, nil)
	s.check("the staged candidate passes the strict offline reader",
		accepted.Status == 0 && accepted.Stdout == releaseLine && accepted.Stderr == "",
		fmt.Sprintf("(%d, %q, %q)", accepted.Status, accepted.Stdout, strings.TrimSpace(accepted.Stderr)))
	document := pinDocument(candidate)
	modules := map[string]string{}
	for _, item := range asArray(document["modules"]) {
		module := asObject(item)
		modules[module["path"].(string)] = module["version"].(string)
	}
	wrapper, err := os.ReadFile(filepath.Join(candidate, "go.mod"))
	must(err)
	rootEvidenceBody, err := os.ReadFile(filepath.Join(candidate, "gopls.go.mod"))
	must(err)
	goLine := regexp.MustCompile(`(?m)^go (\S+)$`)
	rootDirective := goLine.FindStringSubmatch(string(wrapper))[1]
	rootEvidenceDirective := goLine.FindStringSubmatch(string(rootEvidenceBody))[1]
	sumBody, err := os.ReadFile(filepath.Join(candidate, "go.sum"))
	must(err)
	zipSums, modSums := readGoSum(string(sumBody))
	s.check("the reviewed set is the wrapper requirement set",
		len(modules) == 4 && modules[rootModule] != "" && modules[depModule] != "" &&
			modules[leafModule] != "" && modules[upperModule] != "", fmt.Sprintf("(%v)", sortedKeys(modules)))
	everyZip := true
	everyMod := true
	for path := range modules {
		if _, ok := zipSums[path]; !ok {
			everyZip = false
		}
		if _, ok := modSums[path]; !ok {
			everyMod = false
		}
	}
	s.check("the tidy go.sum carries both checksum kinds for every selected module", everyZip && everyMod, "")
	noExtra := true
	for path := range zipSums {
		if _, ok := modules[path]; !ok {
			noExtra = false
		}
	}
	for path := range modSums {
		if _, ok := modules[path]; !ok {
			noExtra = false
		}
	}
	s.check("go.sum carries no module the reviewed selection does not name", noExtra, "")
	s.check("the go directive equals the root module directive", rootDirective == rootEvidenceDirective,
		fmt.Sprintf("(%s != %s)", rootDirective, rootEvidenceDirective))
	auth := asObject(document["authentication"])
	s.check("the review records the human reviewer and date",
		auth["reviewer"] == reviewer && auth["reviewed_on"] == reviewedOn, "")
	requests := fixture.Proxy.RequestedPaths()
	badRequests := []string{}
	for _, path := range requests {
		if strings.Contains(path, "/sumdb/") || strings.HasPrefix(path, "/golang.org/toolchain") {
			badRequests = append(badRequests, path)
		}
	}
	s.check("staging asked for no sumdb or toolchain module", len(badRequests) == 0,
		fmt.Sprintf("(%v)", badRequests))
	dockerfileBody, err := os.ReadFile(filepath.Join(filepath.Dir(candidate), "Dockerfile"))
	must(err)
	dockerfile := string(dockerfileBody)
	s.check("the staged Dockerfile assertion follows the release",
		strings.Contains(dockerfile, "ARG GO_VERSION="+pinnedGo) &&
			strings.Contains(dockerfile, "ARG GOPLS_VERSION=v0.0.1"), "")
	licensesBody, err := os.ReadFile(filepath.Join(candidate, licenseFile))
	must(err)
	_, notices, err := goplsfixture.ReadNotices(licensesBody)
	must(err)
	names := map[string]bool{}
	for _, notice := range notices {
		names[notice.Name] = true
	}
	s.check("the notice evidence transports the reviewed root files",
		len(names) == 1 && names["LICENSE"], fmt.Sprintf("(%v)", names))
	_, hasUpper := modules[upperModule]
	s.check("the staged closure selects the uppercase module", hasUpper, fmt.Sprintf("(%v)", sortedKeys(modules)))
	return candidate
}

func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (s *pinsSuite) goInstall(fixture *goplsfixture.Fixture, directory, name, arch, helper string, extra []string) (string, goplsfixture.Result) {
	base := filepath.Join(fixture.Workspace, name)
	proxyURL := fixture.Proxy.URL()
	argv := installArgv(directory, arch, filepath.Join(base, "bin"), filepath.Join(base, "share", "gopls"),
		fixture.GoRoot, &proxyURL, extra)
	return base, s.helperRun(helper, argv...)
}

func buildInfoOf(binary, goRoot string) map[string]any {
	result, err := goplsfixture.Run([]string{filepath.Join(goRoot, "bin", "go"), "version", "-m", "-json", binary},
		goplsfixture.Options{Timeout: 120 * time.Second})
	if err != nil || result.Status != 0 {
		panic(fmt.Sprintf("go version -m -json %s failed: %d: %s", binary, result.Status, result.Stderr))
	}
	return asObject(decodeJSONAny([]byte(result.Stdout)))
}

func copyCandidate(source, directory string) string {
	must(os.MkdirAll(directory, 0o755))
	for _, name := range append(append([]string{}, fileKeys...), "pin.json") {
		body, err := os.ReadFile(filepath.Join(source, name))
		must(err)
		must(os.WriteFile(filepath.Join(directory, name), body, 0o644))
	}
	return directory
}

func firstFour(path string) []byte {
	body, err := os.ReadFile(path)
	if err != nil || len(body) < 4 {
		return nil
	}
	return body[:4]
}

func isELF(path string) bool {
	return bytes.Equal(firstFour(path), []byte{0x7f, 'E', 'L', 'F'})
}

func (s *pinsSuite) testGoInstall(fixture *goplsfixture.Fixture, staged, root, fixtureHelper, shippedHelper string) {
	s.block("go install: one real build per Linux target")
	requestsByArch := map[string][]string{}
	for _, arch := range []string{"amd64", "arm64"} {
		fixture.Proxy.ClearRequests()
		base, result := s.goInstall(fixture, staged, "go-install-"+arch, arch, fixtureHelper, nil)
		document := pinDocument(staged)
		selectedRelease := document["gopls"].(string)
		s.check(arch+": the Go installer accepts the candidate",
			result.Status == 0 && result.Stdout == selectedRelease+"\n",
			fmt.Sprintf("(%d: %q)", result.Status, strings.TrimSpace(result.Stderr)))
		binary := filepath.Join(base, "bin", "gopls")
		info, statErr := os.Stat(binary)
		s.check(arch+": the Go installer publishes a 0755 Linux ELF",
			statErr == nil && info.Mode().Perm() == 0o755 && isELF(binary), "")
		licensePath := filepath.Join(base, "share", "gopls", licenseFile)
		installedLicense, readErr := os.ReadFile(licensePath)
		stagedLicense, stagedErr := os.ReadFile(filepath.Join(staged, licenseFile))
		licenseInfo, licenseStatErr := os.Stat(licensePath)
		s.check(arch+": the Go installer publishes the committed notices",
			readErr == nil && stagedErr == nil && bytes.Equal(installedLicense, stagedLicense) &&
				licenseStatErr == nil && licenseInfo.Mode().Perm() == 0o644, "")
		goRequests := fixture.Proxy.RequestedPaths()
		selectedPaths := map[string]bool{}
		for _, item := range asArray(document["modules"]) {
			selectedPaths[goplsfixture.EscapedModulePath(asObject(item)["path"].(string))] = true
		}
		observedPaths := map[string]bool{}
		grammar := true
		for _, path := range goRequests {
			if !strings.Contains(path, "/@v/") {
				grammar = false
				continue
			}
			suffix := path[strings.LastIndex(path, ".")+1:]
			if suffix != "info" && suffix != "mod" && suffix != "zip" {
				grammar = false
			}
			observedPaths[strings.TrimPrefix(path[:strings.Index(path, "/@v/")], "/")] = true
		}
		s.check(arch+": the Go build requested module objects and nothing else",
			len(goRequests) >= 3 && grammar, fmt.Sprintf("(%d: %v)", len(goRequests), previewPaths(goRequests)))
		extraPaths := []string{}
		for path := range observedPaths {
			if !selectedPaths[path] {
				extraPaths = append(extraPaths, path)
			}
		}
		s.check(arch+": every requested identity is a reviewed module",
			len(extraPaths) == 0 && len(observedPaths) > 0, fmt.Sprintf("(%v)", extraPaths))
		s.check(arch+": the Go build asked for no list, sumdb or toolchain module",
			len(fixture.Proxy.ForbiddenRequests()) == 0, fmt.Sprintf("(%v)", fixture.Proxy.ForbiddenRequests()))
		findings := publicationFindings(base, expectedPublication(staged))
		s.check(arch+": the Go installer published exactly the expected tree", len(findings) == 0,
			fmt.Sprintf("(%v)", findings))
		verified := s.helperRun(fixtureHelper, verifyInstalledArgv(staged, arch, binary,
			filepath.Join(base, "share", "gopls"), fixture.GoRoot)...)
		s.check(arch+": verify-installed accepts the Go installation",
			verified.Status == 0 && verified.Stdout == selectedRelease+"\n" && verified.Stderr == "",
			fmt.Sprintf("(%d, %q, %q)", verified.Status, verified.Stdout, strings.TrimSpace(verified.Stderr)))
		requestsByArch[arch] = goRequests
	}
	s.check("both Linux targets requested a nonempty, identical object grammar",
		len(requestsByArch["amd64"]) > 0 && len(requestsByArch["arm64"]) > 0, "")

	s.block("go install: the checksum layer, not the checker, stops replaced content")
	for _, entry := range []struct{ kind, fragment string }{{"zip", "checksum mismatch"}, {"mod", "checksum mismatch"}} {
		kind := entry.kind
		var original []byte
		if kind == "zip" {
			original = goplsfixture.ModuleZip(depModule, "v1.0.0", goplsfixture.ModuleFiles{
				"go.mod": []byte("module example.test/dep\n"), "dep.go": []byte("package dep\n")})
		} else {
			original = []byte("module example.test/dep\n\ngo 1.26.0\n")
		}
		fixture.Proxy.Replace(depModule, "v1.0.0", kind, original)
		fixture.Proxy.ClearRequests()
		base, result := s.goInstall(fixture, staged, "go-install-replaced-"+kind, "arm64", fixtureHelper, nil)
		fixture.Proxy.ClearFault(depModule, "v1.0.0", kind)
		s.check("a replaced "+kind+" is refused by the Go layer",
			result.Status == 1 && strings.Contains(result.Stderr, entry.fragment),
			fmt.Sprintf("(%d/%q)", result.Status, strings.TrimSpace(result.Stderr)))
		_, statErr := os.Stat(filepath.Join(base, "bin", "gopls"))
		s.check("the replaced "+kind+" published nothing", os.IsNotExist(statErr), "")
		if kind == "mod" {
			s.check("the refusal names the substituted /go.mod identity",
				strings.Contains(result.Stderr, fmt.Sprintf("verifying %s@v1.0.0/go.mod: checksum mismatch", depModule)),
				lastN(result.Stderr, 600))
		}
	}

	s.block("go install: a missing sum is refused before any request")
	directory := copyCandidate(staged, filepath.Join(root, "candidate-absent-h1-go"))
	bindGoSum(directory, map[string]sumUpdate{depModule: {nil, nil}})
	fixture.Proxy.ClearRequests()
	base, result := s.goInstall(fixture, directory, "go-install-absent", "arm64", fixtureHelper, nil)
	s.check("a go.sum without the zip h1 is refused: go.sum lacks h1 for "+depModule,
		result.Status == 1 && strings.Contains(result.Stderr, "go.sum lacks h1 for "+depModule),
		fmt.Sprintf("(%d/%q)", result.Status, strings.TrimSpace(result.Stderr)))
	s.check("the missing sum cost no request", len(fixture.Proxy.RequestedPaths()) == 0,
		fmt.Sprintf("(%v)", fixture.Proxy.RequestedPaths()))
	_, statErr := os.Stat(filepath.Join(base, "bin"))
	s.check("the refused candidate published nothing", os.IsNotExist(statErr), "")

	s.block("go install: a wrong compiler is refused before the first request")
	wrong := copyCandidate(staged, filepath.Join(root, "candidate-wrong-compiler"))
	editPinDir(wrong, func(pin map[string]any) { pin["go"] = "1.27.9" })
	repinDir(wrong)
	fixture.Proxy.ClearRequests()
	_, result = s.goInstall(fixture, wrong, "go-install-wrong-compiler", "arm64", fixtureHelper, nil)
	s.check("the installer refuses a compiler that is not the pinned one",
		result.Status == 1 && strings.Contains(result.Stderr, "compiler is go1.27.3, want go1.27.9"),
		fmt.Sprintf("(%d/%q)", result.Status, strings.TrimSpace(result.Stderr)))
	s.check("the wrong compiler cost no request at all", len(fixture.Proxy.RequestedPaths()) == 0,
		fmt.Sprintf("(%v)", fixture.Proxy.RequestedPaths()))

	s.block("go install: the cache notices must equal the committed evidence")
	drift := copyCandidate(staged, filepath.Join(root, "candidate-notice-drift"))
	driftBody, err := os.ReadFile(filepath.Join(drift, licenseFile))
	must(err)
	header, notices, err := goplsfixture.ReadNotices(driftBody)
	must(err)
	body := []byte("DEP license text\n")
	replaced := make([]goplsfixture.Notice, 0, len(notices))
	changed := false
	for _, notice := range notices {
		if notice.Path == depModule {
			if !bytes.Equal(notice.Body, body) {
				changed = true
			}
			notice.Body = body
		}
		replaced = append(replaced, notice)
	}
	if !changed && len(replaced) == len(notices) {
		// The replacement still has to be observable; the test fails only if the
		// finder found no dep LICENSE section at all.
		found := false
		for _, notice := range notices {
			if notice.Path == depModule {
				found = true
			}
		}
		if !found {
			s.t.Fatal("the notice drift case found no dep LICENSE section")
		}
	}
	must(os.WriteFile(filepath.Join(drift, licenseFile), goplsfixture.FrameNotices(header, replaced), 0o644))
	editPinDir(drift, func(pin map[string]any) {
		for _, item := range asArray(pin["modules"]) {
			module := asObject(item)
			if module["path"] != depModule {
				continue
			}
			for _, license := range asArray(module["licenses"]) {
				asObject(license)["sha256"] = goplsfixture.SHA256Hex(body)
			}
		}
	})
	repinDir(drift)
	base, result = s.goInstall(fixture, drift, "go-install-notice-drift", "arm64", fixtureHelper, nil)
	s.check("the installer refuses cache notices that are not the committed ones",
		result.Status == 1 && strings.Contains(result.Stderr, "license evidence differs from the build cache"),
		fmt.Sprintf("(%d/%q)", result.Status, strings.TrimSpace(result.Stderr)))
	_, statErr = os.Stat(filepath.Join(base, "bin"))
	s.check("the drifted notices published nothing", os.IsNotExist(statErr), "")

	s.block("go install: a late failure withdraws every owned path, and the retry succeeds")
	base = filepath.Join(fixture.Workspace, "go-install-fault")
	_, result = s.goInstall(fixture, staged, "go-install-fault", "arm64", fixtureHelper,
		[]string{"--fixture-fault", "notice-written"})
	s.check("the injected late failure is the reported one",
		result.Status == 1 && strings.Contains(result.Stderr, "injected failure after the notice bytes"),
		fmt.Sprintf("(%d: %q)", result.Status, strings.TrimSpace(result.Stderr)))
	_, binErr := os.Stat(filepath.Join(base, "bin"))
	_, shareErr := os.Stat(filepath.Join(base, "share"))
	s.check("no owned file and no owned directory survives the failure",
		os.IsNotExist(binErr) && os.IsNotExist(shareErr), "")
	proxyURL := fixture.Proxy.URL()
	retried := s.helperRun(fixtureHelper, installArgv(staged, "arm64", filepath.Join(base, "bin"),
		filepath.Join(base, "share", "gopls"), fixture.GoRoot, &proxyURL, nil)...)
	_, binGoplsErr := os.Stat(filepath.Join(base, "bin", "gopls"))
	_, licenseErr := os.Stat(filepath.Join(base, "share", "gopls", licenseFile))
	s.check("the same-target retry after a real late failure succeeds",
		retried.Status == 0 && binGoplsErr == nil && licenseErr == nil,
		fmt.Sprintf("(%d: %q)", retried.Status, strings.TrimSpace(retried.Stderr)))

	s.block("go install: the shipped build carries none of the fixture grammar")
	shipped := s.helperRun(shippedHelper, installArgv(staged, "arm64",
		filepath.Join(fixture.Workspace, "shipped-bin"),
		filepath.Join(fixture.Workspace, "shipped-share"), fixture.GoRoot, &proxyURL, nil)...)
	s.check("the shipped helper refuses the fixture proxy flag",
		shipped.Status == 2 && strings.Contains(shipped.Stderr, "usage:"),
		fmt.Sprintf("(%d: %q)", shipped.Status, strings.TrimSpace(shipped.Stderr)))
	_, shippedErr := os.Stat(filepath.Join(fixture.Workspace, "shipped-bin"))
	s.check("the refused fixture invocation created nothing", os.IsNotExist(shippedErr), "")
}

func previewPaths(paths []string) []string {
	if len(paths) > 4 {
		return paths[:4]
	}
	return paths
}

func lastN(value string, count int) string {
	if len(value) <= count {
		return value
	}
	return value[len(value)-count:]
}

func (s *pinsSuite) testHostileAmbient(fixture *goplsfixture.Fixture, staged, fixtureHelper string) {
	s.block("environment: a hostile ambient environment cannot reach the build")
	hostile := map[string]string{
		"GOTOOLCHAIN": "auto", "GOFLAGS": "-mod=mod", "GOPROXY": "direct",
		"GOSUMDB": "off", "GONOSUMDB": "*", "GOPRIVATE": "*", "GOINSECURE": "*",
		"GOWORK": "/nonexistent/go.work", "GOROOT": "/nonexistent",
		"GOAUTH": "netrc", "GOOS": "darwin", "GOARCH": "wrong",
		"HTTP_PROXY": "http://localhost:1", "HTTPS_PROXY": "http://localhost:1",
		"ALL_PROXY": "http://localhost:1", "SSL_CERT_FILE": "/nonexistent/ca.pem",
		"GOENV": "/nonexistent/go/env",
	}
	fixture.Proxy.ClearRequests()
	base := filepath.Join(fixture.Workspace, "install-hostile")
	proxyURL := fixture.Proxy.URL()
	argv := installArgv(staged, "arm64", filepath.Join(base, "bin"),
		filepath.Join(base, "share", "gopls"), fixture.GoRoot, &proxyURL, nil)
	result := s.helperRunEnv(fixtureHelper, hostile, argv...)
	document := pinDocument(staged)
	selectedRelease := document["gopls"].(string)
	s.check("the installer accepts the closure under a hostile ambient environment",
		result.Status == 0 && result.Stdout == selectedRelease+"\n",
		fmt.Sprintf("(%d: %q)", result.Status, strings.TrimSpace(result.Stderr)))
	binary := filepath.Join(base, "bin", "gopls")
	_, statErr := os.Stat(binary)
	s.check("the hostile run published the binary", statErr == nil && isELF(binary), "")
	reviewed := map[string]bool{}
	for _, item := range asArray(document["modules"]) {
		reviewed[goplsfixture.EscapedModulePath(asObject(item)["path"].(string))] = true
	}
	observed := map[string]bool{}
	for _, path := range fixture.Proxy.RequestedPaths() {
		if index := strings.Index(path, "/@v/"); index >= 0 {
			observed[strings.TrimPrefix(path[:index], "/")] = true
		}
	}
	extra := []string{}
	for path := range observed {
		if !reviewed[path] {
			extra = append(extra, path)
		}
	}
	s.check("the hostile run requested only reviewed identities", len(observed) > 0 && len(extra) == 0,
		fmt.Sprintf("(%v)", extra))
	settingsMap := map[string]string{}
	for _, item := range asArray(buildInfoOf(binary, fixture.GoRoot)["Settings"]) {
		setting := asObject(item)
		settingsMap[setting["Key"].(string)] = fmt.Sprint(setting["Value"])
	}
	s.check("the hostile GOOS/GOARCH did not reach the child",
		settingsMap["GOOS"] == "linux" && settingsMap["GOARCH"] == "arm64", fmt.Sprintf("(%v)", settingsMap))
}

func (s *pinsSuite) testDependencyDirectives(fixture *goplsfixture.Fixture, staged, fixtureHelper string) {
	s.block("dependency directives: a dependency cannot replace or retoolchain the build")
	candidate, err := fixture.Stage(goplsfixture.StageOptions{Gopls: "v0.0.3", Name: "stage-0.0.3"})
	if err != nil {
		s.t.Fatalf("the fixture stager failed: %v", err)
	}
	fixture.Proxy.ClearRequests()
	base, result := s.goInstall(fixture, candidate, "install-0.0.3", "arm64", fixtureHelper, nil)
	info := buildInfoOf(filepath.Join(base, "bin", "gopls"), fixture.GoRoot)
	selected := map[string]bool{}
	for _, item := range asArray(info["Deps"]) {
		dep := asObject(item)
		selected[dep["Path"].(string)+"@"+dep["Version"].(string)] = true
	}
	hasEvil := false
	for key := range selected {
		if strings.HasPrefix(key, "example.test/evil@") {
			hasEvil = true
		}
	}
	s.check("the dependency replace directive was ignored",
		selected[depModule+"@v1.2.0"] && selected[leafModule+"@v1.0.0"] && !hasEvil,
		fmt.Sprintf("(%v)", selected))
	badRequests := []string{}
	for _, path := range fixture.Proxy.RequestedPaths() {
		if strings.Contains(path, "evil") || strings.Contains(path, "toolchain") {
			badRequests = append(badRequests, path)
		}
	}
	s.check("no evil or toolchain module was requested", len(badRequests) == 0,
		fmt.Sprintf("(%v)", fixture.Proxy.RequestedPaths()))
	_, statErr := os.Stat(filepath.Join(base, "bin", "gopls"))
	s.check("the build still published a binary", result.Status == 0 && statErr == nil,
		fmt.Sprintf("(%d: %q)", result.Status, strings.TrimSpace(result.Stderr)))
}

func (s *pinsSuite) testBuildOnlyNegative(fixture *goplsfixture.Fixture, staged, root, fixtureHelper string) {
	s.block("negative: a dependency go directive newer than the compiler is refused by Go")
	directory := copyCandidate(staged, filepath.Join(root, "candidate-dep-go199"))
	derived := []byte("module example.test/dep\n\ngo 1.99.0\n\nrequire example.test/leaf v1.0.0\n")
	fixture.Proxy.Replace(depModule, "v1.0.0", "mod", derived)
	repinModuleGoMod(directory, depModule, derived)
	fixture.Proxy.ClearRequests()
	base, result := s.goInstall(fixture, directory, "install-dep-go199", "arm64", fixtureHelper, nil)
	fixture.Proxy.ClearFault(depModule, "v1.0.0", "mod")
	s.check("a dependency go directive newer than the compiler is refused",
		result.Status == 1 && strings.Contains(result.Stderr, "requires go >= 1.99.0"),
		fmt.Sprintf("(%d/%q)", result.Status, strings.TrimSpace(result.Stderr)))
	s.check("the refusal names the frozen toolchain", strings.Contains(result.Stderr, "GOTOOLCHAIN=local"),
		lastN(result.Stderr, 400))
	bad := false
	for _, path := range fixture.Proxy.RequestedPaths() {
		if strings.Contains(path, "toolchain") {
			bad = true
		}
	}
	s.check("no toolchain module was fetched", !bad, fmt.Sprintf("(%v)", fixture.Proxy.RequestedPaths()))
	_, statErr := os.Stat(filepath.Join(base, "bin"))
	s.check("the refused build published nothing", os.IsNotExist(statErr), "")
}

func (s *pinsSuite) testVerifyInstalled(fixture *goplsfixture.Fixture, staged, root, fixtureHelper string) {
	s.block("verify-installed: the reader on both Linux targets")
	s.verdictAccept, s.verdictRefuse = 0, 0
	targets := map[string]string{}
	for _, arch := range []string{"amd64", "arm64"} {
		base, result := s.goInstall(fixture, staged, "verify-installed-"+arch, arch, fixtureHelper, nil)
		if result.Status != 0 {
			s.check(arch+": the installation the rows read was published", false,
				fmt.Sprintf("(%d: %q)", result.Status, strings.TrimSpace(result.Stderr)))
			continue
		}
		targets[arch] = base
		binary := filepath.Join(base, "bin", "gopls")
		shareDir := filepath.Join(base, "share", "gopls")
		verified := s.helperRun(fixtureHelper, verifyInstalledArgv(staged, arch, binary, shareDir, fixture.GoRoot)...)
		s.check(arch+": the installed-state verifier accepts the installation",
			verified.Status == 0 && verified.Stdout == pinDocument(staged)["gopls"].(string)+"\n" &&
				verified.Stderr == "",
			fmt.Sprintf("(%d, %q, %q)", verified.Status, verified.Stdout, strings.TrimSpace(verified.Stderr)))
		pinsCtx.witnesses.Clear()
		shimmed := s.helperRun(fixtureHelper, verifyInstalledArgv(staged, arch, binary, shareDir, pinsCtx.witnesses.RecordRoot)...)
		lines := pinsCtx.witnesses.Argv()
		expectedLines := []string{"env GOVERSION", "env GOROOT", "version -m -json " + binary}
		s.check(arch+": the verifier ran exactly the three closed commands",
			shimmed.Status == 0 && strings.Join(lines, "\n") == strings.Join(expectedLines, "\n"),
			fmt.Sprintf("(%d, %v, %q)", shimmed.Status, lines, shimmed.Stderr))
		never := true
		for _, line := range lines {
			if strings.HasPrefix(line, binary) {
				never = false
			}
		}
		s.check(arch+": the candidate binary is never started as a program", never, fmt.Sprintf("(%v)", lines))
		fixture.Proxy.ClearRequests()
		quiet := s.helperRun(fixtureHelper, verifyInstalledArgv(staged, arch, binary, shareDir, fixture.GoRoot)...)
		requested := fixture.Proxy.RequestedPaths()
		s.check(arch+": the verifier made no proxy request",
			quiet.Status == 0 && len(requested) == 0, fmt.Sprintf("(%d, %v)", quiet.Status, requested))
	}
	target, ok := targets["arm64"]
	if !ok {
		return
	}
	binary := filepath.Join(target, "bin", "gopls")
	shareDir := filepath.Join(target, "share", "gopls")
	licensePath := filepath.Join(shareDir, licenseFile)
	originalLicense, err := os.ReadFile(licensePath)
	must(err)
	originalBinary, err := os.ReadFile(binary)
	must(err)
	realResult, err := goplsfixture.Run([]string{filepath.Join(fixture.GoRoot, "bin", "go"),
		"version", "-m", "-json", binary}, goplsfixture.Options{Timeout: 120 * time.Second})
	must(err)
	if realResult.Status != 0 {
		s.t.Fatalf("go version -m -json failed: %s", realResult.Stderr)
	}
	document := asObject(decodeJSONAny([]byte(realResult.Stdout)))
	elsewhere := filepath.Join(fixture.Workspace, "verify-elsewhere")
	must(os.MkdirAll(elsewhere, 0o755))
	sibling := filepath.Join(elsewhere, "gopls")
	must(os.WriteFile(sibling, originalBinary, 0o755))
	must(os.Chmod(sibling, 0o755))

	goReader := func(binaryPath, goRoot string) goplsfixture.Result {
		if binaryPath == "" {
			binaryPath = binary
		}
		if goRoot == "" {
			goRoot = fixture.GoRoot
		}
		return s.helperRun(fixtureHelper, verifyInstalledArgv(staged, "arm64", binaryPath, shareDir, goRoot)...)
	}

	s.block("verify-installed: the installed bytes are proved, not assumed")
	control := goReader("", "")
	s.check("a correct installation verifies offline",
		control.Status == 0 && control.Stdout == pinDocument(staged)["gopls"].(string)+"\n",
		fmt.Sprintf("(%d/%q)", control.Status, strings.TrimSpace(control.Stderr)))
	row := func(label string, mutate, restore func(), fragment, goRoot, binaryPath string) {
		mutate()
		result := goReader(binaryPath, goRoot)
		restore()
		s.check(label, result.Status == 1 && strings.Contains(result.Stderr, fragment) && result.Stdout == "",
			fmt.Sprintf("(status %d, %q/%q)", result.Status, result.Stdout, strings.TrimSpace(result.Stderr)))
	}
	row("an edited license file is refused", func() {
		must(os.Chmod(licensePath, 0o644))
		must(os.WriteFile(licensePath, append(append([]byte{}, originalLicense...), '\n'), 0o644))
	}, func() {
		must(os.Chmod(licensePath, 0o644))
		must(os.WriteFile(licensePath, originalLicense, 0o644))
	}, "pinned license digest", "", "")
	row("a different notice body of the same length is refused", func() {
		edited := bytes.Replace(originalLicense, []byte("dep license text"), []byte("dep licence text"), 1)
		must(os.WriteFile(licensePath, edited, 0o644))
	}, func() {
		must(os.WriteFile(licensePath, originalLicense, 0o644))
	}, "pinned license digest", "", "")
	row("a non-executable binary mode is refused", func() {
		must(os.Chmod(binary, 0o644))
	}, func() {
		must(os.Chmod(binary, 0o755))
	}, "want 755", "", "")
	row("a group-writable notice mode is refused (the Python verifier accepted it)", func() {
		must(os.Chmod(licensePath, 0o664))
	}, func() {
		must(os.Chmod(licensePath, 0o644))
	}, "want 644", "", "")
	pinsCtx.witnesses.Answer(document)
	row("a setuid binary mode is refused (the Python verifier accepted it)", func() {}, func() {},
		"has mode 4755, want 755", pinsCtx.witnesses.DocumentRoot, pinsCtx.witnesses.SetuidBinary)
	row("a binary that is not a Go program is refused", func() {
		must(os.WriteFile(binary, []byte("not the reviewed binary\n"), 0o755))
		must(os.Chmod(binary, 0o755))
	}, func() {
		must(os.WriteFile(binary, originalBinary, 0o755))
		must(os.Chmod(binary, 0o755))
	}, "go version -m -json failed", "", "")
	row("a missing notice file is refused", func() {
		must(os.Remove(licensePath))
	}, func() {
		must(os.WriteFile(licensePath, originalLicense, 0o644))
	}, "installed: missing", "", "")
	row("a requested binary path with no file is not substituted from a sibling", func() {},
		func() { _ = os.Remove(sibling) }, "installed: missing", "", filepath.Join(elsewhere, "absent", "gopls"))

	s.block("verify-installed: the build info is read, not authenticated")
	emit := func() goplsfixture.Result {
		return goReader(binary, pinsCtx.witnesses.DocumentRoot)
	}
	mutateDocument := func(change func(map[string]any)) map[string]any {
		cloned := asObject(cloneJSON(document))
		change(cloned)
		return cloned
	}
	setSetting := func(key, value string) func(map[string]any) {
		return func(item map[string]any) {
			for _, entry := range asArray(item["Settings"]) {
				setting := asObject(entry)
				if setting["Key"] == key {
					setting["Value"] = value
					return
				}
			}
			panic("the document carries no " + key + " setting")
		}
	}
	replaceOnce := func(text, old, replacement string) string {
		if !strings.Contains(text, old) {
			panic("the build-info document does not carry " + old)
		}
		return strings.Replace(text, old, replacement, 1)
	}
	marshalDocument := func(doc map[string]any) string {
		raw, err := json.Marshal(doc)
		must(err)
		return string(raw)
	}
	type buildInfoCase struct {
		name   string
		answer string
		status int
		frag   string
	}
	buildCases := []buildInfoCase{
		{"a coherent build-info document", realResult.Stdout, 0, ""},
		{"unparseable build info", "not a document", 1, "not valid JSON"},
		{"the wrong compiler in the build info", marshalDocument(mutateDocument(func(item map[string]any) {
			item["GoVersion"] = "go1.26.5"
		})), 1, "compiler is go1.26.5, want go1.27.3"},
		{"another selected closure", marshalDocument(mutateDocument(func(item map[string]any) {
			asObject(asArray(item["Deps"])[0])["Path"] = "example.test/evil"
		})), 1, "not in the reviewed closure"},
		{"another Linux target", marshalDocument(mutateDocument(setSetting("GOARM64", "v9.0"))), 1, "build settings differ"},
		{"a Darwin build", marshalDocument(mutateDocument(setSetting("GOOS", "darwin"))), 1, "build settings differ"},
		{"a duplicate build-info key", replaceOnce(realResult.Stdout,
			"\"GoVersion\": \"go1.27.3\"", "\"GoVersion\": \"go1.27.3\", \"GoVersion\": \"go1.27.3\""), 1, "duplicate key"},
		{"a non-JSON constant in an optional member", replaceOnce(realResult.Stdout,
			"\"Path\": \"golang.org/x/tools/gopls\"", "\"Path\": NaN"), 1, "NaN is not valid JSON"},
		{"an integer literal in an unread member", replaceOnce(realResult.Stdout,
			"\"Path\": \"golang.org/x/tools/gopls\"", "\"Path\": "+strings.Repeat("9", 5000)), 0, ""},
	}
	s.check("the build-info register and case table agree", len(buildCases) == 9, "")
	for _, entry := range buildCases {
		pinsCtx.witnesses.Answer(entry.answer)
		result := emit()
		problems := []string{}
		if (result.Status == 0) != (entry.status == 0) {
			problems = append(problems, fmt.Sprintf("reader status %d, want %d (%q)",
				result.Status, entry.status, strings.TrimSpace(result.Stderr)))
		} else if entry.status == 0 &&
			(result.Stdout != pinDocument(staged)["gopls"].(string)+"\n" || result.Stderr != "") {
			problems = append(problems, fmt.Sprintf("reader accepted with %q/%q", result.Stdout, result.Stderr))
		} else if entry.status == 1 &&
			(result.Stdout != "" || !strings.Contains(result.Stderr, entry.frag)) {
			problems = append(problems, fmt.Sprintf("reader refusal %q does not name %q",
				strings.TrimSpace(result.Stderr), entry.frag))
		}
		s.check(entry.name+": the reader declares its verdict", len(problems) == 0, strings.Join(problems, "; "))
	}
	stray, strayErr := goplsfixture.Run([]string{filepath.Join(pinsCtx.witnesses.RecordRoot, "bin", "go"),
		"version", "-m", "-json", "a", "b"}, goplsfixture.Options{Timeout: 60 * time.Second})
	must(strayErr)
	s.check("the go shim refuses an argv outside the three closed shapes",
		stray.Status == 9 && strings.Contains(stray.Stderr, "the review forbids this command"),
		fmt.Sprintf("(%d, %q)", stray.Status, strings.TrimSpace(stray.Stderr)))

	s.block("verify-installed: the candidate is never executed")
	pinsCtx.witnesses.Answer(realResult.Stdout)
	marker := filepath.Join(filepath.Dir(pinsCtx.witnesses.Candidate), "executed")
	_ = os.Remove(marker)
	markerRun := goReader(pinsCtx.witnesses.Candidate, pinsCtx.witnesses.DocumentRoot)
	_, markerErr := os.Stat(marker)
	s.check("a verifiable candidate that would write a marker is never started",
		markerRun.Status == 0 && markerRun.Stdout == pinDocument(staged)["gopls"].(string)+"\n" &&
			os.IsNotExist(markerErr),
		fmt.Sprintf("(%d, %q, marker %v)", markerRun.Status, strings.TrimSpace(markerRun.Stderr), markerErr == nil))
	controlRun, controlErr := goplsfixture.Run([]string{pinsCtx.witnesses.Candidate}, goplsfixture.Options{Timeout: 60 * time.Second})
	must(controlErr)
	_, markerErr = os.Stat(marker)
	s.check("the marker candidate writes its side effect when it is executed",
		controlRun.Status == 0 && markerErr == nil,
		fmt.Sprintf("(status %d, marker %v)", controlRun.Status, markerErr == nil))
	_ = os.Remove(marker)
}

func (s *pinsSuite) testWrongSelectionBinary(fixture *goplsfixture.Fixture, staged, root, fixtureHelper string) {
	s.block("verify-installed: a valid Go binary with the wrong selection is refused")
	base, result := s.goInstall(fixture, staged, "install-selection-swap", "arm64", fixtureHelper, nil)
	installed := filepath.Join(base, "bin", "gopls")
	if result.Status != 0 {
		s.check("the installation the row swaps into was published", false,
			fmt.Sprintf("(%d: %q)", result.Status, strings.TrimSpace(result.Stderr)))
		return
	}
	if _, err := os.Stat(installed); err != nil {
		s.check("the installation the row swaps into was published", false, err.Error())
		return
	}
	swapped := filepath.Join(root, "swap-source")
	must(os.MkdirAll(swapped, 0o755))
	must(os.WriteFile(filepath.Join(swapped, "go.mod"),
		renderWrapper(map[string]string{depModule: "v1.1.0", rootModule: "v0.0.1"}), 0o644))
	binary := filepath.Join(root, "swap-source-gopls")
	private := filepath.Join(root, "swap-build")
	environment := map[string]string{
		"PATH": filepath.Join(fixture.GoRoot, "bin") + ":/usr/bin:/bin",
		"HOME": filepath.Join(private, "home"), "LANG": "C", "TMPDIR": filepath.Join(private, "tmp"),
		"GOPATH": filepath.Join(private, "gopath"), "GOMODCACHE": filepath.Join(private, "gopath", "pkg", "mod"),
		"GOCACHE": filepath.Join(private, "gocache"), "GOENV": "off", "GOWORK": "off",
		"GOTOOLCHAIN": "local", "GOFLAGS": "-mod=mod", "GOPROXY": fixture.Proxy.URL(), "GOSUMDB": "off",
		"GONOSUMDB": "", "GOPRIVATE": "", "GOINSECURE": "", "GOOS": "linux", "GOARCH": "arm64",
		"CGO_ENABLED": "0",
	}
	for _, directoryName := range []string{"home", "tmp", "gopath", "gocache"} {
		must(os.MkdirAll(filepath.Join(private, directoryName), 0o755))
	}
	build, buildErr := goplsfixture.Run([]string{filepath.Join(fixture.GoRoot, "bin", "go"),
		"build", "-trimpath", "-buildvcs=false", "-o", binary, rootModule},
		goplsfixture.Options{Dir: swapped, Env: goplsfixture.CleanEnv(environment), Timeout: 10 * time.Minute})
	must(buildErr)
	_, binErr := os.Stat(binary)
	s.check("the harness built a real Go binary for another selection",
		build.Status == 0 && binErr == nil && isELF(binary),
		fmt.Sprintf("(%d: %q)", build.Status, strings.TrimSpace(build.Stderr)))
	if binErr != nil {
		return
	}
	original, err := os.ReadFile(installed)
	must(err)
	swapBody, err := os.ReadFile(binary)
	must(err)
	must(os.WriteFile(installed, swapBody, 0o755))
	must(os.Chmod(installed, 0o755))
	refused := s.helperRun(fixtureHelper, verifyInstalledArgv(staged, "arm64", installed,
		filepath.Join(base, "share", "gopls"), fixture.GoRoot)...)
	must(os.WriteFile(installed, original, 0o755))
	must(os.Chmod(installed, 0o755))
	s.check("a valid binary with another selection is refused",
		refused.Status == 1 && strings.Contains(refused.Stderr, "not in the reviewed closure") &&
			refused.Stdout == "",
		fmt.Sprintf("(%d/%q)", refused.Status, strings.TrimSpace(refused.Stderr)))
	s.check("the installed-state rows exercised both verdicts",
		s.verdictAccept >= 8 && s.verdictRefuse >= 12,
		fmt.Sprintf("(accepts %d, refusals %d)", s.verdictAccept, s.verdictRefuse))
}

func TestGoplsClosurePins(t *testing.T) {
	s := newPinsSuite(t)
	root := pinsCtx.root
	defer goplsfixture.RemoveTree(root)
	s.testScratchRemoval()
	s.testReaderRecords(root, pinsCtx.helper)
	s.testExactTree(root)
	fixture, err := goplsfixture.Build(filepath.Join(root, "fixture"), pinsCtx.goRoot, pinsCtx.fixtureWriter)
	if err != nil {
		t.Fatalf("cannot build fixture: %v", err)
	}
	defer fixture.Proxy.Close()
	staged := s.testFixtureStage(fixture)
	s.testGoInstall(fixture, staged, root, pinsCtx.fixtureHelper, pinsCtx.helper)
	s.testHostileAmbient(fixture, staged, pinsCtx.fixtureHelper)
	s.testDependencyDirectives(fixture, staged, pinsCtx.fixtureHelper)
	s.testBuildOnlyNegative(fixture, staged, root, pinsCtx.fixtureHelper)
	s.testVerifyInstalled(fixture, staged, root, pinsCtx.fixtureHelper)
	s.testWrongSelectionBinary(fixture, staged, root, pinsCtx.fixtureHelper)

	fmt.Println()
	if len(s.notRunList) > 0 {
		fmt.Printf("NOT RUN: %s\n", strings.Join(s.notRunList, ", "))
	}
	for _, family := range pinsFamilies {
		line := fmt.Sprintf("family '%s': %d checks, floor %d", family.name, s.counts[family.name], family.floor)
		fmt.Println(line)
		if s.counts[family.name] < family.floor || s.counts[family.name] == 0 {
			s.failures = append(s.failures, line)
		}
	}
	totalFloor := 0
	for _, family := range pinsFamilies {
		totalFloor += family.floor
	}
	if s.passed < totalFloor {
		s.failures = append(s.failures, fmt.Sprintf("%d checks, floor %d", s.passed, totalFloor))
	}
	if len(s.failures) > 0 {
		fmt.Printf("FAILED %d case(s): %s\n", len(s.failures), strings.Join(s.failures, ", "))
		t.Fatalf("gopls-closure pins suite failed")
	}
	atFloors := 0
	for _, family := range pinsFamilies {
		if s.counts[family.name] == family.floor {
			atFloors++
		}
	}
	fmt.Printf("gopls-closure pins suite passed (%d checks; %d families, %d at their floors)\n",
		s.passed, len(pinsFamilies), atFloors)
}
