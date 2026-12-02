package dshupgrade

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestRollbackMatrix is the inclusive rollback matrix: a forward failure at each of
// the five destinations, and a restore failure at each destination up to and
// including it.
//
// The cells are *counted*, not assumed: five forward positions and one restore
// position for each destination up to and including it is twenty, and a matrix that
// quietly stopped iterating would otherwise pass on the cells it still ran. The
// count is compared with the reviewed twenty by name (`matrixCells`) once per
// invocation, so a rotation that lost a cell is red even when -count=2 leaves a
// cumulative number that looks full.
//
// No cell is counted twice: the forward-only cell of each destination has its own
// case directory (`publish-N-restore-`), and the restore cells are indexed by the
// destination whose restore was refused. The pair (index, rollback) is the key, and
// the case directory is that key in the Python suite's spelling.
func TestRollbackMatrix(t *testing.T) {
	completed := 0
	for index := 0; index < 5; index++ {
		rollbacks := []string{""}
		for position := 0; position <= index; position++ {
			rollbacks = append(rollbacks, fmt.Sprint(position))
		}
		for _, rollback := range rollbacks {
			index, rollback := index, rollback
			name := "none"
			if rollback != "" {
				name = rollback
			}
			// The subtest is named for the cell, the case directory is named as the
			// Python suite named it: the directory name is the differential's key, and
			// the no-restore cell's directory really does end in a dash.
			cell := func(t *testing.T) { rollbackMatrixCell(t, index, rollback) }
			if run(t, fmt.Sprintf("publish-%d-restore-%s", index, name), cell) {
				completed++
			}
		}
	}
	// The roster names every cell, and this is the count beside it: the two together
	// are what a silent early stop cannot survive.
	if missing, unexpected := matrixRosterDiff(); len(missing) > 0 || len(unexpected) > 0 {
		t.Errorf("the matrix roster does not match the twenty cells: missing %v, unexpected %v", missing, unexpected)
	}
	if completed != matrixCells {
		t.Errorf("the matrix completed %d cells, want %d", completed, matrixCells)
	}
}

// rollbackMatrixCell runs one cell: the forward failure at `index`, and the restore
// failure at `rollback` when the cell has one.
func rollbackMatrixCell(t *testing.T, index int, rollback string) {
	fixture := newCase(t, fmt.Sprintf("publish-%d-restore-%s", index, rollback))
	fixture.fastGate()
	seams := fmt.Sprintf("fail-write=%d", index)
	if rollback != "" {
		seams += fmt.Sprintf(",fail-restore=%s", rollback)
	}
	out := fixture.run(invocation{args: []string{"next"}, seams: seams})
	want := 1
	if rollback != "" {
		want = 3
	}
	if out.status != want {
		t.Fatalf("status %d, want %d\n%s", out.status, want, out.output)
	}
	// The publication's own record: the forward walk stopped at `index`, and every
	// touched destination was restored in reverse -- the walk does not stop at a
	// refused restore.
	published := fixture.copies("publish")
	if walk := fmt.Sprint(published); walk != fmt.Sprint(rangeTo(index)) {
		t.Fatalf("publish walk %v, want %v", published, rangeTo(index))
	}
	restored := fixture.copies("restore")
	if walk := fmt.Sprint(restored); walk != fmt.Sprint(rangeDown(index)) {
		t.Fatalf("restore walk %v, want %v", restored, rangeDown(index))
	}
	report := ownerReportOrFail(t, out.output)
	if want == 1 {
		// The restored failure: the sources are back and nothing is retained.
		if report.retained != "" || report.owner != "" {
			t.Fatalf("a restored failure retained material:\n%s", out.output)
		}
		fixture.unchanged()
		// The restored failure must not claim a publication either: the row is about
		// the rollback, and a report printed on failure would read as success.
		requireAbsentText(t, out.output, "==> pinned ")
	} else {
		requireAbsentText(t, out.output, "==> pinned ")
		requireDirectory(t, report.retained)
		requireRegular(t, report.owner+"/final/pnpm-workspace.yaml")
		requireBackups(t, report.retained, fixture.before)
		// Every destination the forward walk touched before the failure is back to the
		// committed bytes, except the one whose restore was refused; every destination
		// it never reached is untouched.
		for destination := 0; destination < index; destination++ {
			if fmt.Sprint(destination) == rollback {
				continue
			}
			if body := harness.ReadFile(t, fixture.targets[destination]); string(body) != string(fixture.before[destination]) {
				t.Fatalf("destination %d was not restored: %s", destination, diffBody(fixture.before[destination], body))
			}
		}
		for destination := index; destination < 5; destination++ {
			if fmt.Sprint(destination) == rollback || destination == index {
				continue
			}
			if body := harness.ReadFile(t, fixture.targets[destination]); string(body) != string(fixture.before[destination]) {
				t.Fatalf("destination %d was never reached and its bytes changed: %s", destination,
					diffBody(fixture.before[destination], body))
			}
		}
		// The refused restore is named by the owner, which is the only evidence left
		// when the staged bytes equal the committed ones.
		needle := fmt.Sprintf("restore incomplete (%s: ", fixture.targets[atoi(rollback)])
		requireContains(t, out.output, needle)
	}
	fixture.requireClean()
}

// matrixRosterDiff is the twenty cell names the roster must carry, by name.
func matrixRosterDiff() (missing, unexpected []string) {
	want := map[string]bool{}
	for index := 0; index < 5; index++ {
		want[fmt.Sprintf("TestRollbackMatrix/publish-%d-restore-none", index)] = true
		for position := 0; position <= index; position++ {
			want[fmt.Sprintf("TestRollbackMatrix/publish-%d-restore-%d", index, position)] = true
		}
	}
	have := map[string]bool{}
	for _, name := range roster {
		if strings.HasPrefix(name, "TestRollbackMatrix/") {
			have[name] = true
		}
	}
	for name := range want {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	for name := range have {
		if !want[name] {
			unexpected = append(unexpected, name)
		}
	}
	return missing, unexpected
}

// rangeTo is 0..n.
func rangeTo(n int) []int {
	indices := make([]int, 0, n+1)
	for index := 0; index <= n; index++ {
		indices = append(indices, index)
	}
	return indices
}

// rangeDown is n..0.
func rangeDown(n int) []int {
	indices := make([]int, 0, n+1)
	for index := n; index >= 0; index-- {
		indices = append(indices, index)
	}
	return indices
}

// atoi is a one-digit index, which is all a rollback position can be.
func atoi(text string) int {
	return int(text[0] - '0')
}
