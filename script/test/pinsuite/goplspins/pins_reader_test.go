package goplspins

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

type recordCase struct {
	sentence string
	dir      string
	fragment string
	accept   bool
}

func signatureRecord(version string) map[string]any {
	return map[string]any{
		"path": depModule, "version": version, "repository": "https://example.test/dep",
		"ref": "refs/tags/" + version, "tag_object": strings.Repeat("0", 40),
		"commit": strings.Repeat("1", 40), "signed_object": "tag", "format": "ssh",
		"verified": false,
	}
}

func reverseSumLines(directory string) {
	body, err := os.ReadFile(filepath.Join(directory, "go.sum"))
	must(err)
	text := string(body)
	endsNewline := strings.HasSuffix(text, "\n")
	trimmed := strings.TrimSuffix(text, "\n")
	lines := strings.Split(trimmed, "\n")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	out := strings.Join(lines, "\n")
	if endsNewline {
		out += "\n"
	}
	must(os.WriteFile(filepath.Join(directory, "go.sum"), []byte(out), 0o644))
}

func dropSumLine(directory, fragment string) {
	body, err := os.ReadFile(filepath.Join(directory, "go.sum"))
	must(err)
	lines := strings.Split(string(body), "\n")
	kept := []string{}
	for _, line := range lines {
		if !strings.Contains(line, fragment) {
			kept = append(kept, line)
		}
	}
	must(os.WriteFile(filepath.Join(directory, "go.sum"), []byte(strings.Join(kept, "\n")), 0o644))
}

func (s *pinsSuite) rewriteWrapperCheck(directory string, old, new []byte, label string) {
	body, err := os.ReadFile(filepath.Join(directory, "go.mod"))
	must(err)
	s.check(fmt.Sprintf("the %s mutation applied", label), bytes.Contains(body, old), "")
	must(os.WriteFile(filepath.Join(directory, "go.mod"), bytes.Replace(body, old, new, 1), 0o644))
	repinDir(directory)
}

