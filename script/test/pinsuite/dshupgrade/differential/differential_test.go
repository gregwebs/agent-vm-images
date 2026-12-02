package differential

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The controls in this file are the differential's own proof: the normaliser
// replaces what it says it replaces and nothing else, the census keeps what it
// says it keeps, and every fail-closed condition ends the comparison instead of
// quietly shortening it. A differential that compared a smaller matrix, or that
// widened a rule until two different subjects agreed, would report green over
// exactly the port it was built to check.

// roots is the fixture's root set: a case under a suite under tmp, and a
// repository that is not under tmp.
func roots() Roots {
	return Roots{Case: "/tmp/suite/host-checkout", Repo: "/repo", Home: "/home/operator", Tmp: "/tmp"}
}

func testHeader() Header {
	return Header{Kind: kindHeader,
		OuterEnv: map[string]string{"PATH": "/usr/bin:/bin", "HOME": "/home/operator", "TMPDIR": "/tmp"},
		Repo:     "/repo", Home: "/home/operator", Tmp: "/tmp"}
}

func TestNormaliserReplacesRootsLongestFirst(t *testing.T) {
	normal := newNormaliser(roots())
	rows := []struct{ input, want string }{
		{"/tmp/suite/host-checkout/images/standard/Dockerfile", "<CASE>/images/standard/Dockerfile"},
		{"/tmp/suite/operator-home/.docker", "<SUITE>/operator-home/.docker"},
		{"/repo/images/tools/dsh", "<REPO>/images/tools/dsh"},
		{"/home/operator/.docker/config.json", "<HOME>/.docker/config.json"},
		{"/tmp/elsewhere", "<TMP>/elsewhere"},
		// The case root and the suite root must each win over tmp: longest first is
		// what makes the three rules independent.
		{"/tmp/suite", "<SUITE>"},
		{"/tmp/suite/host-checkout/images", "<CASE>/images"},
	}
	for _, row := range rows {
		if got := normal.apply(row.input); got != row.want {
			t.Errorf("normalise %q = %q, want %q", row.input, got, row.want)
		}
	}
}

func TestNormaliserReplacesTokens(t *testing.T) {
	normal := newNormaliser(roots())
	rows := []struct{ input, want string }{
		{"<CASE>/dsh-upgrade.12345/var/pin-publish.99", "<CASE>/dsh-upgrade.<N>/var/pin-publish.<N>"},
		{"/var/dsh-abcdefgh/pnpm-lock.yaml", "/var/dsh-<T>/pnpm-lock.yaml"},
		{"/var/dsh-image-root-01234567/x", "/var/dsh-image-root-<T>/x"},
		{"target/pnpm-primitives-0123456789abcdef0123456789abcdef/x",
			"target/pnpm-primitives-<TOKEN>/x"},
	}
	for _, row := range rows {
		if got := normal.apply(row.input); got != row.want {
			t.Errorf("normalise %q = %q, want %q", row.input, got, row.want)
		}
	}
}

// TestNormaliserSurvivesRealBytes pins what must come through normalisation
// unchanged. An over-broad rule -- "every run of digits", for instance -- would
// keep the differential green over a suite that could not tell 1.1.5 from 1.1.6,
// so each of these is a claim the instrument has to keep.
func TestNormaliserSurvivesRealBytes(t *testing.T) {
	normal := newNormaliser(roots())
	for _, fact := range []string{
		"status 143",
		"backup/0",
		"0.1.5-rc.2",
		"11.11.0",
		"go1.27.3",
		"d41d8cd98f00b204e9800998ecf8427e7f3a1b2c3d4e5f60718293a4b5c6d7e8",
		"sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA==",
		"/opt/homebrew/lib/docker/cli-plugins",
		"candidates: 1.1.5, 1.1.6",
		"publish 3",
	} {
		if got := normal.apply(fact); got != fact {
			t.Errorf("normalise(%q) = %q: a rule changed a fact that must survive", fact, got)
		}
	}
}

