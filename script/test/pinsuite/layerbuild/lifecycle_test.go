package layerbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHealthyColdBuild(t *testing.T) {
	section(t, "healthy cold build", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Name: "healthy"})
		host := suite.hostPlatform
		buildArgv := readTestFile(t, filepath.Join(r.stateDir, "build-argv"))
		pulled := catFile(t, filepath.Join(r.stateDir, "pulled"))
		argvLog := readTestFile(t, filepath.Join(r.stateDir, "argv.log"))
		firstTag := catFile(t, filepath.Join(r.evid, "owned-tag.txt"))
		check(t, "a healthy run exits 0", r.status == 0, r.describe(""))
		check(t, "the verdict names layer and platform",
			strings.Contains(r.output, "PASS layer=rust-dev platform="+host), r.describe(""))
		check(t, "the owned tag was removed",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
		check(t, "every phase passed",
			countLinesContaining(readTestFile(t, filepath.Join(r.evid, "verdicts.txt")), "PASS") == 5,
			r.describe(readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))))
		check(t, "the build is cold", strings.Contains(buildArgv, "--no-cache"), r.describe(buildArgv))
		check(t, "the build is native", strings.Contains(buildArgv, "--platform "+host), r.describe(buildArgv))
		check(t, "the exact context is built", strings.Contains(buildArgv, "examples/layers/rust-dev"), r.describe(buildArgv))
		check(t, "the committed parent is pulled for this platform",
			pulled == host+" "+r.parent, r.describe(pulled))
		pulledParent := ""
		if fields := strings.Fields(pulled); len(fields) >= 2 {
			pulledParent = fields[1]
		}
		check(t, "the build gets the pulled committed parent",
			strings.Contains(buildArgv, "--build-arg BASE_IMAGE="+pulledParent), r.describe(buildArgv))
		check(t, "the run owns exactly one tag",
			countLinesContaining(buildArgv, "agent-vm-layer-build:") == 1, r.describe(buildArgv))
		check(t, "the recorded owned tag is the tag that was built",
			firstTag != "" && strings.Contains(buildArgv, firstTag), r.describe(buildArgv+"\n"+firstTag))
		pullLine := lineNumberWithPrefix(argvLog, "pull ")
		buildLine := lineNumberWithPrefix(argvLog, "build ")
		inspectLine := lineNumberWithPrefix(argvLog, "image inspect agent-vm-layer-build:")
		order := "pull-build-inspect"
		if pullLine <= 0 || buildLine <= pullLine || inspectLine <= buildLine {
			order = fmt.Sprintf("%d/%d/%d", pullLine, buildLine, inspectLine)
		}
		check(t, "the pull, the build and the output inspection happen in that order",
			order == "pull-build-inspect", r.describe(argvLog))
		check(t, "the parent is pulled exactly once",
			countLinesWithPrefix(argvLog, "pull ") == 1, r.describe(argvLog))
		check(t, "only one image is removed",
			countLinesContaining(argvLog, "image rm") == 1, r.describe(argvLog))
	})
}

