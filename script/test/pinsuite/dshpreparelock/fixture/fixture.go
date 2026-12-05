// Package fixture is the dsh preparation and install suite's fixture: the case's own scratch,
// the fake manager, the record parser and the validation of every manager call.
//
// It is a package of its own because the two expressions #284 reproduced -- reading the fake
// manager's record off a fixture field, and waiting on the entry point's process beside the check --
// must not compile in a row, and because no value this package returns is the record, a record path
// or a process: the four record destinations are baked into the fake manager when this package
// writes it, and evidence is read through accessors that validate first. `testdata/bypasses` holds
// those two expressions and this package's own test requires the build to fail naming them, with
// `testdata/rows` as the correct row the same machinery must build, so the rule cannot lapse into a
// comment.
//
// The residue, stated here because it is a property of the shape and not a defect to be found
// later: a row is trusted Go in the same process. It can compose an absolute path, enumerate a
// temporary tree, read a file with os.ReadFile, or find the entry point's pid, and the evidence the
// rows compare -- HOME, the working directory, the prefix a report prints -- is deliberately
// path-shaped, because every case is about where a manager wrote. The boundary makes the accident
// impossible: no field, no name the fixture chose and no environment variable a row sets can point
// the fixture at a record the validator has not read. A row that decides to go around that is a
// review finding, not a compile error. Slice 2 (`dshupgrade`'s fixture) is the same shape with the
// same residue.
//
// Two shipped entry points are driven and neither is imported:
// images/tools/dsh/prepare-lock.sh and images/tools/dsh/install-dsh.sh. Both resolve the
// composed helper through images/tools/dsh/project.py, so the real shared module runs the
// authorization, the four-input transaction and the publication, and the real composed helper
// runs the dsh policy and the staged resolution's validation. The only fake is the package
// manager, confined to the fixture root, which records its argv, its environment and its store
// and simulates `--version`, the lockfile-only resolution and the frozen install separately. A
// PATH `npm`/`pnpm`/`npx` sentinel fails any case whose code path looks a manager up by PATH or
// falls back to npm.
//
// Every path handed to a program is absolute and the fixture's own temporary root is
// symlink-resolved before anything is staged inside it, because the programs chdir and a program
// that prints a path it retained must print the string this package compares against. A row
// names a place through this package -- a case-relative name for Write, Read, Remove, Mkdir, or
// one of the tokens below for an environment value or an argv word -- so a row never holds a
// root, a record path or a process. The fake manager's records are written into a tree that
// neither namespace reaches, so the record is not merely undocumented: no name a row can say
// resolves to it.
package fixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// DSH and Pnpm are the selection and the base pin the committed tiny-dsh fixture carries.
// ForeignPnpm is a base manager this layer does not support, staged in its own fixture root
// because the pin belongs to the root, not to a case.
const (
	DSH         = "0.1.5-rc.2"
	Pnpm        = "11.11.0"
	ForeignPnpm = "12.9.1"
)

// The two places a row may name in an environment value or an argv word. The fixture resolves
// them when it builds the invocation, so a row says where a program must look without holding
// the path: CaseToken is the case's own scratch, OutsideToken is the suite's directory outside
// every fixture root. A name given to Write, Read, Remove, Mkdir, Mode, Chmod, Absent or
// RequireAbsent is resolved inside the case instead, with no token.
const (
	// CaseToken is this case's own scratch directory.
	CaseToken = "{case}"
	// OutsideToken is the suite's directory outside every fixture root.
	OutsideToken = "{outside}"
)

// The two tokens are resolved wherever a row names a place: in an argv word, in an environment
// value, and in the bytes Write and Append stage (so a staged script can name a place in this
// case). A name given to Write, Read, Remove, Mkdir, Mode, Chmod, Absent or RequireAbsent is
// resolved inside the case instead, and carries no token.

// prefixName is the name inside a case that holds its prefix, the one tree a case owns that is
// not under its own scratch: the prefix must live under the fixture root the invocation is
// authorized against.
const prefixName = "prefix"

// identityCall is the argv of the base-manager identity check: the policy flags are part
// of the check, not only of the resolution, so an ambient pnpmfile or registry cannot
// influence it.
const identityCall = "--version --pm-on-fail=error --config.update-notifier=false" +
	" --ignore-pnpmfile --registry=https://registry.npmjs.org/"

// resolutionFlags are the flags the lockfile-only resolution must carry. The scratch
// directory name is random, so the store is checked separately by RequireResolutionFlags.
var resolutionFlags = []string{
	"--lockfile-only", "--no-frozen-lockfile",
	"--config.minimum-release-age=1440", "--config.minimum-release-age-strict=true",
	"--config.minimum-release-age-ignore-missing-time=false",
	"--config.trust-policy=no-downgrade", "--ignore-scripts", "--ignore-pnpmfile",
	"--pm-on-fail=error", "--config.update-notifier=false",
	"--registry=https://registry.npmjs.org/", "--package-import-method=copy", "--reporter=ndjson",
}

// frozenInstallFlags are the flags the production install must carry.
var frozenInstallFlags = []string{
	"--ignore-scripts", "--ignore-pnpmfile", "--pm-on-fail=error",
	"--registry=https://registry.npmjs.org/", "--package-import-method=copy", "--reporter=ndjson",
}

// knobs are the per-invocation state the shell suite kept in globals: the fake manager's mode,
// the extra environment one row needs, which fixture root and contract directory the invocation
// is authorized against, and the slots the install hook is handed. They are set through the
// Case's methods; a row cannot reach the struct.
type knobs struct {
	env              map[string]string
	result           string
	layout           string
	failLock         bool
	failInstall      bool
	failVersion      bool
	managerVersion   string
	mutatePrefix     bool
	sleep            string
	sleepLock        string
	installedVersion string
	fixtureRoot      string
	contractDir      string
	hostCheckout     bool
	dshSlot          string
	pnpmSlot         string
	softFail         string
}

// Case is one case's own scratch: a prefix copied from the committed tiny-dsh fixture, a caller
// HOME carrying its own npm/pnpm configuration, and the fake manager's records.
//
// Every field is unexported and no method returns one: the record paths and the paths a stage
// wrote are the fixture's, and a row asks for evidence or asks for an operation.
type Case struct {
	repo       string
	dir        string
	home       string
	prefix     string
	result     string
	manager    string
	managerLog string
	envLog     string
	stageLog   string
	pidFile    string
	run        knobs
}

// caseNameProblem is the constructor's rule: a case is one directory named by a single
// component, so a name with a separator (which is also the only way to climb), an absolute
// name, an empty name and "." or ".." are refused before the name is joined to anything.
func caseNameProblem(name string) string {
	switch {
	case name == "":
		return "a case name is a single directory name, and it is empty"
	case name == "." || name == "..":
		return fmt.Sprintf("the case name %q names a directory relative to the cases' root, and a case is a name inside it", name)
	case filepath.IsAbs(name):
		return fmt.Sprintf("the case name %q is absolute, and a case is a name inside the cases' root", name)
	case strings.ContainsRune(name, filepath.Separator):
		return fmt.Sprintf("the case name %q contains a separator, and a case is one directory directly under the cases' root", name)
	}
	return ""
}

