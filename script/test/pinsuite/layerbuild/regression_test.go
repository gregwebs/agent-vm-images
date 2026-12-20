package layerbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func waitForNonEmptyFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func TestEgressOwnedFilesListerFailure(t *testing.T) {
	ws := newWorkspace(t)
	r := runCase(t, ws, runSpec{
		Name:           "lister-fails",
		Mode:           "healthy",
		FakeEgressMode: "owned-files-fails",
	})
	verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
	check(t, "an egress lister failure exits 1", r.status == 1, r.describe(""))
	check(t, "the lister failure names the owned-file listing",
		strings.Contains(r.output, "cannot list the egress evidence files"), r.describe(""))
	check(t, "the lister failure records PREFLIGHT FAIL once",
		countLinesContaining(verdicts, "PREFLIGHT FAIL") == 1, r.describe(verdicts))
	check(t, "the lister failure records PULL NOT-RUN",
		strings.Contains(verdicts, "PULL NOT-RUN"), r.describe(verdicts))
	check(t, "the lister failure records BUILD NOT-RUN",
		strings.Contains(verdicts, "BUILD NOT-RUN"), r.describe(verdicts))
	check(t, "the lister failure records INSPECT NOT-RUN",
		strings.Contains(verdicts, "INSPECT NOT-RUN"), r.describe(verdicts))
	check(t, "the lister failure adds no EGRESS verdict before validation",
		countLinesContaining(verdicts, "EGRESS") == 0, r.describe(verdicts))
	check(t, "the lister failure completes cleanup without an owned tag",
		catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
}

func TestEvidenceWriteFailuresFailRun(t *testing.T) {
	rows := []struct {
		name           string
		mode           string
		fakeEgressMode string
	}{
		{"cleanup.txt", "healthy", "owned-files-creates-cleanup-dir"},
		{"evidence.txt", "evidence-conflict", "healthy"},
		{"durations.txt", "durations-conflict", "healthy"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ws := newWorkspace(t)
			r := runCase(t, ws, runSpec{
				Name:           "evidence-write-" + sanitizeName(row.name),
				Mode:           row.mode,
				FakeEgressMode: row.fakeEgressMode,
			})
			check(t, fmt.Sprintf("%s: an evidence write failure exits non-zero", row.name),
				r.status != 0, r.describe(""))
			check(t, fmt.Sprintf("%s: an evidence write failure prints no PASS", row.name),
				countLinesContaining(r.output, "layer-build: PASS") == 0, r.describe(""))
			check(t, fmt.Sprintf("%s: an evidence write failure is diagnosed", row.name),
				strings.Contains(r.output, "layer-build: evidence write failed"), r.describe(""))
		})
	}
}

func TestSignalDuringSlowBuild(t *testing.T) {
	rows := []struct {
		name string
		sig  syscall.Signal
		want int
	}{
		{"INT", syscall.SIGINT, 130},
		{"TERM", syscall.SIGTERM, 143},
		{"HUP", syscall.SIGHUP, 129},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ws := newWorkspace(t)
			r := prepareRun(t, ws, runSpec{
				Name:           "signal-" + row.name,
				Mode:           "build-sleeps",
				FakeEgressMode: "healthy",
				ExtraEnv: map[string]string{
					"LAYER_BUILD_SUPERVISED": "1",
				},
			})
			child := startChild(t, r.argv, r.dir, r.env, r.logPath)
			waitForNonEmptyFile(t, filepath.Join(r.stateDir, "build-started"), 5*time.Second)
			child.signal(row.sig)
			status, output := child.wait(t, 15*time.Second)
			result := &caseResult{status: status, output: output, preparedRun: r}
			verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
			durations := readTestFile(t, filepath.Join(r.evid, "durations.txt"))
			evidence := readTestFile(t, filepath.Join(r.evid, "evidence.txt"))
			check(t, fmt.Sprintf("%s: the signal status is %d", row.name, row.want),
				status == row.want, result.describe(""))
			check(t, fmt.Sprintf("%s: BUILD is the failing phase", row.name),
				strings.Contains(verdicts, "BUILD FAIL"), result.describe(verdicts))
			check(t, fmt.Sprintf("%s: INSPECT is NOT-RUN", row.name),
				strings.Contains(verdicts, "INSPECT NOT-RUN"), result.describe(verdicts))
			check(t, fmt.Sprintf("%s: the interrupted build duration is recorded", row.name),
				countRegexLines(durations, `^build seconds=[0-9]+ status=interrupted$`) == 1,
				result.describe(durations))
			check(t, fmt.Sprintf("%s: cleanup removes the owned tag", row.name),
				catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0",
				result.describe(""))
			check(t, fmt.Sprintf("%s: the evidence records removed cleanup", row.name),
				strings.Contains(evidence, "cleanup=removed"), result.describe(evidence))
		})
	}
}

