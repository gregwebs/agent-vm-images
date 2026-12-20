package layerbuild

import (
	"strings"
	"testing"
	"time"
)

func TestScanArguments(t *testing.T) {
	rows := []struct {
		name    string
		argv    []string
		want    options
		wantErr string
	}{
		{"basic", []string{"--layer", "rust-dev", "--platform", "linux/amd64"}, options{Layer: "rust-dev", Platform: "linux/amd64"}, ""},
		{"equals", []string{"--layer=rust-dev", "--platform=linux/arm64", "--evidence-dir=target/e"}, options{Layer: "rust-dev", Platform: "linux/arm64", EvidenceDir: "target/e"}, ""},
		{"value beginning with dash", []string{"--layer", "-x", "--platform", "linux/amd64"}, options{Layer: "-x", Platform: "linux/amd64"}, ""},
		{"equals value beginning with dash", []string{"--layer=-x", "--platform", "linux/amd64"}, options{Layer: "-x", Platform: "linux/amd64"}, ""},
		{"empty value -x", []string{"--layer", "rust-dev", "--platform", "linux/amd64", "--no-such-option"}, options{}, "unknown argument"},
		{"unknown", []string{"--self-test"}, options{}, "unknown argument"},
		{"bare", []string{"rust-dev"}, options{}, "unexpected argument"},
		{"missing value", []string{"--layer"}, options{}, "requires a value"},
		{"empty value", []string{"--layer", "", "--platform", "linux/amd64"}, options{}, "requires a non-empty value"},
		{"empty equals", []string{"--layer="}, options{}, "requires a non-empty value"},
		{"help", []string{"--help"}, options{}, "help requested"},
		{"short help", []string{"-h"}, options{}, "help requested"},
		{"last wins", []string{"--layer", "a", "--layer", "b"}, options{Layer: "b"}, ""},
	}
	for _, row := range rows {
		got, err := parseOptions(row.argv)
		if row.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), row.wantErr) {
				t.Errorf("%s: error %v does not contain %q", row.name, err, row.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", row.name, err)
			continue
		}
		if got != row.want {
			t.Errorf("%s: options = %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestSanitizeAndRunID(t *testing.T) {
	rows := map[string]string{
		"Rust-Dev":    "rust-dev",
		"linux/amd64": "linux_amd64",
		"a b'c":       "a_b_c",
		"":            "",
		"UPPER.123":   "upper_123",
	}
	for input, want := range rows {
		if got := sanitize(input); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", input, got, want)
		}
	}
	t.Setenv("GITHUB_RUN_ID", "")
	t.Setenv("GITHUB_RUN_ATTEMPT", "")
	runID := makeRunID("rust-dev", "linux/amd64", 42, time.Unix(1000, 0))
	want := "local-0-42-1000-rust-dev-linux_amd64"
	if runID != want {
		t.Fatalf("runID = %q, want %q", runID, want)
	}
	long := makeRunID(strings.Repeat("A", 200), "linux/amd64", 42, time.Unix(1000, 0))
	if len(long) != 100 {
		t.Fatalf("long runID length = %d, want 100", len(long))
	}
}

func TestShellQuoteAndRecordCommand(t *testing.T) {
	rows := map[string]string{
		"rust-dev":         "rust-dev",
		"a b":              "'a b'",
		"it's":             "'it'\\''s'",
		"":                 "''",
		"--progress=plain": "--progress=plain",
	}
	for input, want := range rows {
		if got := shellQuote(input); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", input, got, want)
		}
	}
	line := recordCommandLine("build", []string{"docker", "build", "-t", "a b"})
	if line != "command.build=docker build -t 'a b' \n" {
		t.Fatalf("recordCommandLine = %q", line)
	}
}
