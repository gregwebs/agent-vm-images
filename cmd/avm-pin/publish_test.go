//go:build !example_fixture

package main

// `avm-pin publish`'s argv contract: the refusals that must happen before anything is
// staged, the scratch handover, the two containment rules and the report that must not
// appear unless the publication decided 0. Each case drives the shipped binary as a
// process, because the publication ends the process on every decided outcome — a case
// that called it in-process could not see the status.

import (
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

// handOver makes a scratch the way script/build/publication-handover.sh does, and
// returns the directory and the token that proves the handover.
func handOver(t *testing.T) (string, string) {
	t.Helper()
	owner := filepath.Join(t.TempDir(), "scratch")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	token := "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(owner, handoverMarker), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return owner, token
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

// TestPublishRemovesAProvedScratchOnEveryRefusal: after the `exec` the caller's shell and
// its EXIT trap are gone, so every refusal this verb returns must dispose of the scratch
// the caller handed over. A silent leak would leave a directory nothing names.
func TestPublishRemovesAProvedScratchOnEveryRefusal(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one", "two")
	outside := filepath.Join(t.TempDir(), "elsewhere")
	report := filepath.Join(t.TempDir(), "report")
	if err := os.WriteFile(report, []byte("==> pinned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		status int
		files  []string
		report string
	}{
		{"relative source", 2, []string{"one", filepath.Join(root, "a")}, report},
		{"missing source", 1, []string{filepath.Join(t.TempDir(), "absent"),
			filepath.Join(root, "b")}, report},
		{"missing report", 1, []string{sources[0], filepath.Join(root, "c")},
			filepath.Join(t.TempDir(), "absent-report")},
		{"duplicate destination", 2, []string{sources[0], filepath.Join(root, "same"),
			sources[1], filepath.Join(root, "same")}, report},
		{"destination outside the root", 2, []string{sources[0], outside}, report},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			owner, token := handOver(t)
			argv := []string{"publish", "--root", root, "--owner", owner,
				"--owner-token", token, "--report", testCase.report}
			output, status := runAVMPin(t, shipped, append(argv, testCase.files...)...)
			if status != testCase.status {
				t.Fatalf("%s: status %d, want %d:\n%s", testCase.name, status,
					testCase.status, output)
			}
			if _, err := os.Lstat(owner); err == nil {
				t.Fatalf("%s: the refused run left its scratch behind:\n%s", testCase.name, output)
			}
		})
	}
}

// TestPublishNeverRemovesADirectoryItCannotProve is the other direction: a directory the
// handover does not prove is never removed, on success and on failure, and the decision
// is reported rather than silent.
func TestPublishNeverRemovesADirectoryItCannotProve(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	for _, testCase := range []struct {
		name  string
		setup func(t *testing.T, owner string) string
	}{
		{"no marker and no token", func(t *testing.T, owner string) string { return "" }},
		{"a marker holding another token", func(t *testing.T, owner string) string {
			if err := os.WriteFile(filepath.Join(owner, handoverMarker), []byte("stale\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return "fresh-token"
		}},
		{"a marker planted outside the directory", func(t *testing.T, owner string) string {
			elsewhere := filepath.Join(t.TempDir(), "marker")
			if err := os.WriteFile(elsewhere, []byte("stale\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(owner, handoverMarker)); err != nil {
				t.Fatal(err)
			}
			return "fresh-token"
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			owner := filepath.Join(t.TempDir(), "caller")
			if err := os.Mkdir(owner, 0o700); err != nil {
				t.Fatal(err)
			}
			precious := filepath.Join(owner, "precious")
			if err := os.WriteFile(precious, []byte("keep me\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			token := testCase.setup(t, owner)
			argv := []string{"publish", "--root", root, "--owner", owner}
			if token != "" {
				argv = append(argv, "--owner-token", token)
			}
			output, status := runAVMPin(t, shipped, append(argv,
				sources[0], filepath.Join(root, "published"))...)
			if status != 0 {
				t.Fatalf("%s: status %d:\n%s", testCase.name, status, output)
			}
			contents, err := os.ReadFile(precious)
			if err != nil || string(contents) != "keep me\n" {
				t.Fatalf("%s: a directory the handover does not prove was removed: %v\n%s",
					testCase.name, err, output)
			}
			if !strings.Contains(output, "carries no handover marker from this invocation") {
				t.Fatalf("%s: the decision was not reported:\n%s", testCase.name, output)
			}
		})
	}
}

// TestPublishRemovesAProvedScratchAfterASuccess: the handover the five upgrades make is
// still removed, so the proof does not turn into a leak.
func TestPublishRemovesAProvedScratchAfterASuccess(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	owner, token := handOver(t)
	if err := os.WriteFile(filepath.Join(owner, "staged-leftover"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, status := runAVMPin(t, shipped, "publish", "--root", root, "--owner", owner,
		"--owner-token", token, sources[0], filepath.Join(root, "published"))
	if status != 0 {
		t.Fatalf("the publication failed: status %d:\n%s", status, output)
	}
	if _, err := os.Lstat(owner); err == nil {
		t.Fatalf("a proved scratch survived a decided success:\n%s", output)
	}
	if strings.Contains(output, "carries no handover marker") {
		t.Fatalf("a proved handover was reported as unproved:\n%s", output)
	}
}

// TestPublishRefusesADestinationOutsideTheRoot is the adapter's containment boundary:
// usage 2, with the adapter's own message, and nothing written.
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
	// `..` is the same refusal by another spelling.
	dotdot := filepath.Join(root, "..", "escape")
	output, status = runAVMPin(t, shipped, "publish", "--root", root, sources[0], dotdot)
	if status != 2 || !strings.Contains(output, "destination is outside --root") {
		t.Fatalf("a destination climbing out of the root: status %d:\n%s", status, output)
	}
}

// TestPublishKeepsTheCallersSpelling is the second containment rule from its own side: a
// destination behind a symlinked ancestor reaches the owner, which refuses the
// redirection. If the adapter canonicalised the spelling instead, the write would land in
// the link's target and this row would see status 0.
func TestPublishKeepsTheCallersSpelling(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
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

// TestPublishRefusesADuplicateDestinationSpelledTwoWays: duplicate identity is canonical,
// so `--root` through a symlink and the same file under the resolved spelling are one
// destination, not two.
func TestPublishRefusesADuplicateDestinationSpelledTwoWays(t *testing.T) {
	shipped := buildAVMPin(t, "")
	real := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	staged := t.TempDir()
	one := filepath.Join(staged, "one")
	two := filepath.Join(staged, "two")
	for _, source := range []string{one, two} {
		if err := os.WriteFile(source, []byte("staged\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	output, status := runAVMPin(t, shipped, "publish", "--root", alias,
		one, filepath.Join(alias, "file"), two, filepath.Join(real, "file"))
	if status != 2 || !strings.Contains(output, "duplicate destination: "+filepath.Join(real, "file")) {
		t.Fatalf("one destination under two spellings: status %d:\n%s", status, output)
	}
	if _, err := os.Lstat(filepath.Join(real, "file")); err == nil {
		t.Fatal("the refused argv published its destination")
	}
}

// TestPublishAcceptsADestinationNamedDotDot: filepath.IsLocal is the rule, not a prefix
// test, so a committed file called `..x` is a destination like any other.
func TestPublishAcceptsADestinationNamedDotDot(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	destination := filepath.Join(root, "..x")
	output, status := runAVMPin(t, shipped, "publish", "--root", root, sources[0], destination)
	if status != 0 {
		t.Fatalf("a destination named ..x: status %d:\n%s", status, output)
	}
	raw, err := os.ReadFile(destination)
	if err != nil || string(raw) != "staged one\n" {
		t.Fatalf("a destination named ..x was not published: %v %q\n%s", err, raw, output)
	}
}

// TestPublishAcceptsARootReachedThroughASymlink: the root may be named through a symlink
// while the destinations are named in its resolved form, because both spellings name one
// repository. This is the case the second root spelling in localSpec exists for: the
// caller's `--root` spelling is not the destinations' one, so the resolved root is what
// the relative path is taken from.
func TestPublishAcceptsARootReachedThroughASymlink(t *testing.T) {
	shipped := buildAVMPin(t, "")
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "one")
	if err := os.WriteFile(source, []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	output, status := runAVMPin(t, shipped, "publish", "--root", alias,
		source, filepath.Join(real, "published"))
	if status != 0 {
		t.Fatalf("a root named through a symlink: status %d:\n%s", status, output)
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
	owner, token := handOver(t)
	output, status := runAVMPin(t, shipped, "publish", "--root", root, "--owner", owner,
		"--owner-token", token, "--prefix", "thing: ", "--report", report,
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
	owner, token = handOver(t)
	output, status = runAVMPin(t, shipped, "publish", "--root", blocked, "--owner", owner,
		"--owner-token", token, "--report", report, sources[0],
		filepath.Join(blocked, "directory"))
	if status != 1 {
		t.Fatalf("a destination that is a directory: status %d:\n%s", status, output)
	}
	if strings.Contains(output, "==> pinned thing@1.0.0") {
		t.Fatalf("the report was printed by a run that published nothing:\n%s", output)
	}
	if !strings.Contains(output, "no destination was touched, sources unchanged") {
		t.Fatalf("the failure did not say the sources are unchanged:\n%s", output)
	}
	if _, err := os.Lstat(owner); err == nil {
		t.Fatal("a decided failure retained the caller's scratch")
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
}

// TestPublishRefusesAnOwnerTokenWithoutAnOwner: the token proves a handover, so asking
// for one with nothing to hand over is a malformed invocation.
func TestPublishRefusesAnOwnerTokenWithoutAnOwner(t *testing.T) {
	shipped := buildAVMPin(t, "")
	root, sources := publishFixture(t, "one")
	output, status := runAVMPin(t, shipped, "publish", "--root", root,
		"--owner-token", "token", sources[0], filepath.Join(root, "published"))
	if status != 2 || !strings.Contains(output, "--owner-token needs --owner") {
		t.Fatalf("an owner token without an owner: status %d:\n%s", status, output)
	}
}
