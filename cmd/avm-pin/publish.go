package main

// `avm-pin publish`: the argv adapter the five tool-layer upgrades end in (#262).
//
// It reads one SRC file per DEST, builds a publication.Request and hands it to
// internal/publication. Nothing about the transaction — its phases, its backups, its
// signal windows or its statuses — is decided here; this verb only refuses an argv the
// owner could not have meant. That is why the callers `exec` it rather than call it as
// a child: with the shell process replaced, no trap survives and the Go process owns
// every window from the first backup to the exit.
//
// Every path is absolute. A relative SRC would name a different file than the caller
// read (the transaction writes from its own work directory), and a relative DEST would
// be joined to a root the caller did not name. A DEST that is not inside --root after
// EvalSymlinks is refused as a usage error rather than published, because the owner's
// own containment rule would otherwise report it after it had already staged.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// publishPrefix is this verb's own diagnostic prefix, for the argv it refuses. The
// publication's own lines carry the caller's --prefix instead: those are the caller's
// contract with a maintainer, and the suites read them.
const publishPrefix = "avm-pin publish: "

// publishSeamList is what a fixture build prints for --fixture-seams. It is defined in
// every build so the shipped one can answer "no seam" without naming one.
type publishSeamList struct {
	Requested bool
	Names     []string
}

type publishCommand struct {
	Root   string   `arg:"--root" placeholder:"DIR" help:"the repository every destination is inside"`
	Owner  string   `arg:"--owner" placeholder:"DIR" help:"this invocation's own scratch directory, which the publication removes or retains"`
	Prefix string   `arg:"--prefix" placeholder:"TEXT" help:"the prefix on every publication line and report line"`
	Report string   `arg:"--report" placeholder:"FILE" help:"lines printed only after a publication that decided 0"`
	Files  []string `arg:"positional" placeholder:"SRC DEST"`
	// The fixture grammar is embedded: in the shipped build the type is empty, so the
	// parser has no fixture flag to accept or to refuse (see publish_shipped.go).
	publishFixtureArguments
}

func (publishCommand) Description() string {
	return "Publish staged files through the shared publication transaction."
}

func runPublish(command *publishCommand) int {
	if list := command.seamList(); list.Requested {
		_, _ = os.Stdout.WriteString(strings.Join(list.Names, "\n") + "\n")
		return 0
	}
	if len(command.Files) < 2 || len(command.Files)%2 != 0 {
		return refuse(publishPrefix, 2, "usage: publish --root DIR [--owner DIR] [--prefix TEXT] "+
			"[--report FILE] SRC DEST [SRC DEST ...]")
	}
	if command.Root == "" {
		return refuse(publishPrefix, 2, "--root is required")
	}
	request, status := publishRequest(command)
	if status >= 0 {
		return status
	}
	return command.publish(request)
}

// publishRequest is the whole argv-to-Request mapping, or the status that refuses the
// argv. A negative status means the request was built.
func publishRequest(command *publishCommand) (publication.Request, int) {
	named := append([]string{command.Root}, command.Files...)
	for _, path := range []string{command.Owner, command.Report} {
		if path != "" {
			named = append(named, path)
		}
	}
	for _, path := range named {
		if !filepath.IsAbs(path) {
			return publication.Request{}, refuse(publishPrefix, 2, "every path must be absolute: "+path)
		}
	}
	root, err := filepath.EvalSymlinks(command.Root)
	if err != nil {
		return publication.Request{}, refuse(publishPrefix, 1, "cannot resolve --root ("+err.Error()+")")
	}
	files, status := stagedFiles(root, command.Root, command.Files)
	if status >= 0 {
		return publication.Request{}, status
	}
	lines, err := reportLines(command.Report)
	if err != nil {
		return publication.Request{}, refuse(publishPrefix, 1, err.Error())
	}
	return publication.Request{
		Prefix:     command.Prefix,
		Root:       command.Root,
		TempRoot:   os.Getenv("TMPDIR"),
		TempPrefix: "pin-publish.",
		Stderr:     os.Stderr,
		Report:     publication.Report{To: os.Stdout, Lines: lines},
		Owner:      command.Owner,
		Files:      files,
	}, -1
}

// stagedFiles reads one SRC per DEST, in publication order, refusing a duplicate
// destination and a destination outside the root.
func stagedFiles(root, named string, pairs []string) ([]publication.Staged, int) {
	files := make([]publication.Staged, 0, len(pairs)/2)
	seen := map[string]bool{}
	for index := 0; index < len(pairs); index += 2 {
		source, destination := pairs[index], pairs[index+1]
		if _, inside := insideRoot(root, destination); !inside {
			return nil, refuse(publishPrefix, 2, "destination is outside --root: "+destination)
		}
		cleaned := filepath.Clean(destination)
		if seen[cleaned] {
			return nil, refuse(publishPrefix, 2, "duplicate destination: "+destination)
		}
		seen[cleaned] = true
		// The destination keeps the caller's spelling: resolving an ancestor for the
		// request would publish to the link's target instead of refusing the
		// redirection, which is the owner's decision and not this adapter's.
		relative, ok := localSpec(named, root, destination)
		if !ok {
			return nil, refuse(publishPrefix, 2, "destination is outside --root: "+destination)
		}
		raw, err := os.ReadFile(source)
		if err != nil {
			return nil, refuse(publishPrefix, 1, fmt.Sprintf("cannot read %s (%s); sources unchanged",
				source, err))
		}
		files = append(files, publication.Staged{Path: relative, Raw: raw})
	}
	return files, -1
}

// insideRoot reports the destination's path with every symlinked ancestor resolved,
// and whether that path is local to root. The leaf keeps its own name: a symlinked
// leaf is a redirection the owner refuses itself (and reports after staging), while an
// ancestor that resolves outside the root is an argv mistake this verb can refuse
// before anything is written.
func insideRoot(root, destination string) (string, bool) {
	resolved, err := resolveAncestors(filepath.Dir(destination))
	if err != nil {
		return "", false
	}
	candidate := filepath.Join(resolved, filepath.Base(destination))
	relative, err := filepath.Rel(root, candidate)
	if err != nil || !filepath.IsLocal(relative) {
		return "", false
	}
	return candidate, true
}

// localSpec is destination relative to the root, against either spelling of the root:
// a checkout reached through a symlink (TMPDIR on macOS is the ordinary case) names the
// same repository as its resolved form, and the owner resolves it once more anyway.
func localSpec(named, root, destination string) (string, bool) {
	for _, candidate := range []string{named, root} {
		relative, err := filepath.Rel(candidate, destination)
		// "." is the root itself, which is a directory and not a destination: IsLocal
		// accepts it, and staging would then write over its own scratch.
		if err == nil && relative != "." && filepath.IsLocal(relative) {
			return relative, true
		}
	}
	return "", false
}

// resolveAncestors resolves the longest existing prefix of path, then appends the
// names that do not exist yet. EvalSymlinks alone would refuse a destination whose
// directory the publication is about to create.
func resolveAncestors(path string) (string, error) {
	missing := []string{}
	current := path
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for index := len(missing) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, missing[index])
			}
			return resolved, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

// reportLines is the caller's post-publication output. It travels in the request so
// the transaction prints it after a decided 0 and never after anything else: a caller
// that printed its own "pinned" line would say it after a signal had already decided
// otherwise.
func reportLines(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read --report (%s); sources unchanged", err)
	}
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}
