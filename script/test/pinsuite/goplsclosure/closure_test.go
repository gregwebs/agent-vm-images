package goplsclosure

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const (
	pinnedRelease = "v0.23.0"
	pinnedGo      = "1.27.3"
	rootModule    = "golang.org/x/tools/gopls"
	goModFile     = "go.mod"
	goSumFile     = "go.sum"
	rootEvidence  = "gopls.go.mod"
	pinFile       = "pin.json"
	licenseFile   = "THIRD_PARTY_LICENSES"
	accept        = 0
	refuse        = 1
)

type familiesMap map[string]int

var closureFamilies = familiesMap{
	"committed bytes accepted": 4,
	"input set":                5,
	"pin grammar":              10,
	"file digests":             4,
	"wrapper canonical form":   6,
	"checksums":                6,
	"root evidence h1":         1,
	"adoption and language":    5,
	"module list":              2,
	"notices":                  5,
	"review scope":             10,
	"caller assertions":        3,
	"fixed G3":                 7,
	"deleted oracle":           70,
}

const (
	minimumCases    = 68 + 0
	minimumAccepts  = 5
	minimumRefuses  = 63
	minimumFamilies = 14
)

type formerDivergence struct {
	goStatus   int
	goFragment string
	python     int
	reason     string
}

var formerDivergences = map[string]formerDivergence{
	"FIXED (#188 G3): root evidence names another module": {
		refuse, "the module directive must be " + rootModule, accept,
		"the Python evidence reader never reads the module directive, so a wrong one passed (Python accepted, 2026-12-10); this reader refuses it (#188 G3)"},
	"FIXED (#188 G3): root evidence has an unfinished require block": {
		refuse, "unterminated require block", accept,
		"the Python evidence reader never checks that a require block was closed (Python accepted, 2026-12-10); this reader refuses it (#188 G3)"},
	"FIXED (#188 G3): root evidence carries a tab-separated require directive": {
		accept, "", refuse,
		"the Python evidence reader split the directive on one space, so a tab-separated require directive was invisible and its module was then refused as unadopted (Python refused, 2026-12-10); this reader reads it as Go does (#188 G3)"},
	"FIXED (#188 G3): a duplicated framed notice": {
		refuse, "duplicate notice section for ", accept,
		"the Python loader indexed framed notices by identity, so a duplicate frame collapsed and the notice set still balanced (Python accepted, 2026-12-10); this reader refuses the duplicate (#188 G3)"},
	"FIXED (#188 G3): a duplicate notice name in one module": {
		refuse, "pin.json: duplicate notice ", accept,
		"the Python loader keyed a module's notice rows by name, so a repeated row collapsed (Python accepted, 2026-12-10); this reader refuses it (#188 G3)"},
	"FIXED (#188 G3): two versions of one module path": {
		refuse, "is selected at both", accept,
		"the Python loader keyed the selection by module path, so a second version of one path vanished before the version comparisons (Python accepted, 2026-12-10); this reader refuses it (#188 G3)"},
	"FIXED (#188 G3): an explicitly empty gopls assertion": {
		refuse, "--expect-gopls: expected an exact vX.Y.Z release version", accept,
		"argparse defaulted --expect-gopls to None and the Python reader tested truthiness, so an explicitly empty value meant \"unset\" (Python accepted, 2026-12-10); the Go flag is a pointer, so an empty assertion fails closed"},
}

