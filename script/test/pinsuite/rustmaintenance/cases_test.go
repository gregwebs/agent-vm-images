package rustmaintenance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/rustfixture"
)

func getSecondFixture(t *testing.T) *Fixture {
	t.Helper()
	if fixtureSecond == nil {
		t.Fatal("the second fixture was not built in TestMain")
	}
	return fixtureSecond
}

func checkIt(t *testing.T, name string, condition bool, detail string) {
	t.Helper()
	if condition {
		testCensus.Add("checks", 1)
		t.Logf("  ok   %s", name)
		return
	}
	t.Errorf("FAIL %s %s", name, detail)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func retainedScratch(caseRoot string) (bool, error) {
	entries, err := os.ReadDir(filepath.Join(caseRoot, "tmp"))
	if err != nil {
		return false, fmt.Errorf("cannot read the case TMPDIR: %w", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "upgrade-rust-toolchain.") {
			return true, nil
		}
	}
	return false, nil
}

func currentState(t *testing.T, path string) fileState {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileState{mode: uint32(info.Mode().Perm()), sha: sha256Bytes(harness.ReadFile(t, path))}
}

func preparePinnedTree(t *testing.T, caseRoot string, fixture *Fixture) (string, string) {
	t.Helper()
	treeRoot := newTree(t, caseRoot, fixture)
	data := dataDirectory(treeRoot)
	copyPin(t, fixture.Pinned, data)
	return treeRoot, data
}

func firstAdoptionArgs() []string {
	return []string{
		rustfixture.Channel, "--rustup", rustfixture.RustupVersion,
		"--key", fixtureRoot.Dist.Key,
		"--review-bootstrap-exception", "2026-01-02", "--reviewer", "fixture-reviewer",
	}
}

func TestFirstAdoption(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "first.")
		work := newTree(t, caseRoot, fixtureRoot)
		data := dataDirectory(work)
		evidence := filepath.Join(data, "evidence")
		result := runWriter(t, caseRoot, fixtureRoot, work, firstAdoptionArgs(), nil)
		checkIt(t, "first adoption published (status 0)", result.Status == 0, result.Combined())
		checkIt(t, "pin.json written", fileExists(filepath.Join(data, "pin.json")), "")
		checkIt(t, "evidence directory written", fileExists(filepath.Join(evidence, "arm64-cargo.asc")), "")
		dockerfile := string(harness.ReadFile(t, filepath.Join(work, "examples/layers/rust-dev/Dockerfile")))
		checkIt(t, "Dockerfile assertion unchanged when the channel matches",
			dockerfile == "ARG RUST_TOOLCHAIN="+rustfixture.Channel+"\nFROM fixture\n", dockerfile)
		checkIt(t, "writer prints the renewal it was given",
			strings.Contains(result.Stdout, "bootstrap exception: fixture-reviewer 2026-01-02"), result.Stdout)
	})
}

func TestIdempotentRepeat(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "repeat.")
		work, data := preparePinnedTree(t, caseRoot, fixtureRoot)
		before := snapshotTree(t, data)
		result := runWriter(t, caseRoot, fixtureRoot, work, []string{rustfixture.Channel}, nil)
		checkIt(t, "repeat run reports unchanged", strings.Contains(result.Stdout, "unchanged"), result.Stdout)
		checkIt(t, "repeat run changed no committed bytes", equalSnapshots(snapshotTree(t, data), before), "")
		checkIt(t, "repeat run exit 0", result.Status == 0, result.Stderr)
	})
}

func TestCheckOfflineAndCISafe(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "check.")
		work, _ := preparePinnedTree(t, caseRoot, fixtureRoot)
		result := runWriter(t, caseRoot, fixtureRoot, work, []string{"--check"}, map[string]string{"GITHUB_ACTIONS": "true"})
		checkIt(t, "--check passes under GITHUB_ACTIONS", result.Status == 0, result.Stderr)
		checkIt(t, "--check prints the committed selection", strings.Contains(result.Stdout, "channel="+rustfixture.Channel), result.Stdout)
	})
}

