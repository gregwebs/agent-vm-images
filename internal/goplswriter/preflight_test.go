package goplswriter

// The preflight, the preimage snapshot and the scratch root (#253, plan §2 rows
// "ancestors", "partial pinned state", "preimage snapshot", "scratch base"). Every path in
// this package is absolute, so these cases are too: a writer that resolved a caller's
// relative spelling against whatever directory a process happened to stand in is the bug
// the resolution exists to prevent.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
)

// newRoot is a checkout with the layer directory and the layer Dockerfile, and no data
// directory: a first adoption.
func newRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, Example), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, DockerfileRelative), rootDockerfile)
	return root
}

// rootDockerfile is the layer Dockerfile's two slots, in the shape both the writer's
// preflight and a candidate's rewrite read.
const rootDockerfile = "ARG GOPLS_VERSION=v1.2.3\nARG GO_VERSION=1.27.3\n"

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// refusalOf asserts that err is a refusal and returns its message.
func refusalOf(t *testing.T, err error, want string) {
	t.Helper()
	var decision *Refusal
	if !errors.As(err, &decision) {
		t.Fatalf("want a refusal, got %v", err)
	}
	if !strings.Contains(decision.Message, want) {
		t.Fatalf("refused with %q, want %q", decision.Message, want)
	}
}

func TestPreflightAllowsAMissingOwnedDirectory(t *testing.T) {
	root := newRoot(t)
	if err := preflight(root, loadCommitted); err != nil {
		t.Fatalf("a first adoption was refused: %v", err)
	}
}

func TestPreflightRefusesAMissingAncestorItDoesNotOwn(t *testing.T) {
	root := newRoot(t)
	if err := os.RemoveAll(filepath.Join(root, Example)); err != nil {
		t.Fatal(err)
	}
	refusalOf(t, preflight(root, loadCommitted), "missing destination ancestor: "+Example)
}

func TestPreflightRefusesASymlinkedAncestor(t *testing.T) {
	root := newRoot(t)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "data"), filepath.Join(root, Example+"/data")); err != nil {
		t.Fatal(err)
	}
	refusalOf(t, preflight(root, loadCommitted),
		"symlinked destination ancestor: "+Example+"/data")
}

func TestPreflightRefusesANonDirectoryAncestor(t *testing.T) {
	root := newRoot(t)
	writeFile(t, filepath.Join(root, Example+"/data"), "not a directory\n")
	refusalOf(t, preflight(root, loadCommitted),
		"non-directory destination ancestor: "+Example+"/data")
}

func TestPreflightRefusesASymlinkedDestination(t *testing.T) {
	root := newRoot(t)
	target := filepath.Join(t.TempDir(), "go.mod")
	writeFile(t, target, "module x\n")
	if err := os.MkdirAll(filepath.Join(root, DataRelative), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, DataRelative+"/go.mod")); err != nil {
		t.Fatal(err)
	}
	refusalOf(t, preflight(root, loadCommitted),
		"symlinked destination: "+DataRelative+"/go.mod")
}

// TestPreflightRefusesAFileWhereTheClosureBelongs is the only refusal a file at the
// closure directory's own path gets: the ancestor walk, one component up, which is what
// #347 found when it deleted the destination's own non-directory branch. The name says
// which rule answers rather than which branch the case was written for, because the
// branch it was written for could not be reached by any case.
func TestPreflightRefusesAFileWhereTheClosureBelongs(t *testing.T) {
	root := newRoot(t)
	writeFile(t, filepath.Join(root, DataRelative), "one file where the closure belongs\n")
	refusalOf(t, preflight(root, loadCommitted),
		"non-directory destination ancestor: "+DataRelative)
}

func TestPreflightRefusesAPartialPinnedState(t *testing.T) {
	root := newRoot(t)
	// One committed file and no pin: a retry must recover this by hand rather than
	// overwrite it.
	writeFile(t, filepath.Join(root, DataRelative+"/go.mod"), "module x\n")
	refusalOf(t, preflight(root, loadCommitted),
		"partial or unrecognized gopls closure data; recover or restore it before publishing")
}

func TestTheSnapshotSeesEveryDestinationKindAndByte(t *testing.T) {
	root := newRoot(t)
	before, err := takeSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	after, err := takeSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Equal(after) {
		t.Fatal("an unchanged tree did not equal its own snapshot")
	}
	// A byte.
	writeFile(t, filepath.Join(root, DockerfileRelative), "ARG GO_VERSION=1.27.4\n")
	changed, err := takeSnapshot(root)
	if err != nil {
		t.Fatal(err)
	}
	if before.Equal(changed) {
		t.Fatal("a changed Dockerfile byte did not change the snapshot")
	}
	// A kind: the same bytes, reached through a symlink, are not the same destination.
	other := newRoot(t)
	before, err = takeSnapshot(other)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "Dockerfile")
	writeFile(t, target, "ARG GOPLS_VERSION=v1.2.3\nARG GO_VERSION=1.27.3\n")
	if err := os.Remove(filepath.Join(other, DockerfileRelative)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(other, DockerfileRelative)); err != nil {
		t.Fatal(err)
	}
	after, err = takeSnapshot(other)
	if err != nil {
		t.Fatal(err)
	}
	if before.Equal(after) {
		t.Fatal("a destination replaced by a symlink did not change the snapshot")
	}
}

func TestTheScratchBaseMustResolveOutsideTheCheckout(t *testing.T) {
	root := newRoot(t)
	t.Setenv("TMPDIR", "relative")
	_, err := scratchBase(root)
	refusalOf(t, err, "TMPDIR must be an absolute path: relative")

	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
	_, err = scratchBase(root)
	refusalOf(t, err, "TMPDIR is not a directory")

	inside := filepath.Join(root, "tmp")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", inside)
	_, err = scratchBase(root)
	refusalOf(t, err, "to work inside the repository: TMPDIR is")

	outside := t.TempDir()
	t.Setenv("TMPDIR", outside)
	base, err := scratchBase(root)
	if err != nil {
		t.Fatalf("an outside scratch root was refused: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(outside); err != nil || base != resolved {
		t.Fatalf("scratchBase = %q, want the resolved %q", base, resolved)
	}
}

// The stager's candidate layout is what every reader of the six destinations assumes.
func TestTheStagedLayoutIsTheCandidatesOwn(t *testing.T) {
	staged := "/work/stage"
	for _, destination := range destinations() {
		source := stagedPath(staged, destination)
		if !strings.HasPrefix(source, staged+"/") {
			t.Fatalf("%s resolves outside the candidate: %s", destination, source)
		}
	}
	if stagedPath(staged, DockerfileRelative) != filepath.Join(staged, "Dockerfile") {
		t.Fatalf("the Dockerfile is not at the candidate's root")
	}
	if stagedPath(staged, DataRelative+"/"+string(closure.FilePin)) !=
		filepath.Join(staged, "gopls-closure", string(closure.FilePin)) {
		t.Fatalf("a closure file is not under the candidate's closure directory")
	}
}