type caseSpec struct {
	name     string
	mutate   func(string)
	expect   int
	fragment string
	family   string
	former   *formerDivergence
	args     []string
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func readFile(dir, name string) []byte {
	body, err := os.ReadFile(filepath.Join(dir, name))
	must(err)
	return body
}

func writeFile(dir, name string, content []byte) {
	must(os.WriteFile(filepath.Join(dir, name), content, 0o644))
}

func rewriteFile(dir, name string, mutate func([]byte) []byte) {
	before := readFile(dir, name)
	after := mutate(append([]byte(nil), before...))
	if bytes.Equal(after, before) {
		panic(fmt.Sprintf("%s: the mutation did not apply", name))
	}
	writeFile(dir, name, after)
}

func appendFile(dir, name string, text []byte) {
	rewriteFile(dir, name, func(raw []byte) []byte { return append(raw, text...) })
}

func dropLine(dir, name, fragment string) {
	rewriteFile(dir, name, func(raw []byte) []byte {
		lines := strings.Split(string(raw), "\n")
		kept := []string{}
		for _, line := range lines {
			if !strings.Contains(line, fragment) {
				kept = append(kept, line)
			}
		}
		if len(kept) != len(lines)-1 {
			panic(fmt.Sprintf("%s: no single line carries %q", name, fragment))
		}
		return []byte(strings.Join(kept, "\n"))
	})
}

func decodeJSON(raw []byte) map[string]any {
	var document map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	must(decoder.Decode(&document))
	return document
}

func object(value any) map[string]any {
	if value == nil {
		return nil
	}
	return value.(map[string]any)
}

func array(value any) []any {
	return value.([]any)
}

func encodeJSON(document any) []byte {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	must(encoder.Encode(document))
	return buffer.Bytes()
}

func editPin(dir string, edit func(map[string]any)) {
	document := decodeJSON(readFile(dir, pinFile))
	edit(document)
	writeFile(dir, pinFile, encodeJSON(document))
}

func repin(dir string) {
	digests := map[string]any{}
	for _, name := range []string{goModFile, goSumFile, rootEvidence, licenseFile} {
		digests[name] = goplsfixture.SHA256Hex(readFile(dir, name))
	}
	editPin(dir, func(document map[string]any) {
		document["files"] = digests
		auth := object(document["authentication"])
		scope := object(auth["scope"])
		scope[goModFile] = digests[goModFile]
		scope[goSumFile] = digests[goSumFile]
	})
}

func h1OfGoMod(raw []byte) string { return goplsfixture.H1GoMod(raw) }

func repinRootEvidence(dir string) {
	digest := h1OfGoMod(readFile(dir, rootEvidence))
	rewriteFile(dir, goSumFile, func(raw []byte) []byte {
		lines := strings.Split(string(raw), "\n")
		replaced := 0
		for index, line := range lines {
			fields := strings.Split(line, " ")
			if len(fields) == 3 && fields[0] == rootModule && strings.HasSuffix(fields[1], "/go.mod") {
				lines[index] = strings.Join([]string{fields[0], fields[1], digest}, " ")
				replaced++
			}
		}
		if replaced != 1 {
			panic("go.sum: no root go.mod line to re-bind")
		}
		return []byte(strings.Join(lines, "\n"))
	})
	editPin(dir, func(document map[string]any) {
		for _, item := range array(document["modules"]) {
			module := object(item)
			if module["path"] == rootModule {
				module["go_mod_h1"] = digest
			}
		}
	})
	repin(dir)
}

func noticeFrames(dir string) ([]byte, [][]byte) {
	raw := readFile(dir, licenseFile)
	marker := []byte("=== ")
	first := bytes.Index(raw, marker)
	if first < 0 {
		panic("no notice marker")
	}
	header := raw[:first]
	rest := raw[first:]
	frames := [][]byte{}
	for len(rest) > 0 {
		following := bytes.Index(rest[len(marker):], marker)
		if following < 0 {
			frames = append(frames, rest)
			break
		}
		cut := len(marker) + following
		frames = append(frames, rest[:cut])
		rest = rest[cut:]
	}
	if len(frames) < 30 {
		panic(fmt.Sprintf("found %d notice frames, want at least 30", len(frames)))
	}
	if !bytes.Equal(append(append([]byte{}, header...), bytes.Join(frames, nil)...), raw) {
		panic("the frame split does not rejoin")
	}
	return header, frames
}

func writeFrames(dir string, header []byte, frames [][]byte) {
	writeFile(dir, licenseFile, append(append([]byte{}, header...), bytes.Join(frames, nil)...))
}

func frame(path, version, name string, body []byte) []byte {
	digest := goplsfixture.SHA256Hex(body)
	line := fmt.Sprintf("=== %s %s %s bytes=%d sha256=%s\n", path, version, name, len(body), digest)
	return append(append([]byte(line), body...), '\n')
}

func secondVersion(dir, path, version, other string) {
	header, frames := noticeFrames(dir)
	prefix := fmt.Sprintf("=== %s %s ", path, version)
	selected := -1
	for index, candidate := range frames {
		if bytes.HasPrefix(candidate, []byte(prefix)) {
			if selected >= 0 {
				selected = -2
				break
			}
			selected = index
		}
	}
	if selected < 0 {
		panic(fmt.Sprintf("no single frame for %s@%s", path, version))
	}
	moved := bytes.Replace(frames[selected], []byte(prefix), []byte(fmt.Sprintf("=== %s %s ", path, other)), 1)
	frames = append(frames, moved)
	writeFrames(dir, header, frames)

	readings := map[string]string{}
	editPin(dir, func(document map[string]any) {
		modules := array(document["modules"])
		for index, item := range modules {
			module := object(item)
			if module["path"] == path && module["version"] == version {
				readings["h1"] = module["h1"].(string)
				readings["go_mod_h1"] = module["go_mod_h1"].(string)
				duplicate := map[string]any{}
				for key, value := range module {
					duplicate[key] = value
				}
				duplicate["version"] = other
				rebuilt := append([]any{}, modules[:index]...)
				rebuilt = append(rebuilt, duplicate)
				rebuilt = append(rebuilt, modules[index:]...)
				document["modules"] = rebuilt
				return
			}
		}
		panic(fmt.Sprintf("the pin does not select %s@%s", path, version))
	})
	rewriteFile(dir, goSumFile, func(raw []byte) []byte {
		lines := strings.Split(string(raw), "\n")
		inserted := false
		kept := []string{}
		for _, line := range lines {
			if !inserted && strings.HasPrefix(line, path+" "+version+" ") {
				kept = append(kept, path+" "+other+" "+readings["h1"])
				kept = append(kept, path+" "+other+"/go.mod "+readings["go_mod_h1"])
				inserted = true
			}
			kept = append(kept, line)
		}
		if !inserted {
			panic(fmt.Sprintf("go.sum: no lines for %s %s", path, version))
		}
		return []byte(strings.Join(kept, "\n"))
	})
}

func replaceDigestCharacter(dir, prefix string) {
	rewriteFile(dir, goSumFile, func(raw []byte) []byte {
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			digest := line[len(prefix):]
			replacement := "A"
			if strings.HasPrefix(digest, "A") {
				replacement = "B"
			}
			return []byte(strings.Replace(string(raw), line, prefix+replacement+digest[1:], 1))
		}
		panic(fmt.Sprintf("no line named by %q", prefix))
	})
}

func editAuth(dir string, edit func(map[string]any)) {
	editPin(dir, func(document map[string]any) {
		edit(object(document["authentication"]))
	})
	repin(dir)
}

func scopeRoot(dir string) {
	editAuth(dir, func(auth map[string]any) {
		object(auth["scope"])["root"] = rootModule + "@v0.22.0"
	})
}

func scopeSums(dir string) {
	// The scope digest is the mutation, so this one does not re-pin.
	editPin(dir, func(document map[string]any) {
		object(object(document["authentication"])["scope"])[goSumFile] = strings.Repeat("0", 64)
	})
}

func reviewDate(dir string) {
	editAuth(dir, func(auth map[string]any) { auth["reviewed_on"] = "2026-02-30" })
}

func determination(dir string) {
	editAuth(dir, func(auth map[string]any) { auth["determination"] = "trust-me-v1" })
}

func sumdb(dir string) {
	editAuth(dir, func(auth map[string]any) { auth["sumdb"] = "sum.golang.org" })
}

func emptyEvidence(dir string) {
	editAuth(dir, func(auth map[string]any) { auth["evidence"] = []any{} })
}

func signatureVerified(dir string) {
	editAuth(dir, func(auth map[string]any) {
		object(array(auth["known_vcs_signatures"])[0])["verified"] = true
	})
}

func signatureVersion(dir string) {
	editAuth(dir, func(auth map[string]any) {
		object(array(auth["known_vcs_signatures"])[0])["version"] = "v1.7.0"
	})
}

func provenanceSource(dir string) {
	editPin(dir, func(document map[string]any) {
		object(document["provenance"])["source"] = "https://proxy.golang.org/" + rootModule + "/@v/v0.22.0.info"
	})
	repin(dir)
}

func provenanceAuthenticated(dir string) {
	editPin(dir, func(document map[string]any) {
		object(document["provenance"])["authenticated"] = true
	})
	repin(dir)
}

func symlinkInput(dir string) {
	path := filepath.Join(dir, goSumFile)
	must(os.Remove(path))
	must(os.Symlink(goModFile, path))
}

func directoryInput(dir string) {
	path := filepath.Join(dir, pinFile)
	must(os.Remove(path))
	must(os.Mkdir(path, 0o755))
}

func wrapperReplace(dir string) {
	appendFile(dir, goModFile, []byte("\nreplace github.com/fatih/camelcase => github.com/fatih/camelcase v1.0.0\n"))
	repin(dir)
}