func TestRefusals(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "refusals.")
		work, _ := preparePinnedTree(t, caseRoot, fixtureRoot)
		result := runWriter(t, caseRoot, fixtureRoot, work, []string{rustfixture.Channel}, map[string]string{"GITHUB_ACTIONS": "true"})
		checkIt(t, "publishing under GITHUB_ACTIONS is refused with status 2", result.Status == 2, result.Stderr)
		result = runWriter(t, caseRoot, fixtureRoot, work, []string{"latest"}, nil)
		checkIt(t, "a floating channel is refused with status 2", result.Status == 2, result.Stderr)
		result = runWriter(t, caseRoot, fixtureRoot, work, nil, nil)
		checkIt(t, "missing channel is usage (status 2)", result.Status == 2, result.Stderr)
	})
}

func TestNonDirectoryClosure(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "closure-file.")
		work := newTree(t, caseRoot, fixtureRoot)
		closureFile := dataDirectory(work)
		if err := os.MkdirAll(filepath.Dir(closureFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(closureFile, []byte("not the closure directory\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		result := runWriter(t, caseRoot, fixtureRoot, work, []string{rustfixture.Channel}, nil)
		checkIt(t, "a file where the closure directory belongs is refused with status 1", result.Status == 1, result.Stderr)
		checkIt(t, "the refusal is the ancestor rule, naming the path",
			strings.Contains(result.Stderr, "non-directory destination ancestor: examples/layers/rust-dev/data/rust-toolchain"), result.Stderr)
		body := harness.ReadFile(t, closureFile)
		checkIt(t, "the refused run left the file where it was", string(body) == "not the closure directory\n", string(body))
	})
}

func TestPartialPinnedState(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "partial.")
		work, data := preparePinnedTree(t, caseRoot, fixtureRoot)
		if err := os.Remove(filepath.Join(data, "pin.json")); err != nil {
			t.Fatal(err)
		}
		result := runWriter(t, caseRoot, fixtureRoot, work, firstAdoptionArgs(), nil)
		checkIt(t, "partial pinned state is refused", result.Status == 1, result.Stderr)
		checkIt(t, "refusal names partial/unrecognized data", strings.Contains(result.Stderr, "partial or unrecognized"), result.Stderr)
	})
}

func TestStagingFailures(t *testing.T) {
	runRow(t, t.Name(), func() {
		faults := []struct {
			label string
			setup string
		}{
			{"second architecture bootstrap", "bootstrap-arm64"},
			{"last component signature", "last-signature"},
			{"manifest signature", "manifest-signature"},
			{"manifest checksum line", "manifest-checksum"},
			{"second architecture bootstrap identity", "bootstrap-elf"},
			{"wrong archive digest", "archive-digest"},
		}
		for _, fault := range faults {
			caseRoot := harness.TempDir(t, "stage-"+fault.setup+".")
			work, data := preparePinnedTree(t, caseRoot, fixtureRoot)
			before := snapshotTree(t, data)
			dockerfile := filepath.Join(work, "examples/layers/rust-dev/Dockerfile")
			dockerfileBefore := harness.ReadFile(t, dockerfile)
			result := runWriter(t, caseRoot, fixtureRoot, work,
				[]string{rustfixture.Channel, "--rustup", rustfixture.RustupVersion},
				map[string]string{"FIXTURE_FAULT": fault.setup})
			checkIt(t, fault.label+": staging fails", result.Status != 0, result.Stdout)
			checkIt(t, fault.label+": no destination changed", equalSnapshots(snapshotTree(t, data), before), "")
			checkIt(t, fault.label+": Dockerfile unchanged", bytes.Equal(harness.ReadFile(t, dockerfile), dockerfileBefore), "")
			left, err := retainedScratch(caseRoot)
			if err != nil {
				t.Fatal(err)
			}
			checkIt(t, fault.label+": no recovery material left behind", !left, "(retained work directory)")
		}
		controlRoot := harness.TempDir(t, "missing-scratch.")
		if _, err := retainedScratch(filepath.Join(controlRoot, "missing")); err == nil {
			t.Fatal("the scratch-cleanup check passed when the TMPDIR could not be read")
		}
	})
}

