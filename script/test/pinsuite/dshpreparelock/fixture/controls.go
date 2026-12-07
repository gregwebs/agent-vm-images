package fixture

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// StoreControl is the control for the store assertion every manager-driven row makes. The row
// package's TestStoreRecording is the case; this is its body.
//
// Each row stages a real scratch layout under the suite's fixture root, drives the fake manager
// with one argv and one HOME, and asserts both what the manager recorded and the checker's
// verdict on it, including the reason for a refusal: a row refused for the wrong reason proves
// nothing. The identity in every row is a directory the fixture created, never a value the
// driver chose, and the two link shapes are here because a spelling alone cannot tell a private
// scratch from a symlink to someone else's.
//
// The shapes of the two destinations are here for the same reason: a store path that is not a
// directory (a hardlinked regular file reaches the same path without being a link), and an
// equivalent in-tree HOME spelling whose parent is a link that resolves to the private HOME. A
// control that only knew the canonical spelling of each would have no expectation for either.
//
// It lives beside storeProblem because that is what it controls: from the row package it would
// have to reach the record, the roots and the scratch names, which is the boundary #284 removed.
func StoreControl(t *testing.T, c *Case) {
	t.Helper()
	root := c.run.fixtureRoot
	scratch := func(name string) string {
		directory := filepath.Join(root, "dsh-control-"+name)
		for _, child := range []string{"home", "store", "state", "cache"} {
			mkdir(t, filepath.Join(directory, child))
		}
		t.Cleanup(func() { removeTree(t, directory) })
		return directory
	}
	first := scratch("first")
	shared := filepath.Join(root, "shared-cache")
	mkdir(t, shared)
	t.Cleanup(func() { removeTree(t, shared) })
	elsewhere := filepath.Join(suite.outside, "dsh-other", "store")
	run := func(name string, argv []string, home string) (string, storeFacts) {
		record := filepath.Join(t.TempDir(), "env.log")
		c.runFixture(t, argv, home, record)
		read := func(key string) string {
			for _, line := range strings.Split(string(harness.ReadFile(t, record)), "\n") {
				if value, found := strings.CutPrefix(line, key+"="); found {
					return value
				}
			}
			t.Fatalf("%s recorded no %s", name, key)
			return ""
		}
		scratches := strings.Fields(read("scratches"))
		resolved := strings.Fields(read("scratch-reals"))
		if len(resolved) != len(scratches) {
			t.Fatalf("%s: %d scratches and %d resolved forms", name, len(scratches), len(resolved))
		}
		return read("effective-store"), storeFacts{
			scratches: scratches, resolved: resolved,
			home: read("HOME"), homeReal: read("home-real"), homeLink: read("home-link"),
			store: read("effective-store"), storeLink: read("store-link"),
			storeKind:       read("store-kind"),
			storeParentReal: read("store-parent-real"), root: root,
		}
	}
	for _, row := range []struct {
		name       string
		argv       []string
		home       string
		want       string
		refused    bool
		diagnostic string
	}{
		{"two-token", []string{"--store-dir", filepath.Join(first, "store")}, filepath.Join(first, "home"),
			filepath.Join(first, "store"), false, ""},
		{"equals", []string{"--store-dir=" + filepath.Join(first, "store")}, filepath.Join(first, "home"),
			filepath.Join(first, "store"), false, ""},
		{"last-wins", []string{"--store-dir", elsewhere, "--store-dir", filepath.Join(first, "store")},
			filepath.Join(first, "home"), filepath.Join(first, "store"), false, ""},
		{"store-wrong-sibling", []string{"--store-dir", filepath.Join(first, "cache")},
			filepath.Join(first, "home"), filepath.Join(first, "cache"), true, "store is spelled"},
		{"duplicate-outside", []string{"--store-dir", filepath.Join(first, "store"), "--store-dir", elsewhere},
			filepath.Join(first, "home"), elsewhere, true, "store is spelled"},
		{"after-separator", []string{"--", "--store-dir", filepath.Join(first, "store")},
			filepath.Join(first, "home"), "", true, "saw no --store-dir"},
		{"traversal", []string{"--store-dir", filepath.Join(first, "store") + "/../../outside/store"},
			filepath.Join(first, "home"), filepath.Join(first, "store") + "/../../outside/store", true,
			"store is spelled"},
		{"missing-value", []string{"--store-dir", filepath.Join(first, "store"), "--store-dir"},
			filepath.Join(first, "home"), missingStoreValue, true, "with no value"},
		// The wrong sibling: right scratch, wrong leaf. Only the spelling rule can see it,
		// because the parent resolves to the scratch either way -- which is why these rows
		// exist and why each spelling rule has its own message.
		{"home-normalised", []string{"--store-dir", filepath.Join(first, "store")},
			first + "/./home", filepath.Join(first, "store"), true, "HOME is spelled"},
		{"home-wrong-sibling", []string{"--store-dir", filepath.Join(first, "store")},
			filepath.Join(first, "state"), filepath.Join(first, "store"), true, "HOME is spelled"},
		{"home-elsewhere", []string{"--store-dir", filepath.Join(first, "store")},
			filepath.Join(suite.outside, "home"), filepath.Join(first, "store"), true,
			"HOME is spelled"},
	} {
		recorded, facts := run(row.name, row.argv, row.home)
		if recorded != row.want {
			t.Fatalf("%s: the manager recorded %q, want %q: %v", row.name, recorded, row.want, row.argv)
		}
		err := storeProblem(facts)
		switch {
		case row.refused && err == nil:
			t.Fatalf("%s: the store %q must be refused (%s), and the checker accepted it",
				row.name, recorded, row.diagnostic)
		case row.refused && !strings.Contains(err.Error(), row.diagnostic):
			t.Fatalf("%s: refused for the wrong reason: %v", row.name, err)
		case !row.refused && err != nil:
			t.Fatalf("%s: the store %q must be accepted, and the checker refused it: %v", row.name, recorded, err)
		}
	}

	// Two scratches: HOME and the store both moved to the second one, which still leaves
	// this invocation's own scratch beside it. The refusal must be the ambiguity, not a
	// later check that would have fired anyway.
	second := scratch("second")
	recorded, facts := run("moved-both", []string{"--store-dir", filepath.Join(second, "store")},
		filepath.Join(second, "home"))
	if recorded != filepath.Join(second, "store") {
		t.Fatalf("moved-both: the manager recorded %q", recorded)
	}
	if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("moved-both: two scratches must be refused as ambiguous, and the check said: %v", err)
	}
	removeTree(t, second)
	removeTree(t, first)

	// A store that is a symlink inside a real invocation: the spelling is this
	// invocation's own and the bytes are not.
	linked := scratch("linked")
	removeTree(t, filepath.Join(linked, "store"))
	if err := os.Symlink(shared, filepath.Join(linked, "store")); err != nil {
		t.Fatalf("cannot link the store: %v", err)
	}
	recorded, facts = run("symlinked-store", []string{"--store-dir", filepath.Join(linked, "store")},
		filepath.Join(linked, "home"))
	if recorded != filepath.Join(linked, "store") {
		t.Fatalf("symlinked-store: the manager recorded %q", recorded)
	}
	if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "store is a symlink") {
		t.Fatalf("symlinked-store: a store that is a symlink must be refused by name, and the check said: %v", err)
	}
	removeTree(t, linked)

	// A store path that is a hardlinked regular file: not a link, so the link rule cannot see it,
	// and its parent is this invocation's own scratch, so the spelling and resolution rules cannot
	// either. A private store is a directory pnpm creates, so the bytes at that path are another
	// file's, and the shape has to be refused by its shape.
	hardlinked := scratch("hardlinked")
	outsideBytes := filepath.Join(hardlinked, "cache-bytes")
	harness.WriteFile(t, outsideBytes, []byte("bytes that are another file's\n"))
	removeTree(t, filepath.Join(hardlinked, "store"))
	if err := os.Link(outsideBytes, filepath.Join(hardlinked, "store")); err != nil {
		t.Fatalf("cannot link the store path: %v", err)
	}
	recorded, facts = run("hardlinked-store", []string{"--store-dir", filepath.Join(hardlinked, "store")},
		filepath.Join(hardlinked, "home"))
	if recorded != filepath.Join(hardlinked, "store") {
		t.Fatalf("hardlinked-store: the manager recorded %q", recorded)
	}
	resolvedHardlink, err := filepath.EvalSymlinks(hardlinked)
	if err != nil {
		t.Fatalf("cannot resolve %s: %v", hardlinked, err)
	}
	if facts.storeLink != "no" || facts.storeParentReal != resolvedHardlink {
		t.Fatalf("hardlinked-store: the shape must reach the checker as a non-link inside the scratch, and it recorded link=%q parent=%q",
			facts.storeLink, facts.storeParentReal)
	}
	if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "is a regular file") {
		t.Fatalf("hardlinked-store: a store path that is a hardlinked regular file must be refused as not a directory, and the check said: %v", err)
	}
	removeTree(t, hardlinked)

	// A decoy: the only dsh-* entry is a symlink to a suite-owned directory, and the
	// manager's HOME and store are inside the target. Both halves of the enumeration see
	// the link, and it is refused by name rather than certified.
	decoy := filepath.Join(root, "dsh-decoy")
	if err := os.Symlink(shared, decoy); err != nil {
		t.Fatalf("cannot link the decoy: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(decoy) })
	recorded, facts = run("decoy", []string{"--store-dir", filepath.Join(shared, "store")},
		filepath.Join(shared, "home"))
	if recorded != filepath.Join(shared, "store") {
		t.Fatalf("decoy: the manager recorded %q", recorded)
	}
	if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "scratch is a symlink") {
		t.Fatalf("decoy: a symlinked scratch must be refused by name, and the check said: %v", err)
	}
	removeFile(t, decoy)

	// An equivalent in-tree HOME spelling: HOME is spelled through a link and its parent's own
	// `..`, so the parent is a link that resolves to this invocation's scratch and HOME resolves to
	// the private HOME. A resolution-only rule accepts it; the exact-spelling rule refuses it,
	// because a path whose parent a later link can repoint is not the path the invocation chose.
	equivalent := scratch("equivalent")
	mkdir(t, filepath.Join(equivalent, "sub"))
	if err := os.Symlink(filepath.Join(equivalent, "sub"), filepath.Join(equivalent, "link")); err != nil {
		t.Fatalf("cannot plant the equivalent spelling's link: %v", err)
	}
	recorded, facts = run("home-parent-link", []string{"--store-dir", filepath.Join(equivalent, "store")},
		equivalent+"/link/../home")
	if recorded != filepath.Join(equivalent, "store") {
		t.Fatalf("home-parent-link: the manager recorded %q", recorded)
	}
	if facts.homeReal != filepath.Join(equivalent, "home") {
		t.Fatalf("home-parent-link: the planted spelling resolves to %q, and the row is about a spelling that resolves to the private HOME %q",
			facts.homeReal, filepath.Join(equivalent, "home"))
	}
	if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "HOME is spelled") {
		t.Fatalf("home-parent-link: a HOME spelled through a link to the same directory must be refused by the spelling rule, and the check said: %v", err)
	}
	removeTree(t, equivalent)
}

