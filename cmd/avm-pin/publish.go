package main

// `avm-pin publish`: the argv adapter the five tool-layer upgrades end in (#262).
//
// It reads one SRC file per DEST, builds a publication.Request and hands it to
// internal/publication. Nothing about the transaction — its phases, its backups, its
// signal windows or its statuses — is decided here; this verb only refuses an argv the
// owner could not have meant, and decides whether `--owner` is a directory this
// invocation may delete.
//
// Every path is absolute. A relative SRC would name a different file than the caller
// read (the transaction writes from its own work directory), and a relative DEST would
// be joined to a root the caller did not name.
//
// # `--owner` is a handed-over scratch, not a capability
//
// After `exec` the caller's shell is gone and its EXIT trap with it, so the scratch it
// made must be disposed of by this process. That makes `--owner` a recursive delete
// driven by an argument, so a mistyped path must be told apart from a handover:
// `script/build/publication-handover.sh` writes a fresh random token into the scratch
// immediately before the `exec` and passes the same token as `--owner-token`, and this
// verb removes the directory only when the marker proves the handover.
//
// The threat model is the typo, not a capability boundary. The marker is a bearer value
// and the caller runs the process, so a caller who writes the marker itself is asking for
// the deletion; what the marker buys is that `--owner /somewhere/else` with no marker
// leaves that directory and its contents alone and is reported. For that reason the proof
// is content and never the shape of the path (no TMPDIR prefix, no `mktemp` spelling).
//
// The removal is then verified rather than believed: the owner is resolved once, the
// resolved directory is what is removed, and a directory that still exists afterwards is
// reported. A removal nobody checks is a removal nobody performed — a symlinked spelling
// used to unlink the link and leave the scratch behind while reporting success.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// publishPrefix is this verb's own diagnostic prefix, for the argv it refuses and for a
// scratch it will not delete. The publication's own lines carry the caller's --prefix
// instead: those are the caller's contract with a maintainer, and the suites read them.
const publishPrefix = "avm-pin publish: "

// handoverMarker is the file a caller writes into the scratch it created immediately
// before exec'ing this program, holding the token it also passes as --owner-token. Its
// name, mode and grammar are the mirror of script/build/publication-handover.sh; the shell
// suites prove the two agree, because a drift stops the scratch being removed.
const handoverMarker = ".avm-pin-owner"

// handoverMarkerMode is the only mode a marker may have: a token readable by another user
// is a token another user can present.
const handoverMarkerMode os.FileMode = 0o600

// publishSeamList is what a fixture build prints for --fixture-seams. It is defined in
// every build so the shipped one can answer "no seam" without naming one.
type publishSeamList struct {
	Requested bool
	Names     []string
}

type publishCommand struct {
	Root       string   `arg:"--root" placeholder:"DIR" help:"the repository every destination is inside"`
	Owner      string   `arg:"--owner" placeholder:"DIR" help:"this invocation's scratch directory, removed only when --owner-token proves the handover"`
	OwnerToken string   `arg:"--owner-token" placeholder:"TOKEN" help:"the value this invocation wrote into --owner's handover marker"`
	Prefix     string   `arg:"--prefix" placeholder:"TEXT" help:"the prefix on every publication line and report line"`
	Report     string   `arg:"--report" placeholder:"FILE" help:"lines printed only after a publication that decided 0"`
	Files      []string `arg:"positional" placeholder:"SRC DEST"`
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
	owner, status := handover(command)
	if status >= 0 {
		return status
	}
	// A refusal returns here; the publication itself ends the process on every decided
	// outcome. Both arms dispose of a proved scratch, because the shell that made it is
	// gone: a silent leak would leave a maintainer with a directory nothing names.
	status = publish(command, owner)
	if status >= 0 {
		discardScratch(owner)
	}
	return status
}

// handover decides which directory, if any, this invocation may delete and reports one
// whose handover it cannot prove. A negative status means "carry on".
func handover(command *publishCommand) (string, int) {
	if command.Owner == "" {
		if command.OwnerToken != "" {
			return "", refuse(publishPrefix, 2, "--owner-token needs --owner")
		}
		return "", -1
	}
	scratch, reason := provedOwner(command.Owner, command.OwnerToken)
	if reason != "" {
		reportUnproved(command.Owner, reason)
		return "", -1
	}
	return scratch, -1
}

// disposeHandover disposes of a scratch the raw argv handed over, for a refusal that
// happens before the parser accepted the flags: the caller exec'd, so its EXIT trap is
// gone even when the answer is "usage" or "help". The argv is scanned rather than parsed
// because the parser refused it.
func disposeHandover(args []string) {
	owner, token := ownerFromArgv(args)
	if owner == "" {
		return
	}
	scratch, reason := provedOwner(owner, token)
	if reason != "" {
		reportUnproved(owner, reason+" while the argv was refused")
		return
	}
	discardScratch(scratch)
}

// ownerFromArgv reads --owner and --owner-token out of an argv that may not parse.
func ownerFromArgv(args []string) (string, string) {
	var owner, token string
	for index := 0; index < len(args); index++ {
		name, value, inline := strings.Cut(args[index], "=")
		if name != "--owner" && name != "--owner-token" {
			continue
		}
		if !inline {
			if index+1 >= len(args) {
				continue
			}
			index++
			value = args[index]
		}
		if name == "--owner" {
			owner = value
		} else {
			token = value
		}
	}
	return owner, token
}