func TestIgnoredSignalsStayIgnored(t *testing.T) {
	t.Run("background SIGINT", func(t *testing.T) {
		ws := newWorkspace(t)
		pidfile := filepath.Join(ws.root, "background.pid")
		wrapper := filepath.Join(ws.root, "background.sh")
		writeTestFile(t, wrapper,
			"#!/usr/bin/env bash\n\"$@\" &\nchild=$!\nprintf '%s\\n' \"$child\" > \"$LAYERBUILD_TEST_PIDFILE\"\nwait \"$child\"\n",
			0o755)
		r := prepareRun(t, ws, runSpec{
			Name:           "ignored-int",
			Mode:           "build-sleeps",
			FakeEgressMode: "healthy",
			ExtraEnv: map[string]string{
				"LAYER_BUILD_SUPERVISED":  "1",
				"LAYERBUILD_TEST_PIDFILE": pidfile,
			},
		})
		argv := append([]string{"bash", wrapper}, r.argv...)
		child := startChild(t, argv, r.dir, r.env, r.logPath)
		waitForNonEmptyFile(t, filepath.Join(r.stateDir, "build-started"), 5*time.Second)
		waitForNonEmptyFile(t, pidfile, 5*time.Second)
		pid, err := strconv.Atoi(strings.TrimSpace(readTestFile(t, pidfile)))
		require(t, err == nil, "cannot parse %s: %v", pidfile, err)
		require(t, syscall.Kill(pid, syscall.SIGINT) == nil, "cannot signal %d", pid)
		status, output := child.wait(t, 15*time.Second)
		result := &caseResult{status: status, output: output, preparedRun: r}
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "an inherited SIGINT ignore keeps the run alive", status == 0, result.describe(""))
		check(t, "the background run still passes BUILD",
			strings.Contains(verdicts, "BUILD PASS"), result.describe(verdicts))
		check(t, "the background run still cleans up",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0",
			result.describe(""))
	})

	t.Run("nohup SIGHUP", func(t *testing.T) {
		nohupPath, err := exec.LookPath("nohup")
		require(t, err == nil, "nohup is required for the inherited-SIGHUP case: %v", err)
		ws := newWorkspace(t)
		r := prepareRun(t, ws, runSpec{
			Name:           "ignored-hup",
			Mode:           "build-sleeps",
			FakeEgressMode: "healthy",
			ExtraEnv: map[string]string{
				"LAYER_BUILD_SUPERVISED": "1",
			},
		})
		argv := append([]string{nohupPath}, r.argv...)
		child := startChild(t, argv, r.dir, r.env, r.logPath)
		waitForNonEmptyFile(t, filepath.Join(r.stateDir, "build-started"), 5*time.Second)
		child.signal(syscall.SIGHUP)
		status, output := child.wait(t, 15*time.Second)
		result := &caseResult{status: status, output: output, preparedRun: r}
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "an inherited SIGHUP ignore keeps the run alive", status == 0, result.describe(""))
		check(t, "the nohup run still passes BUILD",
			strings.Contains(verdicts, "BUILD PASS"), result.describe(verdicts))
		check(t, "the nohup run still cleans up",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0",
			result.describe(""))
	})
}

func TestMissingPython3FailsBeforeEvidence(t *testing.T) {
	ws := newWorkspace(t)
	emptyBin := filepath.Join(ws.root, "no-python-bin")
	if err := os.MkdirAll(emptyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	evid := filepath.Join(ws.root, "evidence", "no-python")
	if err := os.MkdirAll(evid, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(evid, "verdicts.txt"), "KEEP\n", 0o644)
	r := runCase(t, ws, runSpec{
		Name: "no-python",
		Args: []string{"--layer", "rust-dev", "--platform", suite.hostPlatform, "--evidence-dir", evid},
		ExtraEnv: map[string]string{
			"PATH": emptyBin,
		},
	})
	check(t, "a missing python3 exits 127", r.status == 127, r.describe(""))
	check(t, "a missing python3 is diagnosed",
		strings.Contains(r.output, "layer-build: python3 not found"), r.describe(""))
	check(t, "a missing python3 leaves the evidence untouched",
		catFile(t, filepath.Join(evid, "verdicts.txt")) == "KEEP", r.describe(""))
	_, err := os.Stat(filepath.Join(evid, "evidence.txt"))
	check(t, "a missing python3 writes no evidence file", os.IsNotExist(err), r.describe(""))
}
