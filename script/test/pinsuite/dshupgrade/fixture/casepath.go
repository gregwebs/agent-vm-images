package fixture

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// casePath is a filesystem path a case owns: a name inside the case's root, verified in
// the case that is using it every time it is used.
//
// It holds a name, not an absolute string: every use resolves it again through the case
// root, refuses an escape or a link, and refuses the value in any case but the one doing
// the work.
//
// What that buys, now that this type is not in the rows' package: the binding cannot be
// undone by a literal -- there is no `casePath` a row can write, and the two fields below
// are not visible outside this package -- so a path a row uses was built by this package for
// that case. What it does not buy is confinement against a row that ignores the surface: a
// row is trusted Go and can compose an absolute string of its own with os.ReadFile. The
// package doc states that residue and why it is not a defect this type can close.
type casePath struct {
	// fixture is the case the path belongs to: the root is read from it at every use, so
	// a path carries no copy of the root that could disagree with the case.
	fixture *Case
	// relative is the name inside that case's root. text names it; it is never executed.
	relative string
}

// pathState is what the constructor promises about the target: a path the case has
// already written, or one the call creates, copies to or removes. That promise is the
// only reason a missing target is allowed, so a mistyped relative name reddens where it
// is named instead of failing later inside a child.
type pathState int

const (
	// mustExist is a path the case has already written.
	mustExist pathState = iota
	// beingCreated is a path the call itself creates, copies to or removes.
	beingCreated
)

// text names the path in a message: the case-relative name, because an absolute string
// taken from here would be one nobody verified.
func (p casePath) text() string { return p.relative }

// usable resolves the path for the case doing the work and reports a refusal in that
// operation's voice: op names what was being done, so the constructor's refusal and the
// write's refusal are different texts. A row about one of them cannot then pass on the
// other -- which is what happened while both said the same thing, and a guard that was
// bypassed left the suite green because a later operation repeated the expected sentence.
func (p casePath) usable(r reporter, active *Case, op string) (string, bool) {
	r.Helper()
	resolved, problem := p.resolve(active)
	if problem != "" {
		r.Fatalf("%s: %s", op, problem)
		return "", false
	}
	return resolved, true
}

// verify is the call's use of a path: the value a child receives, and whether it could be
// resolved. The bool is not decoration. A caller that kept the string alone would build its
// subject from "" when the value was refused -- and Lstat("") is ENOENT, which a proof reads
// as "nothing was written". A proof whose subject could not be verified must fail, not pass
// over a subject it never had.
func (p casePath) verify(r reporter, active *Case) (string, bool) {
	r.Helper()
	return p.usable(r, active, fmt.Sprintf("the call cannot use the case path %q", p.relative))
}

// resolve is verify's work as a value, so the negative table puts every case to the
// function the rows call rather than to a copy of its rule.
func (p casePath) resolve(active *Case) (string, string) {
	if p.fixture == nil || active == nil {
		return "", fmt.Sprintf("the case path %q carries no case: only a case can say what it owns", p.relative)
	}
	if p.fixture != active {
		return "", fmt.Sprintf("the case path %q belongs to the case %q and is used in the call of the case %q: a path is only usable where it was built",
			p.relative, p.fixture.root, active.root)
	}
	if problem := relativeNameProblem(p.relative); problem != "" {
		return "", fmt.Sprintf("the case path %q is not a case-relative name: %s", p.relative, problem)
	}
	root, problem := p.fixture.resolveRoot()
	if problem != "" {
		return "", problem
	}
	return contained(root, p.relative, "case path", "the case root")
}

// relativeNameProblem is the syntax half of the ownership rule, shared by case files and
// the fixture's records: a name is relative, carries no climbing component, and is not the
// empty string. A ".." component is refused by name, not by resolving it and looking at the
// result -- the sentence is "a case-relative name never climbs", and a name that climbs to
// somewhere inside the case is still a name the rule does not allow. (An earlier version
// resolved first and refused only an escape, which made the stated rule broader than the
// code; the row `inside-dotdot` is the one that caught it.)
func relativeNameProblem(relative string) string {
	if relative == "" {
		return "a name is named from its root, not left empty"
	}
	if filepath.IsAbs(relative) {
		return "a name is relative, not absolute"
	}
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		if component == ".." {
			return `it has a ".." component, and a name never climbs`
		}
	}
	return ""
}

// contained resolves a relative name inside base: no link at any component, and a resolved
// path that is still under base. noun and where name the namespace in the refusal, so a
// record path and a case path do not borrow each other's sentences.
func contained(base, relative, noun, where string) (string, string) {
	link, problem := linkIn(base, relative, noun)
	if problem != "" {
		return "", problem
	}
	if link != "" {
		return "", fmt.Sprintf("the %s %q has the link %s in it: a link can mean something else by the time it is used, so a probe path is a name the case created", noun, relative, link)
	}
	resolved, err := resolveChain(filepath.Join(base, relative))
	if err != nil {
		return "", fmt.Sprintf("the %s %q cannot be resolved: %v", noun, relative, err)
	}
	if !insideRoot(base, resolved) {
		return "", fmt.Sprintf("the %s %q resolves to %q, outside %s %q", noun, relative, resolved, where, base)
	}
	return resolved, ""
}