func (s *pinsSuite) recordCases(base string) []recordCase {
	cases := []recordCase{}
	add := func(sentence, dir, fragment string, accept bool) {
		cases = append(cases, recordCase{sentence, dir, fragment, accept})
	}
	mutated := func(slug string, change func(string), combined string, depVersion, gopls string,
		requires, rootRequires map[string]string) {
		dir := freshRecords(pinsCtx.repoRoot, base, slug, depVersion, gopls, requires, rootRequires)
		change(dir)
		sentence, fragment, _ := strings.Cut(combined, ": ")
		if fragment == "" {
			// No colon-space in the sentence: the whole string is the sentence.
			sentence = combined
		}
		add(sentence, dir, fragment, false)
	}

	positive := freshRecords(pinsCtx.repoRoot, base, "positive", "", "", nil, nil)
	add("the canonical record is accepted with the release the consumers parse", positive, "", true)

	mutated("missing-pin", func(dir string) {
		must(os.Remove(filepath.Join(dir, "pin.json")))
	}, "a missing pin is refused: missing input: pin.json", "", "", nil, nil)
	mutated("extra-file", func(dir string) {
		must(os.WriteFile(filepath.Join(dir, ".extra"), []byte("x"), 0o644))
	}, "an unreviewed extra file is refused: unreviewed input: .extra", "", "", nil, nil)
	mutated("symlink-sum", func(dir string) {
		outside := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-outside-sum")
		body, err := os.ReadFile(filepath.Join(dir, "go.sum"))
		must(err)
		must(os.WriteFile(outside, body, 0o644))
		must(os.Remove(filepath.Join(dir, "go.sum")))
		must(os.Symlink(outside, filepath.Join(dir, "go.sum")))
	}, "a symlinked go.sum is refused: symlink go.sum", "", "", nil, nil)
	mutated("digest", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "go.sum"))
		must(err)
		must(os.WriteFile(filepath.Join(dir, "go.sum"), append(body, '\n'), 0o644))
	}, "a changed go.sum byte is refused: bytes differ from the committed digest", "", "", nil, nil)
	mutated("sum-malformed", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "go.sum"))
		must(err)
		must(os.WriteFile(filepath.Join(dir, "go.sum"), append(body, []byte("bogus line\n")...), 0o644))
		repinDir(dir)
	}, "a malformed go.sum line is refused: go.sum: malformed line", "", "", nil, nil)
	mutated("sum-unsorted", func(dir string) {
		reverseSumLines(dir)
		repinDir(dir)
	}, "an unsorted go.sum is refused: unsorted or duplicated entries", "", "", nil, nil)
	mutated("sum-conflicting", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "go.sum"))
		must(err)
		body = append(body, []byte(depModule+" v1.0.0 h1:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=\n")...)
		must(os.WriteFile(filepath.Join(dir, "go.sum"), body, 0o644))
		repinDir(dir)
	}, "a conflicting h1 is refused: conflicting h1", "", "", nil, nil)
	mutated("absent-h1", func(dir string) {
		dropSumLine(dir, depModule+" v1.0.0 h1:")
		repinDir(dir)
	}, fmt.Sprintf("a missing zip h1 is refused: go.sum lacks h1 for %s@v1.0.0", depModule), "", "", nil, nil)
	mutated("absent-go-mod-h1", func(dir string) {
		dropSumLine(dir, depModule+" v1.0.0/go.mod h1:")
		repinDir(dir)
	}, fmt.Sprintf("a missing go.mod hash is refused: go.sum lacks go.mod hash for %s@v1.0.0", depModule), "", "", nil, nil)
	mutated("pin-h1-mismatch", func(dir string) {
		editPinDir(dir, func(pin map[string]any) {
			modules := asArray(pin["modules"])
			module := asObject(modules[0])
			module["h1"] = h1Of([]byte("unreviewed content"))
		})
	}, "a pin h1 that disagrees with go.sum is refused: h1 differs from go.sum", "", "", nil, nil)
	mutated("replace", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		must(err)
		body = append(body, []byte(fmt.Sprintf("\nreplace %s => example.test/evil v1.0.0\n", depModule))...)
		must(os.WriteFile(filepath.Join(dir, "go.mod"), body, 0o644))
		repinDir(dir)
	}, "a replace directive is refused: directive not allowed: replace", "", "", nil, nil)
	mutated("toolchain", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		must(err)
		must(os.WriteFile(filepath.Join(dir, "go.mod"), append(body, []byte("\ntoolchain go1.99.0\n")...), 0o644))
		repinDir(dir)
	}, "a toolchain directive is refused: directive not allowed: toolchain", "", "", nil, nil)
	mutated("newer-go", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		must(err)
		body = bytes.ReplaceAll(body, []byte("go 1.26.0"), []byte("go 1.99.0"))
		must(os.WriteFile(filepath.Join(dir, "go.mod"), body, 0o644))
		repinDir(dir)
	}, "a go directive newer than the root is refused: go directive 1.99.0 does not equal the root module's", "", "", nil, nil)
	mutated("root-evidence", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "gopls.go.mod"))
		must(err)
		must(os.WriteFile(filepath.Join(dir, "gopls.go.mod"), append(body, '\n'), 0o644))
		repinDir(dir)
	}, "root go.mod evidence that does not match go.sum is refused: root go.mod evidence does not match go.sum", "", "", nil, nil)
	mutated("license-dropped", func(dir string) {
		raw, err := os.ReadFile(filepath.Join(dir, licenseFile))
		must(err)
		header, notices, err := goplsfixture.ReadNotices(raw)
		must(err)
		must(os.WriteFile(filepath.Join(dir, licenseFile), goplsfixture.FrameNotices(header, notices[:len(notices)-1]), 0o644))
		repinDir(dir)
	}, "a dropped notice section is refused: license evidence does not match pin.json", "", "", nil, nil)
	mutated("determination", func(dir string) {
		editPinDir(dir, func(pin map[string]any) {
			asObject(pin["authentication"])["determination"] = "trust-on-first-use"
		})
	}, "an unsupported determination is refused: module-channel determination", "", "", nil, nil)
	mutated("scope", func(dir string) {
		editPinDir(dir, func(pin map[string]any) {
			asObject(asObject(pin["authentication"])["scope"])["go.sum"] = strings.Repeat("0", 64)
		})
	}, "a review scope that does not cover the files is refused: module-channel determination does not cover this closure", "", "", nil, nil)
	mutated("signature-verified", func(dir string) {
		editPinDir(dir, func(pin map[string]any) {
			asObject(pin["authentication"])["known_vcs_signatures"] = []any{map[string]any{
				"path": "github.com/fsnotify/fsnotify", "version": "v1.9.0",
				"repository": "https://github.com/fsnotify/fsnotify", "ref": "refs/tags/v1.9.0",
				"tag_object":    "09cce6e5c9ddf78d3dc5bbf3d823ab4d5a2e2c40",
				"commit":        "ae0e7923765f64fb8061396db7edebb558cf6093",
				"signed_object": "commit", "format": "ssh", "verified": true,
			}}
		})
	}, "a verified VCS signature is refused: does not verify VCS signatures", "", "", nil, nil)

	wrongTool := freshRecords(pinsCtx.repoRoot, base, "wrong-tool", "", "", nil, nil)
	s.rewriteWrapperCheck(wrongTool, []byte("tool golang.org/x/tools/gopls"), []byte("tool example.test/other"), "wrong-tool")
	add("a different tool directive is refused", wrongTool, "tool directive must be exactly", false)
	comment := freshRecords(pinsCtx.repoRoot, base, "comment", "", "", nil, nil)
	s.rewriteWrapperCheck(comment, []byte("\nrequire ("), []byte("\n// a comment\nrequire ("), "comment")
	add("a comment outside the canonical form is refused", comment, "not in the reviewed canonical form", false)
	spacing := freshRecords(pinsCtx.repoRoot, base, "spacing", "", "", nil, nil)
	s.rewriteWrapperCheck(spacing, []byte("\texample.test/dep"), []byte("\t example.test/dep"), "spacing")
	add("non-canonical spacing is refused", spacing, "not in the reviewed canonical form", false)
	secondTool := freshRecords(pinsCtx.repoRoot, base, "second-tool", "", "", nil, nil)
	s.rewriteWrapperCheck(secondTool, []byte("tool golang.org/x/tools/gopls"),
		[]byte("tool golang.org/x/tools/gopls\ntool example.test/other"), "second-tool")
	add("a second tool directive is refused", secondTool, "tool directive must be exactly", false)

	changedGraph := filepath.Join(base, "changed-graph")
	writeRecords(changedGraph, syntheticRecords(pinsCtx.repoRoot, "v1.1.0", "", nil,
		map[string]string{depModule: "v1.0.0"}))
	add("a changed graph with an unchanged root is refused", changedGraph,
		"differs from the root module's requirement v1.0.0", false)
	absentFromRoot := filepath.Join(base, "not-in-root")
	writeRecords(absentFromRoot, syntheticRecords(pinsCtx.repoRoot, "", "", map[string]string{
		depModule: "v1.0.0", "example.test/extra": "v1.0.0", rootModule: "v0.0.1",
	}, nil))
	add("a required module the root does not name is refused", absentFromRoot,
		"is not required by the root module", false)

	inventory := freshRecords(pinsCtx.repoRoot, base, "inventory-record", "", "", nil, nil)
	editPinDir(inventory, func(pin map[string]any) {
		asObject(pin["authentication"])["known_vcs_signatures"] = []any{signatureRecord("v1.0.0")}
	})
	add("an inventory record for a selected identity is accepted", inventory, "", true)
	stale := freshRecords(pinsCtx.repoRoot, base, "inventory-stale", "", "", nil, nil)
	editPinDir(stale, func(pin map[string]any) {
		asObject(pin["authentication"])["known_vcs_signatures"] = []any{signatureRecord("v0.9.0")}
	})
	add("a stale inventory record is refused", stale, "signature inventory names", false)
	unselected := freshRecords(pinsCtx.repoRoot, base, "inventory-unselected", "", "", nil, nil)
	editPinDir(unselected, func(pin map[string]any) {
		asObject(pin["authentication"])["known_vcs_signatures"] = []any{map[string]any{
			"path": "example.test/NOT-SELECTED", "version": "v99.0.0",
			"repository": "https://example.test/not-selected", "ref": "refs/tags/v99.0.0",
			"tag_object": strings.Repeat("0", 40), "commit": strings.Repeat("1", 40),
			"signed_object": "tag", "format": "ssh", "verified": false,
		}}
	})
	add("an inventory record for an unselected path is refused", unselected,
		"which the closure does not select", false)
	duplicate := freshRecords(pinsCtx.repoRoot, base, "inventory-duplicate", "", "", nil, nil)
	editPinDir(duplicate, func(pin map[string]any) {
		asObject(pin["authentication"])["known_vcs_signatures"] = []any{
			signatureRecord("v1.0.0"), signatureRecord("v1.0.0")}
	})
	add("a duplicate inventory record is refused", duplicate, "duplicate", false)

	mutated("unknown-key", func(dir string) {
		editPinDir(dir, func(pin map[string]any) { pin["extra"] = 1 })
	}, "an unknown pin key is refused: unknown key 'extra'", "", "", nil, nil)
	mutated("duplicate-key", func(dir string) {
		body, err := os.ReadFile(filepath.Join(dir, "pin.json"))
		must(err)
		text := strings.Replace(string(body), "\"schema\": 1", "\"schema\": 1, \"schema\": 1", 1)
		must(os.WriteFile(filepath.Join(dir, "pin.json"), []byte(text), 0o644))
	}, "a duplicate pin key is refused: duplicate key", "", "", nil, nil)

	nested := filepath.Join(base, "nested")
	records := syntheticRecords(pinsCtx.repoRoot, "", "", nil, nil)
	header, notices, err := goplsfixture.ReadNotices(records.files[licenseFile])
	must(err)
	notices = append(notices, goplsfixture.Notice{
		Path: depModule, Version: "v1.0.0", Name: "sub/LICENSE", Body: []byte("nested\n")})
	records.files[licenseFile] = goplsfixture.FrameNotices(header, notices)
	for _, item := range asArray(records.pin["modules"]) {
		module := asObject(item)
		if module["path"] == depModule {
			licenses := asArray(module["licenses"])
			module["licenses"] = append(licenses, map[string]any{
				"name": "sub/LICENSE", "sha256": goplsfixture.SHA256Hex([]byte("nested\n"))})
		}
	}
	asObject(records.pin["files"])[licenseFile] = goplsfixture.SHA256Hex(records.files[licenseFile])
	writeRecords(nested, records)
	add("an unreviewed nested notice layout is refused", nested, "unsupported license layout", false)

	traversal := filepath.Join(base, "traversal")
	records = syntheticRecords(pinsCtx.repoRoot, "", "", nil, nil)
	firstLicense := asObject(asArray(asObject(asArray(records.pin["modules"])[0])["licenses"])[0])
	firstLicense["name"] = "../LICENSE"
	writeRecords(traversal, records)
	add("a relative notice path is refused", traversal, "not a canonical relative path", false)
	return cases
}