// reportUnproved names a directory this invocation will not remove, once, with the reason.
func reportUnproved(owner, reason string) {
	_, _ = fmt.Fprintf(os.Stderr, "%s--owner %s carries no handover marker from this "+
		"invocation (%s); leaving it in place\n", publishPrefix, owner, reason)
}

// provedOwner returns the resolved scratch whose handover the marker proves, or the reason
// it is not one.
//
// The resolved path is what the caller gets back and what is removed: a spelling that is a
// symlink, or that carries a trailing separator, used to unlink the link and leave the
// directory it named — a success nobody could see was a no-op. The marker itself must be a
// regular single-link file of this invocation's uid with mode 0600: a hard link to
// somebody else's token, or a token another user can read, is not this invocation's proof.
func provedOwner(owner, token string) (string, string) {
	if token == "" {
		return "", "no --owner-token was given"
	}
	if filepath.Clean(owner) != owner {
		return "", "the spelling is not canonical"
	}
	info, err := os.Lstat(owner)
	if err != nil {
		return "", "the directory does not exist"
	}
	if !info.IsDir() {
		return "", "it is not a directory, or it is reached through a symlink"
	}
	marker := filepath.Join(owner, handoverMarker)
	markerInfo, err := os.Lstat(marker)
	if err != nil || !markerInfo.Mode().IsRegular() {
		return "", "the marker is missing or is not a regular file"
	}
	if markerInfo.Mode().Perm() != handoverMarkerMode {
		return "", fmt.Sprintf("the marker's mode is %04o, not %04o", markerInfo.Mode().Perm(),
			handoverMarkerMode)
	}
	if stat, ok := markerInfo.Sys().(*syscall.Stat_t); ok {
		if uint64(stat.Nlink) != 1 {
			return "", "the marker has more than one link"
		}
		if int(stat.Uid) != os.Getuid() {
			return "", "the marker is owned by another user"
		}
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		return "", "the marker cannot be read"
	}
	if strings.TrimSpace(string(raw)) != token {
		return "", "the marker holds another token"
	}
	resolved, err := filepath.EvalSymlinks(owner)
	if err != nil {
		return "", "the directory cannot be resolved"
	}
	return resolved, ""
}

// discardScratch removes a resolved scratch and checks that it is gone: a failure is
// named, and so is a removal that reported success while the directory survived.
func discardScratch(scratch string) {
	if scratch == "" {
		return
	}
	if err := os.RemoveAll(scratch); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s--owner cleanup failed (%s); %s left behind\n",
			publishPrefix, err, scratch)
		return
	}
	if _, err := os.Lstat(scratch); err == nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s--owner cleanup reported success, but %s still "+
			"exists\n", publishPrefix, scratch)
	}
}

// publish is the argv-to-Request mapping and the handover to the owner.
func publish(command *publishCommand, owner string) int {
	if len(command.Files) < 2 || len(command.Files)%2 != 0 {
		return refuse(publishPrefix, 2, "usage: publish --root DIR [--owner DIR] "+
			"[--owner-token TOKEN] [--prefix TEXT] [--report FILE] SRC DEST [SRC DEST ...]")
	}
	if command.Root == "" {
		return refuse(publishPrefix, 2, "--root is required")
	}
	request, status := publishRequest(command, owner)
	if status >= 0 {
		return status
	}
	return command.publish(request)
}

// publishRequest is the whole argv-to-Request mapping, or the status that refuses the
// argv. A negative status means the request was built.
func publishRequest(command *publishCommand, owner string) (publication.Request, int) {
	named := append([]string{command.Root}, command.Files...)
	for _, path := range []string{owner, command.Report} {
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
		Owner:      owner,
		Files:      files,
	}, -1
}

// stagedFiles reads one SRC per DEST, in publication order, refusing a duplicate
// destination and a destination outside the root.
//
// Two rules, each with its own subject:
//   - containment and duplicate identity are canonical: the destination's ancestors are
//     resolved, so `--root` given through a symlink and a destination spelled through the
//     same alias are one path, and two spellings of one file are one destination;
//   - the destination publication is given keeps the caller's spelling, so an ancestor
//     that is a symlink reaches the owner, which refuses the redirection instead of the
//     adapter silently publishing to the link's target.
func stagedFiles(root, named string, pairs []string) ([]publication.Staged, int) {
	files := make([]publication.Staged, 0, len(pairs)/2)
	seen := map[string]bool{}
	for index := 0; index < len(pairs); index += 2 {
		source, destination := pairs[index], pairs[index+1]
		canonical, inside := insideRoot(root, destination)
		if !inside {
			return nil, refuse(publishPrefix, 2, "destination is outside --root: "+destination)
		}
		if seen[canonical] {
			return nil, refuse(publishPrefix, 2, "duplicate destination: "+destination)
		}
		seen[canonical] = true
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

// insideRoot reports the destination's canonical path — every symlinked ancestor
// resolved, the leaf keeping its own name — and whether that path is local to the
// resolved root. The leaf's own symlink is not followed: that is a redirection the owner
// refuses itself, with the diagnostic a maintainer needs.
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

// localSpec is the destination relative to the root, keeping the caller's spelling. Two
// root spellings are tried because a checkout reached through a symlink (TMPDIR on macOS
// is the ordinary case) names the same repository as its resolved form, and either one
// may be what the caller typed on the other side of the pair.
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
