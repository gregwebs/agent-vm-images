package differential

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// Baseline is the frozen record: normalised Python cells, their header and their
// trailer, one JSON line each.
type Baseline struct {
	Header  Header
	Cells   []Cell
	Trailer Trailer
}

// LoadBaseline reads a baseline file. Its lines are the same three kinds a
// record has; a cell line is already normalised, which is why it is read as a
// Cell and not as a Raw.
func LoadBaseline(reader io.Reader) (*Baseline, error) {
	lines, err := readLines(reader)
	if err != nil {
		return nil, err
	}
	baseline := &Baseline{}
	for index, line := range lines {
		kind, err := lineKind(line)
		if err != nil {
			return nil, fmt.Errorf("baseline line %d: %v", index+1, err)
		}
		switch kind {
		case kindHeader:
			if err := json.Unmarshal(line, &baseline.Header); err != nil {
				return nil, fmt.Errorf("baseline line %d: %v", index+1, err)
			}
		case kindCell:
			var cell Cell
			if err := json.Unmarshal(line, &cell); err != nil {
				return nil, fmt.Errorf("baseline line %d: %v", index+1, err)
			}
			baseline.Cells = append(baseline.Cells, cell)
		case kindTrailer:
			if err := json.Unmarshal(line, &baseline.Trailer); err != nil {
				return nil, fmt.Errorf("baseline line %d: %v", index+1, err)
			}
		default:
			return nil, fmt.Errorf("baseline line %d: unknown line kind %q", index+1, kind)
		}
	}
	if baseline.Header.Kind == "" {
		return nil, fmt.Errorf("the baseline has no header line")
	}
	if baseline.Trailer.Kind == "" {
		return nil, fmt.Errorf("the baseline has no trailer line")
	}
	return baseline, nil
}

// LoadBaselineFile is LoadBaseline over a path.
func LoadBaselineFile(path string) (*Baseline, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	return LoadBaseline(handle)
}

// NormaliseFile turns one side's raw record into the normalised cells a
// comparison uses. Every refusal here is a cell that cannot be compared, which
// is a failure rather than a skipped comparison.
func NormaliseFile(file *File) ([]Cell, error) {
	cells := make([]Cell, 0, len(file.Raws))
	for _, raw := range file.Raws {
		cell, err := Normalise(raw, file.Header)
		if err != nil {
			return nil, err
		}
		cells = append(cells, cell)
	}
	return cells, nil
}

// EncodeBaseline writes a baseline: the header, one line per cell in key order,
// the trailer.
func EncodeBaseline(writer io.Writer, baseline *Baseline) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(baseline.Header); err != nil {
		return err
	}
	sorted := append([]Cell(nil), baseline.Cells...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Case != sorted[j].Case {
			return sorted[i].Case < sorted[j].Case
		}
		return sorted[i].Ordinal < sorted[j].Ordinal
	})
	for _, cell := range sorted {
		if err := encoder.Encode(cell); err != nil {
			return err
		}
	}
	return encoder.Encode(baseline.Trailer)
}

// goOnlyEnvironment names the variables a side sets that the other cannot, with
// the reason. It is checked in both directions: the Python side must not carry
// one, and the Go side's value is dropped before the delta is compared.
var goOnlyEnvironment = map[string]string{
	// The Go suite resolves python3 once, in TestMain, before any case PATH
	// exists, and hands the absolute path to the docker and python3 personas.
	"DSH_TEST_PYTHON": "the Go suite resolves python3 before a case PATH exists",
}

// Rotation is one Go record file and the rotation of the package it recorded.
type Rotation struct {
	Number int
	File   *File
	Cells  []Cell
}

// RotationResult is one rotation's outcome: the cells that matched and every
// way this rotation failed to be the whole matrix.
type RotationResult struct {
	Rotation int
	Matched  int
	Total    int
	Problems []string
}

// OK reports whether this rotation matched every cell and had nothing else
// wrong with it.
func (r RotationResult) OK() bool {
	return len(r.Problems) == 0 && r.Matched == r.Total && r.Total == Invocations
}

// Line is the report this rotation prints.
func (r RotationResult) Line() string {
	if !r.OK() {
		return fmt.Sprintf("dshupgrade differential: rotation %d: %d of %d cells matched (%d problems)",
			r.Rotation, r.Matched, r.Total, len(r.Problems))
	}
	return fmt.Sprintf("dshupgrade differential: rotation %d: %d of %d cells matched", r.Rotation, r.Matched, r.Total)
}

// Prepare normalises one rotation's cells and applies the declarations that make
// the two sides comparable.
func Prepare(file *File) ([]Cell, error) {
	cells, err := NormaliseFile(file)
	if err != nil {
		return nil, err
	}
	for index := range cells {
		for name, reason := range goOnlyEnvironment {
			if _, carried := cells[index].Env[name]; carried {
				delete(cells[index].Env, name)
				_ = reason
			}
		}
	}
	return cells, nil
}

