//go:build !example_fixture

package main

// `avm-pin publish`'s argv contract: the refusals that must happen before anything is
// staged, and the report that must not appear unless the publication decided 0. Each
// case drives the shipped binary as a process, because the publication ends the process
// on every decided outcome — a case that called it in-process could not see the status.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// publishFixture builds one root with one staged source per name.
func publishFixture(t *testing.T, names ...string) (root string, sources []string) {
	t.Helper()
	root = t.TempDir()
	staged := t.TempDir()
	for _, name := range names {
		source := filepath.Join(staged, name)
		if err := os.WriteFile(source, []byte("staged "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, source)
	}
	return root, sources
}

func TestPublishRefusesARelativePath(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	output, status := runAVMPin(t, shipped, "publish", "--root", root, "one", "one")
	if status != 2 || !strings.Contains(output, "every path must be absolute: one") {
		t.Fatalf("a relative source and destination: status %d:\n%s", status, output)
	}
	if _, err := os.Lstat(filepath.Join(root, "one")); err == nil {
		t.Fatal("the refused argv published its destination")
	}
	output, status = runAVMPin(t, shipped, "publish", "--root", root, sources[0], "one")
	if status != 2 || !strings.Contains(output, "every path must be absolute: one") {
		t.Fatalf("a relative destination: status %d:\n%s", status, output)
	}
}

func TestPublishRefusesADestinationOutsideTheRoot(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	outside := filepath.Join(t.TempDir(), "elsewhere")
	output, status := runAVMPin(t, shipped, "publish", "--root", root, sources[0], outside)
	if status != 2 || !strings.Contains(output, "destination is outside --root: "+outside) {
		t.Fatalf("a destination outside the root: status %d:\n%s", status, output)
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Fatal("the refused argv published a destination outside the root")
	}
	// `..` is the same refusal by another spelling, and a committed file named `..x` is
	// not: filepath.IsLocal is the rule rather than a prefix test.
	dotdot := filepath.Join(root, "..", "escape")
	output, status = runAVMPin(t, shipped, "publish", "--root", root, sources[0], dotdot)
	if status != 2 || !strings.Contains(output, "destination is outside --root") {
		t.Fatalf("a destination climbing out of the root: status %d:\n%s", status, output)
	}
}

func TestPublishRefusesADuplicateDestination(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one", "two")
	destination := filepath.Join(root, "same")
	output, status := runAVMPin(t, shipped, "publish", "--root", root,
		sources[0], destination, sources[1], destination)
	if status != 2 || !strings.Contains(output, "duplicate destination: "+destination) {
		t.Fatalf("a duplicate destination: status %d:\n%s", status, output)
	}
	if _, err := os.Lstat(destination); err == nil {
		t.Fatal("the refused argv published its destination")
	}
}

func TestPublishRefusesADestinationBehindASymlinkedAncestor(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	// The ancestor resolves inside the root, so containment is satisfied and the
	// redirection is the owner's own refusal: a symlinked ancestor is never published
	// through, however it was spelled.
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "nested", "link")); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "nested", "link", "published")
	output, status := runAVMPin(t, shipped, "publish", "--root", root, sources[0], destination)
	if status != 1 || !strings.Contains(output, "refusing a path reached through a symlink") {
		t.Fatalf("a destination behind a symlinked ancestor: status %d:\n%s", status, output)
	}
	if _, err := os.Lstat(filepath.Join(real, "published")); err == nil {
		t.Fatal("a publication reached through a symlinked ancestor wrote the file")
	}
}

func TestPublishPrintsTheReportOnlyAfterADecidedZero(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one", "two")
	report := filepath.Join(t.TempDir(), "report")
	lines := "==> pinned thing@1.0.0\nNext:\n  bash script/test/contracts.sh\n"
	if err := os.WriteFile(report, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	owner := filepath.Join(t.TempDir(), "owner")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	output, status := runAVMPin(t, shipped, "publish", "--root", root, "--owner", owner,
		"--prefix", "thing: ", "--report", report,
		sources[0], filepath.Join(root, "alpha"), sources[1], filepath.Join(root, "beta"))
	if status != 0 {
		t.Fatalf("the publication failed: status %d:\n%s", status, output)
	}
	for _, line := range strings.Split(strings.TrimSuffix(lines, "\n"), "\n") {
		if !strings.Contains(output, "thing: "+line+"\n") {
			t.Fatalf("the report line %q is missing or carries no prefix:\n%s", line, output)
		}
	}
	if _, err := os.Lstat(owner); err == nil {
		t.Fatal("a decided publication retained its owner scratch")
	}
	// A failure in the backup phase decides 1 with the owner scratch discarded, and a
	// report there would tell the caller the run published.
	blocked := t.TempDir()
	if err := os.Mkdir(filepath.Join(blocked, "directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	output, status = runAVMPin(t, shipped, "publish", "--root", blocked,
		"--report", report, sources[0], filepath.Join(blocked, "directory"))
	if status != 1 {
		t.Fatalf("a destination that is a directory: status %d:\n%s", status, output)
	}
	if strings.Contains(output, "==> pinned thing@1.0.0") {
		t.Fatalf("the report was printed by a run that published nothing:\n%s", output)
	}
	if !strings.Contains(output, "no destination was touched, sources unchanged") {
		t.Fatalf("the failure did not say the sources are unchanged:\n%s", output)
	}
}

// TestPublishRefusesAnOddFileList: a SRC without a DEST is a malformed invocation, not
// a publication of everything but the last path.
func TestPublishRefusesAnOddFileList(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	output, status := runAVMPin(t, shipped, "publish", "--root", root, sources[0])
	if status != 2 || !strings.Contains(output, "usage: publish --root DIR") {
		t.Fatalf("an odd file list: status %d:\n%s", status, output)
	}
	if !strings.Contains(fmt.Sprint(len(sources)), "1") {
		t.Fatal("unreachable: the fixture wrote one source")
	}
}