// linkIn is the first component of the path that is a link, walking from the root so the
// suite's own temporary directory's links are not mistakes. A name the call is about to
// create is not a link; a dangling one is, and Lstat is what tells them apart.
func linkIn(root, relative, noun string) (string, string) {
	current := root
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		if component == "" || component == "." {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		switch {
		case err == nil && info.Mode()&os.ModeSymlink != 0:
			return current, ""
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			// The rest of the name does not exist yet: this call creates it, and a name
			// that is not there is not a link. resolveChain refuses a link that is.
			return "", ""
		default:
			return "", fmt.Sprintf("cannot inspect the %s %q at %s: %v", noun, relative, current, err)
		}
	}
	return "", ""
}

// resolveChain resolves the part of a path that exists, links and all, and keeps the
// names that do not exist yet as plain components: a creating call names a file its
// directory does not hold yet. The path is clean before the call, so the remaining
// components cannot be "..".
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
		// EvalSymlinks reports absence for two different things: a name that is not there,
		// and a link whose target is not there. Lstat tells them apart, and the link is
		// refused rather than read as "not created yet" -- following it is how a write
		// lands outside the case.
		if info, lstatErr := os.Lstat(current); lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is a link whose target does not exist", current)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append([]string{filepath.Base(current)}, missing...)
		current = parent
	}
}

// resolveRoot is the case root with its links resolved and required to be a directory the
// suite itself created: it is what "inside the case" is measured against.
//
// It is resolved on every use and never cached, because a cache is a proof stored in a
// field. The suite-root requirement refuses the ordinary forged fixture; it does not make
// the suite root itself unforgeable inside this package, where the seam controls build a
// forged Case on purpose to prove the refusal (see the package doc's residue). One
// EvalSymlinks per use costs nothing beside the children it guards.
func (f *Case) resolveRoot() (string, string) {
	if f == nil {
		return "", "the case path carries no case: only a case can say what it owns"
	}
	resolved, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		return "", fmt.Sprintf("the case root %q must exist and resolve: %v", f.root, err)
	}
	if !insideRoot(suite.root, resolved) {
		return "", fmt.Sprintf("the case root %q is not under the suite root %q: a case owns only what the suite created", resolved, suite.root)
	}
	return resolved, ""
}

// resolvedRoot is resolveRoot against a reporter.
func (f *Case) resolvedRoot(r reporter) string {
	r.Helper()
	root, problem := f.resolveRoot()
	if problem != "" {
		r.Fatalf("%s", problem)
		return ""
	}
	return root
}

// absenceProblem is "" when the path does not exist, and the reason it cannot be read as
// absent otherwise. Only ENOENT is absence: a permission or I/O error read as "gone" would
// make a proof of "nothing was written" believe itself.
func absenceProblem(path string) string {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Sprintf("%s exists", path)
	case errors.Is(err, fs.ErrNotExist):
		return ""
	default:
		return fmt.Sprintf("cannot tell whether %s is absent: %v", path, err)
	}
}