// TestNormaliserIgnoresANonRoot is the defect the first freeze exposed: a root
// set with no case directory makes `filepath.Dir("")` the string ".", and a rule
// that replaced "." would rewrite every dot in a header's environment -- which is
// how "http://127.0.0.1:9" became "http://127<SUITE>0<SUITE>0<SUITE>1:9".
func TestNormaliserIgnoresANonRoot(t *testing.T) {
	normal := newNormaliser(Roots{Repo: "/repo", Home: "/home/operator", Tmp: "/tmp"})
	for _, fact := range []string{"http://127.0.0.1:9", "0.1.5-rc.2", "pnpm@11.11.0"} {
		if got := normal.apply(fact); got != fact {
			t.Fatalf("normalise(%q) = %q: a non-root replaced it", fact, got)
		}
	}
	if got := normal.apply("/repo/x"); got != "<REPO>/x" {
		t.Fatalf("the real roots still apply: %q", got)
	}
}

func TestCensusKeepsTheFixtureAndDropsTheTools(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("images/tools/dsh/package.json", "{}\n")
	write("bin/upgrade-tools", "#!/bin/sh\n")
	write("events.jsonl", "{}\n")
	write("__pycache__/x.pyc", "cache\n")
	write("capture/copies.log", "publish 0\n")
	if err := os.Symlink("images/tools/dsh", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	entries, err := Census(root)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	var paths []string
	for _, entry := range entries {
		paths = append(paths, entry.Path)
	}
	want := []string{"capture", "capture/copies.log", "images", "images/tools", "images/tools/dsh",
		"images/tools/dsh/package.json", "link"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Fatalf("census paths %v, want %v", paths, want)
	}
	for _, entry := range entries {
		switch entry.Path {
		case "link":
			if entry.Type != "symlink" || entry.Target != "images/tools/dsh" {
				t.Errorf("the symlink recorded as %+v", entry)
			}
		case "capture/copies.log":
			if entry.Type != "file" || !entry.Textual || entry.Text != "publish 0\n" {
				t.Errorf("the text file recorded as %+v", entry)
			}
		case "capture":
			if entry.Type != "dir" || entry.Digest != "" {
				t.Errorf("the directory recorded as %+v", entry)
			}
		}
	}
}

// sampleRecord builds a record that passes every check, so each control below
// can break exactly one thing.
func sampleRecord(count int) *File {
	file := &File{Header: testHeader()}
	for index := 0; index < count; index++ {
		name := "case-" + string(rune('a'+index%26)) + itoa(index/26)
		file.Raws = append(file.Raws, Raw{
			Kind: kindCell, Case: name, Ordinal: 1, Rotation: 1,
			Argv: []string{"/bin/bash", "/tmp/suite/" + name + "/images/tools/dsh/upgrade-dsh.sh"},
			Cwd:  "/repo",
			Env: map[string]string{
				"PATH":   "/tmp/suite/" + name + "/bin:/usr/bin:/bin",
				"HOME":   "/home/operator",
				"TMPDIR": "/tmp/suite/" + name,
			},
			Pre:       []Entry{{Path: "package.json", Type: "file", Mode: 0o644, Text: "{}\n", Textual: true}},
			Status:    0,
			OutputB64: base64.StdEncoding.EncodeToString([]byte("==> pinned @deepseek-ai/dsh@0.1.5-rc.2\n")),
			EventsB64: base64.StdEncoding.EncodeToString([]byte("{\"kind\": \"avm-pin\", \"value\": [\"dsh-upgrade\"]}\n")),
			Post:      []Entry{{Path: "package.json", Type: "file", Mode: 0o644, Text: "{}\n", Textual: true}},
			Completed: true,
			Roots:     Roots{Case: "/tmp/suite/" + name, Repo: "/repo", Home: "/home/operator", Tmp: "/tmp"},
		})
	}
	// The trailer's totals are the Python suite's, capped by what this sample holds:
	// a sample smaller than the suite is what the freeze refusal is about.
	file.Trailer = Trailer{Kind: kindTrailer, Invocations: count,
		CaseDirs: min(count, CaseDirs), PassLines: min(count, PassLines)}
	return file
}

func itoa(value int) string {
	if value == 0 {
		return ""
	}
	return string(rune('0' + value))
}

func baselineFrom(t *testing.T, file *File) *Baseline {
	t.Helper()
	baseline, err := Freeze(file, nil)
	if err != nil {
		t.Fatalf("freeze: %v", err)
	}
	return baseline
}

func rotationFrom(t *testing.T, file *File, number int) Rotation {
	t.Helper()
	cells, err := Prepare(file)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	return Rotation{Number: number, File: file, Cells: cells}
}

// TestCompareMatchesTheWholeMatrix is the green path: a rotation that is the
// baseline reproduces every cell.
func TestCompareMatchesTheWholeMatrix(t *testing.T) {
	record := sampleRecord(Invocations)
	baseline := baselineFrom(t, record)
	results, problems := Compare(baseline, []Rotation{rotationFrom(t, record, 1)})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(results) != 1 || !results[0].OK() || results[0].Matched != Invocations {
		t.Fatalf("results: %+v", results)
	}
	if got := results[0].Line(); got != "dshupgrade differential: rotation 1: 88 of 88 cells matched" {
		t.Fatalf("line %q", got)
	}
}

// TestCompareFailsClosed walks every condition of §5.9 that ends a comparison,
// with the message it must produce. Each row breaks one thing in a record that
// otherwise matches, so a condition that stopped being checked would leave the
// comparison green over a smaller or different matrix.
func TestCompareFailsClosed(t *testing.T) {
	rows := []struct {
		name   string
		mutate func(*File, *Baseline)
		want   string
	}{
		{"go-cell-only", func(file *File, _ *Baseline) {
			extra := sampleRecord(Invocations + 1).Raws[Invocations]
			file.Raws = append(file.Raws, extra)
		}, "ran on the Go side only"},
		{"python-cell-only", func(file *File, _ *Baseline) {
			file.Raws = file.Raws[:len(file.Raws)-1]
		}, "ran on the Python side only"},
		{"duplicate-key", func(file *File, _ *Baseline) {
			file.Raws[1] = file.Raws[0]
		}, "twice"},
		{"field-mismatch", func(file *File, _ *Baseline) {
			file.Raws[0].Status = 1
		}, "status 1, want 0"},
		{"output-mismatch", func(file *File, _ *Baseline) {
			file.Raws[0].OutputB64 = base64.StdEncoding.EncodeToString([]byte("different\n"))
		}, "output differs"},
		{"event-mismatch", func(file *File, _ *Baseline) {
			file.Raws[0].EventsB64 = base64.StdEncoding.EncodeToString([]byte("{\"kind\": \"npm\", \"value\": []}\n"))
		}, "event 1 is npm"},
		{"census-mismatch", func(file *File, _ *Baseline) {
			file.Raws[0].Post = append(file.Raws[0].Post, Entry{Path: "capture/copies.log", Type: "file", Mode: 0o644, Text: "publish 0\n", Textual: true})
		}, "the post-run census differs at capture/copies.log"},
		{"environment-added", func(file *File, _ *Baseline) {
			file.Raws[0].Env["DSH_TEST_MODE"] = "changed-map"
		}, "the environment added DSH_TEST_MODE"},
		{"environment-dropped", func(file *File, _ *Baseline) {
			delete(file.Raws[0].Env, "TMPDIR")
		}, "the environment dropped TMPDIR"},
		{"argv-mismatch", func(file *File, _ *Baseline) {
			file.Raws[0].Argv = append(file.Raws[0].Argv, "extra")
		}, "argv"},
		{"short-rotation", func(file *File, _ *Baseline) {
			file.Raws = file.Raws[:Invocations-1]
		}, "recorded 87 cells, want 88"},
		{"incomplete-cell", func(file *File, _ *Baseline) {
			file.Raws[0].Completed = false
		}, "did not complete"},
		{"traceback-cell", func(file *File, _ *Baseline) {
			file.Raws[0].OutputB64 = base64.StdEncoding.EncodeToString([]byte("Traceback (most recent call last):\nAssertionError\n"))
		}, "the Python fixture failed its own assertion"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			record := sampleRecord(Invocations)
			baseline := baselineFrom(t, record)
			// The Go side's record and the baseline are built from the same sample,
			// so a mutation applied to the Go record is exactly one difference.
			goRecord := sampleRecord(Invocations)
			row.mutate(goRecord, baseline)
			cells, prepareErr := Prepare(goRecord)
			if prepareErr != nil {
				// Two conditions are refused when a cell is normalised, before any
				// comparison: a cell that never completed, and a cell carrying the
				// Python fixture's own assertion failure. Both are the failure.
				if !strings.Contains(prepareErr.Error(), row.want) {
					t.Fatalf("the refusal %q does not name %q", prepareErr, row.want)
				}
				return
			}
			rotation := Rotation{Number: 1, File: goRecord, Cells: cells}
			results, problems := Compare(baseline, []Rotation{rotation})
			var found bool
			for _, problem := range problems {
				found = found || strings.Contains(problem, row.want)
			}
			for _, result := range results {
				for _, problem := range result.Problems {
					found = found || strings.Contains(problem, row.want)
				}
			}
			if !found {
				t.Fatalf("the comparison did not report %q: problems %v, results %+v", row.want, problems, results)
			}
			for _, result := range results {
				if result.OK() {
					t.Fatalf("a rotation with a broken cell reported OK: %+v", result)
				}
			}
		})
	}
}