// runFixture drives the fake manager itself, for the controls over the store rules. It is not a
// product invocation, so there is no product state to check: the states it is handed are the
// subject. Its shape is fixed here -- one argv, one HOME, one record file, under the fixture root
// this case owns -- so a caller cannot hand it an arbitrary process.
//
// The record destination is baked into a program written for this invocation, the same way the
// case's own manager is written: the control names where its record goes, and the environment
// names no destination at all (#284 review).
func (c *Case) runFixture(t *testing.T, argv []string, home, record string) {
	t.Helper()
	dir := t.TempDir()
	manager := filepath.Join(dir, "pnpm-fake")
	writeExecutable(t, manager, recordPaths{
		argv:  filepath.Join(dir, "argv.log"),
		env:   record,
		stage: filepath.Join(dir, "stage.log"),
		pid:   filepath.Join(dir, "manager.pid"),
	}.program())
	harness.Run(t, harness.Spec{
		Argv:  append([]string{manager}, argv...),
		Dir:   dir,
		Clean: true,
		Env: map[string]string{
			"PATH":                  suite.tools + ":/usr/bin:/bin",
			"AGENT_VM_FIXTURE_ROOT": c.run.fixtureRoot,
			"HOME":                  home,
		},
	})
}

// RecoveryControl is the control for the recovery check the two status-3 rows make. The row
// package's TestRecoveryValidation is the case; this is its body.
//
// It stages the recovery those rows read, byte for byte, and then asserts that the two
// corruptions a reader can name are refused: entries whose staged halves are swapped wholesale,
// and a mode that was never the destination's. A check that only proved presence would accept
// both.
//
// It lives beside recoveryProblem for the same reason StoreControl lives beside storeProblem:
// the recovery inventory, the retained scratch names and the retained tree are the fixture's.
func RecoveryControl(t *testing.T, c *Case) {
	t.Helper()
	// The validator finds the recovery by the inventory at the top of one retained
	// scratch, and the staged project by the `prefix` directory of another, so the
	// control stages them where a status-3 publication would leave them.
	recovery := filepath.Join(suite.fixtureRoot, "dsh-validation-recovery")
	staged := filepath.Join(suite.fixtureRoot, "dsh-validation-staged", "prefix")
	t.Cleanup(func() {
		removeTree(t, recovery)
		removeTree(t, filepath.Dir(staged))
	})
	modes := make(map[string]os.FileMode, len(reviewedInputs))
	recorded := c.PrefixModes(t)
	for index, name := range reviewedInputs {
		destination := filepath.Join(c.prefix, name)
		modes[name] = recorded.modes[name]
		harness.WriteFile(t, filepath.Join(staged, name), []byte("staged "+name+"\n"))
		harness.WriteFile(t, filepath.Join(recovery, "backup-"+fmt.Sprint(index)),
			harness.ReadFile(t, destination))
		harness.WriteFile(t, filepath.Join(recovery, "staged-"+fmt.Sprint(index)),
			[]byte("staged "+name+"\n"))
	}
	honest := make([]recoveryInventory, 0, len(reviewedInputs))
	for index, name := range reviewedInputs {
		destination := filepath.Join(c.prefix, name)
		digest := harness.SHA256Hex(harness.ReadFile(t, destination))
		mode := int(modes[name].Perm())
		honest = append(honest, recoveryInventory{
			Destination: destination,
			Source:      filepath.Join(staged, name),
			Backup:      filepath.Join(recovery, "backup-"+fmt.Sprint(index)),
			Staged:      filepath.Join(recovery, "staged-"+fmt.Sprint(index)),
			Existed:     true,
			Mode:        &mode,
			SHA256:      &digest,
		})
	}
	writeInventory(t, filepath.Join(recovery, "inventory.json"), honest)
	if err := c.recoveryProblem(t, recorded); err != nil {
		t.Fatalf("the honest recovery must be accepted: %v", err)
	}

	// Entries 0 and 1 with their staged halves swapped wholesale: each entry still
	// agrees with itself, and only a check that matches an entry to its input sees it.
	swapped := append([]recoveryInventory{}, honest...)
	swapped[0].Source, swapped[1].Source = swapped[1].Source, swapped[0].Source
	swapped[0].Staged, swapped[1].Staged = swapped[1].Staged, swapped[0].Staged
	writeInventory(t, filepath.Join(recovery, "inventory.json"), swapped)
	if err := c.recoveryProblem(t, recorded); err == nil {
		t.Fatalf("a recovery whose entries are swapped between inputs must be refused")
	}

	// A mode that was never the destination's: restoring it would publish the wrong
	// permissions, which is the failure the retained recovery exists to prevent.
	invented := append([]recoveryInventory{}, honest...)
	zero := 0
	invented[0].Mode = &zero
	writeInventory(t, filepath.Join(recovery, "inventory.json"), invented)
	if err := c.recoveryProblem(t, recorded); err == nil {
		t.Fatalf("a recovery that records a mode the destination never had must be refused")
	}
	writeInventory(t, filepath.Join(recovery, "inventory.json"), honest)

	// A staged source that is a symlink to an outside file holding the same bytes: a
	// digest comparison alone blesses it, and the recovery would then depend on bytes
	// that are not in the retained project.
	outside := filepath.Join(suite.outside, "recovery-source")
	harness.WriteFile(t, outside, harness.ReadFile(t, filepath.Join(staged, reviewedInputs[0])))
	t.Cleanup(func() { removeFile(t, outside) })
	removeFile(t, filepath.Join(staged, reviewedInputs[0]))
	if err := os.Symlink(outside, filepath.Join(staged, reviewedInputs[0])); err != nil {
		t.Fatalf("cannot link the staged source: %v", err)
	}
	if err := c.recoveryProblem(t, recorded); err == nil {
		t.Fatalf("a staged source that is a symlink to outside bytes must be refused")
	}
	removeFile(t, filepath.Join(staged, reviewedInputs[0]))
	harness.WriteFile(t, filepath.Join(staged, reviewedInputs[0]), []byte("staged "+reviewedInputs[0]+"\n"))
	if err := c.recoveryProblem(t, recorded); err != nil {
		t.Fatalf("the honest recovery must be accepted again: %v", err)
	}
}

