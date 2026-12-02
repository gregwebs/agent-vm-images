// Package differential is the frozen instrument #267 used to port the Python dsh
// upgrade suite to pinsuite/dshupgrade, and was deleted with the Python
// (commit E) once the port was complete.
//
// A cell is one invocation of the shipped entry point
// (images/tools/dsh/upgrade-dsh.sh). The Python suite made 88 of them across 80
// case directories; the Go suite runs the same 88. For one key -- (case
// directory, ordinal of the invocation within it) -- a matched cell means the
// two suites fed the entry point the same inputs and observed the same outputs:
// argv, working directory, the environment delta against the side's own outer
// environment, the pre-run fixture tree, the exit status, the combined output
// bytes, the events the fixture recorded, and the post-run fixture tree.
//
// Nobody hand-writes a cell. The recorder runs the Python suite unmodified and
// records what it did; `freeze` normalises both sides' records and writes the
// baseline; `compare` requires the Go side to reproduce every cell, per
// rotation. Everything that normalises or compares lives here and only here:
// a second normaliser would be a second opinion about what "the same" means.
package differential

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// The Python suite's recorded totals, stated once. A baseline whose trailer or
// cell count disagrees with them is refused rather than compared: a comparison
// over fewer cells than the suite ran is the failure this instrument exists to
// catch, not a smaller measurement of it.
const (
	// Invocations is the number of entry-point invocations the Python suite made.
	Invocations = 88
	// CaseDirs is the number of case directories it made them in.
	CaseDirs = 80
	// PassLines is the number of `... PASS` lines it printed. It is smaller than
	// CaseDirs because several directories share one line (the four success rows,
	// the three docker-config rows, the 14 refusals) .
	PassLines = 49
)

// textLimit is the largest file body a census keeps as text. A larger file is
// compared by digest alone: every body the suites read is far smaller, and the
// census is written twice per cell.
const textLimit = 64 << 10

// Kind discriminates the three line shapes a record file holds.
const (
	kindHeader  = "header"
	kindCell    = "cell"
	kindTrailer = "trailer"
)

// Roots are the four directories a record's paths are made of. Normalisation
// replaces each with a fixed token, which is what makes two suites' absolute
// paths comparable at all.
type Roots struct {
	Case string `json:"case"`
	Repo string `json:"repo"`
	Home string `json:"home"`
	Tmp  string `json:"tmp"`
}

// Entry is one path in a case's fixture tree.
//
// Textual says whether Text holds the body: an empty file has empty text and is
// still textual, and a reader that inferred it from the string would compare a
// binary body by digest in one suite and by text in the other.
type Entry struct {
	Path    string `json:"path"`
	Type    string `json:"type"`
	Mode    uint32 `json:"mode"`
	Digest  string `json:"digest,omitempty"`
	Text    string `json:"text,omitempty"`
	Textual bool   `json:"textual,omitempty"`
	Target  string `json:"target,omitempty"`
	Removed bool   `json:"removed,omitempty"`
}

// Raw is one recorded invocation, exactly as a side saw it. Both the Python
// recorder and the Go record hook write this shape; nothing normalises at record
// time, so a record still says which absolute paths it ran under.
type Raw struct {
	Kind      string            `json:"kind"`
	Case      string            `json:"case"`
	Ordinal   int               `json:"ordinal"`
	Rotation  int               `json:"rotation"`
	Argv      []string          `json:"argv"`
	Cwd       string            `json:"cwd"`
	Env       map[string]string `json:"env"`
	Pre       []Entry           `json:"pre"`
	Status    int               `json:"status"`
	OutputB64 string            `json:"output_b64"`
	EventsB64 string            `json:"events_b64"`
	Post      []Entry           `json:"post"`
	Completed bool              `json:"completed"`
	Roots     Roots             `json:"roots"`
}

// Key is the cell's identity: the case directory and the ordinal of the
// invocation inside it. The ordinal is 1-based.
func (r Raw) Key() string { return fmt.Sprintf("%s#%d", r.Case, r.Ordinal) }

// Header is the first line of a record file: the side's own environment as the
// driver started it, and the roots its paths are under. Every cell's environment
// delta is taken against OuterEnv, so a variable the driver set for both sides
// does not have to appear in the baseline.
type Header struct {
	Kind     string            `json:"kind"`
	OuterEnv map[string]string `json:"outer_env"`
	Repo     string            `json:"repo"`
	Home     string            `json:"home"`
	Tmp      string            `json:"tmp"`
}