func wrapperToolchain(dir string) {
	appendFile(dir, goModFile, []byte("\ntoolchain go1.99.0\n"))
	repin(dir)
}

func removeLastParen(raw []byte) []byte {
	text := string(raw)
	index := strings.LastIndex(text, ")")
	if index < 0 {
		panic("no closing parenthesis")
	}
	return []byte(text[:index] + text[index+1:])
}

func wrapperUnfinished(dir string) {
	rewriteFile(dir, goModFile, removeLastParen)
	repin(dir)
}

func wrapperModule(dir string) {
	rewriteFile(dir, goModFile, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw),
			"module agent-vm.invalid/go-dev/gopls-closure", "module agent-vm.invalid/other", 1))
	})
	repin(dir)
}

func wrapperTool(dir string) {
	rewriteFile(dir, goModFile, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw), "tool "+rootModule, "tool "+rootModule+"d", 1))
	})
	repin(dir)
}

func wrapperUnsorted(dir string) {
	rewriteFile(dir, goModFile, func(raw []byte) []byte {
		lines := strings.Split(string(raw), "\n")
		for index := 0; index+1 < len(lines); index++ {
			if strings.HasPrefix(lines[index], "\t") && strings.HasPrefix(lines[index+1], "\t") {
				lines[index], lines[index+1] = lines[index+1], lines[index]
				return []byte(strings.Join(lines, "\n"))
			}
		}
		panic("no two adjacent requires to swap")
	})
	repin(dir)
}

func swapAdjacentSums(dir string) {
	rewriteFile(dir, goSumFile, func(raw []byte) []byte {
		lines := strings.Split(string(raw), "\n")
		for index := 0; index+1 < len(lines); index++ {
			if strings.HasPrefix(lines[index], "github.com/fatih/camelcase ") &&
				strings.HasPrefix(lines[index+1], "github.com/fatih/camelcase ") {
				lines[index], lines[index+1] = lines[index+1], lines[index]
				return []byte(strings.Join(lines, "\n"))
			}
		}
		panic("no two adjacent sums for one module to swap")
	})
}

func rootEvidenceDesync(dir string) {
	appendFile(dir, rootEvidence, []byte("\n// re-pinned evidence only\n"))
	repin(dir)
}

func adoptionVersion(dir string) {
	rewriteFile(dir, goModFile, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw), "\tgithub.com/fsnotify/fsnotify v1.9.0",
			"\tgithub.com/fsnotify/fsnotify v1.10.0", 1))
	})
	repin(dir)
}

func adoptionAbsent(dir string) {
	rewriteFile(dir, goModFile, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw), "\tgithub.com/fatih/structtag v1.2.0",
			"\tgithub.com/fatih/structtagx v1.2.0", 1))
	})
	repin(dir)
}

func wrapperGoMismatch(dir string) {
	rewriteFile(dir, goModFile, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw), "\ngo 1.26.0\n", "\ngo 1.26.1\n", 1))
	})
	repin(dir)
}

func languageTooNew(dir string) {
	for _, name := range []string{goModFile, rootEvidence} {
		rewriteFile(dir, name, func(raw []byte) []byte {
			return []byte(strings.Replace(string(raw), "\ngo 1.26.0\n", "\ngo 1.99.0\n", 1))
		})
	}
	repinRootEvidence(dir)
}

func modulesUnsorted(dir string) {
	editPin(dir, func(document map[string]any) {
		modules := array(document["modules"])
		modules[0], modules[1] = modules[1], modules[0]
	})
	repin(dir)
}

func modulesDuplicateRow(dir string) {
	editPin(dir, func(document map[string]any) {
		modules := array(document["modules"])
		document["modules"] = append(modules, modules[0])
	})
	repin(dir)
}

func noticeBodyDrift(dir string) {
	header, frames := noticeFrames(dir)
	modified := append([]byte(nil), frames[0]...)
	newline := bytes.IndexByte(modified, '\n')
	if newline < 0 {
		panic("no frame newline")
	}
	modified[newline+1] ^= 0x20
	writeFrames(dir, header, append([][]byte{modified}, frames[1:]...))
	repin(dir)
}

func noticeNestedLayout(dir string) {
	header, frames := noticeFrames(dir)
	body := []byte("nested notice bytes\n")
	extra := frame("github.com/fatih/camelcase", "v1.0.0", "sub/LICENSE", body)
	writeFrames(dir, header, append(frames, extra))
	digest := goplsfixture.SHA256Hex(body)
	editPin(dir, func(document map[string]any) {
		for _, item := range array(document["modules"]) {
			module := object(item)
			if module["path"] == "github.com/fatih/camelcase" && module["version"] == "v1.0.0" {
				licenses := array(module["licenses"])
				module["licenses"] = append(licenses, map[string]any{"name": "sub/LICENSE", "sha256": digest})
				return
			}
		}
		panic("the pin does not select the module the notice frames")
	})
	repin(dir)
}

func noticeHeader(dir string) {
	rewriteFile(dir, licenseFile, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw),
			"for "+rootModule+" v0.23.0", "for "+rootModule+" v0.22.0", 1))
	})
	repin(dir)
}

func noticeTruncated(dir string) {
	rewriteFile(dir, licenseFile, func(raw []byte) []byte { return raw[:len(raw)-1] })
	repin(dir)
}

func rootEvidenceModule(dir string) {
	rewriteFile(dir, rootEvidence, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw), "module "+rootModule, "module "+rootModule+"x", 1))
	})
	repinRootEvidence(dir)
}

func rootEvidenceUnfinished(dir string) {
	rewriteFile(dir, rootEvidence, removeLastParen)
	repinRootEvidence(dir)
}

func rootEvidenceTab(dir string) {
	rewriteFile(dir, rootEvidence, func(raw []byte) []byte {
		text := strings.Replace(string(raw), "\tgithub.com/fsnotify/fsnotify v1.9.0\n", "", 1)
		return []byte(text + "\nrequire\tgithub.com/fsnotify/fsnotify v1.9.0\n")
	})
	repinRootEvidence(dir)
}

func adoptionRemoved(dir string) {
	rewriteFile(dir, rootEvidence, func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw),
			"\tgithub.com/fatih/structtag v1.2.0 // indirect\n", "", 1))
	})
	repinRootEvidence(dir)
}

func noticeCountOverflow(dir string) {
	rewriteFile(dir, licenseFile, func(raw []byte) []byte {
		start := bytes.Index(raw, []byte("bytes="))
		if start < 0 {
			panic("no bytes= field")
		}
		start += len("bytes=")
		end := start
		for end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
			end++
		}
		return append(append(append([]byte{}, raw[:start]...), []byte("18446744073709551615")...), raw[end:]...)
	})
	repin(dir)
}