// Compare requires every rotation to match the baseline cell for cell. It fails
// closed on anything that would make a rotation a smaller measurement: a
// duplicate key, a cell that did not complete, a key the baseline has and this
// rotation lacks, a key the baseline lacks, a rotation whose cell count is not
// Invocations, and any field that differs.
func Compare(baseline *Baseline, rotations []Rotation) ([]RotationResult, []string) {
	var problems []string
	if len(baseline.Cells) == 0 {
		problems = append(problems, "the baseline holds 0 cells: it was not recorded, and an empty matrix cannot be matched")
	}
	if len(baseline.Cells) != Invocations {
		problems = append(problems, fmt.Sprintf("the baseline holds %d cells, want %d: a baseline that lost a cell compares as a smaller suite",
			len(baseline.Cells), Invocations))
	}
	if baseline.Trailer.Invocations != 0 && baseline.Trailer.Invocations != Invocations {
		problems = append(problems, fmt.Sprintf("the baseline's trailer records %d invocations, want %d",
			baseline.Trailer.Invocations, Invocations))
	}
	if len(problems) > 0 {
		return nil, problems
	}
	wanted := make(map[string]Cell, len(baseline.Cells))
	for _, cell := range baseline.Cells {
		if _, duplicated := wanted[cell.Key()]; duplicated {
			problems = append(problems, fmt.Sprintf("the baseline holds cell %s twice", cell.Key()))
		}
		wanted[cell.Key()] = cell
	}
	if len(problems) > 0 {
		return nil, problems
	}
	results := make([]RotationResult, 0, len(rotations))
	for _, rotation := range rotations {
		results = append(results, compareRotation(rotation, wanted))
	}
	return results, nil
}

// compareRotation compares one rotation against the baseline.
func compareRotation(rotation Rotation, wanted map[string]Cell) RotationResult {
	result := RotationResult{Rotation: rotation.Number, Total: len(rotation.Cells)}
	if len(rotation.Cells) != Invocations {
		result.Problems = append(result.Problems, fmt.Sprintf(
			"rotation %d recorded %d cells, want %d", rotation.Number, len(rotation.Cells), Invocations))
	}
	seen := make(map[string]bool, len(rotation.Cells))
	for _, cell := range rotation.Cells {
		key := cell.Key()
		if seen[key] {
			result.Problems = append(result.Problems, fmt.Sprintf("rotation %d recorded cell %s twice", rotation.Number, key))
			continue
		}
		seen[key] = true
		want, exists := wanted[key]
		if !exists {
			result.Problems = append(result.Problems, fmt.Sprintf(
				"rotation %d: cell %s ran on the Go side only", rotation.Number, key))
			continue
		}
		if differences := compareCells(want, cell); len(differences) > 0 {
			for _, difference := range differences {
				result.Problems = append(result.Problems, fmt.Sprintf("rotation %d: cell %s: %s",
					rotation.Number, key, difference))
			}
			continue
		}
		result.Matched++
	}
	for _, cell := range sortedKeys(wanted) {
		if !seen[cell] {
			result.Problems = append(result.Problems, fmt.Sprintf(
				"rotation %d: cell %s ran on the Python side only", rotation.Number, cell))
		}
	}
	return result
}

// compareCells compares the eight fields of §5.7 in their stated order, so the
// first reported difference is the first one a reader would look for.
func compareCells(want, got Cell) []string {
	var differences []string
	if !equalStrings(want.Argv, got.Argv) {
		differences = append(differences, fmt.Sprintf("argv %v, want %v", got.Argv, want.Argv))
	}
	if want.Cwd != got.Cwd {
		differences = append(differences, fmt.Sprintf("cwd %s, want %s", got.Cwd, want.Cwd))
	}
	differences = append(differences, compareEnvironment(want, got)...)
	if want.PreDigest != got.PreDigest || want.PreCount != got.PreCount {
		differences = append(differences, fmt.Sprintf("the pre-run census differs: %d entries (%s), want %d (%s)",
			got.PreCount, short(got.PreDigest), want.PreCount, short(want.PreDigest)))
	}
	if want.Status != got.Status {
		differences = append(differences, fmt.Sprintf("status %d, want %d", got.Status, want.Status))
	}
	if want.Output != got.Output {
		differences = append(differences, fmt.Sprintf("output differs: %s", firstLineDifference(want.Output, got.Output)))
	}
	if len(want.Events) != len(got.Events) {
		differences = append(differences, fmt.Sprintf("the run recorded %d events, want %d (%s)",
			len(got.Events), len(want.Events), eventSummary(got.Events)))
	} else {
		for index := range want.Events {
			if want.Events[index].Kind != got.Events[index].Kind || string(want.Events[index].Value) != string(got.Events[index].Value) {
				differences = append(differences, fmt.Sprintf("event %d is %s %s, want %s %s", index+1,
					got.Events[index].Kind, string(got.Events[index].Value),
					want.Events[index].Kind, string(want.Events[index].Value)))
				break
			}
		}
	}
	if path, difference := firstCensusDifference(want.PostDelta, got.PostDelta); difference != "" {
		differences = append(differences, fmt.Sprintf("the post-run census differs at %s: %s", path, difference))
	}
	if want.PostDigest != got.PostDigest {
		differences = append(differences, fmt.Sprintf("the post-run census digest is %s, want %s",
			short(got.PostDigest), short(want.PostDigest)))
	}
	return differences
}

