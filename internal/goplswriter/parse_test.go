package goplswriter

// The argv grammar (#253, plan §2 row 1), including the one rule that is not parity: the
// shell writer let `VERSION --check` run the check and swallow the version, which is
// declared difference D1 (status 2 here).

import (
	"errors"
	"strings"
	"testing"
)

func TestParseRefusesMalformedInvocations(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"no root", []string{"gopls-upgrade"}, ""},
		{"relative root", []string{"--root", "relative", "v1.2.3"}, ""},
		{"no version", []string{"--root", "/root"}, ""},
		{"inexact version", []string{"--root", "/root", "v1.2"},
			"a version other than exact vX.Y.Z: v1.2"},
		{"range version", []string{"--root", "/root", "latest"}, ""},
		{"reviewer alone", []string{"--root", "/root", "v1.2.3", "--reviewer", "N"}, ""},
		{"date alone", []string{"--root", "/root", "v1.2.3", "--review-determination",
			"2026-01-02"}, ""},
		{"bad date", []string{"--root", "/root", "v1.2.3", "--review-determination",
			"2026-13-02", "--reviewer", "N"},
			"a review date other than YYYY-MM-DD: 2026-13-02"},
		{"unknown option", []string{"--root", "/root", "v1.2.3", "--bogus"}, ""},
		{"two proposals", []string{"--root", "/root", "v1.2.3", "--proposal", "/a",
			"--proposal", "/b"}, ""},
		// A complete review pair whose reviewer looks like an option: the pair rule
		// cannot catch this, only the value rule can.
		{"option-looking value", []string{"--root", "/root", "v1.2.3",
			"--review-determination", "2026-01-02", "--reviewer", "--proposal"}, ""},
		{"two versions", []string{"--root", "/root", "v1.2.3", "v1.2.4"}, ""},
	} {
		_, err := Parse(test.args)
		var decision *Refusal
		if !errors.As(err, &decision) || decision.Status != 2 {
			t.Fatalf("%s: Parse(%q) = %v, want a status-2 refusal", test.name, test.args, err)
		}
		if test.want != "" && !strings.Contains(decision.Message, test.want) {
			t.Fatalf("%s: Parse(%q) refused with %q, want %q", test.name, test.args,
				decision.Message, test.want)
		}
	}
}

func TestParseCheckStandsAlone(t *testing.T) {
	invocation, err := Parse([]string{"--root", "/root", "--check"})
	if err != nil {
		t.Fatalf("--check alone was refused: %v", err)
	}
	if !invocation.Arguments.Check || invocation.Root != "/root" {
		t.Fatalf("--check parsed as %+v", invocation)
	}
	// D1: the shell writer's `VERSION --check` is refused rather than swallowing the
	// version, and so is anything else beside --check.
	for _, args := range [][]string{
		{"--root", "/root", "v0.0.1", "--check"},
		{"--root", "/root", "--check", "--reviewer", "N"},
		{"--root", "/root", "--check", "--check"},
	} {
		var decision *Refusal
		if _, err := Parse(args); !errors.As(err, &decision) || decision.Status != 2 {
			t.Fatalf("Parse(%q) = %v, want a status-2 refusal", args, err)
		}
	}
}

// TestARefusalIsPrefixedOnce is #253 step 7's R15 witness: the printed refusal carries
// `gopls-closure: refusing ` once. The argv grammar's Message is the text *after* that
// prefix, and two sites used to include it, so the line printed it twice. Reverting either
// site reddens this.
func TestARefusalIsPrefixedOnce(t *testing.T) {
	for _, test := range []struct{ name, want string }{
		{"inexact version", "gopls-closure: refusing a version other than exact vX.Y.Z: v1.2"},
		{"bad date", "gopls-closure: refusing a review date other than YYYY-MM-DD: " +
			"2026-13-02"},
	} {
		args := []string{"--root", "/root", "v1.2"}
		if test.name == "bad date" {
			args = []string{"--root", "/root", "v1.2.3", "--review-determination",
				"2026-13-02", "--reviewer", "N"}
		}
		_, err := Parse(args)
		var out strings.Builder
		if status := Report(&out, err); status != 2 {
			t.Fatalf("%s: Report status = %d, want 2", test.name, status)
		}
		if printed := strings.TrimSuffix(out.String(), "\n"); printed != test.want {
			t.Fatalf("%s: Report printed %q, want %q", test.name, printed, test.want)
		}
	}
}

func TestParseAcceptsTheRenewal(t *testing.T) {
	invocation, err := Parse([]string{"--root", "/root", "v1.2.3",
		"--review-determination", "2026-01-02", "--reviewer", "N",
		"--proposal", "/proposal"})
	if err != nil {
		t.Fatalf("a full renewal was refused: %v", err)
	}
	arguments := invocation.Arguments
	if arguments.Release != "v1.2.3" || arguments.Reviewer != "N" ||
		arguments.Proposal != "/proposal" || arguments.Check {
		t.Fatalf("the renewal parsed as %+v", arguments)
	}
	if arguments.ReviewedOn == nil || string(*arguments.ReviewedOn) != "2026-01-02" {
		t.Fatalf("the review date parsed as %v", arguments.ReviewedOn)
	}
}