func TestOddScratchPath(t *testing.T) {
	section(t, "a scratch path the host allows still runs", func(t *testing.T) {
		ws := newWorkspace(t)
		oddRoot := filepath.Join(ws.root, "odd dir's name")
		r := runCase(t, ws, runSpec{Name: "odd-root", ScratchRoot: oddRoot})
		check(t, "a healthy run under a path with a space and a quote exits 0", r.status == 0, r.describe(""))
		check(t, "the run under the odd path passed every phase",
			strings.Contains(r.output, "PASS layer=rust-dev platform="+suite.hostPlatform), r.describe(""))
		stateArgv := filepath.Join(oddRoot, "state", "odd-root", "argv.log")
		recorded := "lost"
		if info, err := os.Stat(stateArgv); err == nil && info.Size() > 0 {
			recorded = "recorded"
		}
		check(t, "the fake docker recorded argv in the state directory it was given",
			recorded == "recorded", r.describe(recorded))
		check(t, "the odd path reaches cleanup with the owned tag removed",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
	})
}

func TestNoDockerDaemon(t *testing.T) {
	section(t, "the runner needs no Docker daemon", func(t *testing.T) {
		ws := newWorkspace(t)
		check(t, "the control points DOCKER_HOST at a socket that cannot exist",
			selftestDockerHost == "unix:///nonexistent-layer-build-selftest.sock", selftestDockerHost)
		r := runCase(t, ws, runSpec{Name: "daemon-free", DockerHost: selftestDockerHost})
		argvLog := readTestFile(t, filepath.Join(r.stateDir, "argv.log"))
		check(t, "a healthy run exits 0 without a daemon", r.status == 0, r.describe(""))
		check(t, "the shared builder guard and the runner both reached the fake docker",
			countLinesWithPrefix(argvLog, "buildx inspect") == 2, r.describe(argvLog))
	})
}

func TestFreshTagPerRun(t *testing.T) {
	section(t, "every run owns a fresh tag", func(t *testing.T) {
		ws := newWorkspace(t)
		first := runCase(t, ws, runSpec{Name: "fresh-first"})
		require(t, first.status == 0, "the first healthy run failed\n%s", first.describe(""))
		second := runCase(t, ws, runSpec{Name: "fresh-second"})
		check(t, "a second healthy run exits 0", second.status == 0, second.describe(""))
		firstTag := catFile(t, filepath.Join(first.evid, "owned-tag.txt"))
		secondTag := catFile(t, filepath.Join(second.evid, "owned-tag.txt"))
		distinct := firstTag
		if firstTag != secondTag {
			distinct = "distinct"
		}
		check(t, "a second run cannot reuse the first run tag",
			distinct == "distinct", first.describe(firstTag+" vs "+secondTag))
	})
}

func TestForeignTagUntouched(t *testing.T) {
	section(t, "a foreign tag is never touched", func(t *testing.T) {
		ws := newWorkspace(t)
		stateDir := filepath.Join(ws.root, "state", "foreign")
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		foreignID := fmt.Sprintf("sha256:%064d", 7)
		writeTestFile(t, filepath.Join(stateDir, "tag-id.foreign:keep"), foreignID+"\n", 0o644)
		writeTestFile(t, filepath.Join(stateDir, "tag-platform.foreign:keep"), "linux/amd64\n", 0o644)
		r := runCase(t, ws, runSpec{Name: "foreign"})
		argvLog := readTestFile(t, filepath.Join(stateDir, "argv.log"))
		check(t, "a run sharing the daemon still passes", r.status == 0, r.describe(""))
		check(t, "the foreign image is still there",
			catFile(t, filepath.Join(stateDir, "tag-id.foreign:keep")) == foreignID, r.describe(""))
		check(t, "the foreign tag is never named",
			countLinesContaining(argvLog, "foreign:keep") == 0, r.describe(argvLog))
	})
}

func TestWrongPlatformRefused(t *testing.T) {
	section(t, "a wrong platform image is not acceptance", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Mode: "wrong-platform", Name: "wrong-platform"})
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "a wrong-platform image fails the run", r.status != 0, r.describe(""))
		check(t, "the mismatch is named",
			strings.Contains(r.output, "built image platform mismatch"), r.describe(""))
		check(t, "the failing phase is recorded",
			countLinesContaining(verdicts, "INSPECT FAIL") == 1, r.describe(verdicts))
	})
}

func TestFailedBuildSkipsInspect(t *testing.T) {
	section(t, "a failed build never reaches output inspection", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Mode: "build-fails", Name: "build-fails"})
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		evidence := readTestFile(t, filepath.Join(r.evid, "evidence.txt"))
		durations := readTestFile(t, filepath.Join(r.evid, "durations.txt"))
		_, inspectErr := os.Stat(filepath.Join(r.evid, "image-inspect.log"))
		inspectState := "uninspected"
		if inspectErr == nil {
			inspectState = "inspected"
		}
		check(t, "a failed build fails the run", r.status != 0, r.describe(""))
		check(t, "a failed build produces no output-inspection evidence",
			inspectState == "uninspected", r.describe(inspectState))
		check(t, "the build failure is recorded", strings.Contains(verdicts, "BUILD FAIL"), r.describe(verdicts))
		check(t, "the unrun phase is not a pass", strings.Contains(verdicts, "INSPECT NOT-RUN"), r.describe(verdicts))
		check(t, "a confirmed absent tag after a failed build is not a cleanup failure",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
		check(t, "the absence is recorded as such", strings.Contains(evidence, "cleanup=absent"), r.describe(evidence))
		check(t, "the cleanup removal duration is recorded",
			countRegexLines(durations, `^cleanup-remove seconds=[0-9]+ status=[0-9]+$`) == 1,
			r.describe(durations))
		check(t, "the cleanup confirmation inspect writes no duration line",
			countLinesWithPrefix(durations, "cleanup-inspect") == 0, r.describe(durations))
	})
}

func TestMalformedInspectRefused(t *testing.T) {
	section(t, "a malformed output inspection is not acceptance", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Mode: "image-inspect-fails", Name: "image-inspect-fails"})
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "a malformed inspection fails the run", r.status != 0, r.describe(""))
		check(t, "the malformed evidence is named",
			strings.Contains(r.output, "built image inspection has no ID"), r.describe(""))
		check(t, "the phase never passes",
			countLinesContaining(verdicts, "INSPECT PASS") == 0, r.describe(verdicts))
	})
}

func TestRequestLabelsRequired(t *testing.T) {
	section(t, "the built image must carry the request labels", func(t *testing.T) {
		ws := newWorkspace(t)
		healthy := runCase(t, ws, runSpec{Name: "labels-healthy"})
		require(t, healthy.status == 0, "the healthy run failed\n%s", healthy.describe(""))
		healthyEvidence := readTestFile(t, filepath.Join(healthy.evid, "evidence.txt"))
		check(t, "a healthy run records the label check",
			strings.Contains(healthyEvidence, "network_requests=checked"), healthy.describe(healthyEvidence))
		r := runCase(t, ws, runSpec{Mode: "labels-missing", Name: "labels-missing"})
		networkLog := readTestFile(t, filepath.Join(r.evid, "network-requests.log"))
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "a built image without its request label fails the run", r.status != 0, r.describe(""))
		check(t, "the missing label is named",
			strings.Contains(networkLog, "did not reach the final stage"), r.describe(networkLog))
		check(t, "the owned tag is still removed after a label failure",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
		check(t, "the failing phase is recorded", strings.Contains(verdicts, "INSPECT FAIL"), r.describe(verdicts))
	})
}