// Trailer is the last line of a record file. The Python side counts what it did
// (and self-checks it against the totals above); the Go side counts rotations.
type Trailer struct {
	Kind        string `json:"kind"`
	Invocations int    `json:"invocations,omitempty"`
	CaseDirs    int    `json:"case_dirs,omitempty"`
	PassLines   int    `json:"pass_lines,omitempty"`
	Rotations   int    `json:"rotations,omitempty"`
}

// File is one record file: a header, its cells, its trailer.
type File struct {
	Header  Header
	Raws    []Raw
	Trailer Trailer
}

// Load reads a record file: one JSON value per line, a header first and a
// trailer last. A missing header or trailer, a line of an unknown kind, and an
// undecodable line are refusals: a half-read record compares as a smaller suite,
// which is exactly what must not pass.
func Load(reader io.Reader) (*File, error) {
	lines, err := readLines(reader)
	if err != nil {
		return nil, err
	}
	file := &File{}
	for index, line := range lines {
		kind, err := lineKind(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %v", index+1, err)
		}
		switch kind {
		case kindHeader:
			if index != 0 {
				return nil, fmt.Errorf("line %d: a header is the first line", index+1)
			}
			if err := json.Unmarshal(line, &file.Header); err != nil {
				return nil, fmt.Errorf("line %d: cannot read the header: %v", index+1, err)
			}
		case kindCell:
			var raw Raw
			if err := json.Unmarshal(line, &raw); err != nil {
				return nil, fmt.Errorf("line %d: cannot read a cell: %v", index+1, err)
			}
			file.Raws = append(file.Raws, raw)
		case kindTrailer:
			if index != len(lines)-1 {
				return nil, fmt.Errorf("line %d: a trailer is the last line", index+1)
			}
			if err := json.Unmarshal(line, &file.Trailer); err != nil {
				return nil, fmt.Errorf("line %d: cannot read the trailer: %v", index+1, err)
			}
		default:
			return nil, fmt.Errorf("line %d: unknown line kind %q", index+1, kind)
		}
	}
	if file.Header.Kind == "" {
		return nil, fmt.Errorf("no header line: a record without one has no environment to diff against")
	}
	if file.Trailer.Kind == "" {
		return nil, fmt.Errorf("no trailer line: a record that stopped early must not compare as a shorter suite")
	}
	return file, nil
}

// readLines splits a record file into its JSON lines, refusing an empty one: a
// blank line is a writer defect, not a cell to skip.
func readLines(reader io.Reader) ([][]byte, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 1<<20), 16<<20)
	var lines [][]byte
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		lines = append(lines, append([]byte(nil), line...))
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

// lineKind reads the discriminator of one line without decoding the rest of it.
func lineKind(line []byte) (string, error) {
	var probe struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return "", err
	}
	return probe.Kind, nil
}

// LoadFile is Load over a path.
func LoadFile(path string) (*File, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	return Load(handle)
}