// TestCompareRefusesBrokenBaselines covers the baseline-side refusals: an empty
// baseline, a baseline of the wrong size, a duplicate key, and a trailer that
// disagrees with the recorded totals.
func TestCompareRefusesBrokenBaselines(t *testing.T) {
	record := sampleRecord(Invocations)
	cases := []struct {
		name   string
		broken func(*Baseline)
		want   string
	}{
		{"empty", func(baseline *Baseline) { baseline.Cells = nil },
			"the baseline holds 0 cells"},
		{"short", func(baseline *Baseline) { baseline.Cells = baseline.Cells[:Invocations-1] },
			"the baseline holds 87 cells, want 88"},
		{"duplicate", func(baseline *Baseline) { baseline.Cells[1] = baseline.Cells[0] },
			"twice"},
		{"trailer", func(baseline *Baseline) { baseline.Trailer.Invocations = 50 },
			"the baseline's trailer records 50 invocations"},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			baseline := baselineFrom(t, record)
			row.broken(baseline)
			_, problems := Compare(baseline, []Rotation{rotationFrom(t, record, 1)})
			found := false
			for _, problem := range problems {
				found = found || strings.Contains(problem, row.want)
			}
			if !found {
				t.Fatalf("the comparison did not report %q: %v", row.want, problems)
			}
		})
	}
}