func TestParentRequestLabelNotRewritten(t *testing.T) {
	section(t, "a layer cannot rewrite its parent request label", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Mode: "parent-label-overwritten", Name: "parent-label-overwritten"})
		networkLog := readTestFile(t, filepath.Join(r.evid, "network-requests.log"))
		check(t, "a rewritten inherited label fails the run", r.status != 0, r.describe(""))
		check(t, "the rewritten value is named",
			strings.Contains(networkLog, "but the sources and parent imply"), r.describe(networkLog))
	})
}

func TestEgressSmokeOrder(t *testing.T) {
	section(t, "the egress smoke runs on the owned tag, before cleanup", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Name: "egress-order"})
		require(t, r.status == 0, "the healthy egress run failed\n%s", r.describe(""))
		evidence := readTestFile(t, filepath.Join(r.evid, "evidence.txt"))
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		egressArgv := readTestFile(t, filepath.Join(r.stateDir, "egress-argv.log"))
		argvLog := readTestFile(t, filepath.Join(r.stateDir, "argv.log"))
		tag := catFile(t, filepath.Join(r.evid, "owned-tag.txt"))
		check(t, "the fixture is recorded", strings.Contains(evidence, "egress_fixture=yes"), r.describe(evidence))
		check(t, "a layer with a fixture gets the egress bounds",
			strings.Contains(evidence, "supervisor=5700/290"), r.describe(evidence))
		check(t, "the egress phase passed", strings.Contains(verdicts, "EGRESS PASS"), r.describe(verdicts))
		check(t, "the smoke ran on the tag this run built",
			tag != "" && strings.Contains(egressArgv, tag), r.describe(egressArgv))
		check(t, "the smoke was given an evidence directory",
			strings.Contains(egressArgv, "--evidence-dir"), r.describe(egressArgv))
		egressLine := lineNumberWithPrefix(argvLog, "egress-runner ")
		removeLine := lineNumberWithPrefix(argvLog, "image rm ")
		order := fmt.Sprintf("%d/%d", egressLine, removeLine)
		if egressLine > 0 && removeLine > egressLine {
			order = "egress-before-removal"
		}
		check(t, "the smoke runs before the owned tag is removed",
			order == "egress-before-removal", r.describe(argvLog))
	})
}

func TestFailingEgressCleansUp(t *testing.T) {
	section(t, "a failing egress smoke fails the run and still cleans up", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Mode: "egress-fails", Name: "egress-fails"})
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "a failed smoke fails the run", r.status != 0, r.describe(""))
		check(t, "the egress phase is the failure", strings.Contains(verdicts, "EGRESS FAIL"), r.describe(verdicts))
		check(t, "the owned tag is still removed after a failed smoke",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
	})
}

func TestNoFixtureBounds(t *testing.T) {
	section(t, "a layer without a fixture keeps today's bounds", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Name: "wirenboard", Layer: "wirenboard-cpp"})
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		evidence := readTestFile(t, filepath.Join(r.evid, "evidence.txt"))
		egressPath := filepath.Join(r.stateDir, "egress-argv.log")
		invoked := "never"
		if info, err := os.Stat(egressPath); err == nil && info.Size() > 0 {
			invoked = "invoked"
		}
		check(t, "a layer without a fixture still passes", r.status == 0, r.describe(""))
		check(t, "a layer without a fixture runs four phases",
			countLinesContaining(verdicts, "PASS") == 4, r.describe(verdicts))
		check(t, "a layer without a fixture keeps the current bounds",
			strings.Contains(evidence, "supervisor=4500/90"), r.describe(evidence))
		check(t, "the absent fixture is recorded",
			strings.Contains(evidence, "egress_fixture=none"), r.describe(evidence))
		check(t, "the smoke is never invoked for a layer without a fixture",
			invoked == "never", r.describe(invoked))
	})
}

