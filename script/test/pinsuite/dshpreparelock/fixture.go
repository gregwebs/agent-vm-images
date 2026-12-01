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
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
// 54th, and two harness controls are the last two: the package's no-skip scan and the
// store-argument control.
const caseFloor = 56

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
	"TestInstallLayouts/install-private",
	"TestInstallSignals/install-signal",
	"TestInstallSlots/install-missing-contract",
	"TestInstallSlots/install-no-source",
	"TestInstallSlots/install-pnpm-mismatch",
	"TestNoSkipCalls",
	"TestPrivateStoreArgument",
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
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "dsh-") {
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

// recoveryScratch is the one retained scratch directory that carries a recovery inventory,
// read as a regular non-empty file. A status-3 outcome that keeps a directory called
// `inventory.json`, or a readable file with nothing in it, is not a recovery: the point of
// retaining the scratch is that a reader can restore from it.
func (c *caseFixture) recoveryScratch(t *testing.T) (string, []recoveryInventory) {
	t.Helper()
	var found []string
	for _, scratch := range c.scratchDirs(t) {
		if _, err := os.Lstat(filepath.Join(scratch, "inventory.json")); err == nil {
			found = append(found, scratch)
		}
	}
	if len(found) == 0 {
		t.Fatalf("status 3 must retain the publication recovery inventory; the retained scratch was %v",
			c.scratchDirs(t))
	}
	if len(found) > 1 {
		t.Fatalf("status 3 retained %d recovery inventories, and one publication leaves one: %v", len(found), found)
	}
	scratch := found[0]
	path := filepath.Join(scratch, "inventory.json")
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("cannot stat %s: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("the recovery inventory is not a regular file: %s is %s", path, info.Mode())
	}
	body := harness.ReadFile(t, path)
	if len(body) == 0 {
		t.Fatalf("the recovery inventory at %s is empty", path)
	}
	var inventory []recoveryInventory
	if err := json.Unmarshal(body, &inventory); err != nil {
		t.Fatalf("the recovery inventory at %s is not an inventory: %v\n%s", path, err, body)
	}
	if len(inventory) != len(reviewedInputs) {
		t.Fatalf("the recovery inventory holds %d entries, and one publication owns %d inputs:\n%s",
			len(inventory), len(reviewedInputs), body)
	}
	return scratch, inventory
}

// requireRecovery asserts the retained material is enough to restore this prefix: the
// staged project, and an inventory whose every entry names one of this prefix's inputs,
// whose preimage is the committed bytes the case found and whose staged bytes are a
// readable regular file. Existence alone is not the claim -- a recovery nobody could
// restore from is the failure the status exists to prevent.
func (c *caseFixture) requireRecovery(t *testing.T) {
	t.Helper()
	scratch, inventory := c.recoveryScratch(t)
	// The recovery directory and the staged project are two invocation-owned scratch
	// directories, and status 3 keeps both: the inventory names where the staged bytes
	// came from, so a reader restores the prefix from them.
	staged := ""
	for _, directory := range c.scratchDirs(t) {
		if info, err := os.Lstat(filepath.Join(directory, "prefix")); err == nil && info.IsDir() {
			staged = filepath.Join(directory, "prefix")
		}
	}
	if staged == "" {
		t.Fatalf("status 3 must retain the staged project beside its recovery: the retained scratch was %v",
			c.scratchDirs(t))
	}
	for index, entry := range inventory {
		name := reviewedInputs[index]
		destination := filepath.Join(c.prefix, name)
		if entry.Destination != destination {
			t.Fatalf("recovery entry %d names %s, and this publication was writing %s", index, entry.Destination, destination)
		}
		if !entry.Existed || entry.Mode == nil || entry.SHA256 == nil {
			t.Fatalf("recovery entry %d for %s records no preimage: %+v", index, name, entry)
		}
		committed := harness.SHA256Hex(harness.ReadFile(t, destination))
		if committed != *entry.SHA256 {
			t.Fatalf("recovery entry %d records preimage %s, and %s holds %s", index, *entry.SHA256, destination, committed)
		}
		backup := harness.ReadFile(t, entry.Backup)
		if filepath.Dir(entry.Backup) != scratch {
			t.Fatalf("recovery entry %d keeps its preimage outside the recovery directory: %s", index, entry.Backup)
		}
		if harness.SHA256Hex(backup) != *entry.SHA256 {
			t.Fatalf("recovery entry %d's preimage %s does not match the digest it recorded", index, entry.Backup)
		}
		stagedInfo, err := os.Lstat(entry.Staged)
		if err != nil || !stagedInfo.Mode().IsRegular() || stagedInfo.Size() == 0 {
			t.Fatalf("recovery entry %d's staged bytes are not a readable regular file: %s", index, entry.Staged)
		}
		if filepath.Dir(entry.Staged) != scratch {
			t.Fatalf("recovery entry %d keeps its staged bytes outside the recovery directory: %s", index, entry.Staged)
		}
		sourceInfo, err := os.Lstat(entry.Source)
		if err != nil || !sourceInfo.Mode().IsRegular() {
			t.Fatalf("recovery entry %d names a staged source that is gone: %s", index, entry.Source)
		}
		if !strings.HasPrefix(entry.Source, staged+"/") {
			t.Fatalf("recovery entry %d names a staged source outside the retained project %s: %s",
				index, staged, entry.Source)
		}
		if harness.SHA256Hex(harness.ReadFile(t, entry.Source)) != harness.SHA256Hex(harness.ReadFile(t, entry.Staged)) {
			t.Fatalf("recovery entry %d's staged copy is not the bytes it was publishing: %s", index, entry.Staged)
		}
	}
}

// removeScratch removes the scratch a status-3 case deliberately retained.
func (c *caseFixture) removeScratch(t *testing.T) {
	t.Helper()
	for _, directory := range c.scratchDirs(t) {
		removeTree(t, directory)
	}
}

// managerCalls is the fake manager's own record of the argv it was started with.
func (c *caseFixture) managerCalls(t *testing.T) string {
	t.Helper()
	return string(harness.ReadFile(t, c.managerLog))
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
	record := strings.TrimRight(c.managerCalls(t), "\n")
	if record == "" {
		return nil
	}
	return strings.Split(record, "\n")
}

// requireSeed asserts the single resolution's own record: the staged lock's dsh
// selection when one was staged, `none` when the resolution started without it. An empty
// expectation means no resolution ran.
func (c *caseFixture) requireSeed(t *testing.T, want string) {
	t.Helper()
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
	c.requirePrivateStore(t, line)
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
	c.requirePrivateStore(t, line)
}

// requirePrivateStore asserts the call carries `--store-dir` bound to a store inside this
// invocation's own scratch, so a caller or image cache cannot satisfy it.
//
// The assertion is about the option and the value it introduces, not about "some argument
// that starts with the scratch path": with only the latter, renaming the option to
// `--not-store-dir` and leaving the path behind it satisfied this row while the manager
// was handed no store at all (review, round 2).
func (c *caseFixture) requirePrivateStore(t *testing.T, line string) {
	t.Helper()
	if _, err := storeArgument(line, c.run.fixtureRoot); err != nil {
		t.Fatalf("%v", err)
	}
}

// storeArgument is the single statement of what a private store looks like in a manager
// argv: `--store-dir` followed by a value under an invocation scratch directory named
// `dsh-*`, whose own leaf is `store`. TestPrivateStoreArgument is the control.
func storeArgument(line, root string) (string, error) {
	words := strings.Fields(line)
	for index, word := range words {
		if word != "--store-dir" {
			continue
		}
		if index+1 >= len(words) {
			return "", fmt.Errorf("--store-dir introduces no value: %s", line)
		}
		value := words[index+1]
		if !strings.HasPrefix(value, root+"/dsh-") {
			return "", fmt.Errorf("the store is not inside the invocation scratch %s/dsh-: %s", root, line)
		}
		if filepath.Base(value) != "store" {
			return "", fmt.Errorf("the store is not a `store` directory: %s", line)
		}
		return value, nil
	}
	return "", fmt.Errorf("manager call has no --store-dir: %s", line)
}

// requirePrivateManagerState asserts every manager call ran with an invocation-owned
// HOME, XDG and TMPDIR. Caller configuration cannot be discovered and caller caches
// cannot be written only if the manager never sees the caller's own paths.
func (c *caseFixture) requirePrivateManagerState(t *testing.T) {
	t.Helper()
	record := string(harness.ReadFile(t, c.envLog))
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR"} {
		value := c.recordedEnv(t, key)
		if value == "" {
			t.Fatalf("manager environment recorded no %s:\n%s", key, record)
		}
		if !strings.HasPrefix(value, c.run.fixtureRoot+"/dsh-") {
			t.Fatalf("manager did not get an invocation-private %s: %s", key, value)
		}
	}
}