// TestFreezeRefusesAShortRun covers the recorder's own totals: a run that made
// fewer invocations, case directories or PASS lines than the suite is known to
// make is a recorder defect, and freezing it would commit a smaller matrix.
func TestFreezeRefusesAShortRun(t *testing.T) {
	record := sampleRecord(50)
	_, err := Freeze(record, nil)
	if err == nil || !strings.Contains(err.Error(), "88 invocations expected, 50 recorded") {
		t.Fatalf("freeze accepted a 50-cell run: %v", err)
	}
}

// TestFreezeRefusesNondeterminism is the determinism check: a second run that
// differs anywhere refuses the freeze rather than widening a rule.
func TestFreezeRefusesNondeterminism(t *testing.T) {
	first := sampleRecord(Invocations)
	second := sampleRecord(Invocations)
	second.Raws[3].Post = append(second.Raws[3].Post,
		Entry{Path: "manager-ready.json", Type: "file", Mode: 0o644, Text: "{\"pid\": 4312}\n", Textual: true})
	_, err := Freeze(first, second)
	if err == nil || !strings.Contains(err.Error(), "determinism") {
		t.Fatalf("freeze accepted a second run that differed: %v", err)
	}
}

// TestFreezeReproducesThroughTheBytes is the round trip the gate depends on: a
// baseline encoded and decoded again describes the same cells, so `--check` can
// demand byte equality with the committed file.
func TestFreezeReproducesThroughTheBytes(t *testing.T) {
	baseline := baselineFrom(t, sampleRecord(Invocations))
	var first bytes.Buffer
	if err := EncodeBaseline(&first, baseline); err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := LoadBaseline(bytes.NewReader(first.Bytes()))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var second bytes.Buffer
	if err := EncodeBaseline(&second, decoded); err != nil {
		t.Fatalf("encode again: %v", err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatalf("the baseline does not survive a round trip")
	}
	if got := strings.Count(first.String(), "\"kind\":\"cell\""); got != Invocations {
		t.Fatalf("the encoded baseline holds %d cell lines, want %d", got, Invocations)
	}
}

// TestLoadRefusesATruncatedRecord covers the two shapes a truncated record
// takes: no trailer at all, and a line that is not JSON.
func TestLoadRefusesATruncatedRecord(t *testing.T) {
	full := sampleRecord(Invocations)
	var encoded bytes.Buffer
	if err := EncodeBaseline(&encoded, baselineFrom(t, full)); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(encoded.String(), "\n"), "\n")
	noTrailer := strings.Join(lines[:len(lines)-1], "\n")
	if _, err := LoadBaseline(strings.NewReader(noTrailer)); err == nil ||
		!strings.Contains(err.Error(), "no trailer") {
		t.Fatalf("a baseline without its trailer was accepted: %v", err)
	}
	garbled := strings.Join(append(lines[:1], "not json"), "\n")
	if _, err := LoadBaseline(strings.NewReader(garbled)); err == nil {
		t.Fatal("a garbled line was accepted")
	}
}