func TestSymlinkedFixtureRefused(t *testing.T) {
	section(t, "a symlinked fixture is refused in PREFLIGHT", func(t *testing.T) {
		ws := newWorkspace(t)
		controlLayer := "network-requests-symlink-control"
		scratch := filepath.Join(ws.root, "symlink-repo")
		for _, directory := range []string{
			filepath.Join(scratch, "script", "test", "fixtures", "network-requests"),
			filepath.Join(scratch, "examples", "layers", controlLayer),
			filepath.Join(scratch, "target", "avm-ci-bin"),
		} {
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writeTestFile(t, filepath.Join(scratch, "go.mod"), "module scratch\n\ngo 1.27.0\n", 0o644)
		writeTestFile(t, filepath.Join(scratch, "examples", "layers", controlLayer, "Dockerfile"), "FROM scratch\n", 0o644)
		writeTestFile(t, filepath.Join(scratch, "examples", "layers", controlLayer, "pre-existing-file"), "keep me\n", 0o644)
		// Copy the runner's children from the real checkout.
		writeTestFile(t, filepath.Join(scratch, "script", "test", "host-watchdog.py"),
			readTestFile(t, filepath.Join(suite.repoRoot, "script/test/host-watchdog.py")), 0o644)
		copyExecutable(t, filepath.Join(suite.repoRoot, "script/test/network-requests-egress.sh"),
			filepath.Join(scratch, "script", "test", "network-requests-egress.sh"))
		controlFixture := filepath.Join(scratch, "script", "test", "fixtures", "network-requests", controlLayer)
		if err := os.Symlink(filepath.Join(suite.repoRoot, "script/test/fixtures/network-requests/rust-dev"), controlFixture); err != nil {
			t.Fatal(err)
		}
		evid := filepath.Join(scratch, "evidence", "egress-symlink")
		if err := os.MkdirAll(evid, 0o755); err != nil {
			t.Fatal(err)
		}
		spec := runSpec{Name: "egress-symlink", ScratchRoot: scratch, Layer: controlLayer}
		prepared := prepareRun(t, ws, spec)
		prepared.evid = evid
		prepared.logPath = filepath.Join(ws.root, "egress-symlink.log")
		delete(prepared.env, "LAYER_BUILD_EGRESS_RUNNER")
		args := []string{"--layer", controlLayer, "--platform", suite.hostPlatform, "--evidence-dir", evid}
		scratchBinary := filepath.Join(scratch, "target", "avm-ci-bin", "avm-ci")
		copyExecutable(t, suite.avmCI, scratchBinary)
		argv := append([]string{scratchBinary, "layer-build"}, args...)
		status, output := runChild(t, argv, ws.root, prepared.env, prepared.logPath)
		result := &caseResult{status: status, output: output, preparedRun: prepared}
		result.evid = evid
		check(t, "a symlinked fixture is refused", result.status != 0, result.describe(""))
		check(t, "the symlink is named",
			strings.Contains(result.output, "is a symlink, not a real fixture directory"), result.describe(""))
		verdicts := readTestFile(t, filepath.Join(evid, "verdicts.txt"))
		check(t, "the refusal is the recorded verdict",
			countLinesContaining(verdicts, "PREFLIGHT FAIL") == 1, result.describe(verdicts))
		check(t, "a file already in the control context is not removed",
			catFile(t, filepath.Join(scratch, "examples", "layers", controlLayer, "pre-existing-file")) == "keep me",
			result.describe(""))
		info, linkErr := os.Lstat(controlFixture)
		linkState := "gone"
		if linkErr == nil && info.Mode()&os.ModeSymlink != 0 {
			linkState = "kept"
		}
		check(t, "the control fixture symlink is left alone", linkState == "kept", result.describe(linkState))
		plantedContext := "clean"
		if _, err := os.Stat(filepath.Join(suite.repoRoot, "examples/layers", controlLayer)); err == nil {
			plantedContext = "planted"
		}
		check(t, "the control context was not planted in the real checkout",
			plantedContext == "clean", result.describe(plantedContext))
		plantedFixture := "clean"
		if _, err := os.Lstat(filepath.Join(suite.repoRoot, "script/test/fixtures/network-requests", controlLayer)); err == nil {
			plantedFixture = "planted"
		}
		check(t, "the control fixture was not planted in the real checkout",
			plantedFixture == "clean", result.describe(plantedFixture))
	})
}

func TestHungSmokeBounded(t *testing.T) {
	section(t, "a hung smoke is bounded by the phase grace", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{
			Name: "egress-hangs", EgressBounds: "5:2:4000:3", FakeEgressMode: "egress-hangs",
		})
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		durations := readTestFile(t, filepath.Join(r.evid, "durations.txt"))
		check(t, "a hung smoke fails the run", r.status != 0, r.describe(""))
		check(t, "the egress phase is the failure", strings.Contains(verdicts, "EGRESS FAIL"), r.describe(verdicts))
		check(t, "the bound, not a signal, ended the smoke",
			countRegexLines(durations, `^egress seconds=[0-9]+ status=124$`) == 1, r.describe(durations))
		check(t, "the TERM reached the smoke and it finalized its evidence",
			strings.Contains(readTestFile(t, filepath.Join(r.stateDir, "egress-finalized")), "finalized"), r.describe(""))
		check(t, "the owned tag is still removed after a hung smoke",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=0", r.describe(""))
	})
}