// New stages one case and registers its cleanup. The layout is the shell's new_case, and a
// repeated run in one process (-count=2) starts from an empty directory rather than the previous
// iteration's leftovers.
func New(t *testing.T, name string) *Case {
	t.Helper()
	return newCase(t, t, name)
}

// newCase is New against a reporter, so the control over the name rule puts its rows to the
// constructor a row calls without failing the test.
func newCase(t *testing.T, r harness.Reporter, name string) *Case {
	t.Helper()
	// The name is the one row-supplied value that exists before any validated value, and the
	// next statement removes two directories derived from it. A name that is empty, absolute,
	// climbs, contains a separator or names a link at the case's place is refused here, before
	// any cleanup: `../<directory>` used to remove that directory, and the prefix's `p-` join
	// reaches the same place (found in review of #308, slice 2).
	if problem := caseNameProblem(name); problem != "" {
		r.Fatalf("the case will not be created: %s", problem)
		return nil
	}
	repository := harness.Repository(t)
	dir := filepath.Join(suite.cases, name)
	prefix := filepath.Join(suite.fixtureRoot, "p-"+name)
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		r.Fatalf("the case will not be created: %s is a link, and a case is a directory this suite created", dir)
		return nil
	}
	for _, stale := range []string{dir, prefix} {
		removeTree(t, stale)
	}
	for _, directory := range []string{
		dir,
		filepath.Join(dir, "home", ".config", "pnpm"),
		filepath.Join(dir, "home", ".npm"),
		filepath.Join(dir, "result"),
		filepath.Join(dir, "tmp"),
		prefix,
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("cannot create %s: %v", directory, err)
		}
	}
	harness.CopyFiles(t, filepath.Join(repository, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh"), prefix)
	// A caller HOME that carries its own npm/pnpm configuration must be accepted: the
	// manager always runs with a private HOME/XDG, so neither of these can be read.
	home := filepath.Join(dir, "home")
	harness.WriteFile(t, filepath.Join(home, ".npmrc"), []byte("registry=https://caller.invalid\n"))
	harness.WriteFile(t, filepath.Join(home, ".config", "pnpm", "rc"), []byte("registry=https://caller.invalid\n"))
	harness.WriteFile(t, filepath.Join(home, ".npm", "sentinel"), []byte("caller npm cache bytes\n"))
	// The fake manager's records are written into their own tree, which neither of the two
	// namespaces a row can name reaches: the record is not "refused by name", it has no name a
	// row can say. A record inside the case's scratch would be readable through Read, and that
	// is exactly the unvalidated evidence the package boundary exists to remove (#284).
	records := filepath.Join(suite.records, name)
	if err := os.MkdirAll(records, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", records, err)
	}
	c := &Case{
		repo: repository, dir: dir, home: home, prefix: prefix,
		result:     filepath.Join(dir, "result"),
		managerLog: filepath.Join(records, "manager.log"),
		envLog:     filepath.Join(records, "manager-env.log"),
		stageLog:   filepath.Join(records, "stage.log"),
		pidFile:    filepath.Join(records, "manager.pid"),
		run: knobs{
			layout:      "ok",
			fixtureRoot: suite.fixtureRoot,
			contractDir: filepath.Join(suite.fixtureRoot, "recipe-contract"),
		},
	}
	for _, log := range []string{c.managerLog, c.envLog, c.stageLog} {
		harness.WriteFile(t, log, nil)
	}
	c.writeManager(t, c.run.fixtureRoot)
	if left := c.scratchDirs(t); len(left) != 0 {
		t.Fatalf("the fixture root held scratch before this case started: %v", left)
	}
	// The post-run half of the same enumeration is RequireNoScratch, or RemoveScratch for a
	// case that keeps its status-3 material: between the two, the only children the root gains
	// are this invocation's own, which is the identity the store assertion reads.
	t.Cleanup(func() {
		removeTree(t, dir)
		removeTree(t, prefix)
		removeTree(t, records)
		c.removeScratch(t)
	})
	return c
}

// writeManager writes this case's fake manager under the fixture root the invocation is
// authorized against -- the product requires its manager to be inside that root -- with this
// case's record destinations baked into the program. The destinations are not environment: a
// value a row could inject must not be able to point a record somewhere the validator does not
// read (#284 review).
func (c *Case) writeManager(t *testing.T, fixtureRoot string) {
	t.Helper()
	c.manager = filepath.Join(fixtureRoot, "f-"+filepath.Base(c.dir), "pnpm-fake")
	if err := os.MkdirAll(filepath.Dir(c.manager), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", filepath.Dir(c.manager), err)
	}
	manager := c.manager
	writeExecutable(t, manager, recordPaths{
		argv:  c.managerLog,
		env:   c.envLog,
		stage: c.stageLog,
		pid:   c.pidFile,
	}.program())
	t.Cleanup(func() { removeTree(t, filepath.Dir(manager)) })
}

// ---- case-relative operations -------------------------------------------------------------

// resolve is the one place a case-relative name becomes an absolute path, and the place a name
// that leaves the case is refused.
func (c *Case) resolve(t *testing.T, relative, operation string) string {
	t.Helper()
	path, err := c.contained(relative, operation)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return path
}

// contained is resolve as a value: `prefix/...` is the case's prefix (the tree under the fixture
// root the invocation is authorized against) and anything else is the case's own scratch.
//
// A name is refused when it is empty, absolute, climbs out, or goes through a link at *any*
// component -- the last one included -- whose target leaves the tree the name belongs to. The last
// component is the one a case plants most easily, and a final link was how a Read returned the
// manager's record in review: checking parents only protects nothing, because the leaf is the part
// a row controls.
//
// The test is where a link points, not that it is a link: a manager's installed payload is a set of
// links *inside* the prefix (pnpm hoists each package to `node_modules/.pnpm` and links it back), and
// refusing those would refuse the case's subject. A link that resolves inside the tree is the tree.
//
// It is a value rather than a failure so the control over this rule (ContainmentControl, behind
// TestFixtureContainment) can assert the refusal instead of failing on it. A component that does
// not exist yet is where the walk stops: the operation that asked creates the rest, and nothing
// below a missing component can be a link.
func (c *Case) contained(relative, operation string) (string, error) {
	if relative == "" {
		return "", fmt.Errorf("%s: the name is empty", operation)
	}
	if filepath.IsAbs(relative) {
		return "", fmt.Errorf("%s: %q is absolute, and a row names a case-relative name", operation, relative)
	}
	clean := filepath.Clean(relative)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%s: %q climbs out of the case", operation, relative)
	}
	root := c.dir
	if clean == prefixName || strings.HasPrefix(clean, prefixName+"/") {
		root = c.prefix
		clean = strings.TrimPrefix(strings.TrimPrefix(clean, prefixName), "/")
	}
	if clean == "" || clean == "." {
		return root, nil
	}
	current := root
	parts := strings.Split(clean, "/")
	for index, component := range parts {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			break
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link := strings.Join(parts[:index+1], "/")
			target, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", fmt.Errorf("%s: %q goes through the symlink %s, whose target cannot be resolved: %v",
					operation, relative, link, err)
			}
			if !strings.HasPrefix(target+"/", root+"/") {
				return "", fmt.Errorf("%s: %q goes through the symlink %s, which resolves to %s outside the case, and a case-relative name may not leave the case",
					operation, relative, link, target)
			}
		}
	}
	return filepath.Join(root, clean), nil
}

