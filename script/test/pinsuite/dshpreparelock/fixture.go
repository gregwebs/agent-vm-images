// Package dshpreparelock is the black-box owning suite for the dsh layer's
// preparation and owning-install hooks (#213 slice 6), ported from the deleted
// script/test/dsh-prepare-lock.sh.
//
// Two shipped entry points are driven and neither is imported:
// images/tools/dsh/prepare-lock.sh and images/tools/dsh/install-dsh.sh. Both resolve
// the composed helper through images/tools/dsh/project.py, so the real shared module
// runs the authorization, the four-input transaction and the publication, and the
// real composed helper runs the dsh policy and the staged resolution's validation.
// The only fake is the package manager, confined to the fixture root, which records
// its argv, its environment and its store and simulates `--version`, the lockfile-only
// resolution and the frozen install separately. A PATH `npm`/`pnpm`/`npx` sentinel
// fails any case whose code path looks a manager up by PATH or falls back to npm.
//
// Publication fault injection lives in script/test/dsh-project.py, which drives every
// four-file position in-process with a failing os.replace. This suite proves the
// driver end of the same contract: success, a restored failure (status 1) and an
// incomplete rollback (status 3, the real code path: a read-only prefix directory
// makes both the forward write and the restore fail).
//
// Every path handed to a program is absolute and the suite's own temporary root is
// symlink-resolved before anything is staged inside it, because the programs chdir and
// a program that prints a path it retained must print the string this file compares
// against.
//
// Two census rules are stated here because both are whole-run properties and both are
// easy to get wrong in a way that looks green. The case floor compares *executed* cases
// and nothing else: a case counts when its body returns normally, never when it is
// registered, so a skip cannot pay for a case. A filter is not a gate: `-run`, `-skip` and
// `-list` are detected and fail unless AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN
// acknowledges the run is not a gate, because a filtered run cannot report the floor and
// must not look like one that did; and a run that grades no rotation fails outright, which
// is what closes every filter shape this suite does not detect.
package dshpreparelock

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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// partialRunAcknowledgement is the only way to run a subset of this suite.
const partialRunAcknowledgement = "AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN"

// witnessStubVariable replaces the composed helper with a program that exits 0 and does
// nothing. It exists for one claim: every case whose subject is that helper can fail. A
// case that still passes under the stub has no witness, because nothing it asserted was a
// measurement of the program. The cases whose subject runs *before* the helper -- the
// entry point's own prefix, source and contract-dir refusals -- are legitimately green
// here and are witnessed by deleting their rule instead.
//
// It is a knob rather than a case because the claim is about the whole roster at once, in
// a process where every case it covers must be red; a case that made the others red would
// have to re-execute the package, and the case it produced would be a filter that the
// floor cannot grade.
const witnessStubVariable = "AGENT_VM_DSHPREPARELOCK_WITNESS_STUB"

// fixtureDSH and fixturePnpm are the selection and the base pin the committed tiny-dsh
// fixture carries. foreignPnpm is a base manager this layer does not support, staged in
// its own fixture root because the pin belongs to the root, not to a case.
const (
	fixtureDSH  = "0.1.5-rc.2"
	fixturePnpm = "11.11.0"
	foreignPnpm = "12.9.1"
)

// caseFloor is the number of cases one rotation of this package grades. The shell suite
// printed only its web rows and no count at all for the rest, so a deleted case of any
// other kind left no trace.
//
// It is stated twice on purpose: as a floor here and as the roster below. A number alone
// lets a renamed case pass, and a set alone would be a set that defines its own pass if it
// quietly shrank, so a rotation must complete exactly the roster *and* reach this number.
// The shell suite's 54 cases are ported one to one except one duplicate it carried
// (refresh-noop, whose argv and assertions are equal); #226's option-looking prefix is the
// 54th, and five harness controls are the last five: the package's no-skip scan, the control over
// that scan, the control over manager-record binding, the store-recording control and the
// recovery-validation control.
const caseFloor = 60

// roster is every case this package runs, alphabetical. A rotation -- one iteration of
// the whole package -- must complete exactly this set, which is what makes a case that
// stops running red even when -count=2 leaves a cumulative count that looks full.
var roster = []string{
	"TestInstallFailures/install-failure",
	"TestInstallFailures/install-preparation-rollback",
	"TestInstallFailures/install-soft-0",
	"TestInstallFailures/install-soft-1",
	"TestInstallFailures/install-version-mismatch",
	"TestInstallHappyPath/install",
	"TestInstallHappyPath/install-changed",
	"TestInstallLayouts/install-badmap",
	"TestInstallLayouts/install-escape",
	"TestInstallLayouts/install-missing",
	"TestInstallLayouts/install-no-package",
	"TestInstallLayouts/install-private",
	"TestInstallSignals/install-signal",
	"TestInstallSlots/install-missing-contract",
	"TestInstallSlots/install-no-source",
	"TestInstallSlots/install-pnpm-mismatch",
	"TestNoSkipCalls",
	"TestPrepareAuthorization/no-fixture-root",
	"TestPrepareAuthorization/prefix-escape",
	"TestPrepareBaseOwnership/base-pin-missing",
	"TestPrepareBaseOwnership/manager12",
	"TestPrepareBaseOwnership/manifest-manager",
	"TestPrepareBaseOwnership/pnpm-mismatch",
	"TestPrepareCallerConfiguration/caller-config",
	"TestPrepareCallerWords/argv-contract",
	"TestPrepareCallerWords/argv-help",
	"TestPrepareCallerWords/argv-refresh-lock",
	"TestPrepareCallerWords/argv-source",
	"TestPrepareCallerWords/option-looking-prefix",
	"TestPrepareChangedSelection/changed",
	"TestPrepareChangedSelection/changed-moves-retained-snapshot",
	"TestPrepareCommittedBytes/equal-broken-pin",
	"TestPrepareCommittedBytes/equal-missing-pin",
	"TestPrepareCommittedBytes/tampered-workspace",
	"TestPrepareHostCheckout/host-checkout",
	"TestPrepareHostileEnvironment/hostile-env",
	"TestPrepareManagerFailures/manager-failure",
	"TestPrepareManagerFailures/manager-version-mismatch",
	"TestPreparePublication/publication-restored",
	"TestPreparePublication/publication-rollback",
	"TestPrepareRefresh/refresh",
	"TestPrepareRefresh/refresh-changed-selection",
	"TestPrepareRefresh/refresh-drops-changed-metadata",
	"TestPrepareRefresh/refresh-orphan",
	"TestPrepareRefresh/refresh-retains-changed-metadata",
	"TestPrepareRejections/reject-bad-sri",
	"TestPrepareRejections/reject-no-sandbox",
	"TestPrepareRejections/reject-orphan",
	"TestPrepareRejections/reject-peer-wrong",
	"TestPrepareRejections/reject-private-pnpm",
	"TestPrepareReuse/equal",
	"TestPrepareReuse/equal-explicit",
	"TestPrepareSignals/prepare-signal",
	"TestPrepareUsage/argv-version-slot",
	"TestPrepareUsage/bad-version",
	"TestPrepareUsage/usage",
	"TestFactBinding",
	"TestRecoveryValidation",
	"TestSkipScan",
	"TestStoreRecording",
}