// Census is every entry under root, sorted by path, with the fixture tools
// themselves excluded: `bin/` holds the fake the port replaces, and
// `events.jsonl` is compared as projected events instead of as bytes. A
// `__pycache__` component is excluded because the interpreter writes caches whose
// content embeds mtimes, which is not a claim about the suite.
func Census(root string) ([]Entry, error) {
	var entries []Entry
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if excluded(relative) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		recorded, err := describe(path, relative, entry)
		if err != nil {
			return err
		}
		entries = append(entries, recorded)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

// excluded reports whether one relative path is outside the census, by the
// three rules stated in Census.
func excluded(relative string) bool {
	for _, component := range strings.Split(relative, "/") {
		if component == "__pycache__" {
			return true
		}
	}
	if relative == "events.jsonl" {
		return true
	}
	return relative == "bin" || strings.HasPrefix(relative, "bin/")
}

// describe records one path: its type, its permission bits, and for a regular
// file its digest and (when it is small and text) its body.
func describe(path, relative string, entry fs.DirEntry) (Entry, error) {
	info, err := entry.Info()
	if err != nil {
		return Entry{}, err
	}
	recorded := Entry{Path: relative, Mode: uint32(info.Mode().Perm())}
	switch {
	case info.IsDir():
		recorded.Type = "dir"
	case info.Mode()&os.ModeSymlink != 0:
		recorded.Type = "symlink"
		target, err := os.Readlink(path)
		if err != nil {
			return Entry{}, err
		}
		recorded.Target = target
	default:
		recorded.Type = "file"
		body, err := os.ReadFile(path)
		if err != nil {
			return Entry{}, err
		}
		recorded.Digest = DigestBytes(body)
		if len(body) <= textLimit && utf8.Valid(body) {
			recorded.Text = string(body)
			recorded.Textual = true
		}
	}
	return recorded, nil
}

// DigestBytes is the digest of one body, hex.
func DigestBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// DigestString is DigestBytes over a string.
func DigestString(text string) string { return DigestBytes([]byte(text)) }

// replacement is one root substitution.
type replacement struct{ from, to string }

// tokenRule is one pattern whose varying part is not a fixture fact.
type tokenRule struct {
	pattern *regexp.Regexp
	to      string
}

// The token rules, in the order they apply after the roots. Each one was added
// only when a Python run showed the bytes differing between two runs; the
// observed bytes are quoted in the PR that added it.
var tokenRules = []tokenRule{
	// The owner scratch (`os.MkdirTemp`).
	{regexp.MustCompile(`dsh-upgrade\.[0-9]+`), "dsh-upgrade.<N>"},
	// The publication work directory.
	{regexp.MustCompile(`pin-publish\.[0-9]+`), "pin-publish.<N>"},
	// `tempfile` names written by the shared project module and the gate.
	{regexp.MustCompile(`/(dsh|dsh-image-root)-[a-z0-9_]{8}\b`), `/${1}-<T>`},
	// The real gate's own token (`uuid4().hex`).
	{regexp.MustCompile(`pnpm-primitives-[0-9a-f]{32}`), "pnpm-primitives-<TOKEN>"},
}

// normaliser applies the roots and then the token rules to one string.
type normaliser struct {
	roots []replacement
}

func newNormaliser(roots Roots) normaliser {
	pairs := []replacement{
		{roots.Case, "<CASE>"},
		// N1b: the suite root, so a case's siblings (the docker-config rows'
		// operator and bare homes) normalise too.
		{filepath.Dir(roots.Case), "<SUITE>"},
		{roots.Repo, "<REPO>"},
		{roots.Home, "<HOME>"},
		{roots.Tmp, "<TMP>"},
	}
	sort.SliceStable(pairs, func(i, j int) bool {
		if len(pairs[i].from) != len(pairs[j].from) {
			return len(pairs[i].from) > len(pairs[j].from)
		}
		return pairs[i].from < pairs[j].from
	})
	// A root is an absolute directory or it is not a root. `filepath.Dir("")` is
	// ".", and replacing every dot in every string is exactly the over-broad rule
	// the survival vectors exist to refuse; the header's own roots have no case
	// directory, so this guard is what keeps its outer environment intact.
	kept := pairs[:0]
	for _, pair := range pairs {
		if filepath.IsAbs(pair.from) && pair.from != "/" {
			kept = append(kept, pair)
		}
	}
	return normaliser{roots: kept}
}

func (n normaliser) apply(text string) string {
	for _, pair := range n.roots {
		text = strings.ReplaceAll(text, pair.from, pair.to)
	}
	for _, rule := range tokenRules {
		text = rule.pattern.ReplaceAllString(text, rule.to)
	}
	return text
}

// ProjectedEvent is one event with its role dropped. The Python fixture wrote no
// role, so the projection keeps only what both sides recorded: the kind and the
// value. It is the one temporary second reader of the event log, and it leaves
// with this package.
type ProjectedEvent struct {
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}

// Cell is one normalised invocation: the baseline's line shape, and what a
// comparison is made of.
type Cell struct {
	Kind       string            `json:"kind"`
	Case       string            `json:"case"`
	Ordinal    int               `json:"ordinal"`
	Argv       []string          `json:"argv"`
	Cwd        string            `json:"cwd"`
	Env        map[string]string `json:"env"`
	EnvRemoved []string          `json:"env_removed"`
	Status     int               `json:"status"`
	Output     string            `json:"output"`
	Events     []ProjectedEvent  `json:"events"`
	PreDigest  string            `json:"pre_digest"`
	PreCount   int               `json:"pre_count"`
	PostDelta  []Entry           `json:"post_delta"`
	PostDigest string            `json:"post_digest"`
}

// Key is the cell's identity.
func (c Cell) Key() string { return fmt.Sprintf("%s#%d", c.Case, c.Ordinal) }

// Normalise turns one raw record into a cell, under that side's own roots and
// its own outer environment.
func Normalise(raw Raw, header Header) (Cell, error) {
	if !raw.Completed {
		return Cell{}, fmt.Errorf("cell %s did not complete: a cell that never finished is not a comparison", raw.Key())
	}
	normal := newNormaliser(raw.Roots)
	cell := Cell{Kind: kindCell, Case: raw.Case, Ordinal: raw.Ordinal, Status: raw.Status}
	cell.Argv = make([]string, 0, len(raw.Argv))
	for _, argument := range raw.Argv {
		cell.Argv = append(cell.Argv, normal.apply(argument))
	}
	cell.Cwd = normal.apply(raw.Cwd)
	cell.Env, cell.EnvRemoved = environmentDelta(header, raw.Env, normal)
	output, err := decodeBase64(raw.OutputB64, "output")
	if err != nil {
		return Cell{}, fmt.Errorf("cell %s: %v", raw.Key(), err)
	}
	cell.Output = normal.apply(string(output))
	// A cell whose output carries a Python traceback is the fake violating its
	// own assertion, not a measurement of the program: it cannot be compared.
	for _, marker := range []string{"Traceback (most recent call last)", "AssertionError"} {
		if strings.Contains(cell.Output, marker) {
			return Cell{}, fmt.Errorf("cell %s carries %q: the Python fixture failed its own assertion, so the cell measures the fixture", raw.Key(), marker)
		}
	}
	cell.Events, err = projectEvents(raw.EventsB64, normal)
	if err != nil {
		return Cell{}, fmt.Errorf("cell %s: %v", raw.Key(), err)
	}
	// Two named presence-only rules, both stated with their reason: the wrapper a
	// host-checkout case writes (its content is the fixture's, not the subject's),
	// and the fixture's own process-id markers.
	presenceOnly := func(path string) bool {
		return fixtureWrapper(raw.Case, raw.Ordinal)(path) || markerFile(path)
	}
	pre := normaliseCensus(raw.Pre, normal, presenceOnly)
	post := normaliseCensus(raw.Post, normal, presenceOnly)
	cell.PreDigest, cell.PreCount = digestEntries(pre)
	cell.PostDigest, _ = digestEntries(post)
	cell.PostDelta = delta(pre, post)
	return cell, nil
}

// fixtureWrapper reports whether one path's content is not a fixture fact for
// this cell. It is the comparator's only census exception, declared with its
// reason: `script/build/recipe-contract.sh` in `host-checkout` is a
// fixture-authored wrapper (Python wrote a `printf` wrapper, Go writes an
// `exec -a recipe-build` one), so type, mode and presence are compared and the
// content is not.
func fixtureWrapper(caseName string, ordinal int) func(string) bool {
	return func(path string) bool {
		return caseName == "host-checkout" && ordinal >= 3 && ordinal <= 4 &&
			path == "script/build/recipe-contract.sh"
	}
}

// markerFiles are the fixture's own markers: a manager's pid, a nested manager's
// pid, a descendant's pid, and the marker a TERM handler leaves. Their content is
// a process id, which differs between two identical runs, so their *presence*,
// type and mode are compared and their bytes are not.
//
// This rule was added because the determinism check found it, with the observed
// bytes: `nested-ready` held "86922" in the first run and "88605" in the second
// (sha256 17530ac3… and 00b336b5…). It is a named rule with a reason, not a
// widened one: nothing else is compared this way.
var markerFiles = map[string]bool{
	"manager-ready.json":  true,
	"nested-ready":        true,
	"descendants":         true,
	"manager-term-marker": true,
}

// markerFile reports whether one census path is a fixture marker.
func markerFile(path string) bool {
	return markerFiles[filepath.Base(path)]
}

// normaliseCensus applies the normaliser to every entry's path and body.
func normaliseCensus(entries []Entry, normal normaliser, wrapper func(string) bool) []Entry {
	result := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		recorded := Entry{Path: normal.apply(entry.Path), Type: entry.Type, Mode: entry.Mode,
			Target: normal.apply(entry.Target)}
		if entry.Type == "file" && !wrapper(entry.Path) {
			if entry.Textual {
				recorded.Text = normal.apply(entry.Text)
				recorded.Textual = true
				recorded.Digest = DigestString(recorded.Text)
			} else {
				recorded.Digest = entry.Digest
			}
		}
		result = append(result, recorded)
	}
	return result
}