// Write stages bytes at one case-relative name, creating the directories above it. The two
// tokens are resolved in the bytes, so a staged script can name a place in this case without the
// row holding the path.
func (c *Case) Write(t *testing.T, relative string, body []byte) {
	t.Helper()
	path := c.resolve(t, relative, "write "+relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("cannot create the directory for %s: %v", relative, err)
	}
	harness.WriteFile(t, path, []byte(c.expand(t, string(body))))
}

// Read is one case-relative file's bytes.
func (c *Case) Read(t *testing.T, relative string) []byte {
	t.Helper()
	return harness.ReadFile(t, c.resolve(t, relative, "read "+relative))
}

// Append adds bytes to one case-relative file, which is what "drifted bytes" means to the
// reviewed-input check: the committed input grows without its pin being rewritten.
func (c *Case) Append(t *testing.T, relative, body string) {
	t.Helper()
	path := c.resolve(t, relative, "append to "+relative)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("cannot open %s: %v", relative, err)
	}
	if _, err := file.WriteString(c.expand(t, body)); err != nil {
		t.Fatalf("cannot append to %s: %v", relative, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("cannot close %s: %v", relative, err)
	}
}

// Remove deletes one case-relative file.
func (c *Case) Remove(t *testing.T, relative string) {
	t.Helper()
	if err := os.Remove(c.resolve(t, relative, "remove "+relative)); err != nil {
		t.Fatalf("cannot remove %s: %v", relative, err)
	}
}

// Mkdir creates one case-relative directory and its parents.
func (c *Case) Mkdir(t *testing.T, relative string) {
	t.Helper()
	if err := os.MkdirAll(c.resolve(t, relative, "create "+relative), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", relative, err)
	}
}

// Absent reports whether the named path does not exist. Reading a file cannot tell a missing
// artefact from an empty one, so absence is a statement about the path.
func (c *Case) Absent(t *testing.T, relative string) bool {
	t.Helper()
	_, err := os.Lstat(c.resolve(t, relative, "inspect "+relative))
	switch {
	case err == nil:
		return false
	case os.IsNotExist(err):
		return true
	default:
		t.Fatalf("cannot stat %s: %v", relative, err)
		return false
	}
}

// RequireAbsent asserts the named path is absent, with the row's own words for what that means.
func (c *Case) RequireAbsent(t *testing.T, relative, what string) {
	t.Helper()
	if !c.Absent(t, relative) {
		t.Fatalf("%s: %s exists", what, relative)
	}
}

// Mode is one case-relative path's mode. A `prefix` name is the prefix itself.
func (c *Case) Mode(t *testing.T, relative string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(c.resolve(t, relative, "inspect "+relative))
	if err != nil {
		t.Fatalf("cannot stat %s: %v", relative, err)
	}
	return info.Mode()
}

// RequireDir asserts the named path is a directory.
func (c *Case) RequireDir(t *testing.T, relative, what string) {
	t.Helper()
	if info := c.Mode(t, relative); !info.IsDir() {
		t.Fatalf("%s: %s is %s", what, relative, info)
	}
}

// Chmod sets one case-relative path's mode, which is how the publication rows make a write fail.
func (c *Case) Chmod(t *testing.T, relative string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(c.resolve(t, relative, "chmod "+relative), mode); err != nil {
		t.Fatalf("cannot set the mode of %s: %v", relative, err)
	}
}

// JSON reads one value out of a case-relative document.
func (c *Case) JSON(t *testing.T, relative, filter string) string {
	t.Helper()
	return jqValue(t, filter, c.resolve(t, relative, "read "+relative))
}

// LockValue reads one value out of the published lock. `// empty` is not appended, so a caller
// that asserts absence compares against the empty string deliberately.
func (c *Case) LockValue(t *testing.T, filter string) string {
	t.Helper()
	return jqValue(t, filter+" // empty", filepath.Join(c.prefix, "pnpm-lock.yaml"))
}

// ManifestSelection is the prefix's manifest dsh selection.
func (c *Case) ManifestSelection(t *testing.T) string {
	t.Helper()
	return c.JSON(t, prefixName+"/package.json", `.dependencies["@deepseek-ai/dsh"]`)
}

// ---- digests ------------------------------------------------------------------------------

// Digest is one `sha256sum` invocation's output, in the digest file's own format: a digest per
// named file, or one line for one file.
type Digest string