// TestComparePartialIsNotAFullMatch: development mode tolerates the cells a
// family's run did not make, and still refuses one it did make and got wrong.
func TestComparePartialIsNotAFullMatch(t *testing.T) {
	record := sampleRecord(Invocations)
	baseline := baselineFrom(t, record)
	partial := sampleRecord(4)
	result, problems := ComparePartial(baseline, rotationFrom(t, partial, 1))
	if len(problems) != 0 || result.Matched != 4 || result.OK() {
		t.Fatalf("partial result %+v, problems %v", result, problems)
	}
	broken := sampleRecord(4)
	broken.Raws[0].Status = 2
	if _, problems := ComparePartial(baseline, rotationFrom(t, broken, 1)); len(problems) == 0 {
		t.Fatal("a partial comparison accepted a cell that did not match")
	}
	unknown := sampleRecord(4)
	unknown.Raws[3].Case = "not-in-the-baseline"
	if _, problems := ComparePartial(baseline, rotationFrom(t, unknown, 1)); len(problems) == 0 {
		t.Fatal("a partial comparison accepted a cell the baseline does not hold")
	}
}

// TestEnvironmentDeltaIsAgainstTheOuterEnvironment: a variable the driver set for
// both sides is not a cell's own choice, and one the case set or removed is.
func TestEnvironmentDeltaIsAgainstTheOuterEnvironment(t *testing.T) {
	header := testHeader()
	normal := newNormaliser(roots())
	added, removed := environmentDelta(header, map[string]string{
		"PATH":   roots().Case + "/bin:/usr/bin:/bin",
		"HOME":   "/home/operator",
		"TMPDIR": roots().Case,
		"EXTRA":  roots().Case + "/capture",
	}, normal)
	if got := added["PATH"]; got != "<CASE>/bin:/usr/bin:/bin" {
		t.Errorf("PATH delta %q", got)
	}
	if _, kept := added["HOME"]; kept {
		t.Error("HOME is unchanged and must not appear in the delta")
	}
	if got := added["EXTRA"]; got != "<CASE>/capture" {
		t.Errorf("EXTRA delta %q", got)
	}
	if len(removed) != 0 {
		t.Errorf("removed %v, want none", removed)
	}
	_, removed = environmentDelta(header, map[string]string{"PATH": "/usr/bin:/bin", "HOME": "/home/operator"}, normal)
	if strings.Join(removed, " ") != "TMPDIR" {
		t.Errorf("removed %v, want [TMPDIR]", removed)
	}
}