func noticeDuplicateFrame(dir string) {
	header, frames := noticeFrames(dir)
	writeFrames(dir, header, append(frames, frames[0]))
	repin(dir)
}

func noticeDuplicateName(dir string) {
	editPin(dir, func(document map[string]any) {
		for _, item := range array(document["modules"]) {
			module := object(item)
			if module["path"] == "github.com/fatih/camelcase" {
				licenses := array(module["licenses"])
				module["licenses"] = append(licenses, licenses[0])
				return
			}
		}
		panic("the pin does not select the camelcase module")
	})
	repin(dir)
}

func moduleTwoVersions(dir string) {
	secondVersion(dir, "github.com/fatih/camelcase", "v1.0.0", "v0.0.1")
	repin(dir)
}

func noMutation(string) {}

func buildCorpus() []caseSpec {
	cases := []caseSpec{}
	add := func(c caseSpec) { cases = append(cases, c) }

	add(caseSpec{name: "committed data", mutate: noMutation, expect: accept})
	add(caseSpec{name: "committed data with the recipe assertions", mutate: noMutation, expect: accept,
		args: []string{"--expect-gopls", pinnedRelease, "--expect-go", pinnedGo}})
	add(caseSpec{name: "committed data with the release assertion alone", mutate: noMutation, expect: accept,
		args: []string{"--expect-gopls", pinnedRelease}})
	add(caseSpec{name: "committed data with the compiler assertion alone", mutate: noMutation, expect: accept,
		args: []string{"--expect-go", pinnedGo}})

	add(caseSpec{name: "a missing input", mutate: func(dir string) {
		must(os.Remove(filepath.Join(dir, goSumFile)))
	}, expect: refuse, fragment: "missing input: go.sum"})
	add(caseSpec{name: "an unreviewed extra input", mutate: func(dir string) {
		writeFile(dir, ".extra", []byte("unexpected"))
	}, expect: refuse, fragment: "unreviewed input: .extra"})
	add(caseSpec{name: "a missing input beside an unreviewed one", mutate: func(dir string) {
		must(os.Remove(filepath.Join(dir, goSumFile)))
		writeFile(dir, ".extra", []byte("unexpected"))
	}, expect: refuse, fragment: "missing input: go.sum"})
	add(caseSpec{name: "a symlinked input", mutate: symlinkInput, expect: refuse, fragment: "symlink go.sum"})
	add(caseSpec{name: "a directory where an input belongs", mutate: directoryInput, expect: refuse,
		fragment: "not a regular file: pin.json"})

	add(caseSpec{name: "an unknown pin key", mutate: func(dir string) {
		editPin(dir, func(document map[string]any) { document["extra"] = true })
	}, expect: refuse, fragment: "pin.json: unknown key 'extra'"})
	add(caseSpec{name: "a missing pin key", mutate: func(dir string) {
		editPin(dir, func(document map[string]any) { delete(document, "gopls") })
	}, expect: refuse, fragment: "pin.json: missing 'gopls'"})
	add(caseSpec{name: "schema written as a float", mutate: func(dir string) {
		rewriteFile(dir, pinFile, func(raw []byte) []byte {
			return []byte(strings.Replace(string(raw), "\"schema\": 1", "\"schema\": 1.0", 1))
		})
	}, expect: refuse, fragment: "schema: expected an integer"})
	add(caseSpec{name: "schema written as a boolean", mutate: func(dir string) {
		rewriteFile(dir, pinFile, func(raw []byte) []byte {
			return []byte(strings.Replace(string(raw), "\"schema\": 1", "\"schema\": true", 1))
		})
	}, expect: refuse, fragment: "schema: expected an integer"})
	add(caseSpec{name: "a duplicate pin key", mutate: func(dir string) {
		rewriteFile(dir, pinFile, func(raw []byte) []byte {
			return []byte(strings.Replace(string(raw), "\"gopls\": \"v0.23.0\"",
				"\"gopls\": \"v0.23.0\", \"gopls\": \"v0.23.0\"", 1))
		})
	}, expect: refuse, fragment: "duplicate key 'gopls'"})
	add(caseSpec{name: "a leading byte-order mark", mutate: func(dir string) {
		rewriteFile(dir, pinFile, func(raw []byte) []byte {
			return append([]byte{0xef, 0xbb, 0xbf}, raw...)
		})
	}, expect: refuse, fragment: "leading UTF-8 BOM is not accepted"})
	add(caseSpec{name: "a NaN constant", mutate: func(dir string) {
		rewriteFile(dir, pinFile, func(raw []byte) []byte {
			return []byte(strings.Replace(string(raw), "\"schema\": 1", "\"schema\": NaN", 1))
		})
	}, expect: refuse, fragment: "not valid JSON"})
	add(caseSpec{name: "the wrong wrapper module", mutate: func(dir string) {
		editPin(dir, func(document map[string]any) { document["module"] = "agent-vm.invalid/other" })
	}, expect: refuse, fragment: "module must be agent-vm.invalid/go-dev/gopls-closure"})
	add(caseSpec{name: "a release that is not an exact version", mutate: func(dir string) {
		editPin(dir, func(document map[string]any) { document["gopls"] = "v0.23" })
	}, expect: refuse, fragment: "gopls: expected an exact vX.Y.Z release version"})
	add(caseSpec{name: "an unsupported schema", mutate: func(dir string) {
		editPin(dir, func(document map[string]any) { document["schema"] = 2 })
	}, expect: refuse, fragment: "pin.json: unsupported schema"})

	for _, name := range []string{goModFile, goSumFile, rootEvidence, licenseFile} {
		input := name
		add(caseSpec{name: "changed bytes in " + input, mutate: func(dir string) {
			appendFile(dir, input, []byte("\n"))
		}, expect: refuse, fragment: input + ": bytes differ from the committed digest"})
	}

	add(caseSpec{name: "a replace directive in the wrapper", mutate: wrapperReplace, expect: refuse,
		fragment: "directive not allowed: replace"})
	add(caseSpec{name: "a toolchain directive in the wrapper", mutate: wrapperToolchain, expect: refuse,
		fragment: "directive not allowed: toolchain"})
	add(caseSpec{name: "an unfinished require block in the wrapper", mutate: wrapperUnfinished, expect: refuse,
		fragment: "go.mod is not in the reviewed canonical form"})
	add(caseSpec{name: "a wrapper module directive that is not the wrapper", mutate: wrapperModule, expect: refuse,
		fragment: "go.mod: module directive must be"})
	add(caseSpec{name: "a wrapper tool that is not gopls", mutate: wrapperTool, expect: refuse,
		fragment: "go.mod: tool directive must be exactly " + rootModule})
	add(caseSpec{name: "a require block out of sorted order", mutate: wrapperUnsorted, expect: refuse,
		fragment: "go.mod is not in the reviewed canonical form"})

	add(caseSpec{name: "the root zip h1 removed", mutate: func(dir string) {
		dropLine(dir, goSumFile, rootModule+" "+pinnedRelease+" h1:")
		repin(dir)
	}, expect: refuse, fragment: "go.sum lacks h1 for " + rootModule + "@" + pinnedRelease})
	add(caseSpec{name: "the root go.mod h1 removed", mutate: func(dir string) {
		dropLine(dir, goSumFile, rootModule+" "+pinnedRelease+"/go.mod h1:")
		repin(dir)
	}, expect: refuse, fragment: "go.sum lacks go.mod hash for " + rootModule + "@" + pinnedRelease})
	add(caseSpec{name: "a module go.mod h1 moved", mutate: func(dir string) {
		replaceDigestCharacter(dir, "github.com/fatih/camelcase v1.0.0/go.mod h1:")
		repin(dir)
	}, expect: refuse, fragment: "go.mod h1 differs from go.sum"})
	add(caseSpec{name: "a conflicting duplicate sum", mutate: func(dir string) {
		appendFile(dir, goSumFile, []byte("github.com/fatih/camelcase v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"))
		repin(dir)
	}, expect: refuse, fragment: "conflicting"})
	add(caseSpec{name: "two sums out of semver order", mutate: func(dir string) {
		swapAdjacentSums(dir)
		repin(dir)
	}, expect: refuse, fragment: "unsorted or duplicated entries"})
	add(caseSpec{name: "a malformed sum line", mutate: func(dir string) {
		appendFile(dir, goSumFile, []byte("mvdan.cc/gofumpt v0.10.0\n"))
		repin(dir)
	}, expect: refuse, fragment: "malformed line"})

	add(caseSpec{name: "root evidence bytes moved after its digest", mutate: rootEvidenceDesync, expect: refuse,
		fragment: "root go.mod evidence does not match go.sum"})

	add(caseSpec{name: "a selected version the root does not require", mutate: adoptionVersion, expect: refuse,
		fragment: "differs from the root module's requirement"})
	add(caseSpec{name: "a selected module the root does not name", mutate: adoptionAbsent, expect: refuse,
		fragment: "is not required by the root module"})
	add(caseSpec{name: "a root requirement removed from the evidence", mutate: adoptionRemoved, expect: refuse,
		fragment: "is not required by the root module"})
	add(caseSpec{name: "a wrapper go directive that disagrees", mutate: wrapperGoMismatch, expect: refuse,
		fragment: "does not equal the root module"})
	add(caseSpec{name: "a language newer than the compiler", mutate: languageTooNew, expect: refuse,
		fragment: "is newer than the pinned compiler"})

	add(caseSpec{name: "modules out of path order", mutate: modulesUnsorted, expect: refuse,
		fragment: "pin.json: modules must be sorted by path"})
	add(caseSpec{name: "the same module row twice", mutate: modulesDuplicateRow, expect: refuse,
		fragment: "pin.json: duplicate module"})
	add(caseSpec{name: "a notice body that breaks its frame digest", mutate: noticeBodyDrift, expect: refuse,
		fragment: "license evidence differs from the committed digest"})
	add(caseSpec{name: "an unreviewed nested notice layout", mutate: noticeNestedLayout, expect: refuse,
		fragment: "unsupported license layout"})
	add(caseSpec{name: "a notice header naming another release", mutate: noticeHeader, expect: refuse,
		fragment: "header disagrees with the pinned release"})
	add(caseSpec{name: "a truncated final notice frame", mutate: noticeTruncated, expect: refuse,
		fragment: "section is not newline-terminated"})
	add(caseSpec{name: "a frame count larger than the file", mutate: noticeCountOverflow, expect: refuse,
		fragment: "truncated section for "})

	for _, entry := range []struct {
		name     string
		mutate   func(string)
		fragment string
	}{
		{"a scope naming another root", scopeRoot, "scope root"},
		{"a scope that does not cover the committed sums", scopeSums, "digests differ from the committed files"},
		{"a date that is not a calendar day", reviewDate, "not a calendar date: 2026-02-30"},
		{"an unsupported determination", determination, "unsupported determination"},
		{"a sumdb that is not the reviewed key", sumdb, "sumdb is not the reviewed verifier key"},
		{"empty evidence", emptyEvidence, "evidence must be recorded"},
		{"a signature claimed as verified", signatureVerified, "does not verify VCS signatures"},
		{"a signature row that outlived its version", signatureVersion, "but the closure selects"},
		{"an origin that is not this release", provenanceSource, "not the canonical proxy .info origin"},
		{"an authenticated provenance claim", provenanceAuthenticated, "unauthenticated metadata"},
	} {
		add(caseSpec{name: entry.name, mutate: entry.mutate, expect: refuse, fragment: entry.fragment})
	}

	add(caseSpec{name: "a wrong gopls assertion", mutate: noMutation, expect: refuse,
		fragment: fmt.Sprintf("asserted gopls version v0.24.0 != pinned %s", pinnedRelease),
		args:     []string{"--expect-gopls", "v0.24.0"}})
	add(caseSpec{name: "a wrong Go assertion", mutate: noMutation, expect: refuse,
		fragment: fmt.Sprintf("pin generated with go%s; the layer installs go1.27.4", pinnedGo),
		args:     []string{"--expect-go", "1.27.4"}})
	add(caseSpec{name: "a malformed gopls assertion", mutate: noMutation, expect: refuse,
		fragment: "--expect-gopls: expected an exact vX.Y.Z release version",
		args:     []string{"--expect-gopls", "v0.23"}})

	fixed := func(name string, mutate func(string), args ...string) caseSpec {
		entry, ok := formerDivergences[name]
		if !ok {
			panic(name + ": former divergence without a registered entry")
		}
		copy := entry
		return caseSpec{name: name, mutate: mutate, expect: entry.goStatus,
			fragment: entry.goFragment, former: &copy, args: args}
	}
	add(fixed("FIXED (#188 G3): root evidence names another module", rootEvidenceModule))
	add(fixed("FIXED (#188 G3): root evidence has an unfinished require block", rootEvidenceUnfinished))
	add(fixed("FIXED (#188 G3): root evidence carries a tab-separated require directive", rootEvidenceTab))
	add(fixed("FIXED (#188 G3): a duplicated framed notice", noticeDuplicateFrame))
	add(fixed("FIXED (#188 G3): a duplicate notice name in one module", noticeDuplicateName))
	add(fixed("FIXED (#188 G3): two versions of one module path", moduleTwoVersions))
	add(fixed("FIXED (#188 G3): an explicitly empty gopls assertion", noMutation, "--expect-gopls", ""))
	return cases
}

