package dshupgrade

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestPublicationWindows is the six publication windows, named P1-P6.
//
// Each row pauses the publication at a window the fixture names and reads what the
// owner retained. The two assertions the Python suite hand-waved are here with
// premises: P2's copy log (the backup phase was *entered* and nothing was written
// or restored) and P6's leftover (a read-only directory the owner could not empty,
// named once, with its path taken from the message).
func TestPublicationWindows(t *testing.T) {
	// P1: a signal after copies 0 and 1 and mid-copy 2 restores every destination
	// and keeps the complete backup set -- no half-published sources, no deleted
	// recovery.
	run(t, "P1-mid-copy-signal", func(t *testing.T) {
		fixture := newCase(t, "publish-signal")
		fixture.fastGate()
		out := fixture.runUntilPaused(invocation{args: []string{"next"}, seams: "pause-at=publish:2"})
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		fixture.unchanged()
		requireContains(t, out.output, "publication interrupted; sources restored")
		requireAbsentText(t, out.output, "==> pinned ")
		report := ownerReportOrFail(t, out.output)
		if report.retained == "" || report.owner == "" {
			t.Fatalf("the interrupted publication retained no recovery material\n%s", out.output)
		}
		requireDirectory(t, report.retained)
		requireDirectory(t, report.owner)
		requireBackups(t, report.retained, fixture.before)
		requireRegular(t, filepath.Join(report.retained, "backup", ".complete"))
		requireRegular(t, filepath.Join(report.owner, "final", "pnpm-workspace.yaml"))
		fixture.requireClean()
	})

	// P2: a signal while the backups are being taken lands before `.complete`, when
	// no destination has been written. The seam pauses after the first numbered
	// backup, so the row can say what the run had done: at least one backup, and no
	// publish or restore step at all.
	run(t, "P2-backup-phase-signal", func(t *testing.T) {
		fixture := newCase(t, "backup-signal")
		fixture.fastGate()
		out := fixture.runUntilPaused(invocation{args: []string{"next"}, seams: "pause-at=backup:0"})
		if out.status != 143 {
			t.Fatalf("status %d, want 143\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "interrupted before publication; sources unchanged")
		fixture.unchanged()
		requireAbsentText(t, out.output, "==> pinned ")
		// R1 (ruled on #213): a backup-phase signal exits 128+N with the sources
		// unchanged and retains nothing. The shell engine reported 3 here and kept the
		// partial backup set; that branch was its bug, not its contract.
		report := ownerReportOrFail(t, out.output)
		if report.retained != "" || report.owner != "" {
			t.Fatalf("a backup-phase signal retained material:\n%s", out.output)
		}
		// The copy log is the premise *and* the new claim: it exists because the backup
		// phase was entered, and it holds no publish or restore step because nothing
		// was written or rolled back. The Python row asserted only that the sources
		// were unchanged, which is true of both a correct run and one that restored
		// after a backup.
		steps := fixture.copySteps()
		backups := 0
		for _, step := range steps {
			switch {
			case strings.HasPrefix(step, "backup "):
				backups++
			case strings.HasPrefix(step, "publish "), strings.HasPrefix(step, "restore "):
				t.Fatalf("copies.log carries a restore line after a backup-phase signal: %v", steps)
			default:
				t.Fatalf("copies.log carries the unknown step %q", step)
			}
		}
		if backups == 0 {
			t.Fatalf("the copy log records no backup step, so the seam stopped before the backup phase: %v", steps)
		}
		// The scratch here is the transaction's `owner` directory, not the guard's
		// `options.Scratch`: skipping `(*Transaction).removeScratch`'s owner branch
		// reddens this row and no signal row.
		requireScratchGone(t, out.events, fixture.root)
		fixture.requireClean()
	})

	// P3: a signal in the status-3 window -- every copy attempted, recovery decision
	// pending -- keeps the complete backups at status 3, and the one restore that was
	// made to fail really is the only destination still carrying published bytes.
	run(t, "P3-restore-refused-signal", func(t *testing.T) {
		fixture := newCase(t, "publish-window-3")
		fixture.fastGate()
		out := fixture.runUntilPaused(invocation{args: []string{"next"}, seams: "pause-at=returned,fail-write=2,fail-restore=1"})
		if out.status != 3 {
			t.Fatalf("status %d, want 3\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "interrupted and restore incomplete")
		requireAbsentText(t, out.output, "==> pinned ")
		report := ownerReportOrFail(t, out.output)
		requireDirectory(t, report.retained)
		requireRegular(t, filepath.Join(report.owner, "final", "pnpm-workspace.yaml"))
		requireBackups(t, report.retained, fixture.before)
		// The sources really were restored: only the destination whose restore was
		// injected to fail keeps the published bytes.
		for _, index := range []int{0, 2, 3, 4} {
			if body := harness.ReadFile(t, fixture.targets[index]); string(body) != string(fixture.before[index]) {
				t.Fatalf("restored source %d kept published bytes: %s", index, diffBody(fixture.before[index], body))
			}
		}
		if body := harness.ReadFile(t, fixture.targets[1]); string(body) == string(fixture.before[1]) {
			t.Fatalf("the injected restore failure was ignored: destination 1 is back to the committed bytes")
		}
		fixture.requireClean()
	})

	// P4: a signal in the status-0 window leaves the completed publication in place
	// but still refuses to claim it: status 3 plus the retained recovery.
	run(t, "P4-copied-undecided-signal", func(t *testing.T) {
		fixture := newCase(t, "publish-window-0")
		fixture.fastGate()
		out := fixture.runUntilPaused(invocation{args: []string{"next"}, seams: "pause-at=returned"})
		if out.status != 3 {
			t.Fatalf("status %d, want 3\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "publication result undecided when the signal arrived")
		requireAbsentText(t, out.output, "==> pinned ")
		report := ownerReportOrFail(t, out.output)
		requireDirectory(t, report.retained)
		requireDirectory(t, report.owner)
		// rc.1 is what this window was publishing: the row is about the window, not
		// about the selection, so the untouched bytes prove the publication had
		// completed before the signal.
		requireSelection(t, fixture, "0.1.5-rc.1")
		requireContains(t, string(harness.ReadFile(t, fixture.targets[4])), "${AGENT_VERSION_DSH:-0.1.5-rc.1}")
		fixture.requireClean()
	})

	// P5: a signal after the decision but before the exit must not report the signal
	// status nor delete $work: the outcome is undecided for the caller, so the script
	// exits 3 with the recovery material retained.
	run(t, "P5-decided-unreported-signal", func(t *testing.T) {
		fixture := newCase(t, "decided-signal")
		fixture.fastGate()
		out := fixture.runUntilPaused(invocation{args: []string{"next"}, seams: "pause-at=decided"})
		if out.status != 3 {
			t.Fatalf("status %d, want 3\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "publication result undecided when the signal arrived")
		requireAbsentText(t, out.output, "==> pinned ")
		report := ownerReportOrFail(t, out.output)
		requireDirectory(t, report.retained)
		requireRegular(t, filepath.Join(report.owner, "final", "pnpm-workspace.yaml"))
		requireBackups(t, report.retained, fixture.before)
		requireSelection(t, fixture, "0.1.5-rc.1")
		fixture.requireClean()
	})

	// P6: #138's observed cause -- a read-only directory holding a file inside the
	// invocation scratch, which the writer cannot empty. The decided success is kept,
	// the leftover is named exactly once, and it is not recovery material.
	run(t, "P6-scratch-removal-failure", func(t *testing.T) {
		fixture := newCase(t, "cleanup-failure")
		fixture.readOnlyScratch()
		out := fixture.run(invocation{})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		report := ownerReportOrFail(t, out.output)
		if len(report.cleanup) != 1 {
			t.Fatalf("the output carries %d cleanup-failure lines, want exactly one\n%s", len(report.cleanup), out.output)
		}
		line := report.cleanup[0]
		// `owner scratch cleanup failed (<reason>; <path> left behind)`.
		leftover, problem := cleanupLeftover(line)
		if problem != "" {
			t.Fatalf("%s", problem)
		}
		requireDirectory(t, leftover)
		if filepath.Dir(leftover) != fixture.root {
			t.Fatalf("the leftover is %s, whose parent is not the case root %s", leftover, fixture.root)
		}
		if !scratchName(filepath.Base(leftover)) {
			t.Fatalf("the leftover's name %q is not a dsh-upgrade scratch", filepath.Base(leftover))
		}
		requireContains(t, out.output, "==> pinned @deepseek-ai/dsh@"+fixtureDSH)
		requireAbsentText(t, out.output, "recovery material retained")
		requireSelection(t, fixture, fixtureDSH)
		if body := harness.ReadFile(t, fixture.targets[4]); string(body) != string(fixture.dockerfileWithLabel(fixtureDSH)) {
			t.Fatalf("the Dockerfile is not the helper's own bytes for %s: %s", fixtureDSH,
				diffBody(fixture.dockerfileWithLabel(fixtureDSH), body))
		}
		// Restore the permissions the row removed, then remove what it left behind:
		// the scratch is real, so the suite stays re-runnable (also under -count=2).
		_ = filepath.WalkDir(leftover, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
		if err := os.RemoveAll(leftover); err != nil {
			t.Fatalf("cannot remove the leftover %s: %v", leftover, err)
		}
		requireAbsent(t, leftover)
		fixture.requireClean()
	})
}

// cleanupLeftover reads the path out of `owner scratch cleanup failed (<reason>;
// <path> left behind)` and refuses a line that does not carry one.
func cleanupLeftover(line string) (string, string) {
	body := strings.TrimPrefix(line, cleanupPrefix)
	body = strings.TrimSuffix(body, ")")
	separator := strings.Index(body, "; ")
	if separator < 0 {
		return "", fmt.Sprintf("the cleanup line %q names no leftover", line)
	}
	path := strings.TrimSuffix(strings.TrimSpace(body[separator+2:]), " left behind")
	if !filepath.IsAbs(path) {
		return "", fmt.Sprintf("the cleanup line names %q, which is not absolute", path)
	}
	return path, ""
}

// requireDirectory is an `os.Lstat` at a path that must be a directory.
func requireDirectory(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s is missing: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", path)
	}
}

// requireRegular is an `os.Lstat` at a path that must be a regular file.
func requireRegular(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s is missing: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file", path)
	}
}

// requireBackups compares every retained backup with the bytes the case started
// with. The five are compared, not a sample: a backup set that lost one is exactly
// what "the complete backup set" claims it has not.
func requireBackups(t *testing.T, retained string, before [][]byte) {
	t.Helper()
	for index, original := range before {
		path := filepath.Join(retained, "backup", fmt.Sprint(index))
		body := harness.ReadFile(t, path)
		if string(body) != string(original) {
			t.Fatalf("backup/%d does not hold the committed bytes: %s", index, diffBody(original, body))
		}
	}
}

// requireSelection reads the published manifest's dsh dependency. It parses the
// file rather than matching its bytes: the manifest is the product's own encoder's
// output, and a text match would be a second reading of that layout.
func requireSelection(t *testing.T, fixture *caseFixture, want string) {
	t.Helper()
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := jsonUnmarshal(harness.ReadFile(t, fixture.targets[0]), &manifest); err != nil {
		t.Fatalf("the published package.json is not JSON: %v", err)
	}
	if got := manifest.Dependencies["@deepseek-ai/dsh"]; got != want {
		t.Fatalf("package.json selects %q, want %q", got, want)
	}
}
