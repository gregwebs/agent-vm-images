package layerchanges

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (s *selfTest) guardRun(label string, argv []string) (int, string, string) {
	s.t.Helper()
	var stdout, stderr bytes.Buffer
	status := Run(context.Background(), s.fixture.repo, argv, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func guardClaim(failure string) string {
	before, _, found := strings.Cut(failure, ": git ")
	if !found {
		return failure
	}
	return before
}

func (s *selfTest) failsClosed(label string, payload any, kind string) string {
	s.t.Helper()
	output := filepath.Join(s.fixture.root, fmt.Sprintf("output-%d", s.checks))
	evidence := filepath.Join(s.fixture.root, fmt.Sprintf("evidence-%d", s.checks))
	eventPath := s.event(payload)
	status, _, stderr := s.guardRun(label, []string{
		"--event-name", kind,
		"--event-path", eventPath,
		"--output", output,
		"--evidence-dir", evidence,
	})
	s.expect(label, status, 1)
	s.expect(label+": no matrix is emitted", missing(output), true)
	summary := readText(s.t, filepath.Join(evidence, "summary.txt"))
	s.expect(label+": evidence survives the failure", strings.Contains(summary, "FAILED"), true)
	// No unprefixed line can be blamed on another case: git's refusal is several
	// lines and each must name its writer.
	unprefixed := []string{}
	for _, line := range pythonSplitLines(stderr) {
		if !strings.HasPrefix(line, "layer-changes: ") {
			unprefixed = append(unprefixed, line)
		}
	}
	s.expect(label+": every diagnostic line names the guard that wrote it", unprefixed, []string{})
	var record map[string]any
	if err := json.Unmarshal([]byte(readText(s.t, filepath.Join(evidence, "selection.json"))), &record); err != nil {
		s.t.Fatalf("%s: cannot read selection.json: %v", label, err)
	}
	failure, _ := record["failure"].(string)
	return failure
}

func TestSelfTestFailures(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	missingSha := strings.Repeat("f", 40)
	refusal := s.failsClosed("an unavailable comparison commit fails closed",
		pullRequestPayload(f.base, missingSha), "pull_request")
	expectedClaim := fmt.Sprintf("head commit %s is absent and the %s failed",
		missingSha, describeFetch(fetchTimeout))
	s.expect("an unavailable comparison commit names the guard's own refusal",
		guardClaim(refusal), expectedClaim)
	s.failsClosed("a malformed event fails closed",
		map[string]any{"pull_request": map[string]any{"base": map[string]any{}}}, "pull_request")
	s.failsClosed("an abbreviated SHA fails closed",
		pullRequestPayload(f.base[:12], f.base), "pull_request")

	output := filepath.Join(f.root, "output-empty")
	evidence := filepath.Join(f.root, "evidence-empty")
	eventPath := s.event(map[string]any{
		"before": f.base,
		"after":  f.branch("noop", map[string]*string{"README.md": put("# docs\n")}),
	})
	status, _, _ := s.guardRun("a docs-only change succeeds", []string{
		"--event-name", "push",
		"--event-path", eventPath,
		"--output", output,
		"--evidence-dir", evidence,
	})
	s.expect("a docs-only change succeeds", status, 0)
	s.expect("an empty selection is exactly {\"include\":[]}",
		readText(t, output), "matrix={\"include\":[]}\nhas_layers=false\n")
	s.expect("a docs-only run still writes evidence",
		strings.Contains(readText(t, filepath.Join(evidence, "summary.txt")), "rows: 0"), true)
}

func TestRunUsageIsStatusTwo(t *testing.T) {
	f := newFixture(t)
	eventPath := filepath.Join(f.root, "event.json")
	if err := os.WriteFile(eventPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(f.root, "output")
	for _, testCase := range []struct {
		name string
		argv []string
	}{
		{"no arguments", nil},
		{"missing event path", []string{"--event-name", "push", "--output", output}},
		{"empty event path", []string{"--event-name", "push", "--event-path", "", "--output", output}},
		{"invalid event name", []string{"--event-name", "bogus", "--event-path", eventPath, "--output", output}},
		{"unknown flag", []string{"--event-name", "push", "--event-path", eventPath, "--output", output, "--self-test"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := Run(context.Background(), f.repo, testCase.argv, &stdout, &stderr)
			if status != 2 {
				t.Fatalf("status = %d, want 2 (stdout %q, stderr %q)", status, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("a usage refusal wrote %q to stdout", stdout.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("a usage refusal wrote nothing to stderr")
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if status := Run(context.Background(), f.repo, []string{"--help"}, &stdout, &stderr); status != 0 {
		t.Fatalf("--help status = %d, want 0 (%q)", status, stderr.String())
	}
	if !strings.Contains(stdout.String(), "--event-name") {
		t.Fatalf("--help wrote %q, want the flag grammar", stdout.String())
	}
}