// insideRoot reports whether a resolved absolute path is the root or below it.
func insideRoot(root, path string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

// ownRoot is the case root itself, as the directory a call runs in. It is built as the
// name "." rather than through own, because the root is what own measures against; every
// use verifies it, so the literal carries no authority.
func (f *Case) ownRoot(r reporter) casePath {
	r.Helper()
	return casePath{fixture: f, relative: "."}
}

// own resolves one case-relative name and returns it as a casePath. Construction verifies
// the same way every use does, and mustExist additionally requires the case to have
// written it.
func (f *Case) own(r reporter, relative string, state pathState) casePath {
	r.Helper()
	path := casePath{fixture: f, relative: relative}
	resolved, ok := path.usable(r, f, fmt.Sprintf("the case will not construct the path %q", relative))
	if !ok {
		return casePath{}
	}
	if state == mustExist {
		_, err := os.Lstat(resolved)
		switch {
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			r.Fatalf("the case path %q does not exist (%s), and this call does not create it", relative, resolved)
		default:
			r.Fatalf("cannot inspect the case path %q: %v", relative, err)
		}
	}
	return path
}

// tokenPath is where a row's word becomes the string a child receives: `{case}` in an argv
// word, an environment value or a working directory stands for the case's own root, and the
// name after it is resolved by the same rule every case file is (it is the one place a row
// names a place without holding one). A word without the token is passed through untouched,
// which is what keeps a row's deliberate literal -- an unreviewed `--pnpm`, an absolute path
// the product must refuse -- expressible.
func (f *Case) tokenPath(r reporter, token, operation string) string {
	r.Helper()
	switch {
	case strings.HasPrefix(token, CaseToken):
		relative := strings.TrimPrefix(token, CaseToken)
		relative = strings.TrimPrefix(relative, string(filepath.Separator))
		if relative == "" {
			relative = "."
		}
		path := casePath{fixture: f, relative: relative}
		resolved, ok := path.usable(r, f, operation)
		if !ok {
			return ""
		}
		return resolved
	case strings.HasPrefix(token, RecordToken):
		relative := strings.TrimPrefix(token, RecordToken)
		relative = strings.TrimPrefix(relative, string(filepath.Separator))
		resolved, problem := f.resolveRecord(relative)
		if problem != "" {
			r.Fatalf("%s: %s", operation, problem)
			return ""
		}
		return resolved
	}
	return token
}

// resolveRecord is the records' half of the same rule: a record name may not be empty,
// absolute, climbing or reach a link, and it resolves inside the case's record directory.
// The record directory is not a place a case-relative name reaches, so this is the only
// namespace a marker is read and written through.
func (f *Case) resolveRecord(relative string) (string, string) {
	if problem := relativeNameProblem(relative); problem != "" {
		return "", fmt.Sprintf("the record name %q is not a record-relative name: %s", relative, problem)
	}
	base, err := filepath.EvalSymlinks(f.records)
	if err != nil {
		return "", fmt.Sprintf("the case's record directory %q must exist and resolve: %v", f.records, err)
	}
	if !insideRoot(suite.root, base) {
		return "", fmt.Sprintf("the case's record directory %q is not under the suite root", base)
	}
	return contained(base, relative, "record path", "the case's record directory")
}

// The filesystem operations are methods on the case, not on the path: the receiver is
// the case doing the work, so the active case is never taken from the value being operated
// on. A path built for one case cannot be written, read or inspected while handling
// another -- the binding is the method's receiver, not a comparison the caller could skip.
//
// Every method that takes a casePath is a place where that binding can be undone, so each
// one needs its own row in PathRefusalsControl AND its own recorded mutation. There are
// four -- write, read, mkdir, present -- and each has both (the mutation takes the active
// case from the path instead of the receiver, and only that method's row reddens). A fifth
// method has to arrive with a fifth row: the rule is the rows, not this sentence. Since the
// split the rows cannot express the mutation at all from their package: the receiver is the
// only case a row can hand one of these methods.
//
// write stages bytes at the path, creating its directory. It resolves again, and creates
// the file with O_NOFOLLOW, so a link at the final component is refused rather than
// followed even if one appears between the check and this call.
//
// The limit, stated where `write` is read: O_NOFOLLOW is a property of the final component,
// not of the whole operation. An intermediate directory replaced by a link between the
// check and the MkdirAll/open would be followed, and read and mkdir inherit that limit.
// Confining a hostile concurrent writer needs descriptor-relative traversal (openat with
// O_BENEATH, or a handle per component), which this suite does not do and does not need:
// the claim here is about the calls the fixture makes in one case under the suite's own
// temporary root, not confinement against a process racing the suite inside it.
func (f *Case) write(r reporter, p casePath, body []byte) {
	r.Helper()
	path, ok := p.usable(r, f, fmt.Sprintf("the write to the case path %q was refused", p.relative))
	if !ok {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.Fatalf("cannot create the directory of %s: %v", path, err)
		return
	}
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		r.Fatalf("cannot write %s: %v", path, err)
		return
	}
	defer func() { _ = handle.Close() }()
	if _, err := handle.Write(body); err != nil {
		r.Fatalf("cannot write %s: %v", path, err)
	}
}

// read is the bytes at the path.
func (f *Case) read(r reporter, p casePath) []byte {
	r.Helper()
	path, ok := p.usable(r, f, fmt.Sprintf("the read of the case path %q was refused", p.relative))
	if !ok {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("cannot read %s: %v", path, err)
		return nil
	}
	return body
}

// present reports whether the path exists, refusing every error but absence: an
// unreadable directory reported as "gone" would make a precondition believe it.
func (f *Case) present(r reporter, p casePath) bool {
	r.Helper()
	path, ok := p.usable(r, f, fmt.Sprintf("the case will not inspect the path %q", p.relative))
	if !ok {
		return false
	}
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true
	case errors.Is(err, fs.ErrNotExist):
		return false
	default:
		r.Fatalf("cannot inspect the case path %s: %v", path, err)
		return false
	}
}

// mkdir creates the path as a directory, so a call can run in it.
func (f *Case) mkdir(r reporter, p casePath) {
	r.Helper()
	path, ok := p.usable(r, f, fmt.Sprintf("the case will not make the directory %q", p.relative))
	if !ok {
		return
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		r.Fatalf("cannot create the case directory %s: %v", path, err)
	}
}