// writeInventory writes one recovery inventory.
func writeInventory(t *testing.T, path string, inventory []recoveryInventory) {
	t.Helper()
	body, err := json.MarshalIndent(inventory, "", "  ")
	if err != nil {
		t.Fatalf("cannot render the recovery inventory: %v", err)
	}
	harness.WriteFile(t, path, append(body, '\n'))
}

// FactControl is the control over manager-record binding: a fact block belongs to the call whose
// window it is in, a fact outside any block is refused, a second fact block for one call is
// refused, and the shortfall diagnostic is a whole sentence rather than a fragment. The row
// package's TestFactBinding is the case; this is its body.
//
// The shapes here are what an earlier version accepted: facts placed after a call's window closed
// (and therefore attributable to whatever came before), a second fact block for the same call (the
// last value winning), and a shortfall message with a negative count.
//
// It lives beside parseCallBlocks because staging a record is exactly the capability the boundary
// keeps out of the rows: the case names the shapes, and only this package can write the file the
// parser reads.
func FactControl(t *testing.T, c *Case) {
	t.Helper()
	block := func(index int) string {
		return fmt.Sprintf("call=%d\nscratches=%s\nscratch-reals=%s\ncall-end=%d\n",
			index, c.prefix, c.prefix, index)
	}
	facts := func(call int, entries ...string) string {
		return fmt.Sprintf("fact-call=%d\n%s\nfact-end=%d\n", call, strings.Join(entries, "\n"), call)
	}
	// The install call owns its facts: they are in its window.
	harness.WriteFile(t, c.envLog, []byte(block(1)+block(2)+facts(2, "payload-manifest=own")))
	blocks, err := parseCallBlocks(c.envLog)
	if err != nil {
		t.Fatalf("the honest record must parse: %v", err)
	}
	if len(blocks) != 2 || blocks[1].facts["payload-manifest"] != "own" || blocks[0].facts != nil {
		t.Fatalf("a fact must belong to the call whose window carries it: %+v", blocks)
	}
	// The same fact recorded for call 2 after call 3 started: its window has closed.
	harness.WriteFile(t, c.envLog, []byte(block(1)+block(2)+block(3)+facts(2, "payload-manifest=late")))
	if _, err := parseCallBlocks(c.envLog); err == nil || !strings.Contains(err.Error(), "whose window is not open") {
		t.Fatalf("a fact recorded outside its call's window must be refused by that rule, and it said: %v", err)
	}
	// A fact naming an earlier call while its successor is open: the successor's block has
	// started, so the earlier call's window has closed. The last-closed-owner check above
	// passes for this shape; only the open-successor check refuses it.
	harness.WriteFile(t, c.envLog, []byte(block(1)+"call=2\n"+facts(1, "payload-manifest=stale")+"call-end=2\n"))
	if _, err := parseCallBlocks(c.envLog); err == nil || !strings.Contains(err.Error(), "has not ended") {
		t.Fatalf("a fact recorded while its successor is open must be refused by that rule, and it said: %v", err)
	}
	// Two fact blocks for one call.
	harness.WriteFile(t, c.envLog, []byte(block(1)+facts(1, "payload-manifest=first")+facts(1, "payload-manifest=second")))
	if _, err := parseCallBlocks(c.envLog); err == nil || !strings.Contains(err.Error(), "recorded two fact blocks") {
		t.Fatalf("a second fact block for one call must be refused by that rule, and it said: %v", err)
	}
	// The same fact twice in one block.
	harness.WriteFile(t, c.envLog, []byte(block(1)+facts(1, "payload-manifest=first", "payload-manifest=second")))
	if _, err := parseCallBlocks(c.envLog); err == nil || !strings.Contains(err.Error(), "recorded the fact payload-manifest twice") {
		t.Fatalf("a fact recorded twice must be refused by that rule, and it said: %v", err)
	}
	// The shortfall and surplus forms, as whole sentences: a fragment check would accept a
	// message with a negative count appended.
	for _, row := range []struct {
		invocations, recorded int
		want                  string
	}{
		{2, 1, "the manager ran 2 time(s) and recorded 1 environment block(s): 1 call(s) were never checked"},
		{1, 2, "the manager ran 1 time(s) and recorded 2 environment block(s): 1 surplus block(s), and the manager records one block per invocation"},
		{1, 1, "the manager ran 1 time(s) and recorded 1 environment block(s): the counts agree"},
	} {
		got := fmt.Sprintf("the manager ran %d time(s) and recorded %d environment block(s): %s",
			row.invocations, row.recorded, blockShortfall(row.invocations, row.recorded))
		if got != row.want {
			t.Fatalf("the shortfall sentence is %q, want %q", got, row.want)
		}
	}
}