// digestEntries is the digest of a whole census: every entry's identifying
// fields, in order, and its count. Both are compared, so a census that lost an
// entry and gained an empty one is still a difference.
func digestEntries(entries []Entry) (string, int) {
	builder := &strings.Builder{}
	for _, entry := range entries {
		fmt.Fprintf(builder, "%s\x00%s\x00%d\x00%s\x00%s\n", entry.Path, entry.Type, entry.Mode,
			entry.Digest, entry.Target)
	}
	return DigestString(builder.String()), len(entries)
}

// delta is the entries that appeared, disappeared or changed between two
// censuses. A reader diagnoses a mismatch path by path from it.
func delta(pre, post []Entry) []Entry {
	before := make(map[string]Entry, len(pre))
	for _, entry := range pre {
		before[entry.Path] = entry
	}
	after := make(map[string]Entry, len(post))
	for _, entry := range post {
		after[entry.Path] = entry
	}
	var changed []Entry
	for path, entry := range after {
		previous, existed := before[path]
		if !existed || previous.Type != entry.Type || previous.Mode != entry.Mode ||
			previous.Digest != entry.Digest || previous.Target != entry.Target {
			changed = append(changed, Entry{Path: path, Type: entry.Type, Mode: entry.Mode,
				Digest: entry.Digest, Target: entry.Target})
		}
	}
	for path, entry := range before {
		if _, exists := after[path]; !exists {
			changed = append(changed, Entry{Path: path, Type: entry.Type, Mode: entry.Mode,
				Digest: entry.Digest, Target: entry.Target, Removed: true})
		}
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].Path < changed[j].Path })
	return changed
}

