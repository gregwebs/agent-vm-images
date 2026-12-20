package census

import (
	"strings"
	"testing"
)

func newTestCensus(floor int, roster []string, expected map[string]int) *Census {
	return New("test", "TEST_ALLOW_PARTIAL_RUN", floor, roster, expected)
}

func gradeNames(c *Census, names ...string) {
	for _, name := range names {
		c.Register(name)
		c.Complete(name)
	}
}

func requireFailure(t *testing.T, failures []error, fragments ...string) {
	t.Helper()
	if len(failures) == 0 {
		t.Fatalf("expected a failure containing %v, got none", fragments)
	}
	joined := ""
	for _, failure := range failures {
		joined += failure.Error() + "\n"
	}
	for _, fragment := range fragments {
		if !strings.Contains(joined, fragment) {
			t.Fatalf("failures %q do not contain %q", joined, fragment)
		}
	}
}

func TestLiteralFloorIsIndependentOfRoster(t *testing.T) {
	c := newTestCensus(3, []string{"A", "B"}, nil)
	gradeNames(c, "A", "B")
	executed, rotations, failures := c.Finish()
	if executed != 2 || rotations != 1 {
		t.Fatalf("executed %d rotations %d, want 2 and 1", executed, rotations)
	}
	requireFailure(t, failures, "literal floor is 3", "executed 2 cases (floor 3)")
}

func TestMissingAndExtraCasesFail(t *testing.T) {
	missing := newTestCensus(2, []string{"A", "B"}, nil)
	gradeNames(missing, "A")
	_, _, missingFailures := missing.Finish()
	requireFailure(t, missingFailures, "executed 1 case (floor 2)", "missing [B]")

	extra := newTestCensus(2, []string{"A", "B"}, nil)
	gradeNames(extra, "A", "B", "C")
	_, _, extraFailures := extra.Finish()
	requireFailure(t, extraFailures, "executed 3 cases (floor 2)", "unexpected [C]")
}

func TestCounterValueMissingAndUnexpectedDiagnostics(t *testing.T) {
	mismatch := newTestCensus(1, []string{"A"}, map[string]int{"rows": 2})
	mismatch.Register("A")
	mismatch.Add("rows", 1)
	mismatch.Complete("A")
	_, _, mismatchFailures := mismatch.Finish()
	requireFailure(t, mismatchFailures, "rows=1(want 2)")

	missing := newTestCensus(1, []string{"A"}, map[string]int{"rows": 1})
	gradeNames(missing, "A")
	_, _, missingFailures := missing.Finish()
	requireFailure(t, missingFailures, "rows=<missing>(want 1)")

	unexpected := newTestCensus(1, []string{"A"}, map[string]int{"rows": 1})
	unexpected.Register("A")
	unexpected.Add("rows", 1)
	unexpected.Add("other", 1)
	unexpected.Complete("A")
	_, _, unexpectedFailures := unexpected.Finish()
	requireFailure(t, unexpectedFailures, "other=1(want <none>)")

	zeroWanted := newTestCensus(1, []string{"A"}, map[string]int{"z": 0})
	gradeNames(zeroWanted, "A")
	_, _, zeroFailures := zeroWanted.Finish()
	requireFailure(t, zeroFailures, "z=<missing>(want 0)")
	for _, failure := range zeroFailures {
		if strings.Contains(failure.Error(), "z=0(want 0)") {
			t.Fatalf("missing counter printed as a present zero: %v", failure)
		}
	}
}

func TestSnapshotRestoreDiscountsDiscardedAttempt(t *testing.T) {
	c := newTestCensus(2, []string{"A", "B"}, map[string]int{"rows": 2})
	c.Register("A")
	c.Complete("A")
	c.Add("rows", 1)
	snapshot := c.Snapshot()
	c.Complete("discarded")
	c.Add("rows", 1)
	c.Restore(snapshot)
	c.Register("B")
	c.Complete("B")
	c.Add("rows", 1)
	executed, rotations, failures := c.Finish()
	if executed != 2 || rotations != 1 || len(failures) != 0 {
		t.Fatalf("executed %d rotations %d failures %v, want 2, 1 and none", executed, rotations, failures)
	}
}

func TestTwoRotationsGradeAndResetSeparately(t *testing.T) {
	c := newTestCensus(2, []string{"A", "B"}, map[string]int{"rows": 2})
	gradeNames(c, "A", "B")
	c.Add("rows", 2)
	gradeNames(c, "A", "B")
	c.Add("rows", 2)
	executed, rotations, failures := c.Finish()
	if executed != 2 || rotations != 2 || len(failures) != 0 {
		t.Fatalf("executed %d rotations %d failures %v, want 2, 2 and none", executed, rotations, failures)
	}

	secondMissing := newTestCensus(2, []string{"A", "B"}, map[string]int{"rows": 2})
	gradeNames(secondMissing, "A", "B")
	secondMissing.Add("rows", 2)
	secondMissing.Register("A")
	secondMissing.Complete("B")
	_, rotations, failures = secondMissing.Finish()
	if rotations != 2 {
		t.Fatalf("rotations %d, want 2", rotations)
	}
	requireFailure(t, failures, "rotation 2: executed 1 case (floor 2)", "rotation 2: the cases that ran were not the roster: missing [A]")
}

func TestFinishWithNoRotationFails(t *testing.T) {
	c := newTestCensus(1, []string{"A"}, nil)
	executed, rotations, failures := c.Finish()
	if executed != 0 || rotations != 0 {
		t.Fatalf("executed %d rotations %d, want 0 and 0", executed, rotations)
	}
	requireFailure(t, failures, "no rotation ran")
}

func TestCountersAndCounterAccessors(t *testing.T) {
	c := newTestCensus(1, []string{"A"}, nil)
	c.Add("rows", 2)
	if c.Counter("rows") != 2 {
		t.Fatalf("Counter rows = %d, want 2", c.Counter("rows"))
	}
	copied := c.Counters()
	copied["rows"] = 99
	if c.Counter("rows") != 2 {
		t.Fatalf("Counters returned an alias: %d", c.Counter("rows"))
	}
}