var caseFamily = map[string]string{
	"committed data": "committed bytes accepted",
	"committed data with the recipe assertions":        "committed bytes accepted",
	"committed data with the release assertion alone":  "committed bytes accepted",
	"committed data with the compiler assertion alone": "committed bytes accepted",
	"a missing input":                                                          "input set",
	"an unreviewed extra input":                                                "input set",
	"a missing input beside an unreviewed one":                                 "input set",
	"a symlinked input":                                                        "input set",
	"a directory where an input belongs":                                       "input set",
	"an unknown pin key":                                                       "pin grammar",
	"a missing pin key":                                                        "pin grammar",
	"schema written as a float":                                                "pin grammar",
	"schema written as a boolean":                                              "pin grammar",
	"a duplicate pin key":                                                      "pin grammar",
	"a leading byte-order mark":                                                "pin grammar",
	"a NaN constant":                                                           "pin grammar",
	"the wrong wrapper module":                                                 "pin grammar",
	"a release that is not an exact version":                                   "pin grammar",
	"an unsupported schema":                                                    "pin grammar",
	"changed bytes in " + goModFile:                                            "file digests",
	"changed bytes in " + goSumFile:                                            "file digests",
	"changed bytes in " + rootEvidence:                                         "file digests",
	"changed bytes in " + licenseFile:                                          "file digests",
	"a replace directive in the wrapper":                                       "wrapper canonical form",
	"a toolchain directive in the wrapper":                                     "wrapper canonical form",
	"an unfinished require block in the wrapper":                               "wrapper canonical form",
	"a wrapper module directive that is not the wrapper":                       "wrapper canonical form",
	"a wrapper tool that is not gopls":                                         "wrapper canonical form",
	"a require block out of sorted order":                                      "wrapper canonical form",
	"the root zip h1 removed":                                                  "checksums",
	"the root go.mod h1 removed":                                               "checksums",
	"a module go.mod h1 moved":                                                 "checksums",
	"a conflicting duplicate sum":                                              "checksums",
	"two sums out of semver order":                                             "checksums",
	"a malformed sum line":                                                     "checksums",
	"root evidence bytes moved after its digest":                               "root evidence h1",
	"a selected version the root does not require":                             "adoption and language",
	"a selected module the root does not name":                                 "adoption and language",
	"a root requirement removed from the evidence":                             "adoption and language",
	"a wrapper go directive that disagrees":                                    "adoption and language",
	"a language newer than the compiler":                                       "adoption and language",
	"modules out of path order":                                                "module list",
	"the same module row twice":                                                "module list",
	"a notice body that breaks its frame digest":                               "notices",
	"an unreviewed nested notice layout":                                       "notices",
	"a notice header naming another release":                                   "notices",
	"a truncated final notice frame":                                           "notices",
	"a frame count larger than the file":                                       "notices",
	"a scope naming another root":                                              "review scope",
	"a scope that does not cover the committed sums":                           "review scope",
	"a date that is not a calendar day":                                        "review scope",
	"an unsupported determination":                                             "review scope",
	"a sumdb that is not the reviewed key":                                     "review scope",
	"empty evidence":                                                           "review scope",
	"a signature claimed as verified":                                          "review scope",
	"a signature row that outlived its version":                                "review scope",
	"an origin that is not this release":                                       "review scope",
	"an authenticated provenance claim":                                        "review scope",
	"a wrong gopls assertion":                                                  "caller assertions",
	"a wrong Go assertion":                                                     "caller assertions",
	"a malformed gopls assertion":                                              "caller assertions",
	"FIXED (#188 G3): root evidence names another module":                      "fixed G3",
	"FIXED (#188 G3): root evidence has an unfinished require block":           "fixed G3",
	"FIXED (#188 G3): root evidence carries a tab-separated require directive": "fixed G3",
	"FIXED (#188 G3): a duplicated framed notice":                              "fixed G3",
	"FIXED (#188 G3): a duplicate notice name in one module":                   "fixed G3",
	"FIXED (#188 G3): two versions of one module path":                         "fixed G3",
	"FIXED (#188 G3): an explicitly empty gopls assertion":                     "fixed G3",
}