func TestSupervisorTermDuringEgress(t *testing.T) {
	section(t, "a supervisor TERM during EGRESS still reaches cleanup", func(t *testing.T) {
		watchdog := filepath.Join(suite.repoRoot, "script/test/host-watchdog.py")
		info, err := os.Stat(watchdog)
		sibling := filepath.Join(filepath.Dir(watchdog), "inner-watchdog-fault.py")
		siblingInfo, siblingErr := os.Stat(sibling)
		condition := err == nil && !info.IsDir() && siblingErr == nil && !siblingInfo.IsDir()
		check(t, "the fault fixture loads the watchdog this runner is configured with",
			condition, fmt.Sprintf("%s %s", watchdog, sibling))
	})

	section(t, "a cleanup transcript is held by the gate until it is released", func(t *testing.T) {
		ws := newWorkspace(t)
		gateBin := filepath.Join(ws.root, "cleanup-gate", "bin")
		if err := os.MkdirAll(gateBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(suite.testtools, filepath.Join(gateBin, "tee")); err != nil {
			t.Fatal(err)
		}
		gateRelease := filepath.Join(ws.root, "state", "cleanup-gate", "release")
		gateLog := filepath.Join(ws.root, "state", "cleanup-gate", "cleanup-wiring.log")
		if err := os.MkdirAll(filepath.Dir(gateRelease), 0o755); err != nil {
			t.Fatal(err)
		}
		gateEnv := map[string]string{
			"PATH":                          gateBin + ":" + os.Getenv("PATH"),
			"FAKE_TEE_MODE":                 "gate",
			"SELFTEST_CLEANUP_GATE_RELEASE": gateRelease,
		}
		command := []string{"bash", "-c", fmt.Sprintf("printf 'released\\n' | tee -a %q >/dev/null", gateLog)}
		child := startChild(t, command, ws.root, gateEnv, filepath.Join(ws.root, "gate-shell.log"))
		waited := 0
		for waited < 100 {
			if _, err := os.Stat(gateLog + ".gate-entered"); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
			waited++
		}
		_, enteredErr := os.Stat(gateLog + ".gate-entered")
		gateState := "unguarded"
		if enteredErr == nil {
			gateState = "gated"
		}
		check(t, "a cleanup transcript reaches the gate", gateState == "gated", gateState)
		logState := "held"
		if _, err := os.Stat(gateLog); err == nil {
			logState = "written"
		}
		check(t, "nothing is recorded while the gate is closed", logState == "held", logState)
		writeTestFile(t, gateRelease, "", 0o644)
		gateStatus, _ := child.wait(t, 30*time.Second)
		check(t, "the shim exits once the gate is released", gateStatus == 0, fmt.Sprintf("status %d", gateStatus))
		check(t, "the released transcript is the one the child wrote",
			catFile(t, gateLog) == "released", readTestFile(t, gateLog))

		nested := func(name, grace, releasePath string) *caseResult {
			t.Helper()
			r := prepareRun(t, ws, runSpec{
				Name:           name,
				Mode:           "healthy",
				FakeEgressMode: "egress-ignores-term",
				EgressBounds:   "12:4:" + grace + ":3",
				EgressWatchdog: filepath.Join(suite.repoRoot, "script/test/inner-watchdog-fault.py"),
				ExtraEnv: map[string]string{
					"PATH":                          gateBin + ":" + ws.bin + ":" + os.Getenv("PATH"),
					"FAKE_TEE_MODE":                 "gate",
					"SELFTEST_CLEANUP_GATE_RELEASE": releasePath,
					"INNER_WATCHDOG_FAULT_RELEASE":  releasePath,
				},
			})
			child := startChild(t, r.argv, r.dir, r.env, r.logPath)
			waited := 0
			for waited < 200 {
				if info, err := os.Stat(filepath.Join(r.stateDir, "egress-argv.log")); err == nil && info.Size() > 0 {
					break
				}
				time.Sleep(100 * time.Millisecond)
				waited++
			}
			child.signal(syscall.SIGTERM)
			status, output := child.wait(t, 90*time.Second)
			return &caseResult{status: status, output: output, preparedRun: r}
		}

		release := filepath.Join(ws.root, "state", "nested-supervisor", "release")
		r := nested("nested-supervisor", "11.5", release)
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		cleanupPath := filepath.Join(r.evid, "cleanup.txt")
		cleanup := "none"
		if body, err := os.ReadFile(cleanupPath); err == nil {
			cleanup = strings.TrimRight(string(body), "\n")
		}
		check(t, "the supervisor exits on the inherited TERM", r.status == 143, r.describe(""))
		check(t, "the interrupted phase is a failure", strings.Contains(verdicts, "EGRESS FAIL"), r.describe(verdicts))
		check(t, "both escalation windows are covered and cleanup completed",
			cleanup == "completed status=0", r.describe(cleanup))
		releaseState := "open"
		if _, err := os.Stat(release); err == nil {
			releaseState = "closed"
		}
		check(t, "the fixture spent both escalation windows inside the two-window grace",
			releaseState == "closed", r.describe(releaseState))
		argvLog := readTestFile(t, filepath.Join(r.stateDir, "argv.log"))
		check(t, "the owned tag was removed after the nested escalation",
			strings.Contains(argvLog, "image rm"), r.describe(argvLog))

		controlRelease := filepath.Join(ws.root, "state", "nested-supervisor-control", "release")
		control := nested("nested-supervisor-control", "7.5", controlRelease)
		controlCleanup := "skipped"
		if _, err := os.Stat(filepath.Join(control.evid, "cleanup.txt")); err == nil {
			controlCleanup = "entered"
		}
		check(t, "a one-window grace is not enough: cleanup is killed before it can complete",
			controlCleanup == "skipped", control.describe(controlCleanup))
		controlReleaseState := "held"
		if _, err := os.Stat(controlRelease); err == nil {
			controlReleaseState = "released"
		}
		check(t, "the nested escalation was still inside its second window when the run was killed",
			controlReleaseState == "held", control.describe(controlReleaseState))
	})
}

func TestCleanupFailureStillFails(t *testing.T) {
	section(t, "a genuine cleanup failure is still a failure", func(t *testing.T) {
		ws := newWorkspace(t)
		r := runCase(t, ws, runSpec{Mode: "cleanup-fails", Name: "cleanup-fails"})
		check(t, "a cleanup failure fails the run", r.status != 0, r.describe(""))
		check(t, "the cleanup failure is named",
			strings.Contains(r.output, "owned-tag cleanup failed"), r.describe(""))
		check(t, "the cleanup result is recorded",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=1", r.describe(""))
	})
}

func TestLostCleanupTranscript(t *testing.T) {
	section(t, "a lost cleanup transcript is a cleanup failure", func(t *testing.T) {
		ws := newWorkspace(t)
		lostTee := filepath.Join(ws.root, "lost-tee")
		if err := os.MkdirAll(lostTee, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(suite.testtools, filepath.Join(lostTee, "tee")); err != nil {
			t.Fatal(err)
		}
		r := runCase(t, ws, runSpec{
			Name:       "lost-cleanup-log",
			PathPrefix: lostTee + ":",
			ExtraEnv:   map[string]string{"FAKE_TEE_MODE": "lost-cleanup"},
		})
		evidence := readTestFile(t, filepath.Join(r.evid, "evidence.txt"))
		verdicts := readTestFile(t, filepath.Join(r.evid, "verdicts.txt"))
		check(t, "a lost cleanup transcript fails the run", r.status != 0, r.describe(""))
		check(t, "the lost transcript is named",
			strings.Contains(r.output, "owned-tag cleanup failed"), r.describe(""))
		check(t, "the cleanup status is recorded as failed",
			catFile(t, filepath.Join(r.evid, "cleanup.txt")) == "completed status=1", r.describe(""))
		check(t, "a lost record is not an absent image",
			strings.Contains(evidence, "cleanup=remove-log-lost"), r.describe(evidence))
		check(t, "the build itself passed",
			countLinesContaining(verdicts, "PASS") == 5, r.describe(verdicts))
	})
}

func TestRefusedRunClearsEarlierVerdicts(t *testing.T) {
	section(t, "a refused run keeps no earlier verdicts", func(t *testing.T) {
		ws := newWorkspace(t)
		evid := filepath.Join(ws.root, "evidence", "refused")
		if err := os.MkdirAll(evid, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(evid, "verdicts.txt"), "PREFLIGHT PASS\nPULL PASS\nBUILD PASS\nINSPECT PASS\n", 0o644)
		writeTestFile(t, filepath.Join(evid, "cleanup.txt"), "completed status=0\n", 0o644)
		writeTestFile(t, filepath.Join(evid, "owned-tag.txt"), "agent-vm-layer-build:stale\n", 0o644)
		writeTestFile(t, filepath.Join(evid, "image-inspect.log"), "[{\"Id\":\"sha256:stale\"}]\n", 0o644)
		r := runCase(t, ws, runSpec{Name: "refused", Layer: "not-a-layer"})
		verdicts := readTestFile(t, filepath.Join(evid, "verdicts.txt"))
		evidence := readTestFile(t, filepath.Join(evid, "evidence.txt"))
		check(t, "a context that does not exist is refused", r.status != 0, r.describe(""))
		check(t, "the earlier run PASS verdicts are gone",
			countLinesContaining(verdicts, "PASS") == 0, r.describe(verdicts))
		check(t, "the refusal is the recorded verdict",
			strings.Contains(verdicts, "PREFLIGHT FAIL"), r.describe(verdicts))
		check(t, "the refusal reason is recorded",
			strings.Contains(evidence, "preflight_failure="), r.describe(evidence))
		tagState := "removed"
		if _, err := os.Stat(filepath.Join(evid, "owned-tag.txt")); err == nil {
			tagState = "kept"
		}
		check(t, "the earlier run owned tag is not adopted", tagState == "removed", r.describe(tagState))
		logState := "removed"
		if _, err := os.Stat(filepath.Join(evid, "image-inspect.log")); err == nil {
			logState = "kept"
		}
		check(t, "the earlier run phase log is gone with its verdict", logState == "removed", r.describe(logState))
	})
}

func TestReusedEvidenceClearsEgress(t *testing.T) {
	section(t, "a reused evidence directory cannot keep an old egress verdict", func(t *testing.T) {
		ws := newWorkspace(t)
		evid := filepath.Join(ws.root, "evidence", "stale-egress")
		if err := os.MkdirAll(filepath.Join(evid, "egress"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(evid, "egress", "summary.txt"), "strict=PASS\ndenial=PASS\n", 0o644)
		writeTestFile(t, filepath.Join(evid, "egress", "egress-strict.log"), "ALLOW https://stale.example/\n", 0o644)
		writeTestFile(t, filepath.Join(evid, "egress", "unrelated.txt"), "keep me\n", 0o644)
		writeTestFile(t, filepath.Join(evid, "keep.txt"), "keep me\n", 0o644)
		falseBinary, err := exec.LookPath("false")
		if err != nil {
			t.Fatal(err)
		}
		r := runCase(t, ws, runSpec{
			Name: "stale-egress",
			ExtraEnv: map[string]string{
				"DOCKER": falseBinary,
			},
		})
		verdicts := readTestFile(t, filepath.Join(evid, "verdicts.txt"))
		check(t, "a preflight failure after reuse still fails", r.status != 0, r.describe(""))
		check(t, "the refusal is the recorded verdict",
			countLinesContaining(verdicts, "PREFLIGHT FAIL") == 1, r.describe(verdicts))
		check(t, "the egress phase never ran", strings.Contains(verdicts, "EGRESS NOT-RUN"), r.describe(verdicts))
		summaryState := "cleared"
		if _, err := os.Stat(filepath.Join(evid, "egress", "summary.txt")); err == nil {
			summaryState = "kept"
		}
		check(t, "the earlier run egress verdict is gone", summaryState == "cleared", r.describe(summaryState))
		egressLogState := "cleared"
		if _, err := os.Stat(filepath.Join(evid, "egress", "egress-strict.log")); err == nil {
			egressLogState = "kept"
		}
		check(t, "the earlier run egress log is gone", egressLogState == "cleared", r.describe(egressLogState))
		check(t, "an unrelated file inside the egress directory stays",
			catFile(t, filepath.Join(evid, "egress", "unrelated.txt")) == "keep me", r.describe(""))
		check(t, "an unrelated evidence file is untouched",
			catFile(t, filepath.Join(evid, "keep.txt")) == "keep me", r.describe(""))
	})
}

func TestUsageErrorTouchesNoEvidence(t *testing.T) {
	section(t, "a usage error touches no evidence", func(t *testing.T) {
		ws := newWorkspace(t)
		evid := filepath.Join(ws.root, "evidence", "usage")
		if err := os.MkdirAll(evid, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(evid, "verdicts.txt"), "PREFLIGHT PASS\n", 0o644)
		r := runCase(t, ws, runSpec{Name: "usage", ExtraArgs: []string{"--no-such-option"}})
		check(t, "an unknown option exits 2", r.status == 2, r.describe(""))
		check(t, "a usage error leaves the evidence untouched",
			catFile(t, filepath.Join(evid, "verdicts.txt")) == "PREFLIGHT PASS", r.describe(""))
		check(t, "a usage error prints a diagnostic and one usage line",
			strings.HasPrefix(r.output, "layer-build: unknown argument --no-such-option\n") &&
				countLinesWithPrefix(r.output, "usage: avm-ci layer-build ") == 1,
			r.describe(""))

		for _, row := range []struct {
			name string
			args []string
		}{
			{"self-test", []string{"--self-test"}},
			{"missing-value", []string{"--platform", suite.hostPlatform, "--layer"}},
		} {
			rowEvid := filepath.Join(ws.root, "evidence", row.name)
			if err := os.MkdirAll(rowEvid, 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(rowEvid, "verdicts.txt"), "PREFLIGHT PASS\n", 0o644)
			args := append(append([]string{}, row.args...), "--evidence-dir", rowEvid)
			result := runCase(t, ws, runSpec{Name: row.name, Args: args})
			require(t, result.status == 2, "%s: status %d, want 2\n%s", row.name, result.status, result.describe(""))
			require(t, strings.HasPrefix(result.output, "layer-build: ") &&
				countLinesWithPrefix(result.output, "usage: avm-ci layer-build ") == 1,
				"%s: wrong usage stderr shape\n%s", row.name, result.describe(""))
			require(t, catFile(t, filepath.Join(rowEvid, "verdicts.txt")) == "PREFLIGHT PASS",
				"%s: the evidence was touched\n%s", row.name, result.describe(""))
		}

		for _, row := range []struct {
			name string
			args []string
		}{
			{"empty-separate", []string{"--layer", "", "--platform", suite.hostPlatform, "--evidence-dir", filepath.Join(ws.root, "evidence", "empty-separate")}},
			{"empty-equals", []string{"--layer=", "--platform", suite.hostPlatform, "--evidence-dir", filepath.Join(ws.root, "evidence", "empty-equals")}},
		} {
			rowEvid := row.args[len(row.args)-1]
			if err := os.MkdirAll(rowEvid, 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(rowEvid, "verdicts.txt"), "PREFLIGHT PASS\n", 0o644)
			result := runCase(t, ws, runSpec{Name: row.name, Args: row.args})
			require(t, result.status == 2, "%s: status %d, want 2\n%s", row.name, result.status, result.describe(""))
			require(t, strings.HasPrefix(result.output, "layer-build: ") &&
				countLinesWithPrefix(result.output, "usage: avm-ci layer-build ") == 1,
				"%s: wrong usage stderr shape\n%s", row.name, result.describe(""))
			require(t, catFile(t, filepath.Join(rowEvid, "verdicts.txt")) == "PREFLIGHT PASS",
				"%s: the evidence was touched\n%s", row.name, result.describe(""))
		}
		for _, flag := range []string{"--help", "-h"} {
			name := "help"
			if flag == "-h" {
				name = "short-help"
			}
			helpEvid := filepath.Join(ws.root, "evidence", name)
			if err := os.MkdirAll(helpEvid, 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(helpEvid, "verdicts.txt"), "KEEP\n", 0o644)
			result := runCase(t, ws, runSpec{Name: name, Args: []string{flag, "--evidence-dir", helpEvid}})
			require(t, result.status == 2, "%s: status %d, want 2\n%s", flag, result.status, result.describe(""))
			require(t, strings.HasPrefix(result.output, "layer-build: ") &&
				countLinesWithPrefix(result.output, "usage: avm-ci layer-build ") == 1,
				"%s: wrong usage stderr shape\n%s", flag, result.describe(""))
			require(t, catFile(t, filepath.Join(helpEvid, "verdicts.txt")) == "KEEP",
				"%s: the evidence was touched\n%s", flag, result.describe(""))
		}
		dashEvid := filepath.Join(ws.root, "evidence", "dash-layer")
		dash := runCase(t, ws, runSpec{
			Name: "dash-layer",
			Args: []string{"--layer", "-x", "--platform", suite.hostPlatform, "--evidence-dir", dashEvid},
		})
		require(t, dash.status == 2, "--layer -x: status %d, want 2\n%s", dash.status, dash.describe(""))
		dashVerdicts := readTestFile(t, filepath.Join(dashEvid, "verdicts.txt"))
		dashEvidence := readTestFile(t, filepath.Join(dashEvid, "evidence.txt"))
		require(t, strings.Contains(dashVerdicts, "PREFLIGHT FAIL"), "--layer -x: %s", dash.describe(dashVerdicts))
		require(t, strings.Contains(dashEvidence, "preflight_failure="), "--layer -x: %s", dash.describe(dashEvidence))
	})
}

func TestGitFactsOutcomes(t *testing.T) {
	section(t, "each git fact carries its own outcome", func(t *testing.T) {
		ws := newWorkspace(t)
		shimRoot := filepath.Join(ws.root, "git-shim")
		noCommit := filepath.Join(shimRoot, "no-commit")
		noStatus := filepath.Join(shimRoot, "no-status")
		for _, directory := range []string{noCommit, noStatus} {
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(suite.testtools, filepath.Join(directory, "git")); err != nil {
				t.Fatal(err)
			}
		}
		noCommitRun := runCase(t, ws, runSpec{
			Name: "git-no-commit", PathPrefix: noCommit + ":",
			ExtraEnv: map[string]string{"FAKE_GIT_MODE": "no-commit"},
		})
		noCommitEvidence := readTestFile(t, filepath.Join(noCommitRun.evid, "evidence.txt"))
		noCommitDurations := readTestFile(t, filepath.Join(noCommitRun.evid, "durations.txt"))
		check(t, "a run without a source commit still passes", noCommitRun.status == 0, noCommitRun.describe(""))
		check(t, "the unestablished commit is unknown",
			strings.Contains(noCommitEvidence, "source_sha=unknown"), noCommitRun.describe(noCommitEvidence))
		check(t, "the clean tree is still recorded",
			strings.Contains(noCommitEvidence, "dirty=no"), noCommitRun.describe(noCommitEvidence))
		check(t, "no combined git fact contradicts them",
			countLinesWithPrefix(noCommitEvidence, "git=") == 0, noCommitRun.describe(noCommitEvidence))
		check(t, "the failed rev-parse carries its own failure mark",
			countRegexLines(noCommitDurations, `^source-sha seconds=[0-9]+ status=1$`) == 1,
			noCommitRun.describe(noCommitDurations))
		check(t, "the clean tree carries its own success mark",
			countRegexLines(noCommitDurations, `^worktree-status seconds=[0-9]+ status=0$`) == 1,
			noCommitRun.describe(noCommitDurations))

		noStatusRun := runCase(t, ws, runSpec{
			Name: "git-no-status", PathPrefix: noStatus + ":",
			ExtraEnv: map[string]string{"FAKE_GIT_MODE": "no-status"},
		})
		noStatusEvidence := readTestFile(t, filepath.Join(noStatusRun.evid, "evidence.txt"))
		check(t, "a run without a tree status still passes", noStatusRun.status == 0, noStatusRun.describe(""))
		check(t, "an unchecked tree is unknown, not clean",
			strings.Contains(noStatusEvidence, "dirty=unknown"), noStatusRun.describe(noStatusEvidence))
		check(t, "the commit is recorded when rev-parse succeeds",
			countRegexLines(noStatusEvidence, `^source_sha=[0-9a-f]{40}$`) == 1,
			noStatusRun.describe(noStatusEvidence))
	})
}