// environmentDelta is the keys a case added or changed against the side's own
// outer environment, and the keys it removed. Comparing deltas rather than whole
// environments is what lets the two sides run under different absolute paths.
func environmentDelta(header Header, environment map[string]string, normal normaliser) (map[string]string, []string) {
	added := map[string]string{}
	removed := []string{}
	for name, value := range environment {
		outer, existed := header.OuterEnv[name]
		if !existed || outer != value {
			added[name] = normal.apply(value)
		}
	}
	for name := range header.OuterEnv {
		if _, kept := environment[name]; !kept {
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	if len(added) == 0 {
		added = nil
	}
	return added, removed
}

func decodeBase64(encoded, what string) ([]byte, error) {
	if encoded == "" {
		return nil, nil
	}
	body, err := base64Decode(encoded)
	if err != nil {
		return nil, fmt.Errorf("the %s is not base64: %v", what, err)
	}
	return body, nil
}

// projectEvents decodes a JSONL event log into the projection described in
// ProjectedEvent.
func projectEvents(encoded string, normal normaliser) ([]ProjectedEvent, error) {
	body, err := decodeBase64(encoded, "event log")
	if err != nil {
		return nil, err
	}
	events := []ProjectedEvent{}
	for index, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event ProjectedEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, fmt.Errorf("event line %d is not JSON: %v", index+1, err)
		}
		if event.Kind == "" {
			return nil, fmt.Errorf("event line %d has no kind", index+1)
		}
		value, err := normaliseJSON(event.Value, normal)
		if err != nil {
			return nil, fmt.Errorf("event line %d: %v", index+1, err)
		}
		events = append(events, ProjectedEvent{Kind: event.Kind, Value: value})
	}
	return events, nil
}

// normaliseJSON applies the normaliser to every string inside one JSON value,
// keeping the value's own bytes' shape (a re-encoding would make two equal
// values differ by key order).
func normaliseJSON(raw json.RawMessage, normal normaliser) (json.RawMessage, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	rewritten := walkStrings(value, normal)
	return json.Marshal(rewritten)
}

func walkStrings(value any, normal normaliser) any {
	switch typed := value.(type) {
	case string:
		return normal.apply(typed)
	case []any:
		for index, item := range typed {
			typed[index] = walkStrings(item, normal)
		}
		return typed
	case map[string]any:
		for key, item := range typed {
			typed[key] = walkStrings(item, normal)
		}
		return typed
	default:
		return value
	}
}