type observation struct {
	status int
	stdout string
	stderr string
}

func buildHelper(t *testing.T, root string) string {
	t.Helper()
	result, err := goplsfixture.Run([]string{"bash", filepath.Join(root, "script", "build", "example-helper.sh"),
		"go-dev", "--root", root, "--os", goplsfixture.HostOS()}, goplsfixture.Options{Dir: root, Timeout: 30 * time.Minute})
	if err != nil || result.Status != 0 {
		t.Fatalf("cannot build the host helper: %v\n%s%s", err, result.Stdout, result.Stderr)
	}
	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	if len(lines) == 0 {
		t.Fatalf("the helper builder printed nothing")
	}
	binary := lines[len(lines)-1]
	if !filepath.IsAbs(binary) {
		t.Fatalf("the builder printed a relative path: %s", binary)
	}
	info, err := os.Stat(binary)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("the builder printed a path with no executable: %s", binary)
	}
	return binary
}

func runHelperCheck(helper, data string, args []string) observation {
	argv := append([]string{helper, "check", data}, args...)
	result, err := goplsfixture.Run(argv, goplsfixture.Options{
		Dir:     repoRootOrDie(),
		Env:     goplsfixture.MergeEnv(map[string]string{"PYTHONDONTWRITEBYTECODE": "1"}),
		Timeout: 30 * time.Minute,
	})
	if err != nil {
		panic(err)
	}
	return observation{result.Status, result.Stdout, result.Stderr}
}

func repoRootOrDie() string {
	root, err := goplsfixture.RepositoryRoot()
	if err != nil {
		panic(err)
	}
	return root
}

