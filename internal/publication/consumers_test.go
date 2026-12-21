package publication

// #262 moved the five tool-layer upgrades — dsh, Pi, the bridge, the Antigravity
// CLI and the OpenCode plugin — off `script/build/transactional-publish.sh` and
// onto this package. #388 deleted the shell engine and its harness after this
// package owned every transaction rule; these tests hold the deletion in place and
// keep the deleted harness names from returning as live commands.

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestShellPublishEngineIsDeleted(t *testing.T) {
	root := repositoryRoot(t)
	tracked := trackedFiles(t, root)
	for _, name := range []string{
		"script/build/transactional-publish.sh",
		"script/test/transactional-publish.sh",
		"script/test/transactional-publish-check-mode.py",
	} {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s still exists on disk: %v", name, err)
		}
		for _, listed := range tracked {
			if listed == name {
				t.Errorf("%s is still tracked by git", name)
			}
		}
	}
}

// TestTheShellPublishEngineHasNoConsumer derives the set of tracked files that
// source the shell engine and requires it to be empty. The derivation is
// `git ls-files`, so only committed sources count.
func TestTheShellPublishEngineHasNoConsumer(t *testing.T) {
	root := repositoryRoot(t)
	tracked := trackedFiles(t, root)
	if len(tracked) == 0 {
		t.Fatal("git ls-files returned nothing: a broken derivation cannot pass as no consumer")
	}
	derived := publishEngineConsumers(t, root, tracked)
	if examined := publishEngineExamined(root, tracked); examined == 0 {
		t.Fatal("the consumer derivation examined no tracked source, so it is green over nothing")
	}
	for _, name := range derived {
		t.Errorf("%s sources script/build/transactional-publish.sh; the shell engine is deleted and every writer publishes through publication.Publish", name)
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("git rev-parse --show-toplevel: %v", err)
	}
	return strings.TrimSpace(string(output))
}

func trackedFiles(t *testing.T, root string) []string {
	t.Helper()
	listed, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	var names []string
	for _, name := range strings.Split(string(listed), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

func publishEngineExamined(root string, tracked []string) int {
	examined := 0
	for _, name := range tracked {
		if strings.HasPrefix(name, "script/test/") || name == "script/build/transactional-publish.sh" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		examined++
	}
	return examined
}

func publishEngineConsumers(t *testing.T, root string, tracked []string) []string {
	t.Helper()
	var consumers []string
	for _, name := range tracked {
		if strings.HasPrefix(name, "script/test/") || name == "script/build/transactional-publish.sh" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		if sourcesEngine(raw) {
			consumers = append(consumers, name)
		}
	}
	return consumers
}

func sourcesEngine(raw []byte) bool {
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "source ")
		if !ok {
			rest, ok = strings.CutPrefix(line, ". ")
		}
		if ok && strings.Contains(rest, "script/build/transactional-publish.sh") {
			return true
		}
	}
	return false
}

var deletedHarnessPattern = regexp.MustCompile(`parent-pins\.py|base-inputs\.py|chrome-mcp-upgrade\.py|rust-toolchain-maintenance\.py|fixtures/parent-pins/tools\.py|fixtures/chrome-mcp-upgrade/tools\.py|script/test/(agent-versions|upgrade-scripts|transactional-publish)\.sh|transactional-publish\.sh`)

// deletedReferenceAllowance is one exact historical line approved in the
// deleted-reference guard. Matching only the path and the exact trimmed line
// text keeps an issue number in a new live command from granting an exemption.
type deletedReferenceAllowance struct {
	Path string
	Line string
}

var deletedReferenceAllowances = []deletedReferenceAllowance{
	{
		Path: "docs/adr/0017-go-programs.md",
		Line: "was the five-file transaction in `script/build/transactional-publish.sh` (superseded by #388) and that it",
	},
	{
		Path: "docs/adr/0017-go-programs.md",
		Line: "**The remaining maintainer-program harnesses are Go (#388).** The six remaining harnesses are Go packages under `script/test/pinsuite/` over `pinsuite/harness`: `parentpins` (with a `tools/` fixture command), `baseinputs`, `chromemcp` (with `tools/`), `agentversions` (with `stubs/`), `upgradescripts` (with `npmstub/`) and `rustmaintenance` (with shared `pinsuite/rustfixture`), and the deleted Python/shell harnesses and fixture tools are `parent-pins.py`, `fixtures/parent-pins/tools.py`, `base-inputs.py`, `chrome-mcp-upgrade.py`, `fixtures/chrome-mcp-upgrade/tools.py`, `agent-versions.sh`, `upgrade-scripts.sh`, `rust-toolchain-maintenance.py` (#388).",
	},
	{
		Path: "docs/adr/0017-go-programs.md",
		Line: "- `script/build/transactional-publish.sh` and its harness are deleted; `internal/publication` owns the contract and `consumers_test.go` now proves the engine is absent and deleted harness names are unreferenced outside these historical lines (#388).",
	},
	{
		Path: "script/test/pinsuite/release/fixture/repo.go",
		Line: "\"script/test/base-inputs.py\": {",
	},
	{
		Path: "script/test/pinsuite/release/fixture/repo.go",
		Line: "\"script/test/parent-pins.py\": {",
	},
}