// compareEnvironment compares the two environment deltas. A variable one side
// set and the other did not is as much a difference as a different value.
func compareEnvironment(want, got Cell) []string {
	var differences []string
	names := map[string]bool{}
	for name := range want.Env {
		names[name] = true
	}
	for name := range got.Env {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		wantValue, wanted := want.Env[name]
		gotValue, carried := got.Env[name]
		switch {
		case wanted && !carried:
			differences = append(differences, fmt.Sprintf("the environment dropped %s=%s", name, wantValue))
		case !wanted && carried:
			differences = append(differences, fmt.Sprintf("the environment added %s=%s", name, gotValue))
		case wantValue != gotValue:
			differences = append(differences, fmt.Sprintf("the environment has %s=%s, want %s", name, gotValue, wantValue))
		}
	}
	if !equalStrings(want.EnvRemoved, got.EnvRemoved) {
		differences = append(differences, fmt.Sprintf("the environment removed %v, want %v", got.EnvRemoved, want.EnvRemoved))
	}
	return differences
}

// firstCensusDifference names the first path whose post-run record differs, with
// what differs about it.
func firstCensusDifference(want, got []Entry) (string, string) {
	wanted := make(map[string]Entry, len(want))
	for _, entry := range want {
		wanted[entry.Path] = entry
	}
	seen := make(map[string]bool, len(got))
	for _, entry := range got {
		seen[entry.Path] = true
		previous, existed := wanted[entry.Path]
		if !existed {
			return entry.Path, "the Go side changed it and the Python side did not"
		}
		if previous.Type != entry.Type || previous.Mode != entry.Mode || previous.Digest != entry.Digest ||
			previous.Removed != entry.Removed || previous.Target != entry.Target {
			return entry.Path, fmt.Sprintf("%+v, want %+v", entry, previous)
		}
	}
	for _, entry := range want {
		if !seen[entry.Path] {
			return entry.Path, "the Python side changed it and the Go side did not"
		}
	}
	return "", ""
}

// firstLineDifference is the first line two outputs disagree on, with both
// sides, so a failure names the text rather than the length.
func firstLineDifference(want, got string) string {
	wanted := strings.Split(want, "\n")
	recorded := strings.Split(got, "\n")
	for index := 0; index < len(wanted) || index < len(recorded); index++ {
		var wantLine, gotLine string
		if index < len(wanted) {
			wantLine = wanted[index]
		}
		if index < len(recorded) {
			gotLine = recorded[index]
		}
		if wantLine != gotLine {
			return fmt.Sprintf("line %d is %q, want %q", index+1, gotLine, wantLine)
		}
	}
	return "the bytes differ and the lines do not"
}

// eventSummary names the kinds a run recorded, for a count mismatch.
func eventSummary(events []ProjectedEvent) string {
	kinds := make([]string, 0, len(events))
	for _, event := range events {
		kinds = append(kinds, event.Kind)
	}
	return strings.Join(kinds, " ")
}

func short(digest string) string {
	if len(digest) <= 12 {
		return digest
	}
	return digest[:12]
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func sortedKeys(cells map[string]Cell) []string {
	keys := make([]string, 0, len(cells))
	for key := range cells {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// decodeError keeps the base64 helper's failure a value, so a caller can name
// the field it was decoding.
func base64Decode(encoded string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(encoded)
}

// ComparePartial compares the cells one family's run made against the baseline,
// tolerating the cells that run did not make. It is development mode: it requires
// its own acknowledgement at the driver and prints a line that says it is not a
// gate. A cell it did compare must match, and a cell the baseline does not hold
// is a failure -- a partial run may be smaller, never different.
func ComparePartial(baseline *Baseline, rotation Rotation) (RotationResult, []string) {
	wanted := make(map[string]Cell, len(baseline.Cells))
	for _, cell := range baseline.Cells {
		wanted[cell.Key()] = cell
	}
	result := RotationResult{Rotation: rotation.Number, Total: len(baseline.Cells)}
	seen := make(map[string]bool, len(rotation.Cells))
	for _, cell := range rotation.Cells {
		key := cell.Key()
		if seen[key] {
			result.Problems = append(result.Problems, fmt.Sprintf("cell %s ran twice in one rotation", key))
			continue
		}
		seen[key] = true
		want, exists := wanted[key]
		if !exists {
			result.Problems = append(result.Problems, fmt.Sprintf("cell %s is not in the baseline", key))
			continue
		}
		if differences := compareCells(want, cell); len(differences) > 0 {
			for _, difference := range differences {
				result.Problems = append(result.Problems, fmt.Sprintf("cell %s: %s", key, difference))
			}
			continue
		}
		result.Matched++
	}
	return result, result.Problems
}