func (s *pinsSuite) checkRecord(helper, directory string, expectGopls, expectGo *string) goplsfixture.Result {
	argv := []string{"check", directory}
	if expectGopls != nil {
		argv = append(argv, "--expect-gopls", *expectGopls)
	}
	if expectGo != nil {
		argv = append(argv, "--expect-go", *expectGo)
	}
	return s.helperRun(helper, argv...)
}

func (s *pinsSuite) refusesCheck(name, helper, directory, expected string, expectGopls, expectGo *string) {
	result := s.checkRecord(helper, directory, expectGopls, expectGo)
	s.check(name, result.Status == 1 && strings.Contains(result.Stderr, expected) && result.Stdout == "",
		fmt.Sprintf("(status %d, %q/%q)", result.Status, strings.TrimSpace(result.Stdout), strings.TrimSpace(result.Stderr)))
}

func (s *pinsSuite) testReaderRecords(base, helper string) {
	s.block("check: independently authored records through the shipped reader")
	cases := s.recordCases(base)
	for _, c := range cases {
		if c.accept {
			result := s.checkRecord(helper, c.dir, nil, nil)
			s.check(c.sentence, result.Status == 0 && result.Stdout == releaseLine && result.Stderr == "",
				fmt.Sprintf("(status %d, %q, %q)", result.Status, result.Stdout, strings.TrimSpace(result.Stderr)))
		} else {
			s.refusesCheck(c.sentence, helper, c.dir, c.fragment, nil, nil)
		}
	}
	positive := filepath.Join(base, "positive")
	document := pinDocument(positive)
	body, err := os.ReadFile(filepath.Join(positive, "go.sum"))
	must(err)
	_, modSums := readGoSum(string(body))
	versions := map[string]string{}
	for _, item := range asArray(document["modules"]) {
		module := asObject(item)
		versions[module["path"].(string)] = module["version"].(string)
	}
	rootEvidenceBody, err := os.ReadFile(filepath.Join(positive, "gopls.go.mod"))
	must(err)
	s.check("the root go.mod evidence is bound by go.sum",
		modSums[rootModule] == h1GoMod(rootEvidenceBody) && versions[rootModule] == document["gopls"], "")

	wrapperBody, err := os.ReadFile(filepath.Join(positive, "go.mod"))
	must(err)
	wrapperRe := regexp.MustCompile(`(?m)^\t(\S+) (\S+) // indirect$`)
	wrapperMatches := wrapperRe.FindAllStringSubmatch(string(wrapperBody), -1)
	rootRe := regexp.MustCompile(`(?m)^\t(\S+) (\S+)$`)
	rootMatches := rootRe.FindAllStringSubmatch(string(rootEvidenceBody), -1)
	wrapperReq := map[string]bool{}
	for _, match := range wrapperMatches {
		wrapperReq[match[1]] = true
	}
	rootReq := map[string]bool{}
	for _, match := range rootMatches {
		rootReq[match[1]] = true
	}
	moduleSet := map[string]bool{}
	for _, item := range asArray(document["modules"]) {
		moduleSet[asObject(item)["path"].(string)] = true
	}
	equalSets := len(moduleSet) == len(wrapperReq)
	for name := range moduleSet {
		if !wrapperReq[name] {
			equalSets = false
		}
	}
	rootSubset := true
	for name := range rootReq {
		if !wrapperReq[name] {
			rootSubset = false
		}
	}
	s.check("the reviewed set equals the wrapper requirements", equalSets && rootSubset, "")

	authentication := reviewedAuthentication(pinsCtx.repoRoot)
	emitted := asObject(document["authentication"])
	s.check("the emitted synthetic record carries the committed review constants",
		emitted["determination"] == authentication["determination"] &&
			emitted["follow_up"] == authentication["follow_up"] &&
			emitted["notice_policy"] == authentication["notice_policy"], "")
	s.check("an unlisted synthetic selection projects an empty signature inventory",
		len(asArray(emitted["known_vcs_signatures"])) == 0, "")

	expect := "v0.0.2"
	s.refusesCheck("an asserted gopls version that disagrees is refused", helper, positive,
		"asserted gopls version", &expect, nil)
	expectGo := "1.26.5"
	s.refusesCheck("an asserted Go version that disagrees is refused", helper, positive,
		fmt.Sprintf("pin generated with go%s; the layer installs go1.26.5", pinnedGo), nil, &expectGo)

	raw, err := os.ReadFile(filepath.Join(positive, licenseFile))
	must(err)
	header, notices, err := goplsfixture.ReadNotices(raw)
	must(err)
	s.check("the framing round-trips byte for byte",
		bytes.Equal(goplsfixture.FrameNotices(header, notices), raw) && len(notices) == 2, "")
}