func failuresFor(c caseSpec, observed observation) []string {
	problems := []string{}
	if observed.status != c.expect {
		problems = append(problems, fmt.Sprintf("go status %d, want %d (%s)",
			observed.status, c.expect, strings.TrimSpace(observed.stderr)))
	}
	if c.expect == accept {
		if observed.stdout != pinnedRelease+"\n" {
			problems = append(problems, fmt.Sprintf("go accepted with stdout %q, want the selected release %q",
				observed.stdout, pinnedRelease))
		}
		if observed.stderr != "" {
			problems = append(problems, fmt.Sprintf("go accepted but wrote stderr %q", observed.stderr))
		}
	} else {
		if observed.stdout != "" {
			problems = append(problems, fmt.Sprintf("go refused but wrote stdout %q", observed.stdout))
		}
		fragment := c.fragment
		if c.former != nil {
			fragment = c.former.goFragment
		}
		if fragment != "" && !strings.Contains(observed.stderr, fragment) {
			problems = append(problems, fmt.Sprintf("go refusal %q does not name %q",
				strings.TrimSpace(observed.stderr), fragment))
		}
	}
	return problems
}

func copyDir(source, destination string) {
	entries, err := os.ReadDir(source)
	must(err)
	must(os.MkdirAll(destination, 0o755))
	for _, entry := range entries {
		src := filepath.Join(source, entry.Name())
		dst := filepath.Join(destination, entry.Name())
		if entry.IsDir() {
			copyDir(src, dst)
			continue
		}
		body, readErr := os.ReadFile(src)
		must(readErr)
		info, infoErr := entry.Info()
		mode := os.FileMode(0o644)
		if infoErr == nil {
			mode = info.Mode().Perm()
		}
		must(os.WriteFile(dst, body, mode))
	}
}

func checkWrongExpectationControl(t *testing.T, helper, scratch, data string) string {
	t.Helper()
	directory := filepath.Join(scratch, "control")
	copyDir(data, directory)
	observed := runHelperCheck(helper, directory, nil)
	wrong := caseSpec{name: "control", expect: refuse}
	if len(failuresFor(wrong, observed)) == 0 {
		t.Fatal("the comparator accepted a case whose expectation contradicts the reader; it cannot fail, so it cannot pass")
	}
	return "control: a wrong expected verdict is reported (the table, not this control, is what catches a runner substitution)"
}

func trackedBodies(t *testing.T, root string) [][2]string {
	t.Helper()
	paths, err := goplsfixture.Tracked(root)
	must(err)
	bodies := make([][2]string, 0, len(paths))
	for _, relative := range paths {
		body, err := os.ReadFile(filepath.Join(root, relative))
		if err != nil {
			continue
		}
		bodies = append(bodies, [2]string{relative, strings.ToValidUTF8(string(body), "\uFFFD")})
	}
	return bodies
}

// deletedOracleIsAbsent is the row: the controls first, then the live scan over
// the whole checkout.
//
// Its static limits, so the claim is not wider than the check:
//
//   - a name assembled at run time (`__import__('gopls_' + 'closure')`, a computed
//     exec path) is out of reach of the text and the AST scan;
//   - a reimplementation with different names and changed bytes passes: the
//     definition ban covers the deleted API's names, the digest ban exact copies only;
//   - a reimplementation in another language is not looked for. For the layer, the
//     example-layers sweep (`unguarded example script`, exact RUN shapes) refuses a
//     new script or mount; for Go code the guarded-import register and review are the
//     controls, not this row;
//   - only tracked files are scanned -- an untracked copy is invisible, which is also
//     why it cannot be productive in CI (a checkout has only tracked files);
//   - content is decoded as UTF-8 with replacement, so a name inside a compressed or
//     encoded blob is invisible;
//   - the row runs in full `contracts.sh` (CI `contracts / fast`), not in
//     `--guard-only`;
//   - it proves absence of the deleted implementations, not that nothing else reaches
//     the network or executes a program: that is the OS boundary's job in the suites,
//     and the image's `--network=none` and RUN-shape gates in the layer;
//   - the Go port's Python import and definition scan is a lexical pass: it ignores
//     comments and string contents and requires every bracket to balance, so a syntax
//     error that still balances (for example an invalid statement) is not reported as
//     unparseable the way a Python parser would;
//   - on-disk absence (`<path> is absent`) and listing absence (`<path> is not in the
//     tracked listing`) are two distinct rules: #349 split the one name the Python
//     guard printed for both.
func deletedOracleIsAbsent(t *testing.T, root string) []guardResult {
	t.Helper()
	fmt.Println("deleted oracle: absent, and unnamed anywhere in the tree")
	results := []guardResult{}
	for _, relative := range deletedFiles {
		_, err := os.Stat(filepath.Join(root, relative))
		exists := err == nil
		detail := ""
		if exists {
			detail = fmt.Sprintf("([%s])", relative)
		}
		results = append(results, guardResult{relative + " is absent", !exists, detail})
	}
	results = append(results, reintroductionControls(root)...)
	bodies := trackedBodies(t, root)
	findings := map[string]goplsfixture.Finding{}
	for _, finding := range goplsfixture.Scan(bodies, deletionTable) {
		findings[finding.Rule] = finding
	}
	rules := []string{}
	for _, relative := range deletedFiles {
		rules = append(rules, relative+" is not in the tracked listing")
	}
	for _, name := range deletedNames {
		rules = append(rules, fmt.Sprintf("no tracked file names '%s'", name))
	}
	for _, name := range deletedModules {
		rules = append(rules, fmt.Sprintf("no tracked Python file imports '%s'", name))
	}
	for _, name := range deletedDefinitions {
		rules = append(rules, fmt.Sprintf("no tracked Python file defines '%s'", name))
	}
	rules = append(rules, "no tracked file is a byte copy of a deleted file",
		"every tracked Python file parses, so the import scan covers it")
	for _, name := range deletedMachinery {
		rules = append(rules, fmt.Sprintf("%s do not name '%s'", machineryLabel, name))
	}
	for _, rule := range rules {
		finding, found := findings[rule]
		detail := ""
		if found {
			detail = fmt.Sprintf("(%v)", finding.Paths)
		}
		results = append(results, guardResult{rule, !found, detail})
	}
	pythonCount := 0
	for _, file := range bodies {
		if strings.HasSuffix(file[0], ".py") {
			pythonCount++
		}
	}
	results = append(results,
		guardResult{fmt.Sprintf("the scan covered at least %d tracked files", 1000),
			len(bodies) >= 1000, fmt.Sprintf("(%d)", len(bodies))},
		guardResult{fmt.Sprintf("the scan covered at least %d tracked Python files", 100),
			pythonCount >= 100, fmt.Sprintf("(%d)", pythonCount)})
	listing := map[string]bool{}
	for _, file := range bodies {
		listing[file[0]] = true
	}
	sentinels := []string{"go.mod", deletionOwner,
		"examples/layers/go-dev/Dockerfile"}
	missing := []string{}
	for _, sentinel := range sentinels {
		if !listing[sentinel] {
			missing = append(missing, sentinel)
		}
	}
	results = append(results, guardResult{
		"the listing is this checkout, not an empty or foreign answer",
		len(missing) == 0, fmt.Sprintf("(%v)", missing)})
	for _, result := range results {
		mark := "ok  "
		if !result.passed {
			mark = "FAIL"
		}
		line := fmt.Sprintf("  %s %s %s", mark, result.name, result.detail)
		fmt.Println(strings.TrimRight(line, " "))
	}
	return results
}

