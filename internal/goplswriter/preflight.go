package goplswriter

// The fixed destination list, the preflight and the preimage snapshot (#253, plan §2
// rows "fixed six destinations", "ancestors", "partial pinned state", "preimage
// snapshot"). The shell writer walked the ancestors with `[ -L ]`/`[ -d ]` and recorded a
// `sha256sum` file it compared with `cmp`; both are one pass over the same list here, and
// the snapshot is in memory so it never becomes a file the run has to clean up.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
)

const (
	// Example is the go-dev layer, and DataRelative the committed closure inside it.
	Example            = "examples/layers/go-dev"
	DataRelative       = Example + "/data/gopls-closure"
	DockerfileRelative = Example + "/Dockerfile"
)

// destinations is the one fixed destination list, in the order the shell writer
// published it.
func destinations() []string {
	return []string{
		DataRelative + "/" + string(closure.FileGoMod),
		DataRelative + "/" + string(closure.FileGoSum),
		DataRelative + "/" + string(closure.FilePin),
		DataRelative + "/" + string(closure.FileRootGoMod),
		DataRelative + "/" + string(closure.FileLicenses),
		DockerfileRelative,
	}
}

// ownedDirectories are the only ancestors this writer may create, and therefore the only
// ones a preflight lets be missing.
func ownedDirectories() []string { return []string{Example + "/data", DataRelative} }

func ownedDirectory(relative string) bool {
	for _, owned := range ownedDirectories() {
		if owned == relative {
			return true
		}
	}
	return false
}

// preflight is the shell writer's ancestor walk and its partial-state refusal: every destination
// ancestor is a real directory inside the checkout, only an owned directory may be missing,
// and committed data that exists must load. A partial pinned state is recovered by a human,
// never overwritten.
//
// The closure directory has no non-directory refusal of its own: it is an ancestor of every
// closure file, one component up from each of them, so the walk refuses a file there with
// the ancestor line before this function reaches it. The branch that would have tested it
// here could not run and was deleted (#347), rather than kept as defence in depth that no
// mutation can redden.
func preflight(root string, load loadDirectory) error {
	for _, destination := range destinations() {
		if err := checkAncestors(root, destination); err != nil {
			return err
		}
	}
	data := filepath.Join(root, DataRelative)
	_, err := os.Lstat(data)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return refusal("cannot inspect %s: %v", DataRelative, err)
	}
	if _, err := load(data); err != nil {
		return refusal("partial or unrecognized gopls closure data; recover or restore it " +
			"before publishing")
	}
	return nil
}

// checkAncestors walks the directory components of one destination. A symlinked
// component would silently redirect publication outside the checkout, so it is refused
// before the directory test, and the destination itself may not be a symlink either.
func checkAncestors(root, destination string) error {
	components := strings.Split(destination, "/")
	prefix := ""
	for _, component := range components[:len(components)-1] {
		if prefix == "" {
			prefix = component
		} else {
			prefix = prefix + "/" + component
		}
		info, err := os.Lstat(filepath.Join(root, prefix))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if !ownedDirectory(prefix) {
				return refusal("missing destination ancestor: %s", prefix)
			}
		case err != nil:
			return refusal("cannot inspect %s: %v", prefix, err)
		case info.Mode()&fs.ModeSymlink != 0:
			return refusal("symlinked destination ancestor: %s", prefix)
		case info.IsDir():
		default:
			return refusal("non-directory destination ancestor: %s", prefix)
		}
	}
	info, err := os.Lstat(filepath.Join(root, destination))
	switch {
	case err == nil && info.Mode()&fs.ModeSymlink != 0:
		return refusal("symlinked destination: %s", destination)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return refusal("cannot inspect %s: %v", destination, err)
	}
	return nil
}

// record is one destination's preimage: whether it was there, whether it was a regular
// file, and the bytes' digest.
type record struct {
	Present bool
	Regular bool
	Digest  [sha256.Size]byte
}

// snapshot is the preimage of the six destinations.
type snapshot map[string]record

// takeSnapshot reads the six destinations once, before staging.
func takeSnapshot(root string) (snapshot, error) {
	taken := snapshot{}
	for _, destination := range destinations() {
		absolute := filepath.Join(root, destination)
		info, err := os.Lstat(absolute)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			taken[destination] = record{}
			continue
		case err != nil:
			return nil, fmt.Errorf("cannot inspect %s: %v", destination, err)
		case !info.Mode().IsRegular():
			taken[destination] = record{Present: true}
			continue
		}
		raw, err := os.ReadFile(absolute)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %v", destination, err)
		}
		taken[destination] = record{Present: true, Regular: true, Digest: sha256.Sum256(raw)}
	}
	return taken, nil
}

// Equal reports that nothing the snapshot records changed: presence, kind and bytes.
func (taken snapshot) Equal(other snapshot) bool {
	for _, destination := range destinations() {
		if taken[destination] != other[destination] {
			return false
		}
	}
	return true
}

// loadDirectory is the one reader of a directory's committed closure bytes. It is a
// parameter so a witness can drive the rules around a load without fabricating a valid
// five-file closure; a run uses closure.Load.
type loadDirectory func(directory string) (*closure.Data, error)

// loadCommitted is a run's reader: the layer's own loader over the committed bytes.
func loadCommitted(directory string) (*closure.Data, error) {
	source, err := closure.DirSource(directory)
	if err != nil {
		return nil, err
	}
	return closure.Load(context.Background(), closure.Request{}, source)
}

// scratchBase is the scratch root the guard creates the owner under. It must be absolute,
// a directory, and resolve outside the checkout: a retained proposal inside the tree would
// be untracked repository state no publication owns.
func scratchBase(root string) (string, error) {
	base := os.Getenv("TMPDIR")
	if base == "" {
		base = "/tmp"
	}
	base = strings.TrimSuffix(base, "/")
	if !filepath.IsAbs(base) {
		return "", refusal("TMPDIR must be an absolute path: %s", base)
	}
	info, err := os.Stat(base)
	if err != nil || !info.IsDir() {
		return "", refusal("TMPDIR is not a directory: %s", base)
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", refusal("cannot resolve TMPDIR: %s", base)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", refusal("cannot resolve the repository root")
	}
	if realBase == realRoot || strings.HasPrefix(realBase, realRoot+string(filepath.Separator)) {
		return "", refusal("to work inside the repository: TMPDIR is %s", realBase)
	}
	return realBase, nil
}

// stagedPath is where the stager's candidate holds one destination. The stager writes the
// closure directory and the Dockerfile beside it, not at the destination's own path.
func stagedPath(staged, destination string) string {
	if destination == DockerfileRelative {
		return filepath.Join(staged, "Dockerfile")
	}
	return filepath.Join(staged, "gopls-closure",
		strings.TrimPrefix(destination, DataRelative+"/"))
}