type deletedReferenceFinding struct {
	Path string
	Line int
	Text string
}

func approvedDeletedReference(path, line string) bool {
	trimmed := strings.TrimSpace(line)
	for _, allowance := range deletedReferenceAllowances {
		if allowance.Path == path && allowance.Line == trimmed {
			return true
		}
	}
	return false
}

func deletedHarnessReferenceFindings(path string, raw []byte) []deletedReferenceFinding {
	var findings []deletedReferenceFinding
	for index, line := range strings.Split(string(raw), "\n") {
		if !deletedHarnessPattern.MatchString(line) {
			continue
		}
		if approvedDeletedReference(path, line) {
			continue
		}
		findings = append(findings, deletedReferenceFinding{
			Path: path,
			Line: index + 1,
			Text: strings.TrimSpace(line),
		})
	}
	return findings
}

// TestDeletedHarnessesAreNotReferenced scans every tracked non-binary file for the
// deleted harness, fixture-tool and engine names. Historical prose is allowed only
// on an explicitly approved exact path and line; every other match is a finding.
func TestDeletedHarnessesAreNotReferenced(t *testing.T) {
	root := repositoryRoot(t)
	tracked := trackedFiles(t, root)
	if len(tracked) == 0 {
		t.Fatal("git ls-files returned nothing: an empty scan cannot pass")
	}
	scanned := 0
	for _, name := range tracked {
		if name == "internal/publication/consumers_test.go" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		scanned++
		for _, finding := range deletedHarnessReferenceFindings(name, raw) {
			t.Errorf("%s:%d names a deleted harness, fixture tool or the deleted shell engine: %s", finding.Path, finding.Line, finding.Text)
		}
	}
	if scanned == 0 {
		t.Fatal("the reference scan read no tracked source, so it is green over nothing")
	}
}

func TestDeletedHarnessReferenceGuardRejectsFixtureTools(t *testing.T) {
	rows := []struct {
		name string
		path string
		line string
	}{
		{"parent-pins tools", "docs/example.md", "python3 script/test/fixtures/parent-pins/tools.py"},
		{"chrome-mcp tools", "script/test/example.sh", "bash script/test/fixtures/chrome-mcp-upgrade/tools.py"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			findings := deletedHarnessReferenceFindings(row.path, []byte(row.line+"\n"))
			if len(findings) != 1 {
				t.Fatalf("findings %v for %q, want one", findings, row.line)
			}
			if findings[0].Text != row.line {
				t.Fatalf("finding text %q, want %q", findings[0].Text, row.line)
			}
		})
	}
}

func TestDeletedHarnessReferenceGuardRejectsLiveCommandOnIssueLine(t *testing.T) {
	for _, marker := range []string{"#191", "#388"} {
		line := "bash script/test/parent-pins.py # historical mention " + marker
		for _, path := range []string{"docs/adr/0017-go-programs.md", "script/test/contracts.sh"} {
			findings := deletedHarnessReferenceFindings(path, []byte(line+"\n"))
			if len(findings) != 1 {
				t.Fatalf("%s: findings %v for %q, want one", path, findings, line)
			}
		}
	}
}

func TestDeletedHarnessReferenceGuardAllowsOnlyApprovedLines(t *testing.T) {
	for _, allowance := range deletedReferenceAllowances {
		findings := deletedHarnessReferenceFindings(allowance.Path, []byte(allowance.Line+"\n"))
		if len(findings) != 0 {
			t.Fatalf("%s: approved line reported %v", allowance.Path, findings)
		}
		if !deletedHarnessPattern.MatchString(allowance.Line) {
			t.Fatalf("allowance for %s no longer names a deleted path: %s", allowance.Path, allowance.Line)
		}
	}
}