func TestBootstrapExceptionRenewal(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "renew.")
		work, data := preparePinnedTree(t, caseRoot, fixtureRoot)
		faulted := map[string]string{"FIXTURE_FAULT": "bootstrap-bytes"}
		result := runWriter(t, caseRoot, fixtureRoot, work, []string{rustfixture.Channel}, faulted)
		combined := result.Combined()
		checkIt(t, "changed bootstrap identity without review is refused",
			result.Status == 1 && strings.Contains(combined, "hash-only bootstrap exception requires renewed review"), combined)
		checkIt(t, "the refusal shows the old and new identity", strings.Contains(combined, "-> new"), combined)
		checkIt(t, "refused renewal left the committed pin byte-identical",
			equalSnapshots(snapshotTree(t, data), snapshotTree(t, fixtureRoot.Pinned)), "")
		result = runWriter(t, caseRoot, fixtureRoot, work,
			[]string{rustfixture.Channel, "--review-bootstrap-exception", "2026-02-03", "--reviewer", "second-reviewer"}, faulted)
		checkIt(t, "an explicit reviewed renewal publishes a visible proposal", result.Status == 0, result.Combined())
		var document map[string]any
		if err := json.Unmarshal(harness.ReadFile(t, filepath.Join(data, "pin.json")), &document); err != nil {
			t.Fatal(err)
		}
		exception, _ := document["bootstrap_exception"].(map[string]any)
		checkIt(t, "renewal records the new reviewer and date",
			exception["reviewer"] == "second-reviewer" && exception["reviewed_on"] == "2026-02-03", "")
	})
}

func TestFirstAdoptionPublicationFailure(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "adopt-fail.")
		work := newTree(t, caseRoot, fixtureRoot)
		data := dataDirectory(work)
		dockerfile := filepath.Join(work, "examples/layers/rust-dev/Dockerfile")
		dockerfileBefore := harness.ReadFile(t, dockerfile)
		args := firstAdoptionArgs()
		result := runWriterSeam(t, caseRoot, fixtureRoot, work, args, "fail-write=19")
		checkIt(t, "first adoption: failed publication exits 1", result.Status == 1, result.Combined())
		noFiles := true
		_ = filepath.WalkDir(data, func(path string, entry os.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				noFiles = false
			}
			return nil
		})
		checkIt(t, "first adoption: no pinned file survives the rollback", noFiles, "")
		_, statErr := os.Stat(data)
		checkIt(t, "first adoption: no empty directory survives to poison a retry", os.IsNotExist(statErr), "")
		checkIt(t, "first adoption: the Dockerfile is unchanged", bytes.Equal(harness.ReadFile(t, dockerfile), dockerfileBefore), "")
		result = runWriter(t, caseRoot, fixtureRoot, work, args, nil)
		checkIt(t, "first adoption: a clean retry after the failed rollback succeeds", result.Status == 0, result.Combined())
		checkIt(t, "first adoption: the retry published the pin", fileExists(filepath.Join(data, "pin.json")), "")
	})
}

func TestPublicationRollback(t *testing.T) {
	runRow(t, t.Name(), func() {
		second := getSecondFixture(t)
		caseRoot := harness.TempDir(t, "rollback.")
		work, data := preparePinnedTree(t, caseRoot, second)
		dockerfile := filepath.Join(work, "examples/layers/rust-dev/Dockerfile")
		dockerfileBefore := currentState(t, dockerfile)
		before := fullSnapshot(t, data)
		capture := filepath.Join(caseRoot, "capture")
		changed := changedFiles(fixtureRoot.Dist.Files, second.Dist.Files)
		checkIt(t, "the second upstream build really changes the committed bytes", changed > 20, fmt.Sprintf("changed=%d", changed))
		result := runWriter(t, caseRoot, second, work, []string{rustfixture.Channel},
			map[string]string{"AVM_PIN_FIXTURE_SEAMS": "fail-write=19", "AVM_PIN_FIXTURE_CAPTURE": capture})
		checkIt(t, "failed publication exits 1", result.Status == 1, result.Combined())
		logPath := filepath.Join(capture, "copies.log")
		logBody := ""
		if raw, err := os.ReadFile(logPath); err == nil {
			logBody = string(raw)
		}
		checkIt(t, "the failing destination really was written and truncated",
			fileExists(logPath) && strings.Contains(logBody, "publish 19"), logBody)
		checkIt(t, "failed publication restored every destination byte and mode",
			equalFullSnapshots(fullSnapshot(t, data), before), snapshotDifference(before, fullSnapshot(t, data)))
		checkIt(t, "failed publication restored the failing destination itself",
			currentState(t, dockerfile) == dockerfileBefore, "")
	})
}