// suite is the shared fixture tree and the case census. It is built in TestMain because
// it outlives every case: the two fixture roots, the fake manager and the recipe-contract
// copies are authorized once, as the shell suite authorized them once.
var suite = struct {
	root        string
	bin         string
	cases       string
	tools       string
	tmp         string
	fixtureRoot string
	foreignRoot string
	outside     string
	census      census
}{}

// census counts the cases that ran, one rotation at a time.
//
// A rotation is one iteration of the whole package. `-count=2` runs every case twice in
// one process, and a single cumulative count would let the second iteration pay for a case
// the first one lost, so a name registered twice closes the rotation that just ended and
// grades it before the next one starts.
type census struct {
	mutex      sync.Mutex
	registered map[string]bool
	completed  []string
	graded     int
	rotations  int
	failures   []error
}

// register opens a case. A name seen twice in one process means the previous rotation
// finished: it is graded here, so each iteration answers for itself.
func (c *census) register(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.registered == nil {
		c.registered = map[string]bool{}
	}
	if c.registered[name] {
		c.gradeLocked()
	}
	c.registered[name] = true
}

// complete records a case whose body returned normally. Completion is the only thing that
// counts: test state cannot answer it, because a parent does not inherit a skipped
// subtest's skip, and a registration is not a case.
func (c *census) complete(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.completed = append(c.completed, name)
}

// gradeLocked grades the rotation that just ended and starts the next one.
func (c *census) gradeLocked() {
	c.rotations++
	c.graded = len(c.completed)
	if c.graded < caseFloor {
		c.failures = append(c.failures, fmt.Errorf("executed %d %s (floor %d): a case stopped running",
			c.graded, caseWord(c.graded), caseFloor))
	}
	if missing, unexpected := rosterDiff(c.completed); len(missing) > 0 || len(unexpected) > 0 {
		c.failures = append(c.failures, fmt.Errorf("the cases that ran were not the roster: missing %v, unexpected %v",
			missing, unexpected))
	}
	c.registered = map[string]bool{}
	c.completed = nil
}

// finish grades the last rotation and returns what this process executed, how many
// rotations it saw, and every failure.
//
// A process that graded no rotation at all is a failure, not an empty pass: `-skip '.*'`,
// a renamed test function and any other way to empty the run leave the floor unmeasured,
// and a run that reports `executed 0 cases (floor 55) in 0 rotations` has to be red. The
// floor is only ever a property of a whole rotation, so there is no "nothing to check".
func (c *census) finish() (int, int, []error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if len(c.registered) > 0 {
		c.gradeLocked()
	}
	if c.rotations == 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"no rotation ran: nothing graded %d %s, so the floor was never measured", caseFloor, caseWord(caseFloor)))
	}
	return c.graded, c.rotations, c.failures
}