func TestClosureParity(t *testing.T) {
	root, err := goplsfixture.RepositoryRoot()
	must(err)
	example := filepath.Join(root, "examples", "layers", "go-dev")
	data := filepath.Join(example, "data", "gopls-closure")
	if _, err := os.Stat(filepath.Join(data, pinFile)); err != nil {
		t.Fatalf("gopls-closure-parity: missing %s", filepath.Join(data, pinFile))
	}
	fmt.Println(goplsfixture.FrozenLine)

	helper := buildHelper(t, root)
	scratch, err := goplsfixture.TempDir("gopls-closure-parity.")
	must(err)
	defer goplsfixture.RemoveTree(scratch)

	cases := buildCorpus()
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.name] {
			t.Fatalf("gopls-closure-parity: duplicate case names: %s", c.name)
		}
		seen[c.name] = true
	}
	corpusFamilies := map[string]bool{"deleted oracle": true}
	for index := range cases {
		family, ok := caseFamily[cases[index].name]
		if !ok {
			t.Fatalf("gopls-closure-parity: %s belongs to no family", cases[index].name)
		}
		cases[index].family = family
		corpusFamilies[family] = true
	}
	if len(corpusFamilies) != len(closureFamilies) {
		t.Fatalf("gopls-closure-parity: the corpus and floors disagree: corpus %v floors %v",
			corpusFamilies, closureFamilies)
	}
	for family := range closureFamilies {
		if !corpusFamilies[family] {
			t.Fatalf("gopls-closure-parity: family %q has no case", family)
		}
	}
	registered := map[string]bool{}
	for name := range formerDivergences {
		registered[name] = true
	}
	witness := map[string]bool{}
	for _, c := range cases {
		if c.former != nil {
			witness[c.name] = true
		}
	}
	if len(registered) != len(witness) {
		t.Fatalf("gopls-closure-parity: the former-divergence register and cases differ")
	}
	for name := range registered {
		if !witness[name] {
			t.Fatalf("gopls-closure-parity: registered former divergence %s has no case", name)
		}
	}
	for name, entry := range formerDivergences {
		if entry.goStatus == refuse && entry.goFragment == "" {
			t.Fatalf("%s: the registered refusal names no fragment", name)
		}
		if entry.goStatus == accept && entry.goFragment != "" {
			t.Fatalf("%s: the registered acceptance carries a fragment", name)
		}
	}

	control := checkWrongExpectationControl(t, helper, scratch, data)
	counts := map[string]int{}
	for family := range closureFamilies {
		counts[family] = 0
	}
	guard := deletedOracleIsAbsent(t, root)
	counts["deleted oracle"] = len(guard)
	accepts, refusals := 0, 0
	problems := []string{}
	for index, c := range cases {
		directory := filepath.Join(scratch, fmt.Sprintf("case-%03d", index+1))
		copyDir(data, directory)
		c.mutate(directory)
		observed := runHelperCheck(helper, directory, c.args)
		counts[c.family]++
		if c.expect == accept {
			accepts++
		} else {
			refusals++
		}
		found := failuresFor(c, observed)
		detail := fmt.Sprintf("go=%d", observed.status)
		if len(found) > 0 {
			problems = append(problems, fmt.Sprintf("%s (%s)", c.name, detail))
			for _, problem := range found {
				problems = append(problems, "  "+problem)
			}
			fmt.Printf("case %d/%d FAIL %s [%s]\n", index+1, len(cases), c.name, detail)
		} else {
			fmt.Printf("case %d/%d ok   %s [%s]\n", index+1, len(cases), c.name, detail)
		}
	}
	fmt.Println(control)
	familyOrder := []string{
		"committed bytes accepted", "input set", "pin grammar", "file digests",
		"wrapper canonical form", "checksums", "root evidence h1",
		"adoption and language", "module list", "notices", "review scope",
		"caller assertions", "fixed G3", "deleted oracle",
	}
	for _, family := range familyOrder {
		floor := closureFamilies[family]
		if floor <= 0 {
			problems = append(problems, fmt.Sprintf("family '%s': floor %d, and a floor must be positive", family, floor))
		}
		fmt.Printf("family '%s': %d cases, floor %d\n", family, counts[family], floor)
		if counts[family] < floor || counts[family] == 0 {
			problems = append(problems, fmt.Sprintf("family '%s': %d cases, floor %d", family, counts[family], floor))
		}
	}
	if len(closureFamilies) < minimumFamilies {
		problems = append(problems, fmt.Sprintf("%d families, want at least %d", len(closureFamilies), minimumFamilies))
	}
	if len(cases) < minimumCases {
		problems = append(problems, fmt.Sprintf("%d cases, want at least %d", len(cases), minimumCases))
	}
	if accepts < minimumAccepts {
		problems = append(problems, fmt.Sprintf("%d accepts, want at least %d", accepts, minimumAccepts))
	}
	if refusals < minimumRefuses {
		problems = append(problems, fmt.Sprintf("%d refusals, want at least %d", refusals, minimumRefuses))
	}
	for _, result := range guard {
		if !result.passed {
			problems = append(problems, fmt.Sprintf("%s %s", result.name, result.detail))
		}
	}
	if len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintln(os.Stderr, problem)
		}
		t.Fatalf("gopls-closure-parity: FAIL")
	}
	fmt.Printf("gopls-closure-parity: %d cases, %d accepted, %d refused, all floors held\n",
		len(cases), accepts, refusals)
}

const partialRunAcknowledgement = "AGENT_VM_GOPLS_CLOSURE_ALLOW_PARTIAL_RUN"

func TestMain(m *testing.M) {
	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		filtered = selected.Value.String() != "" && selected.Value.String() != ".*"
	}
	if filtered && os.Getenv(partialRunAcknowledgement) != "1" {
		fmt.Fprintf(os.Stderr,
			"goplsclosure: -run selected a subset, so the case floor was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			partialRunAcknowledgement)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