func TestIncompleteBackup(t *testing.T) {
	runRow(t, t.Name(), func() {
		second := getSecondFixture(t)
		caseRoot := harness.TempDir(t, "backup-fail.")
		work, data := preparePinnedTree(t, caseRoot, second)
		dockerfile := filepath.Join(work, "examples/layers/rust-dev/Dockerfile")
		dockerfileBefore := currentState(t, dockerfile)
		before := fullSnapshot(t, data)
		capture := filepath.Join(caseRoot, "capture")
		blocked := filepath.Join(data, "pin.json")
		info, err := os.Stat(blocked)
		if err != nil {
			t.Fatal(err)
		}
		blockedMode := info.Mode().Perm()
		if err := os.Chmod(blocked, 0o000); err != nil {
			t.Fatal(err)
		}
		result := runWriter(t, caseRoot, second, work, []string{rustfixture.Channel},
			map[string]string{"AVM_PIN_FIXTURE_CAPTURE": capture})
		if err := os.Chmod(blocked, blockedMode); err != nil {
			t.Fatal(err)
		}
		checkIt(t, "a failed backup exits 1", result.Status == 1, result.Combined())
		copiesLog := ""
		if raw, err := os.ReadFile(filepath.Join(capture, "copies.log")); err == nil {
			copiesLog = string(raw)
		}
		hasPublish := false
		for _, line := range strings.Split(copiesLog, "\n") {
			if strings.HasPrefix(line, "publish ") {
				hasPublish = true
			}
		}
		checkIt(t, "a failed backup copies nothing into a destination", !hasPublish, copiesLog)
		checkIt(t, "a failed backup changed no destination byte or mode",
			equalFullSnapshots(fullSnapshot(t, data), before) && currentState(t, dockerfile) == dockerfileBefore, "")
	})
}

