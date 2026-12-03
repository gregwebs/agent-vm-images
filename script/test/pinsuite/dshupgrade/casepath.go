package dshupgrade

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// casePath is a filesystem path proved to be inside one case's root.
//
// It exists because a lexical scan of a probe's argv is a second reading of path
// syntax, not a proof of ownership: it cannot see a path in an environment value,
// through a symlinked directory, in a bare `..`, or after the `=` of a flag. A
// casePath has no constructor but the case's own `own`, which resolves the root,
// resolves the target's parent chain with EvalSymlinks and refuses anything that lands
// outside -- so a path that escapes cannot be constructed, and a table cannot hold one.
type casePath struct {
	path string
}

// pathState is what the constructor promises about the target: a path the case has
// already written, or one the call creates, copies to or removes. That promise is the
// only reason a missing target is allowed, so a mistyped relative name reddens where
// it is named instead of failing later inside a child.
type pathState int

const (
	// mustExist is a path the case has already written.
	mustExist pathState = iota
	// beingCreated is a path the call itself creates, copies to or removes.
	beingCreated
)

// own resolves one case-relative name to a path inside this case's root. The name is
// relative on purpose: an absolute one would be joined into the root and check
// nothing, so it is refused as the mistake it is.
func (f *caseFixture) own(t *testing.T, relative string, state pathState) casePath {
	t.Helper()
	if relative == "" || filepath.IsAbs(relative) {
		t.Fatalf("%q is not a case-relative name: a probe path is named from the case root, not from the host", relative)
	}
	root := f.resolvedRoot(t)
	resolved, err := resolveChain(filepath.Join(root, relative))
	if err != nil {
		t.Fatalf("the case path %q cannot be resolved: %v", relative, err)
	}
	if !insideRoot(root, resolved) {
		t.Fatalf("the case path %q resolves to %q, outside the case root %q", relative, resolved, root)
	}
	if state == mustExist {
		_, err := os.Lstat(resolved)
		switch {
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			t.Fatalf("the case path %q does not exist (%s), and this call does not create it", relative, resolved)
		default:
			t.Fatalf("cannot inspect the case path %q: %v", relative, err)
		}
	}
	return casePath{path: resolved}
}

// resolveChain resolves the part of a path that exists, links and all, and keeps the
// leading names that do not exist yet as plain components: a call that creates a file
// names one its directory does not hold yet, so the chain has to be resolved as far as
// it goes. The path is cleaned before the call, so the remaining components cannot be
// ".." -- they are names this call is about to create.
func resolveChain(path string) (string, error) {
	missing := []string{}
	for current := path; ; {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append([]string{filepath.Base(current)}, missing...)
		current = parent
	}
}

// resolvedRoot is the case root with its links resolved, computed once: it is what
// "inside the case" is measured against.
func (f *caseFixture) resolvedRoot(t *testing.T) string {
	t.Helper()
	if f.realRoot == "" {
		resolved, err := filepath.EvalSymlinks(f.root)
		if err != nil {
			t.Fatalf("cannot resolve the case root %s: %v", f.root, err)
		}
		f.realRoot = resolved
	}
	return f.realRoot
}

// insideRoot reports whether a resolved absolute path is the root or below it.
func insideRoot(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

// ownRoot is the case root itself, as the directory a call runs in.
func (f *caseFixture) ownRoot(t *testing.T) casePath {
	t.Helper()
	return casePath{path: f.resolvedRoot(t)}
}

// statePath is the fake docker client's state file as a case path: the client refuses
// to start without it, so a probe that needs the client must be able to name it.
func (f *caseFixture) statePath(t *testing.T) casePath {
	t.Helper()
	return f.own(t, dockerStateFile, beingCreated)
}

// text is the path as a child receives it.
func (p casePath) text() string { return p.path }

// write stages bytes at the path, creating its directory. It is the only way a probe
// writes, so a write cannot name a path no constructor validated.
func (p casePath) write(t *testing.T, body []byte) {
	t.Helper()
	harness.WriteFile(t, p.path, body)
}

// read is the bytes at the path.
func (p casePath) read(t *testing.T) []byte {
	t.Helper()
	return harness.ReadFile(t, p.path)
}

// present reports whether the path exists, refusing every error but absence: an
// unreadable directory reported as "gone" would make a precondition believe it.
func (p casePath) present(t *testing.T) bool {
	t.Helper()
	_, err := os.Lstat(p.path)
	switch {
	case err == nil:
		return true
	case errors.Is(err, fs.ErrNotExist):
		return false
	default:
		t.Fatalf("cannot inspect the case path %s: %v", p.path, err)
		return false
	}
}

// mkdir creates the path as a directory, so a call can run in it.
func (p casePath) mkdir(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(p.path, 0o755); err != nil {
		t.Fatalf("cannot create the case directory %s: %v", p.path, err)
	}
}