// Sum is the hex digest of a single-file digest, without the name `sha256sum` puts after it.
func (d Digest) Sum() string {
	if fields := strings.Fields(string(d)); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// PrefixDigest is `sha256sum` over the four committed inputs, in the order a reader compares
// them.
func (c *Case) PrefixDigest(t *testing.T) Digest {
	t.Helper()
	return c.digest(t, c.prefix, reviewedInputs)
}

// RequirePrefixUnchanged asserts the four committed inputs are the bytes the case found.
func (c *Case) RequirePrefixUnchanged(t *testing.T, before Digest) {
	t.Helper()
	if now := c.PrefixDigest(t); now != before {
		t.Fatalf("committed inputs changed:\n--- before\n%s\n--- after\n%s", before, now)
	}
}

// ReviewedDigest is the digest over the three inputs `pnpm-inputs.sha256` pins, in that file's
// order: what a published pins file must describe.
func (c *Case) ReviewedDigest(t *testing.T) Digest {
	t.Helper()
	return c.digest(t, c.prefix, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"})
}

// PublishedPins is the prefix's `pnpm-inputs.sha256` as published.
func (c *Case) PublishedPins(t *testing.T) Digest {
	t.Helper()
	return Digest(c.Read(t, prefixName+"/pnpm-inputs.sha256"))
}

// LockDigest is the prefix's published lock, as `sha256sum` reads it.
func (c *Case) LockDigest(t *testing.T) Digest {
	t.Helper()
	return c.digest(t, c.prefix, []string{"pnpm-lock.yaml"})
}

// CommittedLockDigest is one committed fixture's lock, so a row can state that the published
// lock is the resolution's own bytes rather than a rewrite that happens to be valid.
func (c *Case) CommittedLockDigest(t *testing.T, committed string) Digest {
	t.Helper()
	return c.digest(t, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", committed),
		[]string{"pnpm-lock.yaml"})
}

// CallerHomeDigest is the caller HOME's bytes, so a case can prove the hook never wrote to it.
func (c *Case) CallerHomeDigest(t *testing.T) Digest {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(c.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		body := harness.ReadFile(t, path)
		relative, err := filepath.Rel(c.home, path)
		if err != nil {
			return err
		}
		lines = append(lines, harness.SHA256Hex(body)+"  "+filepath.ToSlash(relative))
		return nil
	})
	if err != nil {
		t.Fatalf("cannot walk the caller HOME: %v", err)
	}
	sort.Strings(lines)
	return Digest(strings.Join(lines, "\n"))
}

// InCallerHome reports whether a value the record carries is the caller HOME or inside it. It
// answers the question a row needs without the row holding the caller HOME's path.
func (c *Case) InCallerHome(value string) bool {
	return value == c.home || strings.HasPrefix(value, c.home+"/")
}

// InPrefix reports whether a value the record carries is this case's prefix or inside it, which
// is how a row states that a call worked in the prefix it was authorized against.
func (c *Case) InPrefix(value string) bool {
	return value == c.prefix || strings.HasPrefix(value, c.prefix+"/")
}

// RequireNames asserts a program's output names the place a template asks for: {payload} is the
// payload directory the install call recorded and {prefix} is this case's prefix, so a row states
// what a diagnostic must name without holding either path.
func (c *Case) RequireNames(t *testing.T, result Result, template, why string) {
	t.Helper()
	payload := c.InstallCall(t).Facts().Require(t, "payload-dir")
	named := strings.NewReplacer("{payload}", payload, "{prefix}", c.prefix).Replace(template)
	if !strings.Contains(result.Output(), named) {
		t.Fatalf("%s %s\n%s", why, named, result.Report())
	}
}

// digest is one `sha256sum` invocation, in the digest file's own format.
func (c *Case) digest(t *testing.T, directory string, names []string) Digest {
	t.Helper()
	result := harness.Run(t, harness.Spec{
		Argv:  append([]string{"sha256sum"}, names...),
		Dir:   directory,
		Clean: true,
		Env:   map[string]string{"PATH": suite.tools + ":/usr/bin:/bin"},
	})
	result.RequireStatus(t, 0)
	return Digest(result.Stdout)
}

// jqValue runs one jq read and returns its trimmed answer.
func jqValue(t *testing.T, filter, path string) string {
	t.Helper()
	result := harness.Run(t, harness.Spec{
		Argv:  []string{"jq", "-r", filter, path},
		Dir:   harness.Repository(t),
		Clean: true,
		Env:   map[string]string{"PATH": suite.tools + ":/usr/bin:/bin"},
	})
	result.RequireStatus(t, 0)
	return strings.TrimSpace(result.Stdout)
}

// ---- staging the committed fixtures -------------------------------------------------------

// RewritePrefixLock applies a jq filter to the committed lock and re-pins the prefix.
func (c *Case) RewritePrefixLock(t *testing.T, filter string) {
	t.Helper()
	c.jqFilter(t, filter, filepath.Join(c.prefix, "pnpm-lock.yaml"), filepath.Join(c.prefix, "pnpm-lock.yaml"))
	c.pinInputs(t)
}

// RewriteManifest writes the prefix's manifest as one jq filter over a committed fixture's
// manifest, which is how a row states a manifest change without restating the document.
func (c *Case) RewriteManifest(t *testing.T, committed, filter string) {
	t.Helper()
	c.jqFilter(t, filter, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", committed, "package.json"),
		filepath.Join(c.prefix, "package.json"))
}

// WriteResult stages the graph a resolution returns, from one committed fixture.
func (c *Case) WriteResult(t *testing.T, source, filter string) {
	t.Helper()
	fixture := filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", source)
	harness.CopyFile(t, filepath.Join(fixture, "package.json"), filepath.Join(c.result, "package.json"))
	c.jqFilter(t, filter, filepath.Join(fixture, "pnpm-lock.yaml"), filepath.Join(c.result, "pnpm-lock.yaml"))
	c.run.result = c.result
}

// WriteResultFromPrefix stages a resolution that reproduces the committed graph with one
// upstream change: the manager keeps every locked version and records today's registry
// metadata.
func (c *Case) WriteResultFromPrefix(t *testing.T, filter string) {
	t.Helper()
	harness.CopyFile(t, filepath.Join(c.prefix, "package.json"), filepath.Join(c.result, "package.json"))
	c.jqFilter(t, filter, filepath.Join(c.prefix, "pnpm-lock.yaml"), filepath.Join(c.result, "pnpm-lock.yaml"))
	c.run.result = c.result
}

// pinInputs re-pins the prefix after a case rewrote the lock by hand, exactly as the
// reviewed-input rule expects a changed lock to be pinned.
func (c *Case) pinInputs(t *testing.T) {
	t.Helper()
	harness.WriteFile(t, filepath.Join(c.prefix, "pnpm-inputs.sha256"),
		[]byte(c.digest(t, c.prefix, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"})))
}

// jqFilter rewrites one lock with the fixture's own filter. The filters are the fixture's
// data: restating them as Go JSON edits would be a second statement of the graph these
// cases are about.
func (c *Case) jqFilter(t *testing.T, filter, source, destination string) {
	t.Helper()
	result := harness.Run(t, harness.Spec{
		Argv:  []string{"jq", filter, source},
		Dir:   c.repo,
		Clean: true,
		Env:   map[string]string{"PATH": suite.tools + ":/usr/bin:/bin"},
	})
	result.RequireStatus(t, 0)
	harness.WriteFile(t, destination, []byte(result.Stdout))
}

// StageForeignRoot points this case at the fixture root whose base pin this layer does not
// support. The pin belongs to the root, so the prefix, the contract copy and the scratch root
// move with it.
func (c *Case) StageForeignRoot(t *testing.T) {
	t.Helper()
	name := "p-" + filepath.Base(c.dir)
	c.run.fixtureRoot = suite.foreignRoot
	c.run.contractDir = filepath.Join(suite.foreignRoot, "recipe-contract")
	c.prefix = filepath.Join(suite.foreignRoot, name)
	removeTree(t, c.prefix)
	// The product requires the manager inside the root the invocation is authorized against, so the
	// program moves with the root; its record destinations do not, because they are the case's.
	c.writeManager(t, suite.foreignRoot)
	if err := os.MkdirAll(c.prefix, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", c.prefix, err)
	}
	harness.CopyFiles(t, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh"), c.prefix)
	t.Cleanup(func() { removeTree(t, c.prefix) })
}

// HoldBasePin moves the base pin aside for the rest of the case, so an invocation finds none
// where the root it is authorized against keeps one.
func (c *Case) HoldBasePin(t *testing.T) {
	t.Helper()
	pin := filepath.Join(suite.fixtureRoot, "pnpm", "pin.json")
	hold := pin + ".hold"
	if err := os.Rename(pin, hold); err != nil {
		t.Fatalf("cannot hold the base pin: %v", err)
	}
	t.Cleanup(func() { _ = os.Rename(hold, pin) })
}

// Escape is a prefix staged outside every fixture root and named inside the fixture root by a
// symlink: the shape the entry point must refuse rather than write through.
type Escape struct {
	c       *Case
	outside string
	link    string
}

// StageEscape stages the escaping prefix and returns it. The link is created under the fixture
// root, which is the authorization the entry point checks; the committed inputs are the bytes
// the row digests before and after.
func (c *Case) StageEscape(t *testing.T) *Escape {
	t.Helper()
	outside := filepath.Join(suite.outside, "escape-"+filepath.Base(c.dir))
	removeTree(t, outside)
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("cannot create the escaping prefix: %v", err)
	}
	harness.CopyFiles(t, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh"), outside)
	link := filepath.Join(suite.fixtureRoot, "p-escape-"+filepath.Base(c.dir))
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("cannot link the escaping prefix: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(link)
		removeTree(t, outside)
	})
	return &Escape{c: c, outside: outside, link: link}
}

// Digest is the outside tree's four committed inputs.
func (e *Escape) Digest(t *testing.T) Digest {
	t.Helper()
	return e.c.digest(t, e.outside, reviewedInputs)
}

// Prepare drives the entry point with the symlink as its prefix.
func (e *Escape) Prepare(t *testing.T, words ...string) Result {
	t.Helper()
	return e.c.PrepareWithPrefix(t, e.link, words...)
}

// ---- knobs --------------------------------------------------------------------------------

// Layout selects the payload the fake manager installs.
func (c *Case) Layout(layout string) { c.run.layout = layout }

// FailLock makes the lockfile-only resolution fail.
func (c *Case) FailLock() { c.run.failLock = true }

// FailInstall makes the frozen install fail.
func (c *Case) FailInstall() { c.run.failInstall = true }

// FailVersion makes the identity check fail.
func (c *Case) FailVersion() { c.run.failVersion = true }

// ManagerReports makes the manager report a version other than the base pin.
func (c *Case) ManagerReports(version string) { c.run.managerVersion = version }

// InstallsVersion makes the manager install a version other than the selected one.
func (c *Case) InstallsVersion(version string) { c.run.installedVersion = version }

// MutatePrefix makes the manager plant an unreviewed input in the prefix after
// authorization, which is the publication failure a restore covers.
func (c *Case) MutatePrefix() { c.run.mutatePrefix = true }

// Sleep blocks the frozen install this long after it has created the payload.
func (c *Case) Sleep(duration string) { c.run.sleep = duration }

// SleepResolution blocks the lockfile-only resolution this long, and records its pid, so a case
// can interrupt a running resolution rather than its startup.
func (c *Case) SleepResolution(duration string) { c.run.sleepLock = duration }

// Slots sets the compatibility slots the install hook is handed.
func (c *Case) Slots(dsh, pnpm string) {
	c.run.dshSlot = dsh
	c.run.pnpmSlot = pnpm
}

// SoftFail sets the install hook's soft-fail slot.
func (c *Case) SoftFail(value string) { c.run.softFail = value }

// HostCheckout authorizes the scratch root and exports no fixture root, which is the ordinary
// developer path.
func (c *Case) HostCheckout() { c.run.hostCheckout = true }

// NoFixtureRoot drops the authorized fixture root, so the invocation has none.
func (c *Case) NoFixtureRoot() { c.run.fixtureRoot = "" }

// MissingContract points the hook at a contract directory that is not there.
func (c *Case) MissingContract() {
	c.run.contractDir = filepath.Join(suite.fixtureRoot, "absent-contract")
}

// SetEnv adds environment to the next invocations. A value may carry CaseToken or OutsideToken,
// which the fixture resolves when it builds the invocation, so an injected word can name a place
// inside this case without the row holding the path.
//
// The manager's record destinations are not environment and are not here: they are baked into the
// program this case's fixture writes, so no value set here can point a record somewhere the
// validator does not read. A name from the fake manager's old knobs (STUB_LOG, STUB_ENV_LOG,
// STUB_STAGE_LOG, STUB_PID_FILE) is therefore inert -- it is passed through like any other
// variable and read by nobody.
func (c *Case) SetEnv(env map[string]string) { c.run.env = env }

// expand resolves the two tokens in an environment value or an argv word.
func (c *Case) expand(t *testing.T, value string) string {
	t.Helper()
	value = strings.ReplaceAll(value, CaseToken, c.dir)
	return strings.ReplaceAll(value, OutsideToken, suite.outside)
}

// ---- environments and invocations ---------------------------------------------------------

// prepareEnv is the environment every preparation invocation starts from, exactly as the
// shell's `env -i` named it.
func (c *Case) prepareEnv(t *testing.T) map[string]string {
	env := map[string]string{
		"PATH":                       suite.bin + ":" + suite.tools + ":/usr/bin:/bin",
		"HOME":                       c.home,
		"TMPDIR":                     filepath.Join(c.dir, "tmp"),
		"AGENT_VM_FIXTURE_ROOT":      c.run.fixtureRoot,
		"AGENT_VM_FIXTURE_PNPM":      c.manager,
		"AGENT_VM_CONTRACT_DIR":      c.run.contractDir,
		"AGENT_VM_FIXTURE_BASE_PNPM": "",
		"STUB_RESULT":                c.run.result,
		"STUB_LAYOUT":                c.run.layout,
		"STUB_FAIL_LOCK":             yesNo(c.run.failLock),
		"STUB_FAIL_INSTALL":          yesNo(c.run.failInstall),
		"STUB_FAIL_VERSION":          yesNo(c.run.failVersion),
		"STUB_VERSION":               c.run.managerVersion,
		"STUB_MUTATE_PREFIX":         yesNo(c.run.mutatePrefix),
		"STUB_SLEEP":                 c.run.sleep,
		"STUB_SLEEP_LOCK":            c.run.sleepLock,
		"STUB_INSTALLED_VERSION":     c.run.installedVersion,
		"STUB_PREFIX":                c.prefix,
		"STUB_OUTSIDE":               suite.outside,
	}
	if c.run.hostCheckout {
		// A host checkout authorizes the scratch root it stages its prefix in and exports
		// no fixture root at all: a developer upgrade is the ordinary path, not a fixture
		// exception.
		delete(env, "AGENT_VM_FIXTURE_ROOT")
		env["AGENT_VM_SCRATCH_ROOT"] = c.run.fixtureRoot
	}
	for name, value := range c.run.env {
		env[name] = c.expand(t, value)
	}
	return env
}

// PreparesWithEnv reports whether the environment a preparation invocation starts from declares
// the named variable. It answers a row's premise without handing the row the environment.
func (c *Case) PreparesWithEnv(t *testing.T, name string) bool {
	t.Helper()
	_, declared := c.prepareEnv(t)[name]
	return declared
}

// installEnv is the install hook's environment. Every container slot is a variable here
// because install-dsh.sh is the only place the image's environment is read.
func (c *Case) installEnv(t *testing.T) map[string]string {
	env := map[string]string{
		"PATH":                    suite.bin + ":" + suite.tools + ":/usr/bin:/bin",
		"HOME":                    c.home,
		"TMPDIR":                  filepath.Join(c.dir, "tmp"),
		"AGENT_VM_FIXTURE_ROOT":   c.run.fixtureRoot,
		"AGENT_VM_FIXTURE_PNPM":   c.manager,
		"AGENT_VM_CONTRACT_DIR":   c.run.contractDir,
		"AGENT_VM_DSH_SOURCE_DIR": filepath.Join(c.repo, "images", "tools", "dsh"),
		"AGENT_VM_DSH_PREFIX":     c.prefix,
		"AGENT_VM_DSH_COMMAND":    c.prefix + ".dsh",
		"AGENT_VM_VERSION_DSH":    c.run.dshSlot,
		"AGENT_VM_VERSION_PNPM":   c.run.pnpmSlot,
		"AGENT_INSTALL_SOFT_FAIL": c.run.softFail,
		"STUB_RESULT":             c.run.result,
		"STUB_LAYOUT":             c.run.layout,
		"STUB_FAIL_LOCK":          yesNo(c.run.failLock),
		"STUB_FAIL_INSTALL":       yesNo(c.run.failInstall),
		"STUB_FAIL_VERSION":       yesNo(c.run.failVersion),
		"STUB_VERSION":            c.run.managerVersion,
		"STUB_SLEEP":              c.run.sleep,
		"STUB_SLEEP_LOCK":         c.run.sleepLock,
		"STUB_INSTALLED_VERSION":  c.run.installedVersion,
		"STUB_PREFIX":             c.prefix,
		"STUB_OUTSIDE":            suite.outside,
	}
	for name, value := range c.run.env {
		env[name] = c.expand(t, value)
	}
	return env
}

// yesNo is the fake manager's own boolean grammar.
func yesNo(value bool) string {
	if value {
		return "1"
	}
	return ""
}

// prepareSpec is one `prepare-lock.sh PREFIX words...` invocation.
func (c *Case) prepareSpec(t *testing.T, words ...string) harness.Spec {
	return c.prepareSpecFor(t, c.prefix, words...)
}

// prepareSpecFor is prepareSpec against an explicit prefix, for the rows whose subject is
// the prefix slot itself.
func (c *Case) prepareSpecFor(t *testing.T, prefix string, words ...string) harness.Spec {
	expanded := []string{"sh", filepath.Join(c.repo, "images", "tools", "dsh", "prepare-lock.sh"),
		c.expand(t, prefix)}
	for _, word := range words {
		expanded = append(expanded, c.expand(t, word))
	}
	return harness.Spec{Argv: expanded, Dir: c.repo, Clean: true, Env: c.prepareEnv(t)}
}

// installSpec is one `install-dsh.sh` invocation: the hook reads only the environment.
func (c *Case) installSpec(t *testing.T) harness.Spec {
	return harness.Spec{
		Argv:  []string{"sh", filepath.Join(c.repo, "images", "tools", "dsh", "install-dsh.sh")},
		Dir:   c.repo,
		Clean: true,
		Env:   c.installEnv(t),
	}
}

// Prepare drives the preparation entry point as a child process and checks every manager call it
// made.
func (c *Case) Prepare(t *testing.T, words ...string) Result {
	t.Helper()
	return c.runEntry(t, c.prepareSpec(t, words...))
}

// PrepareWithPrefix drives the entry point with an explicit prefix argument, which is what the
// rows whose subject is the prefix slot itself need.
func (c *Case) PrepareWithPrefix(t *testing.T, prefix string, words ...string) Result {
	t.Helper()
	return c.runEntry(t, c.prepareSpecFor(t, prefix, words...))
}

// StartPrepare starts the preparation entry point and returns it still running.
func (c *Case) StartPrepare(t *testing.T, words ...string) *Entry {
	t.Helper()
	return c.startEntry(t, c.prepareSpec(t, words...))
}

// Install drives the owning install hook as a child process and checks every manager call it
// made.
func (c *Case) Install(t *testing.T) Result {
	t.Helper()
	return c.runEntry(t, c.installSpec(t))
}

// StartInstall starts the install hook and returns it still running.
func (c *Case) StartInstall(t *testing.T) *Entry {
	t.Helper()
	return c.startEntry(t, c.installSpec(t))
}

// runEntry runs a shipped entry point and checks every manager call it made.
//
// The check is part of the act, not a step a caller remembers, because forgetting it is not
// visible from a green run (review, rounds 7, 8 and 9). What makes it impossible to forget is the
// validator every accessor starts with, and what makes it impossible to avoid is this package:
// the record the check reads is not reachable from the rows.
func (c *Case) runEntry(t *testing.T, spec harness.Spec) Result {
	t.Helper()
	result := harness.Run(t, spec)
	c.checkManagerState(t)
	return Result{result: result}
}

// startEntry starts a shipped entry point and returns it still running; its Wait checks.
func (c *Case) startEntry(t *testing.T, spec harness.Spec) *Entry {
	t.Helper()
	return &Entry{process: harness.Start(t, spec), fixture: c}
}

// Result is one shipped entry point's outcome: a status and its streams. Its zero value is not a
// result a row can see half of, because the fixture only ever returns one after checking the
// manager calls the invocation made.
type Result struct {
	result harness.Result
}

// Status is the child's exit status.
func (r Result) Status() int { return r.result.Status }

// Report renders the command and its streams for a failure message.
func (r Result) Report() string { return r.result.Report() }

// Output is the two streams as one string: the shell merged them, and a diagnostic's stream is
// not what these cases are about.
func (r Result) Output() string { return r.result.Stdout + r.result.Stderr }

// Entry is a shipped entry point that is still running. Its Wait is the only way to collect its
// result, and that is where the manager calls it made are checked: a row cannot see a success it
// never had checked, and a killed or failed call is checked on the way out too.
//
// The process is this package's own: no method returns it, so a row cannot wait on it beside the
// check.
type Entry struct {
	process *harness.Process
	fixture *Case
}

// Signal sends one signal to the entry point.
func (e *Entry) Signal(signal os.Signal) { e.process.Signal(signal) }

// Pid is the entry point's process id.
func (e *Entry) Pid() int { return e.process.Pid() }

// Running reports whether the entry point is still running.
func (e *Entry) Running() bool { return e.process.Running() }

// Wait collects the child's result and checks every manager call it made.
func (e *Entry) Wait(t *testing.T) Result {
	t.Helper()
	result := e.process.Wait(t)
	e.fixture.checkManagerState(t)
	return Result{result: result}
}

// WaitFor waits for one case-relative path a running child is supposed to produce, and fails
// when the child finishes first: the absence is then a statement about the child, not the wait.
func (c *Case) WaitFor(t *testing.T, entry *Entry, relative string, bound time.Duration) {
	t.Helper()
	c.waitForFile(t, entry, c.resolve(t, relative, "wait for "+relative), relative, bound)
}

// WaitForManagerPID waits for the pid file the fake manager writes when a case asked it to
// block, which is the only live evidence that a resolution or an install is running.
func (c *Case) WaitForManagerPID(t *testing.T, entry *Entry, bound time.Duration) {
	t.Helper()
	c.waitForFile(t, entry, c.pidFile, "the manager's pid file", bound)
}

// waitForFile is the wait both of the above are: a path, the words its absence is reported in,
// and a bound, so a wait that never ends reports the thing it waited for.
func (c *Case) waitForFile(t *testing.T, entry *Entry, path, what string, bound time.Duration) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		if !entry.Running() {
			t.Fatalf("%s never appeared and the child had already finished, so this case interrupted nothing", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never appeared within %s", what, bound)
}

// ---- recovery -----------------------------------------------------------------------------

// reviewedInputs are the four files the publication transaction owns, in its order.
var reviewedInputs = []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"}

// recoveryInventory is one entry of the inventory a failed publication leaves behind: the
// destination it was writing, the preimage it kept, the bytes it was publishing and the
// digest of what was there before.
type recoveryInventory struct {
	Destination string  `json:"destination"`
	Source      string  `json:"source"`
	Backup      string  `json:"backup"`
	Staged      string  `json:"staged"`
	Existed     bool    `json:"existed"`
	Mode        *int    `json:"mode"`
	SHA256      *string `json:"sha256"`
}

// Modes is the committed inputs' modes before a case publishes anything, which is what the
// recovery must be able to restore.
type Modes struct {
	modes map[string]os.FileMode
}

// PrefixModes records the committed inputs' modes from the fixture root this case is authorized
// against.
func (c *Case) PrefixModes(t *testing.T) Modes {
	t.Helper()
	modes := make(map[string]os.FileMode, len(reviewedInputs))
	for _, name := range reviewedInputs {
		info, err := os.Lstat(filepath.Join(c.prefix, name))
		if err != nil {
			t.Fatalf("cannot stat %s: %v", name, err)
		}
		modes[name] = info.Mode()
	}
	return Modes{modes: modes}
}

// RequireRecovery asserts the retained material is enough to restore this prefix: the staged
// project, and an inventory whose every entry names one of this prefix's inputs, whose
// preimage is the committed bytes the case found and whose staged bytes are the bytes that
// input was going to be published as.
//
// Each entry is looked up by destination and matched to the input it names, so entries cannot
// pass by agreeing with themselves: `source` must be the staged path for *that* input, the
// `staged-<i>` copy must carry that input's staged bytes, and `mode` must be the mode the
// destination had before publication -- a recovery that recorded the wrong mode restores the
// wrong permissions, which is a failure this status exists to prevent.
func (c *Case) RequireRecovery(t *testing.T, modes Modes) {
	t.Helper()
	if err := c.recoveryProblem(t, modes); err != nil {
		t.Fatalf("%v", err)
	}
}

// recoveryProblem is RequireRecovery as a value, so the corruptions a reviewer can name --
// swapped entries, an invented mode, an empty preimage -- can be staged as a permanent
// control instead of trusted (RecoveryControl, behind TestRecoveryValidation).
func (c *Case) recoveryProblem(t *testing.T, modes Modes) error {
	t.Helper()
	recovery, staged, inventory, err := c.readRecovery(t)
	if err != nil {
		return err
	}
	byDestination := make(map[string]recoveryInventory, len(inventory))
	for _, entry := range inventory {
		if _, twice := byDestination[entry.Destination]; twice {
			return fmt.Errorf("the recovery inventory names %s twice", entry.Destination)
		}
		byDestination[entry.Destination] = entry
	}
	for _, name := range reviewedInputs {
		destination := filepath.Join(c.prefix, name)
		entry, present := byDestination[destination]
		if !present {
			return fmt.Errorf("the recovery inventory names no entry for %s", destination)
		}
		mode, expected := modes.modes[name]
		if !expected {
			return fmt.Errorf("the case recorded no pre-publication mode for %s", name)
		}
		if entry.Mode == nil || os.FileMode(*entry.Mode) != mode.Perm() {
			return fmt.Errorf("recovery entry for %s records mode %v, and it was %v before publication",
				name, entry.Mode, mode.Perm())
		}
		if !entry.Existed || entry.SHA256 == nil {
			return fmt.Errorf("recovery entry for %s records no preimage", name)
		}
		committed := harness.SHA256Hex(harness.ReadFile(t, destination))
		if committed != *entry.SHA256 {
			return fmt.Errorf("recovery entry for %s records preimage %s, and %s holds %s",
				name, *entry.SHA256, destination, committed)
		}
		if filepath.Dir(entry.Backup) != recovery {
			return fmt.Errorf("recovery entry for %s keeps its preimage outside %s: %s", name, recovery, entry.Backup)
		}
		if harness.SHA256Hex(readRecoveryFile(t, entry.Backup)) != *entry.SHA256 {
			return fmt.Errorf("recovery entry for %s's preimage %s does not match the digest it recorded", name, entry.Backup)
		}
		// The staged half is matched against the input, not against the entry: a pair of
		// entries swapped wholesale still agrees with itself.
		proposed := filepath.Join(staged, name)
		if entry.Source != proposed {
			return fmt.Errorf("recovery entry for %s names the staged source %s, and its staged path is %s",
				name, entry.Source, proposed)
		}
		if filepath.Dir(entry.Staged) != recovery {
			return fmt.Errorf("recovery entry for %s keeps its staged bytes outside %s: %s", name, recovery, entry.Staged)
		}
		// A recovery may not depend on bytes outside the retained project, so every component
		// below the root must be a real directory and the two leaves must be regular files that
		// are read without following a link. Comparing digests alone accepted a staged source
		// that was a symlink to an outside file holding the same bytes (review, round 4).
		if err := regularWithin(entry.Source, c.run.fixtureRoot); err != nil {
			return fmt.Errorf("recovery entry for %s: %v", name, err)
		}
		if info, err := os.Lstat(entry.Staged); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("recovery entry for %s's staged bytes are not a regular file: %s", name, entry.Staged)
		}
		if harness.SHA256Hex(readRecoveryFile(t, entry.Staged)) != harness.SHA256Hex(readRecoveryFile(t, proposed)) {
			return fmt.Errorf("recovery entry for %s's staged copy %s is not the bytes %s was going to publish",
				name, entry.Staged, proposed)
		}
	}
	return nil
}

// readRecovery finds the one retained scratch directory that carries a recovery inventory, and
// the staged project beside it.
func (c *Case) readRecovery(t *testing.T) (string, string, []recoveryInventory, error) {
	t.Helper()
	var recovery []string
	for _, scratch := range c.scratchDirs(t) {
		if _, err := os.Lstat(filepath.Join(scratch, "inventory.json")); err == nil {
			recovery = append(recovery, scratch)
		}
	}
	if len(recovery) == 0 {
		return "", "", nil, fmt.Errorf("status 3 must retain the publication recovery inventory; the retained scratch was %v",
			c.scratchDirs(t))
	}
	if len(recovery) > 1 {
		return "", "", nil, fmt.Errorf("status 3 retained %d recovery inventories, and one publication leaves one: %v",
			len(recovery), recovery)
	}
	staged := ""
	for _, directory := range c.scratchDirs(t) {
		if info, err := os.Lstat(filepath.Join(directory, "prefix")); err == nil && info.IsDir() {
			staged = filepath.Join(directory, "prefix")
		}
	}
	if staged == "" {
		return "", "", nil, fmt.Errorf("status 3 must retain the staged project beside its recovery: the retained scratch was %v",
			c.scratchDirs(t))
	}
	inventory, err := readInventory(t, filepath.Join(recovery[0], "inventory.json"))
	if err != nil {
		return "", "", nil, err
	}
	return recovery[0], staged, inventory, nil
}

// regularWithin asserts every component of path below root is a real directory and the leaf is a
// regular file: no symlink anywhere on the way, so the bytes belong to the tree they claim.
func regularWithin(path, root string) error {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if relative == "." || strings.HasPrefix(relative, "..") {
		return fmt.Errorf("%s is not inside %s", path, root)
	}
	components := append([]string{root}, strings.Split(relative, "/")...)
	current := components[0]
	for index, component := range components[1:] {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("cannot stat %s: %v", current, err)
		}
		leaf := index == len(components)-2
		if !leaf {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s is not a real directory", current)
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file: it is %s", current, info.Mode())
		}
	}
	return nil
}

// readRecoveryFile reads a retained file without following a link, so a symlink planted in a
// recovery cannot supply the bytes a digest comparison then blesses.
func readRecoveryFile(t *testing.T, path string) []byte {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatalf("cannot open %s without following a link: %v", path, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		t.Fatalf("cannot stat %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file: %s", path, info.Mode())
	}
	body, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	return body
}

// readInventory is the inventory as a file: a regular, non-empty file holding one entry per
// reviewed input.
func readInventory(t *testing.T, path string) ([]recoveryInventory, error) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot stat %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the recovery inventory is not a regular file: %s is %s", path, info.Mode())
	}
	body := harness.ReadFile(t, path)
	if len(body) == 0 {
		return nil, fmt.Errorf("the recovery inventory at %s is empty", path)
	}
	var inventory []recoveryInventory
	if err := json.Unmarshal(body, &inventory); err != nil {
		return nil, fmt.Errorf("the recovery inventory at %s is not an inventory: %v\n%s", path, err, body)
	}
	if len(inventory) != len(reviewedInputs) {
		return nil, fmt.Errorf("the recovery inventory holds %d entries, and one publication owns %d inputs",
			len(inventory), len(reviewedInputs))
	}
	return inventory, nil
}

// ---- scratch ------------------------------------------------------------------------------

// RequireNoScratch asserts the fixture root holds no invocation scratch: every call
// created one and every outcome but status 3 removed it.
func (c *Case) RequireNoScratch(t *testing.T) {
	t.Helper()
	if left := c.scratchDirs(t); len(left) != 0 {
		t.Fatalf("scratch was not cleaned up: %v", left)
	}
}

// RemoveScratch removes the scratch a status-3 case deliberately retained.
func (c *Case) RemoveScratch(t *testing.T) {
	t.Helper()
	c.removeScratch(t)
}

// removeScratch is RemoveScratch without a case of its own, for the constructor's cleanup.
func (c *Case) removeScratch(t *testing.T) {
	t.Helper()
	for _, directory := range c.scratchDirs(t) {
		removeTree(t, directory)
	}
}

// scratchDirs lists the invocation scratch directories under the fixture root, which is
// the authorized scratch root: the program names each one `dsh-*`.
func (c *Case) scratchDirs(t *testing.T) []string {
	t.Helper()
	if c.run.fixtureRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(c.run.fixtureRoot)
	if err != nil {
		t.Fatalf("cannot read the fixture root %s: %v", c.run.fixtureRoot, err)
	}
	var found []string
	for _, entry := range entries {
		// Any entry, a link included: this is the same set the manager records, so a
		// shape one half can see and the other cannot is impossible.
		if strings.HasPrefix(entry.Name(), "dsh-") {
			found = append(found, filepath.Join(c.run.fixtureRoot, entry.Name()))
		}
	}
	return found
}

// removeTree removes one fixture tree, opening up what a publication case made read-only.
//
// A link is left alone: chmod on a link follows it (or fails on the link itself), and the target is
// not this fixture's to open up. A containment refusal leaves a link behind by design, so cleanup
// has to tolerate the state its own refusal produced rather than reporting an error while cleaning
// up a correct refusal (#284 review). RemoveAll unlinks, so nothing below is followed.
func removeTree(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatalf("cannot inspect %s: %v", path, err)
	}
	if err := filepath.WalkDir(path, func(entry string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		return os.Chmod(entry, 0o755)
	}); err != nil {
		t.Fatalf("cannot open up %s: %v", path, err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("cannot remove %s: %v", path, err)
	}
}

// buildHelper compiles the composed helper in this checkout, once per run, and returns
// the directory the build printed.
//
// The shell suite built it the same way and copied `<context>/out` into the fixture root
// so a case could authorize its own copy; the copy is what makes every case's contract
// directory a byte-for-byte copy of the reviewed one. A private copy is taken under the
// publication lock (`--copy-to`), because the canonical directory is swapped by every
// publisher and a reader in the rename window sees it absent.
func buildHelper(reporter harness.Reporter) (string, error) {
	root := harness.Repository(reporter)
	command := exec.Command("bash", filepath.Join(root, "script", "build", "recipe-contract.sh"), "--native",
		"--copy-to", harness.PrivateContext(reporter, "dshpreparelock"))
	command.Dir = root
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("cannot build the native recipe-contract helper: %v\n%s\n%s",
			err, stdout.String(), stderr.String())
	}
	// The build prints the composed directory on stdout and its noise on stderr; the last
	// line is the answer, and it must be absolute because every diagnostic names it.
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("the helper build printed %q, which is not an absolute directory", path)
	}
	return path, nil
}