func TestRestorationFailure(t *testing.T) {
	runRow(t, t.Name(), func() {
		second := getSecondFixture(t)
		caseRoot := harness.TempDir(t, "restore-fail.")
		work, data := preparePinnedTree(t, caseRoot, second)
		blocked := filepath.Join(data, "evidence", "rustup-amd64.sha256")
		before := fullSnapshot(t, data)
		if err := os.Chmod(blocked, 0o400); err != nil {
			t.Fatal(err)
		}
		var result WriterResult
		func() {
			defer func() {
				_ = os.Chmod(blocked, 0o600)
				cleanupRetained(result)
			}()
			result = runWriter(t, caseRoot, second, work, []string{rustfixture.Channel}, nil)
			retained := retainedWork(result)
			checkIt(t, "a failed restoration exits 3", result.Status == 3, result.Combined())
			pinBefore := harness.ReadFile(t, filepath.Join(fixtureRoot.Pinned, "pin.json"))
			pinAfter := harness.ReadFile(t, filepath.Join(data, "pin.json"))
			checkIt(t, "a failed restoration still restored the earlier destinations", bytes.Equal(pinAfter, pinBefore), "")
			checkIt(t, "a failed restoration retains a recovery map and backups",
				retained != "" && fileExists(filepath.Join(retained, "recovery.json")) && dirExists(filepath.Join(retained, "backup")), retained)
			destinationsOK := false
			createdOK := false
			if retained != "" {
				if raw, err := os.ReadFile(filepath.Join(retained, "recovery.json")); err == nil {
					var plan map[string]any
					if err := json.Unmarshal(raw, &plan); err == nil {
						destinations, _ := plan["destinations"].([]any)
						destinationsOK = len(destinations) == 20
						if destinationsOK {
							for _, entry := range destinations {
								object, _ := entry.(map[string]any)
								if object == nil {
									destinationsOK = false
									break
								}
								for _, key := range []string{"destination", "existed", "backup"} {
									if _, present := object[key]; !present {
										destinationsOK = false
									}
								}
							}
						}
						created, _ := plan["created_directories"].([]any)
						createdOK = plan["created_directories"] != nil && len(created) == 0
					}
				}
			}
			checkIt(t, "the recovery map names every destination and its ownership", destinationsOK, "")
			checkIt(t, "the recovery map records the directories this run created", createdOK, "")
		}()
		checkIt(t, "the restored bytes after a failed restoration match the snapshot for earlier files",
			fullSnapshot(t, data)["pin.json"] == before["pin.json"], "")
	})
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func TestPublicationSignalWindows(t *testing.T) {
	runRow(t, t.Name(), func() {
		second := getSecondFixture(t)
		labels := []struct {
			label     string
			seams     string
			code      int
			message   string
			retention string
		}{
			{"backup", "pause-at=backup:0", 143, "interrupted before publication; sources unchanged", "none"},
			{"complete-backup", "pause-at=publish:0", 143, "publication interrupted; sources restored", "backups"},
			{"published-window", "pause-at=returned", 3, "publication result undecided when the signal arrived", "recovery"},
			{"decided-window", "pause-at=decided", 3, "publication result undecided when the signal arrived", "recovery"},
		}
		for _, label := range labels {
			caseRoot := harness.TempDir(t, "signal-"+label.label+".")
			work, data := preparePinnedTree(t, caseRoot, second)
			before := fullSnapshot(t, data)
			dockerfile := filepath.Join(work, "examples/layers/rust-dev/Dockerfile")
			dockerfileBefore := currentState(t, dockerfile)
			result := runWriterSeam(t, caseRoot, second, work, []string{rustfixture.Channel}, label.seams)
			func() {
				defer cleanupRetained(result)
				retained := retainedPaths(result)
				checkIt(t, "signal "+label.label+": exits "+itoa(label.code), result.Status == label.code, result.Combined())
				checkIt(t, "signal "+label.label+": reports the documented outcome", strings.Contains(result.Combined(), label.message), result.Stderr)
				if label.retention == "none" {
					checkIt(t, "signal "+label.label+": sources are unchanged",
						equalFullSnapshots(fullSnapshot(t, data), before) && currentState(t, dockerfile) == dockerfileBefore,
						snapshotDifference(before, fullSnapshot(t, data)))
					checkIt(t, "signal "+label.label+": no recovery material is retained", len(retained) == 0, strings.Join(retained, ","))
				} else {
					unchanged := equalFullSnapshots(fullSnapshot(t, data), before) && currentState(t, dockerfile) == dockerfileBefore
					checkIt(t, "signal "+label.label+": sources are unchanged or a complete published set",
						unchanged || writerCheck(t, caseRoot, second, work),
						snapshotDifference(before, fullSnapshot(t, data)))
					complete := false
					for _, path := range retained {
						if label.retention == "backups" {
							if fileExists(filepath.Join(path, "backup", ".complete")) {
								complete = true
							}
						} else if fileExists(filepath.Join(path, "recovery.json")) {
							complete = true
						}
					}
					checkIt(t, "signal "+label.label+": recovery material is retained", len(retained) > 0 && complete, strings.Join(retained, ","))
				}
			}()
		}
	})
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func TestReadOnlyCheckWritesNothing(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "bytecode.")
		work, _ := preparePinnedTree(t, caseRoot, fixtureRoot)
		before := fullSnapshot(t, work)
		result := runWriter(t, caseRoot, fixtureRoot, work, []string{"--check"}, nil)
		checkIt(t, "the shell writer --check runs without the caller setting the variable", result.Status == 0, result.Stderr)
		checkIt(t, "the shell writer --check writes no byte or mode in the tree",
			equalFullSnapshots(fullSnapshot(t, work), before), snapshotDifference(before, fullSnapshot(t, work)))
	})
}

func TestSignalDuringStaging(t *testing.T) {
	runRow(t, t.Name(), func() {
		caseRoot := harness.TempDir(t, "signal-stage.")
		work, data := preparePinnedTree(t, caseRoot, fixtureRoot)
		before := snapshotTree(t, data)
		result := runWriterSignalledAfter(t, caseRoot, fixtureRoot, work, []string{rustfixture.Channel})
		checkIt(t, "signal while staging reports 128+15", result.Status == 143, result.Combined())
		checkIt(t, "sources unchanged after a staging signal", equalSnapshots(snapshotTree(t, data), before), "")
		left, err := retainedScratch(caseRoot)
		if err != nil {
			t.Fatal(err)
		}
		checkIt(t, "staging signal left no recovery material", !left && len(retainedPaths(result)) == 0, strings.Join(retainedPaths(result), ","))
	})
}