// mkdir creates one directory a control stages into.
func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", path, err)
	}
}

// removeFile deletes one fixture file a control has to take away.
func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("cannot remove %s: %v", path, err)
	}
}

// ContainmentControl is the control for the rule every case-relative operation depends on: a name
// that leaves the case is refused, and a link is refused at every component, the last included.
// The row package's TestFixtureContainment is the case.
//
// The positive half is part of it -- a name the case staged reads normally, and a link whose target
// is inside the case, which is the shape a manager's installed payload has -- so the control cannot
// be satisfied by a resolver that refuses everything or by one that refuses every link. The two
// outside rows are the ones this control exists for: a link the case planted as its own final
// component, and one as a parent, both naming bytes outside the case. The refusal is returned
// instead of the bytes, and the bytes are then read here, where they legitimately live, to show the
// link was the only way to them and that it was refused.
func ContainmentControl(t *testing.T, c *Case) {
	t.Helper()
	c.Write(t, "staged.txt", []byte("inside the case\n"))
	if body := string(c.Read(t, "staged.txt")); body != "inside the case\n" {
		t.Fatalf("a name the case staged must read normally, and it read %q", body)
	}

	outside := filepath.Join(suite.outside, "containment-"+filepath.Base(c.dir))
	harness.WriteFile(t, outside, []byte("outside the case\n"))
	t.Cleanup(func() { removeFile(t, outside) })

	for _, row := range []struct{ name, relative, want string }{
		{"empty", "", "the name is empty"},
		{"absolute", "/etc/passwd", "is absolute"},
		{"climbs-out", "../outside", "climbs out of the case"},
		{"climbs-deep", "../../outside", "climbs out of the case"},
	} {
		if _, err := c.contained(row.relative, "read "+row.relative); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Fatalf("%s: %q must be refused (%s), and the resolver said: %v", row.name, row.relative, row.want, err)
		}
	}

	for _, row := range []struct{ name, link, relative string }{
		{"final-link", "leak", "leak"},
		{"parent-link", "waypoint", "waypoint/anything"},
	} {
		link := filepath.Join(c.dir, row.link)
		if err := os.Symlink(outside, link); err != nil {
			t.Fatalf("%s: cannot plant the link: %v", row.name, err)
		}
		t.Cleanup(func() { _ = os.Remove(link) })
		_, err := c.contained(row.relative, "read "+row.relative)
		if err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), row.link) {
			t.Fatalf("%s: %q must be refused by the link's own name, and the resolver said: %v", row.name, row.relative, err)
		}
	}

	// A link whose target is inside the case is the case: a manager hoists its payload and links it
	// back, and a resolver that refused every link could not read what a case installed.
	if err := os.Symlink(filepath.Join(c.dir, "staged.txt"), filepath.Join(c.dir, "inside-link")); err != nil {
		t.Fatalf("cannot plant the inside link: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(c.dir, "inside-link")) })
	if body := string(c.Read(t, "inside-link")); body != "inside the case\n" {
		t.Fatalf("a link that stays inside the case must read normally, and it read %q", body)
	}

	// The bytes the links pointed at were reachable all along, and only from here: the refusal above
	// is a refusal, not an absent target.
	if body := string(harness.ReadFile(t, outside)); body != "outside the case\n" {
		t.Fatalf("the outside bytes changed, so the refusal above was not what this control measured: %q", body)
	}
}

// recordingReporter keeps what a control's constructor refused, so the control can read the
// refusal without failing the test.
type recordingReporter struct{ messages []string }

func (r *recordingReporter) Helper()                           {}
func (r *recordingReporter) Cleanup(func())                    {}
func (r *recordingReporter) Skipf(string, ...any)              {}
func (r *recordingReporter) Errorf(format string, args ...any) { r.Fatalf(format, args...) }
func (r *recordingReporter) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

// NameControl is the control for the constructor's name rule. New joins the caller's name to
// two suite directories and then removes them, so a name that climbs reached a directory
// outside the suite and deleted it before this control existed (review of #308). The rows put
// the rule to the constructor a row calls, and each proof checks the thing the join would have
// reached is still there: the refusal has to come before the cleanup, not after it.
func NameControl(t *testing.T) {
	t.Helper()
	twin := filepath.Join(suite.root, "name-control-twin")
	removeTree(t, twin)
	if err := os.MkdirAll(twin, 0o755); err != nil {
		t.Fatalf("cannot create the constructor control's outside directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(twin, "sentinel"), []byte("keep"), 0o600); err != nil {
		t.Fatalf("cannot write the constructor control's sentinel: %v", err)
	}
	t.Cleanup(func() { removeTree(t, twin) })
	linkName := filepath.Join(suite.cases, "name-control-link")
	if err := os.Symlink(twin, linkName); err != nil {
		t.Fatalf("cannot plant the constructor control's link: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(linkName) })
	rows := []struct {
		name    string
		attempt func(r harness.Reporter)
		wants   []string
		proof   func(t *testing.T)
	}{
		{
			"empty", func(r harness.Reporter) { newCase(t, r, "") },
			[]string{"the case will not be created", "and it is empty"}, nil,
		},
		{
			"absolute", func(r harness.Reporter) { newCase(t, r, filepath.Join(twin, "child")) },
			[]string{"the case will not be created", "is absolute"}, nil,
		},
		{
			"separator", func(r harness.Reporter) { newCase(t, r, "a/b") },
			[]string{"the case will not be created", "contains a separator"},
			func(t *testing.T) {
				if _, err := os.Lstat(filepath.Join(suite.cases, "a")); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("the refused name created %s under the cases' root", filepath.Join(suite.cases, "a"))
				}
			},
		},
		{
			// `../<twin>` joined to the cases' root is the twin, and the prefix's `p-` join
			// reaches the same place; both were removed before the name was ever checked.
			"climb", func(r harness.Reporter) { newCase(t, r, "../"+filepath.Base(twin)) },
			[]string{"the case will not be created", "contains a separator"},
			func(t *testing.T) {
				if _, err := os.Lstat(filepath.Join(twin, "sentinel")); err != nil {
					t.Fatalf("the refused case name deleted the outside directory: %v", err)
				}
			},
		},
		{
			"dotdot", func(r harness.Reporter) { newCase(t, r, "..") },
			[]string{"the case will not be created", "a case is a name inside it"},
			func(t *testing.T) {
				if _, err := os.Lstat(suite.cases); err != nil {
					t.Fatalf("the refused name removed the cases' root: %v", err)
				}
			},
		},
		{
			"link", func(r harness.Reporter) { newCase(t, r, "name-control-link") },
			[]string{"the case will not be created", "is a link"},
			func(t *testing.T) {
				if _, err := os.Lstat(filepath.Join(twin, "sentinel")); err != nil {
					t.Fatalf("the refused case name wrote through the link: %v", err)
				}
			},
		},
	}
	for _, row := range rows {
		recorder := &recordingReporter{}
		row.attempt(recorder)
		if len(recorder.messages) == 0 {
			t.Fatalf("%s: the constructor accepted the name, and it must be refused with messages naming %v", row.name, row.wants)
		}
		refusal := strings.Join(recorder.messages, "; ")
		for _, want := range row.wants {
			if !strings.Contains(refusal, want) {
				t.Fatalf("%s: the refusal is %q, and it must name %q", row.name, recorder.messages, want)
			}
		}
		if row.proof != nil {
			row.proof(t)
		}
	}
}
