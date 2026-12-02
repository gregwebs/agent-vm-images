package differential

import (
	"fmt"
	"sort"
)

// Freeze turns one unmodified Python run's record into the baseline, and refuses
// it unless the run is the whole matrix the recorded totals name.
//
// `again` is the determinism check: the recorder ran twice, and the second run's
// normalised bytes must equal the first's. A difference is not tolerated by
// widening a rule silently -- it becomes a named normalisation row with its
// observed bytes, or the field is made presence-only by name with the reason --
// so the refusal here is the point of the check.
func Freeze(record, again *File) (*Baseline, error) {
	if record.Trailer.Invocations != Invocations {
		return nil, fmt.Errorf("freeze: %d invocations expected, %d recorded", Invocations, record.Trailer.Invocations)
	}
	if record.Trailer.CaseDirs != CaseDirs {
		return nil, fmt.Errorf("freeze: %d case directories expected, %d recorded", CaseDirs, record.Trailer.CaseDirs)
	}
	if record.Trailer.PassLines != PassLines {
		return nil, fmt.Errorf("freeze: %d PASS lines expected, %d recorded", PassLines, record.Trailer.PassLines)
	}
	cells, err := NormaliseFile(record)
	if err != nil {
		return nil, fmt.Errorf("freeze: %v", err)
	}
	if len(cells) != Invocations {
		return nil, fmt.Errorf("freeze: %d cells normalised, want %d", len(cells), Invocations)
	}
	if again != nil {
		repeated, err := NormaliseFile(again)
		if err != nil {
			return nil, fmt.Errorf("freeze (determinism): %v", err)
		}
		reproduced, differences := compareDeterminism(cells, repeated)
		if reproduced != Invocations || len(differences) > 0 {
			for _, difference := range differences {
				return nil, fmt.Errorf("freeze (determinism): %s", difference)
			}
			return nil, fmt.Errorf("freeze (determinism): the second run reproduced %d of %d cells",
				reproduced, Invocations)
		}
		fmt.Printf("determinism: the second run reproduced %d of %d cells\n", reproduced, Invocations)
	}
	baseline := &Baseline{
		Header: normalisedHeader(record.Header),
		Cells:  cells,
		Trailer: Trailer{
			Kind:        kindTrailer,
			Invocations: record.Trailer.Invocations,
			CaseDirs:    record.Trailer.CaseDirs,
			PassLines:   record.Trailer.PassLines,
		},
	}
	return baseline, nil
}

// compareDeterminism compares two normalised runs of the same recorder, cell by
// cell and in the same order rules are compared at freeze.
func compareDeterminism(first, second []Cell) (int, []string) {
	reproduced := 0
	var differences []string
	if len(first) != len(second) {
		differences = append(differences, fmt.Sprintf("the first run made %d cells and the second %d",
			len(first), len(second)))
	}
	byKey := make(map[string]Cell, len(second))
	for _, cell := range second {
		byKey[cell.Key()] = cell
	}
	for _, cell := range first {
		repeated, exists := byKey[cell.Key()]
		if !exists {
			differences = append(differences, fmt.Sprintf("cell %s is missing from the second run", cell.Key()))
			continue
		}
		if reported := compareCells(cell, repeated); len(reported) > 0 {
			differences = append(differences, fmt.Sprintf("cell %s: %s", cell.Key(), reported[0]))
			continue
		}
		reproduced++
	}
	sort.Strings(differences)
	return reproduced, differences
}

// normalisedHeader is the baseline's header: the recorder's outer environment
// with each root replaced, so the committed header is stable across runs. A
// header that carried the scratch paths it was recorded under could not be
// reproduced byte for byte, which is the whole determinism claim.
func normalisedHeader(header Header) Header {
	roots := Roots{Repo: header.Repo, Home: header.Home, Tmp: header.Tmp}
	normal := newNormaliser(roots)
	outer := make(map[string]string, len(header.OuterEnv))
	for name, value := range header.OuterEnv {
		outer[name] = normal.apply(value)
	}
	return Header{Kind: kindHeader, OuterEnv: outer, Repo: "<REPO>", Home: "<HOME>", Tmp: "<TMP>"}
}