// recordedEnv is the first recorded value of one manager environment key.
func (c *caseFixture) recordedEnv(t *testing.T, key string) string {
	t.Helper()
	for _, line := range strings.Split(string(harness.ReadFile(t, c.envLog)), "\n") {
		if value, found := strings.CutPrefix(line, key+"="); found {
			return value
		}
	}
	return ""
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

// prepare drives the preparation entry point as a child process.
func (c *caseFixture) prepare(t *testing.T, words ...string) harness.Result {
	t.Helper()
	return harness.Run(t, c.prepareSpec(words...))
}

// prepareWithPrefix drives the entry point with an explicit prefix argument.
func (c *caseFixture) prepareWithPrefix(t *testing.T, prefix string, words ...string) harness.Result {
	t.Helper()
	return harness.Run(t, c.prepareSpecFor(prefix, words...))
}

// startPrepare starts the preparation entry point and returns it still running: a case
// about a signal needs the process before it exits.
func (c *caseFixture) startPrepare(t *testing.T, words ...string) *harness.Process {
	t.Helper()
	return harness.Start(t, c.prepareSpec(words...))
}

// install drives the owning install hook as a child process.
func (c *caseFixture) install(t *testing.T) harness.Result {
	t.Helper()
	return harness.Run(t, c.installSpec())
}

// startInstall starts the install hook and returns it still running.
func (c *caseFixture) startInstall(t *testing.T) *harness.Process {
	t.Helper()
	return harness.Start(t, c.installSpec())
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
func waitForFile(t *testing.T, process *harness.Process, path string, bound time.Duration) {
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