// TestProjectedEventsDropRoles keeps the projection honest: the Go fixture
// records a role the Python one did not, and the comparison is over kind and
// value only.
func TestProjectedEventsDropRoles(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(
		"{\"kind\": \"pnpm\", \"role\": \"resolve\", \"value\": {\"args\": [\"install\"]}}\n" +
			"{\"kind\": \"npm\", \"role\": \"dist-tags\", \"value\": [\"view\", \"@deepseek-ai/dsh\"]}\n"))
	events, err := projectEvents(encoded, newNormaliser(roots()))
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	if len(events) != 2 || events[0].Kind != "pnpm" || events[1].Kind != "npm" {
		t.Fatalf("events %+v", events)
	}
	if strings.Contains(string(events[0].Value), "role") {
		t.Fatalf("the projection kept a role: %s", events[0].Value)
	}
}

// TestCensusDigestIsOrderSensitive keeps a digest from being a set: a census
// whose entries are reordered, or that lost one and gained an empty one, is a
// different fixture tree.
func TestCensusDigestIsOrderSensitive(t *testing.T) {
	first := []Entry{{Path: "a", Type: "file", Mode: 0o644, Digest: "1"},
		{Path: "b", Type: "file", Mode: 0o644, Digest: "2"}}
	second := []Entry{first[1], first[0]}
	digestA, countA := digestEntries(first)
	digestB, countB := digestEntries(second)
	if digestA == digestB {
		t.Fatal("the census digest ignores entry order")
	}
	if countA != 2 || countB != 2 {
		t.Fatalf("counts %d, %d", countA, countB)
	}
}

// TestFixtureWrapperExceptionIsNarrow: the one census exception is the wrapper
// in host-checkout's last two invocations, and nothing else.
func TestFixtureWrapperExceptionIsNarrow(t *testing.T) {
	rows := []struct {
		cell string
		ord  int
		path string
		want bool
	}{
		{"host-checkout", 3, "script/build/recipe-contract.sh", true},
		{"host-checkout", 4, "script/build/recipe-contract.sh", true},
		{"host-checkout", 1, "script/build/recipe-contract.sh", false},
		{"host-checkout", 4, "script/build/recipe-contract-real.sh", false},
		{"default", 4, "script/build/recipe-contract.sh", false},
	}
	for _, row := range rows {
		if got := fixtureWrapper(row.cell, row.ord)(row.path); got != row.want {
			t.Errorf("fixtureWrapper(%s, %d)(%s) = %v, want %v", row.cell, row.ord, row.path, got, row.want)
		}
	}
}

// TestSourceDigestMovesWithTheSubject is the manifest's mechanism, checked
// directly: the digest of this repository's own packages is stable, non-empty,
// and different for two different package sets.
func TestSourceDigestMovesWithTheSubject(t *testing.T) {
	root := repositoryRoot(t)
	avmPin, err := SourceDigest(root, "./cmd/avm-pin", "example_fixture")
	if err != nil {
		t.Fatalf("digest avm-pin: %v", err)
	}
	other, err := SourceDigest(root, "./script/test/pinsuite/harness", "")
	if err != nil {
		t.Fatalf("digest the harness: %v", err)
	}
	if avmPin == "" || other == "" || avmPin == other {
		t.Fatalf("digests %q and %q", avmPin, other)
	}
	again, err := SourceDigest(root, "./cmd/avm-pin", "example_fixture")
	if err != nil || again != avmPin {
		t.Fatalf("the digest is not stable: %v (%s, %s)", err, avmPin, again)
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatal("no go.mod above the test's directory")
		}
		directory = parent
	}
}

