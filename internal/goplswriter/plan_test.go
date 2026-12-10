package goplswriter

// The route from staged bytes to a publication (#253, plan §2 rows "no-op", "supplied
// proposal shape", "success report"). The order the bind and the no-op decision stand in
// is exercised at the run level, in writer_test.go, because that is where the shell
// writer's defect lived.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
)

// candidateBytes are the six destinations' proposed bytes.
func candidateBytes() map[string]string {
	bytes := map[string]string{}
	for _, destination := range destinations() {
		bytes[destination] = "candidate " + destination + "\n"
	}
	return bytes
}

// stagedTree writes a candidate the way the stager does: the closure directory, the
// Dockerfile and the summary beside it.
func stagedTree(t *testing.T, bytes map[string]string) string {
	t.Helper()
	staged := t.TempDir()
	for destination, raw := range bytes {
		writeFile(t, stagedPath(staged, destination), raw)
	}
	writeFile(t, filepath.Join(staged, "summary.txt"), "summary\n")
	return staged
}

// committedTree writes the same bytes into the checkout's destinations.
func committedTree(t *testing.T, root string, bytes map[string]string) {
	t.Helper()
	for destination, raw := range bytes {
		writeFile(t, filepath.Join(root, destination), raw)
	}
}

// proposalTree writes a retained proposal and the candidate it binds to. The proposal's
// record has no review and the candidate's has one: those two fields are what a renewal is
// allowed to add.
func proposalTree(t *testing.T, bytes map[string]string) (string, string) {
	t.Helper()
	proposal, candidate := t.TempDir(), t.TempDir()
	for _, name := range []struct{ file closure.Filename }{
		{closure.FileGoMod}, {closure.FileGoSum}, {closure.FileRootGoMod},
		{closure.FileLicenses}} {
		raw := bytes[DataRelative+"/"+string(name.file)]
		writeFile(t, filepath.Join(proposal, "gopls-closure", string(name.file)), raw)
		writeFile(t, filepath.Join(candidate, "gopls-closure", string(name.file)), raw)
	}
	writeFile(t, filepath.Join(proposal, "gopls-closure", ProposalFile), proposalDocument)
	writeFile(t, filepath.Join(candidate, "gopls-closure", string(closure.FilePin)),
		stagedDocument)
	writeFile(t, filepath.Join(proposal, "Dockerfile"), bytes[DockerfileRelative])
	writeFile(t, filepath.Join(candidate, "Dockerfile"), bytes[DockerfileRelative])
	return proposal, candidate
}

func TestUnchangedComparesEveryDestination(t *testing.T) {
	root := newRoot(t)
	bytes := candidateBytes()
	staged := stagedTree(t, bytes)
	committedTree(t, root, bytes)
	unchanged, err := Unchanged(root, staged)
	if err != nil || !unchanged {
		t.Fatalf("an identical candidate: unchanged=%v, %v", unchanged, err)
	}
	// One byte in one destination is enough.
	writeFile(t, filepath.Join(root, DataRelative+"/go.sum"), "different\n")
	unchanged, err = Unchanged(root, staged)
	if err != nil || unchanged {
		t.Fatalf("one changed byte: unchanged=%v, %v", unchanged, err)
	}
	// The stager must have produced a regular file; a missing one is a refusal, not a
	// difference, because publishing it would delete the destination.
	if err := os.Remove(stagedPath(staged, DockerfileRelative)); err != nil {
		t.Fatal(err)
	}
	_, err = Unchanged(root, staged)
	refusalOf(t, err, "the stager did not produce "+DockerfileRelative)
}

func TestBindRefusesADriftedProposal(t *testing.T) {
	bytes := candidateBytes()
	proposal, candidate := proposalTree(t, bytes)
	// The review date and reviewer are the two fields a renewal may add, so they differ
	// and the bind still succeeds.
	if err := Bind(proposal, candidate); err != nil {
		t.Fatalf("a renewal against its own proposal was refused: %v", err)
	}
	// One byte of one data file.
	writeFile(t, filepath.Join(candidate, "gopls-closure", string(closure.FileGoSum)),
		"drifted\n")
	refusalOf(t, Bind(proposal, candidate),
		"the reviewed proposal changed since it was retained: go.sum")

	// The recipe.
	writeFile(t, filepath.Join(candidate, "gopls-closure", string(closure.FileGoSum)),
		bytes[DataRelative+"/"+string(closure.FileGoSum)])
	writeFile(t, filepath.Join(candidate, "Dockerfile"), "ARG GO_VERSION=1.27.4\n")
	refusalOf(t, Bind(proposal, candidate),
		"the reviewed proposal changed since it was retained: Dockerfile")

	// The record.
	writeFile(t, filepath.Join(candidate, "Dockerfile"), bytes[DockerfileRelative])
	writeFile(t, filepath.Join(candidate, "gopls-closure", string(closure.FilePin)),
		strings.Replace(stagedDocument, `"method":"sumdb"`, `"method":"proxy"`, 1))
	refusalOf(t, Bind(proposal, candidate),
		"the reviewed proposal changed since it was retained: authentication")

	// The shape.
	refusalOf(t, Bind(filepath.Join(t.TempDir(), "absent"), candidate),
		"--proposal is not a directory")
	refusalOf(t, Bind(t.TempDir(), candidate),
		"--proposal is not a retained proposal: missing "+ProposalFile)
}

const (
	proposalDocument = `{"schema":"gopls-closure-v1","authentication":{"method":"sumdb",` +
		`"reviewed_on":null,"reviewer":null}}`
	stagedDocument = `{"schema":"gopls-closure-v1","authentication":{"method":"sumdb",` +
		`"reviewed_on":"2026-01-02","reviewer":"N"}}`
)

func TestTheReportNamesTheSixDestinations(t *testing.T) {
	lines := reportLines("v1.2.3")
	if len(lines) == 0 || !strings.Contains(lines[0], "published (v1.2.3)") {
		t.Fatalf("the report does not open with the publication: %q", lines)
	}
	joined := strings.Join(lines, "\n")
	for _, destination := range destinations() {
		if !strings.Contains(joined, "  "+destination) {
			t.Fatalf("the report does not name %s:\n%s", destination, joined)
		}
	}
	// D17: the hint names Go commands, never `python3`. The two deleted Python file
	// names that used to be listed here are now the deletion guard's subject
	// (script/test/gopls-closure-parity.py), which is their one owner.
	for _, forbidden := range []string{"python3"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("the report still names %q:\n%s", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "avm-pin gopls-upgrade --root \"$PWD\" --check") ||
		!strings.Contains(joined, "bash script/test/contracts.sh") {
		t.Fatalf("the report names no next gate:\n%s", joined)
	}
	if len(lines) < 6 {
		t.Fatalf("the report has %d lines: %q", len(lines), lines)
	}
}