// rosterDiff is the completed set against the roster, both sorted.
func rosterDiff(completed []string) (missing, unexpected []string) {
	ran := map[string]bool{}
	for _, name := range completed {
		ran[name] = true
	}
	want := map[string]bool{}
	for _, name := range roster {
		want[name] = true
		if !ran[name] {
			missing = append(missing, name)
		}
	}
	for name := range ran {
		if !want[name] {
			unexpected = append(unexpected, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	return missing, unexpected
}

// caseWord keeps the report's grammar from claiming "1 cases".
func caseWord(count int) string {
	if count == 1 {
		return "case"
	}
	return "cases"
}

// rotationWord is caseWord for iterations of the whole package.
func rotationWord(count int) string {
	if count == 1 {
		return "rotation"
	}
	return "rotations"
}

// run is t.Run with this suite's census: the body is one case, and it counts when the
// body returns normally.
func run(t *testing.T, name string, body func(*testing.T)) {
	t.Run(name, func(t *testing.T) {
		suite.census.register(t.Name())
		body(t)
		suite.census.complete(t.Name())
	})
}

// runCase is run for a case that is a whole test.
func runCase(t *testing.T, body func(*testing.T)) {
	suite.census.register(t.Name())
	body(t)
	suite.census.complete(t.Name())
}

// knobs are the per-invocation state the shell suite kept in globals: the fake
// manager's mode, the extra environment one row needs, which fixture root and contract
// directory the invocation is authorized against, and the slots the install hook is
// handed.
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
	pidFile          string
	installedVersion string
	fixtureRoot      string
	contractDir      string
	hostCheckout     bool
	dshSlot          string
	pnpmSlot         string
	softFail         string
}

// caseFixture is one case's own scratch: a prefix copied from the committed tiny-dsh
// fixture, a caller HOME carrying its own npm/pnpm configuration, and the log files the
// fake manager writes.
type caseFixture struct {
	repo       string
	dir        string
	home       string
	prefix     string
	result     string
	managerLog string
	envLog     string
	stageLog   string
	run        knobs
}

// newCase stages one case and registers its cleanup. The layout is the shell's new_case,
// and a repeated run in one process (-count=2) starts from an empty directory rather than
// the previous iteration's leftovers.
func newCase(t *testing.T, name string) *caseFixture {
	t.Helper()
	repository := harness.Repository(t)
	dir := filepath.Join(suite.cases, name)
	prefix := filepath.Join(suite.fixtureRoot, "p-"+name)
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
	c := &caseFixture{
		repo: repository, dir: dir, home: home, prefix: prefix,
		result:     filepath.Join(dir, "result"),
		managerLog: filepath.Join(dir, "manager.log"),
		envLog:     filepath.Join(dir, "manager-env.log"),
		stageLog:   filepath.Join(dir, "stage.log"),
		run:        knobs{layout: "ok", fixtureRoot: suite.fixtureRoot, contractDir: filepath.Join(suite.fixtureRoot, "recipe-contract")},
	}
	for _, log := range []string{c.managerLog, c.envLog, c.stageLog} {
		harness.WriteFile(t, log, nil)
	}
	if left := c.scratchDirs(t); len(left) != 0 {
		t.Fatalf("the fixture root held scratch before this case started: %v", left)
	}
	// The post-run half of the same enumeration is requireNoScratch, or removeScratch for a
	// case that keeps its status-3 material: between the two, the only children the root gains
	// are this invocation's own, which is the identity the store assertion reads.
	t.Cleanup(func() {
		removeTree(t, dir)
		removeTree(t, prefix)
		c.removeScratch(t)
	})
	return c
}

// removeTree removes one fixture tree, opening up what a publication case made read-only.
func removeTree(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatalf("cannot inspect %s: %v", path, err)
	}
	if err := filepath.WalkDir(path, func(entry string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(entry, 0o755)
	}); err != nil {
		t.Fatalf("cannot open up %s: %v", path, err)
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("cannot remove %s: %v", path, err)
	}
}

// requireNoScratch asserts the fixture root holds no invocation scratch: every call
// created one and every outcome but status 3 removed it.
func (c *caseFixture) requireNoScratch(t *testing.T) {
	t.Helper()
	if left := c.scratchDirs(t); len(left) != 0 {
		t.Fatalf("scratch was not cleaned up: %v", left)
	}
}

// scratchDirs lists the invocation scratch directories under the fixture root, which is
// the authorized scratch root: the program names each one `dsh-*`.
func (c *caseFixture) scratchDirs(t *testing.T) []string {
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

// requireRecovery asserts the retained material is enough to restore this prefix: the staged
// project, and an inventory whose every entry names one of this prefix's inputs, whose
// preimage is the committed bytes the case found and whose staged bytes are the bytes that
// input was going to be published as.
//
// Each entry is looked up by destination and matched to the input it names, so entries cannot
// pass by agreeing with themselves: `source` must be the staged path for *that* input, the
// `staged-<i>` copy must carry that input's staged bytes, and `mode` must be the mode the
// destination had before publication -- a recovery that recorded the wrong mode restores the
// wrong permissions, which is a failure this status exists to prevent.
func (c *caseFixture) requireRecovery(t *testing.T, modes map[string]os.FileMode) {
	t.Helper()
	if err := c.recoveryProblem(t, modes); err != nil {
		t.Fatalf("%v", err)
	}
}

// recoveryProblem is requireRecovery as a value, so the corruptions a reviewer can name --
// swapped entries, an invented mode, an empty preimage -- can be staged as a permanent
// control instead of trusted (TestRecoveryValidation).
func (c *caseFixture) recoveryProblem(t *testing.T, modes map[string]os.FileMode) error {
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
		mode, expected := modes[name]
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

// recoveryScratch finds the one retained scratch directory that carries a recovery inventory,
// and the staged project beside it.
func (c *caseFixture) readRecovery(t *testing.T) (string, string, []recoveryInventory, error) {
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

// prefixModes is the committed inputs' modes before a case publishes anything, which is what
// the recovery must be able to restore.
func (c *caseFixture) prefixModes(t *testing.T) map[string]os.FileMode {
	t.Helper()
	modes := make(map[string]os.FileMode, len(reviewedInputs))
	for _, name := range reviewedInputs {
		info, err := os.Lstat(filepath.Join(c.prefix, name))
		if err != nil {
			t.Fatalf("cannot stat %s: %v", name, err)
		}
		modes[name] = info.Mode()
	}
	return modes
}

// removeScratch removes the scratch a status-3 case deliberately retained.
func (c *caseFixture) removeScratch(t *testing.T) {
	t.Helper()
	for _, directory := range c.scratchDirs(t) {
		removeTree(t, directory)
	}
}

// managerCalls is the fake manager's own record of the argv it was started with. It is manager
// evidence, so it validates the record first.
func (c *caseFixture) managerCalls(t *testing.T) string {
	t.Helper()
	c.validate(t)
	return string(harness.ReadFile(t, c.managerLog))
}

// rawManagerLines is the argv record without validation, for the validator itself.
func (c *caseFixture) rawManagerLines(t *testing.T) []string {
	t.Helper()
	record := strings.TrimRight(string(harness.ReadFile(t, c.managerLog)), "\n")
	if record == "" {
		return nil
	}
	return strings.Split(record, "\n")
}

// requireManagerCalls asserts the exact sequence of manager invocations. An empty
// expectation is how a row proves it started no manager at all.
func (c *caseFixture) requireManagerCalls(t *testing.T, want string) {
	t.Helper()
	if actual := c.managerCalls(t); actual != want {
		t.Fatalf("unexpected manager calls:\n--- expected\n%s\n--- actual\n%s", want, actual)
	}
}

// managerLines is the recorded argv, one call per line.
func (c *caseFixture) managerLines(t *testing.T) []string {
	t.Helper()
	c.validate(t)
	return c.rawManagerLines(t)
}

// requireSeed asserts the single resolution's own record: the staged lock's dsh
// selection when one was staged, `none` when the resolution started without it. An empty
// expectation means no resolution ran.
func (c *caseFixture) requireSeed(t *testing.T, want string) {
	t.Helper()
	c.validate(t)
	// The fake manager writes one line, so the record is compared the way `$(cat)` read it.
	if actual := strings.TrimSpace(string(harness.ReadFile(t, c.stageLog))); actual != want {
		t.Fatalf("resolver seed: expected %q, got %q", want, actual)
	}
}

// requireTwoManagerCalls asserts the identity check followed by exactly one envelope call
// and returns the second line: every case about a manager-driven outcome is that shape.
func (c *caseFixture) requireTwoManagerCalls(t *testing.T) string {
	t.Helper()
	lines := c.managerLines(t)
	if len(lines) != 2 {
		t.Fatalf("exactly two manager calls expected, got %d:\n%s", len(lines), c.managerCalls(t))
	}
	if lines[0] != identityCall {
		t.Fatalf("the first manager call must be the identity check, got %q", lines[0])
	}
	return lines[1]
}

// identityCall is the argv of the base-manager identity check: the policy flags are part
// of the check, not only of the resolution, so an ambient pnpmfile or registry cannot
// influence it.
const identityCall = "--version --pm-on-fail=error --config.update-notifier=false" +
	" --ignore-pnpmfile --registry=https://registry.npmjs.org/"

// resolutionFlags are the flags the lockfile-only resolution must carry. The scratch
// directory name is random, so the store is checked separately by requireResolutionFlags.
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

// requireResolutionFlags asserts the second call is the unseeded lockfile-only
// resolution, with the policy flags and an invocation-private store.
func (c *caseFixture) requireResolutionFlags(t *testing.T) {
	t.Helper()
	line := c.requireTwoManagerCalls(t)
	for _, flag := range resolutionFlags {
		if !strings.Contains(line, " "+flag) {
			t.Fatalf("manager call missing %s: %s", flag, line)
		}
	}
	if strings.Contains(line, "--prod ") {
		t.Fatalf("the resolution must not be a production install: %s", line)
	}
	c.requirePrivateStore(t, storeCall)
}

// requireFrozenInstallFlags asserts the second call is the frozen production install.
func (c *caseFixture) requireFrozenInstallFlags(t *testing.T) {
	t.Helper()
	line := c.requireTwoManagerCalls(t)
	if !strings.HasPrefix(line, "install --prod --frozen-lockfile ") {
		t.Fatalf("not a frozen production install: %s", line)
	}
	for _, flag := range frozenInstallFlags {
		if !strings.Contains(line, " "+flag) {
			t.Fatalf("install call missing %s: %s", flag, line)
		}
	}
	if strings.Contains(line, "--no-optional") {
		t.Fatalf("install must retain optionals: %s", line)
	}
	c.requirePrivateStore(t, storeCall)
}

// requirePrivateStore asserts the store the *manager* says it would use is this invocation's
// own. The block it reads is the one the manager writes for that call, and checkManagerState has
// already refused a record whose blocks do not match its invocations.
func (c *caseFixture) requirePrivateStore(t *testing.T, call int) {
	t.Helper()
	blocks := c.callBlocks(t)
	if call >= len(blocks) {
		t.Fatalf("the manager recorded %d calls, and the store-bearing one is %d", len(blocks), call+1)
	}
	if err := storeProblem(blockFacts(blocks[call], c.run.fixtureRoot)); err != nil {
		t.Fatalf("manager call %d: %v", call+1, err)
	}
}

// storeFacts is everything the store assertion is allowed to know, read from one block.
type storeFacts struct {
	scratches       []string // the entries the invocation created, as spelled
	resolved        []string // the same entries resolved, or "<symlink>" for a link
	home            string
	homeReal        string
	homeLink        string
	store           string
	storeLink       string
	storeParentReal string
	root            string
}

// storeCall is the envelope call: the identity check runs first and takes no store, and the
// resolution or install after it is the call whose private store is the claim.
const storeCall = 1

// missingStoreValue is what the manager records when the last `--store-dir` it was handed had no
// value: a manager refuses that option rather than keeping the one before it.
const missingStoreValue = "<missing --store-dir value>"

// storeProblem is the whole of what "this invocation's own store" means, as a value: the one
// scratch the invocation created, the HOME and store the manager was given both as spelled and
// as resolved, and the root the scratch lives under.
//
// The spelling comparisons are exact, not cleaned: a normalised spelling (`<scratch>/./home`) is
// a different spelling, and comparing the resolution instead would accept it -- which is why the
// two rules are separate statements with separate diagnostics.
func storeProblem(facts storeFacts) error {
	switch {
	case len(facts.scratches) == 0:
		return fmt.Errorf("the invocation created no scratch under %s when the manager ran", facts.root)
	case len(facts.scratches) > 1:
		return fmt.Errorf("the fixture root held %d invocation scratches when the manager ran, so this call's own scratch is ambiguous: %v",
			len(facts.scratches), facts.scratches)
	}
	spelling, resolved := facts.scratches[0], facts.resolved[0]
	if resolved == "<symlink>" {
		return fmt.Errorf("the invocation's scratch is a symlink, so the manager would work in a directory this invocation does not own: %s", spelling)
	}
	if !strings.HasPrefix(spelling+"/", facts.root+"/dsh-") {
		return fmt.Errorf("the invocation's scratch %s is not a scratch under %s", spelling, facts.root)
	}
	if !strings.HasPrefix(resolved+"/", facts.root+"/dsh-") {
		return fmt.Errorf("the invocation's scratch %s resolves to %s, which is not a scratch under %s", spelling, resolved, facts.root)
	}
	if facts.home != filepath.Join(spelling, "home") {
		return fmt.Errorf("the manager's HOME is spelled %q, and this invocation's private HOME is spelled %q",
			facts.home, filepath.Join(spelling, "home"))
	}
	if facts.homeLink != "no" {
		return fmt.Errorf("the manager's HOME is a symlink, so its private state is somewhere else: %s", facts.home)
	}
	if filepath.Clean(facts.homeReal) != filepath.Join(resolved, "home") {
		return fmt.Errorf("the manager's HOME resolves to %q, which is not this invocation's private HOME %q",
			facts.homeReal, filepath.Join(resolved, "home"))
	}
	if facts.store == "" {
		return fmt.Errorf("the manager saw no --store-dir, so it would use a caller or image cache")
	}
	if facts.store == missingStoreValue {
		return fmt.Errorf("the manager was handed a --store-dir with no value, which a manager refuses")
	}
	if facts.store != filepath.Join(spelling, "store") {
		return fmt.Errorf("the manager's store is spelled %q, and this invocation's own store is spelled %q",
			facts.store, filepath.Join(spelling, "store"))
	}
	if facts.storeLink != "no" {
		return fmt.Errorf("the manager's store is a symlink, so the bytes would land outside this invocation's scratch: %s", facts.store)
	}
	if filepath.Clean(facts.storeParentReal) != resolved {
		return fmt.Errorf("the manager's store resolves to %q, which is not this invocation's own store %q",
			facts.storeParentReal, filepath.Join(resolved, "store"))
	}
	return nil
}

// managerStateDirs are the six private-state directories every manager call is handed, by the
// variable the driver exports and the directory name inside the invocation's scratch.
//
// The coupling to the product's layout is deliberate and stated once: `processEnvironment` in
// `internal/dsh/manager.go` names these six and the directories under the invocation's work, so a
// rename there must change this table -- and if only one side changes, the diagnostic names the
// variable and both paths.
var managerStateDirs = []struct{ variable, directory string }{
	{"HOME", "home"},
	{"XDG_CONFIG_HOME", "config"},
	{"XDG_CACHE_HOME", "cache"},
	{"XDG_DATA_HOME", "data"},
	{"XDG_STATE_HOME", "state"},
	{"TMPDIR", "tmp"},
}

// callBlock is one manager invocation's recorded environment and facts. The manager writes the
// block when the invocation ends, so its facts are inside the call that produced them and the
// terminator can never arrive before them.
type callBlock struct {
	index  int
	values map[string]string
	facts  map[string]string
}

// callBlocks is the only way a row reads manager evidence, and it validates that evidence first.
func (c *caseFixture) callBlocks(t *testing.T) []callBlock {
	t.Helper()
	return c.validate(t)
}

// validate parses the record, requires one block per invocation, and checks every call's private
// state and store. Every accessor a row can call runs it, so a row cannot obtain manager evidence
// whose validation has not run: `managerCalls`, `managerLines`, `recordedEnv`, `recordedEnvValues`,
// `callFacts`, `installCall`, `requireSeed` and `requireManagerCalls` all go through here, and so do
// `runEntry` and `startEntry`.
func (c *caseFixture) validate(t *testing.T) []callBlock {
	t.Helper()
	c.settle(t)
	blocks, err := parseCallBlocks(c.envLog)
	if err != nil {
		t.Fatalf("%v", err)
	}
	invocations := len(c.rawManagerLines(t))
	if invocations != len(blocks) {
		t.Fatalf("the manager ran %d time(s) and recorded %d environment block(s): %s",
			invocations, len(blocks), blockShortfall(invocations, len(blocks)))
	}
	for _, block := range blocks {
		facts := blockFacts(block, c.run.fixtureRoot)
		if len(facts.scratches) != 1 {
			t.Fatalf("call %d saw %d invocation scratches, and its private state is one invocation's: %v",
				block.index, len(facts.scratches), facts.scratches)
		}
		links, reals := statePairs(t, block)
		for _, state := range managerStateDirs {
			value := block.values[state.variable]
			expected := filepath.Join(facts.scratches[0], state.directory)
			if value != expected {
				t.Fatalf("call %d: %s is %q, and this invocation's private %s is %q",
					block.index, state.variable, value, state.variable, expected)
			}
			if links[state.variable] != "no" {
				t.Fatalf("call %d: %s is a symlink, so the bytes would land outside this invocation's scratch: %s",
					block.index, state.variable, value)
			}
			if reals[state.variable] != filepath.Join(facts.resolved[0], state.directory) {
				t.Fatalf("call %d: %s resolves to %q, which is not this invocation's private %s %q",
					block.index, state.variable, reals[state.variable], state.variable,
					filepath.Join(facts.resolved[0], state.directory))
			}
		}
		// Only the envelope call carries a store: the identity check runs before it and takes
		// none, which is the product's own order. The envelope call is the last one.
		if block.index == len(blocks) && len(blocks) > 1 {
			if err := storeProblem(facts); err != nil {
				t.Fatalf("call %d: %v", block.index, err)
			}
		}
	}
	return blocks
}

// recordSettle bounds the wait for a killed manager to finish writing the block it writes on its
// way out. A manager that survives the hook for a moment is normal -- the envelope TERMs its group
// and the hook exits at once -- so reading the record without this wait would report a shortfall
// that is only a race. The wait is bounded, and a record that never completes still fails.
const recordSettle = 5 * time.Second

// settle waits, bounded, for the record to catch up with the invocations.
func (c *caseFixture) settle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(recordSettle)
	for time.Now().Before(deadline) {
		blocks, err := parseCallBlocks(c.envLog)
		if err == nil && len(blocks) == len(c.rawManagerLines(t)) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// parseCallBlocks reads the record as a value: one terminated block per invocation, no line
// outside a block, and a fact block that names the call whose window it appears in -- after that
// call started and before the next one did. One fact block per call, and one value per key.
func parseCallBlocks(path string) ([]callBlock, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var blocks []callBlock
	var current *callBlock
	var facts *callBlock
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("the manager recorded a line with no value: %q", line)
		}
		switch name {
		case "call":
			if current != nil {
				return nil, fmt.Errorf("call %s started before call %d ended", value, current.index)
			}
			if facts != nil {
				return nil, fmt.Errorf("call %s started before the fact block for call %d ended", value, facts.index)
			}
			index, err := recordIndex(value)
			if err != nil {
				return nil, err
			}
			current = &callBlock{index: index, values: map[string]string{}}
		case "call-end":
			if current == nil {
				return nil, fmt.Errorf("a call-end marker with no call started: %q", line)
			}
			if end, err := recordIndex(value); err != nil || end != current.index {
				return nil, fmt.Errorf("call %d ended as call %s", current.index, value)
			}
			blocks = append(blocks, *current)
			current = nil
		case "fact-call":
			if facts != nil {
				return nil, fmt.Errorf("a fact block started before the one for call %d ended", facts.index)
			}
			owner, err := recordIndex(value)
			if err != nil {
				return nil, err
			}
			// The window: the call must have started and ended, and the next call must not
			// have started. A fact recorded outside its call's window could not have been
			// produced by it, so it is refused rather than attributed to a neighbour.
			ended := len(blocks)
			if ended == 0 || blocks[ended-1].index != owner {
				return nil, fmt.Errorf("a fact block names call %d, whose window is not open", owner)
			}
			if current != nil {
				return nil, fmt.Errorf("a fact block names call %d while call %d has not ended", owner, current.index)
			}
			if blocks[ended-1].facts != nil {
				return nil, fmt.Errorf("call %d recorded two fact blocks, and a call has one", owner)
			}
			facts = &blocks[ended-1]
			facts.facts = map[string]string{}
		case "fact-end":
			if facts == nil {
				return nil, fmt.Errorf("a fact-end marker with no fact block started: %q", line)
			}
			if end, err := recordIndex(value); err != nil || end != facts.index {
				return nil, fmt.Errorf("the fact block for call %d ended as call %s", facts.index, value)
			}
			facts = nil
		default:
			switch {
			case current != nil:
				if _, twice := current.values[name]; twice {
					return nil, fmt.Errorf("call %d recorded %s twice, and a call records it once",
						current.index, name)
				}
				current.values[name] = value
			case facts != nil:
				if _, twice := facts.facts[name]; twice {
					return nil, fmt.Errorf("call %d recorded the fact %s twice", facts.index, name)
				}
				facts.facts[name] = value
			default:
				return nil, fmt.Errorf("the manager recorded %q outside any call block", line)
			}
		}
	}
	if current != nil {
		return nil, fmt.Errorf("call %d was never terminated, so its environment is incomplete", current.index)
	}
	if facts != nil {
		return nil, fmt.Errorf("the fact block for call %d was never terminated", facts.index)
	}
	for index, block := range blocks {
		if block.index != index+1 {
			return nil, fmt.Errorf("the recorded call blocks are not contiguous: block %d says call %d", index+1, block.index)
		}
	}
	return blocks, nil
}

// blockShortfall names how a record and its invocations disagree, in words: a diagnostic that
// says "-1 call(s) would never be checked" is a defect of its own.
func blockShortfall(invocations, recorded int) string {
	switch {
	case recorded < invocations:
		return fmt.Sprintf("%d call(s) were never checked", invocations-recorded)
	case recorded > invocations:
		return fmt.Sprintf("%d surplus block(s), and the manager records one block per invocation", recorded-invocations)
	default:
		return "the counts agree"
	}
}

// recordIndex reads one call marker.
func recordIndex(value string) (int, error) {
	index, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("the manager recorded a marker that is not a call index: %q", value)
	}
	return index, nil
}

// statePairs reads the per-variable link and resolution records of one block.
func statePairs(t *testing.T, block callBlock) (links, reals map[string]string) {
	t.Helper()
	read := func(key string) map[string]string {
		pairs := map[string]string{}
		for _, entry := range strings.Fields(block.values[key]) {
			name, value, found := strings.Cut(entry, "=")
			if !found {
				t.Fatalf("call %d recorded an unreadable %s entry: %q", block.index, key, entry)
			}
			pairs[name] = value
		}
		return pairs
	}
	return read("state-links"), read("state-reals")
}

// blockFacts is one block as the store assertion reads it.
func blockFacts(block callBlock, root string) storeFacts {
	return storeFacts{
		scratches:       strings.Fields(block.values["scratches"]),
		resolved:        strings.Fields(block.values["scratch-reals"]),
		home:            block.values["HOME"],
		homeReal:        block.values["home-real"],
		homeLink:        block.values["home-link"],
		store:           block.values["effective-store"],
		storeLink:       block.values["store-link"],
		storeParentReal: block.values["store-parent-real"],
		root:            root,
	}
}

// recordedEnv is the first recorded value of one manager environment key.
func (c *caseFixture) recordedEnv(t *testing.T, key string) string {
	t.Helper()
	values := c.recordedEnvValues(t, key)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// installCall is the index of the call that ran the frozen install: the argv log has one line per
// call, so the block whose argv names `install --prod` is the one whose facts the layout rows read.
func (c *caseFixture) installCall(t *testing.T) int {
	t.Helper()
	c.validate(t)
	for index, line := range c.managerLines(t) {
		if strings.HasPrefix(line, "install --prod ") {
			return index
		}
	}
	t.Fatalf("no manager call was a frozen install: %s", c.managerCalls(t))
	return 0
}

// callValue is one value of the given call's environment block -- its working directory, its
// scratch, its private state -- read from that call only.
func (c *caseFixture) callValue(t *testing.T, call int, key string) string {
	t.Helper()
	blocks := c.validate(t)
	if call >= len(blocks) {
		t.Fatalf("the manager recorded %d calls, and %s belongs to call %d", len(blocks), key, call+1)
	}
	value, recorded := blocks[call].values[key]
	if !recorded {
		t.Fatalf("call %d recorded no %s", call+1, key)
	}
	return value
}

// callFacts is one fact the given call recorded, read from that call's own fact block: a fact
// cannot be read from a neighbouring call, which is what "the last line in the log" allowed.
func (c *caseFixture) callFacts(t *testing.T, call int, key string) string {
	t.Helper()
	blocks := c.validate(t)
	if call >= len(blocks) {
		t.Fatalf("the manager recorded %d calls, and fact %s belongs to call %d", len(blocks), key, call+1)
	}
	value, recorded := blocks[call].facts[key]
	if !recorded {
		t.Fatalf("call %d recorded no %s", call+1, key)
	}
	return value
}

// recordedEnvValues is every recorded value of one key, one per manager call: the fake
// appends one block per invocation, so a call whose environment differs cannot hide behind
// the first one.
func (c *caseFixture) recordedEnvValues(t *testing.T, key string) []string {
	t.Helper()
	c.validate(t)
	var values []string
	for _, line := range strings.Split(string(harness.ReadFile(t, c.envLog)), "\n") {
		if value, found := strings.CutPrefix(line, key+"="); found {
			values = append(values, value)
		}
	}
	return values
}

// requirePrefixUnchanged asserts the four committed inputs are the bytes the case found.
func (c *caseFixture) requirePrefixUnchanged(t *testing.T, before string) {
	t.Helper()
	if now := c.prefixDigest(t); now != before {
		t.Fatalf("committed inputs changed:\n--- before\n%s\n--- after\n%s", before, now)
	}
}

// prefixDigest is `sha256sum` over the four committed inputs, in the order a reader
// compares them.
func (c *caseFixture) prefixDigest(t *testing.T) string {
	t.Helper()
	return c.digest(t, c.prefix, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"})
}

// digest is one `sha256sum` invocation, in the digest file's own format.
func (c *caseFixture) digest(t *testing.T, directory string, names []string) string {
	t.Helper()
	result := harness.Run(t, harness.Spec{
		Argv:  append([]string{"sha256sum"}, names...),
		Dir:   directory,
		Clean: true,
		Env:   map[string]string{"PATH": suite.tools + ":/usr/bin:/bin"},
	})
	result.RequireStatus(t, 0)
	return result.Stdout
}

// pinInputs re-pins the prefix after a case rewrote the lock by hand, exactly as the
// reviewed-input rule expects a changed lock to be pinned.
func (c *caseFixture) pinInputs(t *testing.T) {
	t.Helper()
	harness.WriteFile(t, filepath.Join(c.prefix, "pnpm-inputs.sha256"),
		[]byte(c.digest(t, c.prefix, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"})))
}

// rewritePrefixLock applies a jq filter to the committed lock and re-pins the prefix.
func (c *caseFixture) rewritePrefixLock(t *testing.T, filter string) {
	t.Helper()
	c.jqFilter(t, filter, filepath.Join(c.prefix, "pnpm-lock.yaml"), filepath.Join(c.prefix, "pnpm-lock.yaml"))
	c.pinInputs(t)
}

// writeResult stages the graph a resolution returns, from one committed fixture.
func (c *caseFixture) writeResult(t *testing.T, source, filter string) {
	t.Helper()
	fixture := filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", source)
	harness.CopyFile(t, filepath.Join(fixture, "package.json"), filepath.Join(c.result, "package.json"))
	c.jqFilter(t, filter, filepath.Join(fixture, "pnpm-lock.yaml"), filepath.Join(c.result, "pnpm-lock.yaml"))
	c.run.result = c.result
}

// writeResultFromPrefix stages a resolution that reproduces the committed graph with one
// upstream change: the manager keeps every locked version and records today's registry
// metadata.
func (c *caseFixture) writeResultFromPrefix(t *testing.T, filter string) {
	t.Helper()
	harness.CopyFile(t, filepath.Join(c.prefix, "package.json"), filepath.Join(c.result, "package.json"))
	c.jqFilter(t, filter, filepath.Join(c.prefix, "pnpm-lock.yaml"), filepath.Join(c.result, "pnpm-lock.yaml"))
	c.run.result = c.result
}

// jqFilter rewrites one lock with the fixture's own filter. The filters are the fixture's
// data: restating them as Go JSON edits would be a second statement of the graph these
// cases are about.
func (c *caseFixture) jqFilter(t *testing.T, filter, source, destination string) {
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

// prepareEnv is the environment every preparation invocation starts from, exactly as the
// shell's `env -i` named it.
func (c *caseFixture) prepareEnv() map[string]string {
	env := map[string]string{
		"PATH":                       suite.bin + ":" + suite.tools + ":/usr/bin:/bin",
		"HOME":                       c.home,
		"TMPDIR":                     filepath.Join(c.dir, "tmp"),
		"AGENT_VM_FIXTURE_ROOT":      c.run.fixtureRoot,
		"AGENT_VM_FIXTURE_PNPM":      filepath.Join(suite.fixtureRoot, "pnpm-fake"),
		"AGENT_VM_CONTRACT_DIR":      c.run.contractDir,
		"AGENT_VM_FIXTURE_BASE_PNPM": "",
		"STUB_LOG":                   c.managerLog,
		"STUB_ENV_LOG":               c.envLog,
		"STUB_STAGE_LOG":             c.stageLog,
		"STUB_RESULT":                c.run.result,
		"STUB_LAYOUT":                c.run.layout,
		"STUB_FAIL_LOCK":             yesNo(c.run.failLock),
		"STUB_FAIL_INSTALL":          yesNo(c.run.failInstall),
		"STUB_FAIL_VERSION":          yesNo(c.run.failVersion),
		"STUB_VERSION":               c.run.managerVersion,
		"STUB_MUTATE_PREFIX":         yesNo(c.run.mutatePrefix),
		"STUB_SLEEP":                 c.run.sleep,
		"STUB_SLEEP_LOCK":            c.run.sleepLock,
		"STUB_PID_FILE":              c.run.pidFile,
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
		env[name] = value
	}
	return env
}

// installEnv is the install hook's environment. Every container slot is a variable here
// because install-dsh.sh is the only place the image's environment is read.
func (c *caseFixture) installEnv() map[string]string {
	env := map[string]string{
		"PATH":                    suite.bin + ":" + suite.tools + ":/usr/bin:/bin",
		"HOME":                    c.home,
		"TMPDIR":                  filepath.Join(c.dir, "tmp"),
		"AGENT_VM_FIXTURE_ROOT":   c.run.fixtureRoot,
		"AGENT_VM_FIXTURE_PNPM":   filepath.Join(suite.fixtureRoot, "pnpm-fake"),
		"AGENT_VM_CONTRACT_DIR":   c.run.contractDir,
		"AGENT_VM_DSH_SOURCE_DIR": filepath.Join(c.repo, "images", "tools", "dsh"),
		"AGENT_VM_DSH_PREFIX":     c.prefix,
		"AGENT_VM_DSH_COMMAND":    c.prefix + ".dsh",
		"AGENT_VM_VERSION_DSH":    c.run.dshSlot,
		"AGENT_VM_VERSION_PNPM":   c.run.pnpmSlot,
		"AGENT_INSTALL_SOFT_FAIL": c.run.softFail,
		"STUB_LOG":                c.managerLog,
		"STUB_ENV_LOG":            c.envLog,
		"STUB_STAGE_LOG":          c.stageLog,
		"STUB_RESULT":             c.run.result,
		"STUB_LAYOUT":             c.run.layout,
		"STUB_FAIL_LOCK":          yesNo(c.run.failLock),
		"STUB_FAIL_INSTALL":       yesNo(c.run.failInstall),
		"STUB_FAIL_VERSION":       yesNo(c.run.failVersion),
		"STUB_VERSION":            c.run.managerVersion,
		"STUB_SLEEP":              c.run.sleep,
		"STUB_SLEEP_LOCK":         c.run.sleepLock,
		"STUB_PID_FILE":           c.run.pidFile,
		"STUB_INSTALLED_VERSION":  c.run.installedVersion,
		"STUB_PREFIX":             c.prefix,
		"STUB_OUTSIDE":            suite.outside,
	}
	for name, value := range c.run.env {
		env[name] = value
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
func (c *caseFixture) prepareSpec(words ...string) harness.Spec {
	return c.prepareSpecFor(c.prefix, words...)
}

// prepareSpecFor is prepareSpec against an explicit prefix, for the rows whose subject is
// the prefix slot itself.
func (c *caseFixture) prepareSpecFor(prefix string, words ...string) harness.Spec {
	argv := append([]string{"sh", filepath.Join(c.repo, "images", "tools", "dsh", "prepare-lock.sh"), prefix}, words...)
	return harness.Spec{Argv: argv, Dir: c.repo, Clean: true, Env: c.prepareEnv()}
}

// installSpec is one `install-dsh.sh` invocation: the hook reads only the environment.
func (c *caseFixture) installSpec() harness.Spec {
	return harness.Spec{
		Argv:  []string{"sh", filepath.Join(c.repo, "images", "tools", "dsh", "install-dsh.sh")},
		Dir:   c.repo,
		Clean: true,
		Env:   c.installEnv(),
	}
}

// entry is a shipped entry point that is still running. Its Wait is the only way to collect its
// result, and that is where the manager calls it made are checked: a row cannot see a success it
// never had checked, and a killed or failed call is checked on the way out too.
type entry struct {
	process *harness.Process
	fixture *caseFixture
}

// Signal sends one signal to the entry point.
func (e *entry) Signal(signal os.Signal) { e.process.Signal(signal) }

// Pid is the entry point's process id.
func (e *entry) Pid() int { return e.process.Pid() }

// Running reports whether the entry point is still running.
func (e *entry) Running() bool { return e.process.Running() }

// Wait collects the child's result and checks every manager call it made.
func (e *entry) Wait(t *testing.T) harness.Result {
	t.Helper()
	result := e.process.Wait(t)
	e.fixture.validate(t)
	return result
}

// runEntry runs a shipped entry point and checks every manager call it made.
//
// The check is part of the act, not a step a caller remembers, because forgetting it is not
// visible from a green run (review, rounds 7, 8 and 9). What makes it impossible to forget is the
// accessor funnel in `validate`: every function that returns manager evidence calls it first.
func (c *caseFixture) runEntry(t *testing.T, spec harness.Spec) harness.Result {
	t.Helper()
	result := harness.Run(t, spec)
	c.validate(t)
	return result
}

// startEntry starts a shipped entry point and returns it still running; its Wait checks.
func (c *caseFixture) startEntry(t *testing.T, spec harness.Spec) *entry {
	t.Helper()
	return &entry{process: harness.Start(t, spec), fixture: c}
}

// runFixture drives the fake manager itself, for the controls over the store rules. It is not a
// product invocation, so there is no product state to check: the states it is handed are the
// subject. Its shape is fixed here -- one argv, one HOME, one record file, under the fixture root
// this case owns -- so a caller cannot hand it an arbitrary process.
func (c *caseFixture) runFixture(t *testing.T, argv []string, home, record string) {
	t.Helper()
	harness.Run(t, harness.Spec{
		Argv:  append([]string{filepath.Join(c.run.fixtureRoot, "pnpm-fake")}, argv...),
		Dir:   t.TempDir(),
		Clean: true,
		Env: map[string]string{
			"PATH":                  suite.tools + ":/usr/bin:/bin",
			"STUB_ENV_LOG":          record,
			"AGENT_VM_FIXTURE_ROOT": c.run.fixtureRoot,
			"HOME":                  home,
		},
	})
}

// prepare drives the preparation entry point as a child process.
func (c *caseFixture) prepare(t *testing.T, words ...string) harness.Result {
	t.Helper()
	return c.runEntry(t, c.prepareSpec(words...))
}

// prepareWithPrefix drives the entry point with an explicit prefix argument.
func (c *caseFixture) prepareWithPrefix(t *testing.T, prefix string, words ...string) harness.Result {
	t.Helper()
	return c.runEntry(t, c.prepareSpecFor(prefix, words...))
}

// startPrepare starts the preparation entry point and returns it still running.
func (c *caseFixture) startPrepare(t *testing.T, words ...string) *entry {
	t.Helper()
	return c.startEntry(t, c.prepareSpec(words...))
}

// install drives the owning install hook as a child process.
func (c *caseFixture) install(t *testing.T) harness.Result {
	t.Helper()
	return c.runEntry(t, c.installSpec())
}

// startInstall starts the install hook and returns it still running.
func (c *caseFixture) startInstall(t *testing.T) *entry {
	t.Helper()
	return c.startEntry(t, c.installSpec())
}

// requireAbsent asserts the path itself is absent. Reading a file cannot tell a missing
// artefact from an empty one, so absence is a statement about the path.
func requireAbsent(t *testing.T, path, what string) {
	t.Helper()
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		t.Fatalf("%s: %s exists", what, path)
	case !os.IsNotExist(err):
		t.Fatalf("cannot stat %s: %v", path, err)
	}
}

// requireContains fails when the combined output does not carry needle. The shell merged
// the two streams, and a diagnostic's stream is not what these cases are about.
func requireContains(t *testing.T, result harness.Result, needle string) {
	t.Helper()
	if !strings.Contains(result.Stdout+result.Stderr, needle) {
		t.Fatalf("expected the output to carry %q\n%s", needle, result.Report())
	}
}

// requireNoOutputContains is a row's negative half: a word that must not appear.
func requireNoOutputContains(t *testing.T, result harness.Result, needle, why string) {
	t.Helper()
	if strings.Contains(result.Stdout+result.Stderr, needle) {
		t.Fatalf("%s\n%s", why, result.Report())
	}
}

// waitForFile waits for one record a running child is supposed to produce, and fails when
// the child finishes first: the absence is then a statement about the child, not the wait.
func waitForFile(t *testing.T, process *entry, path string, bound time.Duration) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		if !process.Running() {
			t.Fatalf("%s never appeared and the child had already finished, so this case interrupted nothing", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never appeared within %s", path, bound)
}

// homeDigest is the caller HOME's bytes, so a case can prove the hook never wrote to it.
func homeDigest(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		body := harness.ReadFile(t, path)
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		lines = append(lines, harness.SHA256Hex(body)+"  "+filepath.ToSlash(relative))
		return nil
	})
	if err != nil {
		t.Fatalf("cannot walk %s: %v", root, err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// mkdir creates one directory a case stages into.
func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", path, err)
	}
}

// appendFile adds bytes to a committed input without re-pinning it, which is what
// "drifted bytes" means to the reviewed-input check.
func appendFile(t *testing.T, path, body string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("cannot open %s: %v", path, err)
	}
	if _, err := file.WriteString(body); err != nil {
		t.Fatalf("cannot append to %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("cannot close %s: %v", path, err)
	}
}

// removeFile deletes one fixture file a case has to take away.
func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("cannot remove %s: %v", path, err)
	}
}

// renameFile moves one fixture file aside.
func renameFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("cannot rename %s: %v", from, err)
	}
}

// chmod sets one mode, which is how the publication rows make a write fail.
func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("cannot set the mode of %s: %v", path, err)
	}
}

// stageForeignRoot points this case at the fixture root whose base pin this layer does not
// support. The pin belongs to the root, so the prefix, the contract copy and the scratch
// root move with it.
func (c *caseFixture) stageForeignRoot(t *testing.T, name string) {
	t.Helper()
	c.run.fixtureRoot = suite.foreignRoot
	c.run.contractDir = filepath.Join(suite.foreignRoot, "recipe-contract")
	c.prefix = filepath.Join(suite.foreignRoot, name)
	mkdir(t, c.prefix)
	harness.CopyFiles(t, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh"), c.prefix)
	t.Cleanup(func() { removeTree(t, c.prefix) })
}

// manifestSelection is the committed manifest's dsh selection.
func manifestSelection(t *testing.T, prefix string) string {
	t.Helper()
	return jsonField(t, filepath.Join(prefix, "package.json"), `.dependencies["@deepseek-ai/dsh"]`)
}

// jsonField reads one value out of a fixture document.
func jsonField(t *testing.T, path, filter string) string {
	t.Helper()
	return jqValue(t, filter, path)
}

// lockValue reads one value out of the published lock. `// empty` is not appended, so a
// caller that asserts absence compares against the empty string deliberately.
func lockValue(t *testing.T, prefix, filter string) string {
	t.Helper()
	return jqValue(t, filter+" // empty", filepath.Join(prefix, "pnpm-lock.yaml"))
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

// requireManagerGone asserts the resolver this case signalled is no longer running. A pid
// file is the only live evidence the fake manager leaves, and a resolver that outlived the
// hook would rewrite the staged graph after the caller removed it.
func (c *caseFixture) requireManagerGone(t *testing.T) {
	t.Helper()
	body := strings.TrimSpace(string(harness.ReadFile(t, c.run.pidFile)))
	if body == "" {
		t.Fatalf("the manager recorded no pid")
	}
	pid := 0
	if _, err := fmt.Sscanf(body, "%d", &pid); err != nil || pid <= 1 {
		t.Fatalf("the recorded manager pid %q is not a usable pid", body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, syscall.Signal(0)); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("the resolver survived the signal: pid %d is still running", pid)
}

// requireStatus is every "this must fail" row's first assertion, with the status named.
func requireStatus(t *testing.T, result harness.Result, want int, why string) {
	t.Helper()
	if result.Status != want {
		t.Fatalf("%s: status %d, want %d\n%s", why, result.Status, want, result.Report())
	}
}

// requireFailure asserts a nonzero status: the shape every refusal row starts with.
func requireFailure(t *testing.T, result harness.Result, why string) {
	t.Helper()
	if result.Status == 0 {
		t.Fatalf("%s\n%s", why, result.Report())
	}
}

// requireSuccess asserts the status a happy-path row needs.
func requireSuccess(t *testing.T, result harness.Result, why string) {
	t.Helper()
	if result.Status != 0 {
		t.Fatalf("%s\n%s", why, result.Report())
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