// TestManifestRefusesAnotherSubject is the manifest's property, over a subject this
// test builds: a recorded manifest and a current one are compared field by field, and
// each branch must refuse and name what moved.
//
// It computes nothing from the live checkout -- `go list -deps` against the checkout
// depends on the runner's toolchain resolution, flags and module cache, which is how
// this test failed on CI while passing on a developer machine. The digest *mechanics*
// are a separate property (TestSourceDigestMovesWithTheSubject).
func TestManifestRefusesAnotherSubject(t *testing.T) {
	recorded := &Manifest{
		BaselineSHA256: "baseline-digest", Invocations: Invocations, CaseDirs: CaseDirs,
		PassLines: PassLines, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Python: "Python 3.15.0",
		Sources: map[string]string{"avm-pin": "source-a", "recipe-contract": "source-b"},
		Files:   map[string]string{"script/test/dsh-upgrade.py": "file-a", "go.mod": "mod-a"},
		Trees:   map[string]string{"images/tools/dsh": "tree-a", "script/build": "tree-b"},
	}
	current := func() *Manifest {
		copied := *recorded
		copied.Sources = map[string]string{}
		copied.Files = map[string]string{}
		copied.Trees = map[string]string{}
		for name, digest := range recorded.Sources {
			copied.Sources[name] = digest
		}
		for name, digest := range recorded.Files {
			copied.Files[name] = digest
		}
		for name, digest := range recorded.Trees {
			copied.Trees[name] = digest
		}
		return &copied
	}
	// The control: the recorded manifest against itself is clean, so each refusal below
	// is the difference and not the machinery.
	if problems := compareManifests(recorded, current()); len(problems) != 0 {
		t.Fatalf("a manifest did not verify against itself: %v", problems)
	}
	rows := []struct {
		name   string
		change func(*Manifest)
		want   string
	}{
		{"source", func(m *Manifest) { m.Sources["avm-pin"] = "other" }, "the avm-pin source digest"},
		{"file", func(m *Manifest) { m.Files["script/test/dsh-upgrade.py"] = "other" }, "script/test/dsh-upgrade.py"},
		{"tree", func(m *Manifest) { m.Trees["images/tools/dsh"] = "other" }, "images/tools/dsh"},
		{"baseline", func(m *Manifest) { m.BaselineSHA256 = "other" }, "baseline.jsonl"},
		// The other platform, derived rather than named: a literal "amd64" is a no-op on
		// an amd64 runner, which is exactly how this row failed on CI and passed here.
		{"platform", func(m *Manifest) { m.GOARCH = otherArch(m.GOARCH) }, "recorded on"},
		{"python", func(m *Manifest) { m.Python = "Python 3.9.0" }, "python3"},
		{"dropped", func(m *Manifest) { delete(m.Files, "go.mod") }, "go.mod"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			broken := current()
			row.change(broken)
			problems := compareManifests(recorded, broken)
			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, row.want) {
				t.Fatalf("the refusal does not name %q: %v", row.want, problems)
			}
			if len(row.name) > 0 && !strings.Contains(joined, "re-freeze") && row.name != "platform" && row.name != "totals" {
				t.Fatalf("the refusal does not say to re-freeze: %v", problems)
			}
		})
	}
}

var _ = io.EOF
var _ = json.Marshal

// otherArch is a GOARCH that is not this one.
func otherArch(arch string) string {
	if arch == "amd64" {
		return "arm64"
	}
	return "amd64"
}
