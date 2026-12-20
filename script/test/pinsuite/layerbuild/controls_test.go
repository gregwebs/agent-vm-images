package layerbuild

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// skipSelectors are the testing methods and harness helpers that stop a case
// without failing it. harness.RequireTools is deliberately not used anywhere in
// this suite: missing prerequisites fail the affected test or TestMain.
var skipSelectors = map[string]bool{
	"Skip": true, "Skipf": true, "SkipNow": true, "RequireTools": true,
}

func scanSuiteSource(path string, source []byte) ([]string, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, imported := range parsed.Imports {
		decoded, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			problems = append(problems, files.Position(imported.Pos()).String()+" has an unreadable import path")
			continue
		}
		if decoded == "reflect" {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports reflect")
		}
		if decoded == "internal" || strings.HasPrefix(decoded, "internal/") ||
			strings.HasPrefix(decoded, "github.com/gregwebs/agent-vm-images/internal/") ||
			decoded == "github.com/gregwebs/agent-vm-images/internal" {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports internal package "+decoded)
		}
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		selector, isSelector := node.(*ast.SelectorExpr)
		if !isSelector || !skipSelectors[selector.Sel.Name] {
			return true
		}
		var printed bytes.Buffer
		if err := printer.Fprint(&printed, token.NewFileSet(), selector.X); err != nil {
			printed.WriteString("expression")
		}
		problems = append(problems, files.Position(selector.Sel.Pos()).String()+": "+selector.Sel.Name+" on "+printed.String())
		return true
	})
	return problems, nil
}

func TestNoSkipCalls(t *testing.T) {
	directories := []string{".", filepath.Join(".", "testtools")}
	scanned := 0
	for _, directory := range directories {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("cannot read %s: %v", directory, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(directory, entry.Name())
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("cannot read %s: %v", path, err)
			}
			problems, err := scanSuiteSource(path, body)
			if err != nil {
				t.Fatalf("cannot parse %s: %v", path, err)
			}
			scanned++
			for _, problem := range problems {
				t.Errorf("%s", problem)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("the scan read no source, so it is green over nothing")
	}
}

func TestSkipScan(t *testing.T) {
	rows := []struct {
		name    string
		source  string
		problem string
	}{
		{"skip", "package p\nfunc f(t *testing.T) { t.Skip(\"why\") }\n", "Skip on t"},
		{"skipf", "package p\nfunc f(t *testing.T) { t.Skipf(\"why\") }\n", "Skipf on t"},
		{"skipnow", "package p\nfunc f(t *testing.T) { t.SkipNow() }\n", "SkipNow on t"},
		{"method-value", "package p\nfunc f(t *testing.T) { skip := t.Skip; skip(\"why\") }\n", "Skip on t"},
		{"require-tools", "package p\nfunc f(t *testing.T) { harness.RequireTools(t, \"bash\") }\n", "RequireTools on harness"},
		{"internal-import", "package p\nimport \"github.com/gregwebs/agent-vm-images/internal/layerbuild\"\n", "imports internal package"},
		{"reflect-import", "package p\nimport `reflect`\nvar _ = reflect.ValueOf\n", "imports reflect"},
		{"clean", "package p\nimport \"testing\"\nfunc f(t *testing.T) { t.Log(\"fine\") }\n", ""},
	}
	for _, row := range rows {
		problems, err := scanSuiteSource(row.name+".go", []byte(row.source))
		if err != nil {
			t.Fatalf("%s: cannot parse: %v", row.name, err)
		}
		if row.problem == "" {
			if len(problems) != 0 {
				t.Fatalf("%s: clean source reported %v", row.name, problems)
			}
			continue
		}
		found := false
		for _, problem := range problems {
			if strings.Contains(problem, row.problem) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: problems %v do not contain %q", row.name, problems, row.problem)
		}
	}
}

func TestFixtureSeamsAreTagged(t *testing.T) {
	ws := newWorkspace(t)
	bytesOfDefault, err := os.ReadFile(suite.avmCI)
	if err != nil {
		t.Fatalf("cannot read the default binary: %v", err)
	}
	bytesOfFixture, err := os.ReadFile(suite.fixtureAVMCI)
	if err != nil {
		t.Fatalf("cannot read the fixture binary: %v", err)
	}
	for _, name := range []string{"fixture-egress-bounds", "fixture-egress-watchdog"} {
		require(t, !strings.Contains(string(bytesOfDefault), name),
			"the default binary's bytes contain the seam flag name %q", name)
		require(t, strings.Contains(string(bytesOfFixture), name),
			"the fixture binary's bytes do not contain the seam flag name %q", name)
	}

	defaultEvid := filepath.Join(ws.root, "evidence", "seam-default")
	if err := os.MkdirAll(defaultEvid, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(defaultEvid, "verdicts.txt"), "KEEP\n", 0o644)
	defaultResult := runCase(t, ws, runSpec{
		Name: "seam-default", ExtraArgs: []string{"--fixture-egress-bounds", "5:2:4000:3"},
	})
	require(t, defaultResult.status == 2, "the default binary accepted a fixture flag: status %d\n%s",
		defaultResult.status, defaultResult.describe(""))
	require(t, strings.Contains(defaultResult.output, "unknown argument"),
		"the default binary's diagnostic is not an unknown-argument diagnostic:\n%s", defaultResult.describe(""))
	require(t, catFile(t, filepath.Join(defaultEvid, "verdicts.txt")) == "KEEP",
		"the default binary touched the evidence:\n%s", defaultResult.describe(""))
	_, evidenceErr := os.Stat(filepath.Join(defaultEvid, "evidence.txt"))
	require(t, os.IsNotExist(evidenceErr), "the default binary wrote evidence.txt for a usage error")

	watchdogEvid := filepath.Join(ws.root, "evidence", "seam-watchdog-only")
	if err := os.MkdirAll(watchdogEvid, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(watchdogEvid, "verdicts.txt"), "KEEP\n", 0o644)
	watchdogOnly := runCase(t, ws, runSpec{
		Name:           "seam-watchdog-only",
		EgressWatchdog: filepath.Join(suite.repoRoot, "script/test/inner-watchdog-fault.py"),
	})
	require(t, watchdogOnly.status == 2, "fixture watchdog without bounds: status %d\n%s",
		watchdogOnly.status, watchdogOnly.describe(""))
	require(t, catFile(t, filepath.Join(watchdogEvid, "verdicts.txt")) == "KEEP",
		"fixture watchdog without bounds touched the evidence:\n%s", watchdogOnly.describe(""))

	malformed := runCase(t, ws, runSpec{Name: "seam-malformed", EgressBounds: "not-bounds"})
	require(t, malformed.status == 2, "malformed fixture bounds: status %d\n%s", malformed.status, malformed.describe(""))
	nonPositive := runCase(t, ws, runSpec{Name: "seam-zero", EgressBounds: "0:2:4000:3"})
	require(t, nonPositive.status == 2, "zero fixture bounds: status %d\n%s", nonPositive.status, nonPositive.describe(""))
	missingValue := runCase(t, ws, runSpec{
		Name: "seam-missing", ExtraArgs: []string{"--fixture-egress-bounds"},
	})
	require(t, missingValue.status == 2, "missing fixture bounds value: status %d\n%s", missingValue.status, missingValue.describe(""))

	accepted := runCase(t, ws, runSpec{Name: "seam-accepted", EgressBounds: "5:2:4000:3"})
	require(t, accepted.status == 0, "the fixture binary refused a healthy scaled run\n%s", accepted.describe(""))
	acceptedEvidence := readTestFile(t, filepath.Join(accepted.evid, "evidence.txt"))
	require(t, strings.Contains(acceptedEvidence, "supervisor=5700/4000"), "the fixture grace was not applied:\n%s", acceptedEvidence)
	require(t, strings.Contains(acceptedEvidence, "egress_fixture=yes"), "the fixture run did not discover egress:\n%s", acceptedEvidence)

	retiredEnv := runCase(t, ws, runSpec{
		Name: "seam-retired-env",
		ExtraEnv: map[string]string{
			"LAYER_BUILD_SELF_TEST":                 "1",
			"LAYER_BUILD_SELF_TEST_EGRESS_SECONDS":  "5:2:4000:3",
			"LAYER_BUILD_SELF_TEST_EGRESS_WATCHDOG": filepath.Join(suite.repoRoot, "script/test/inner-watchdog-fault.py"),
		},
	})
	require(t, retiredEnv.status == 0, "default binary with retired self-test env failed\n%s", retiredEnv.describe(""))
	retiredEvidence := readTestFile(t, filepath.Join(retiredEnv.evid, "evidence.txt"))
	require(t, strings.Contains(retiredEvidence, "supervisor=5700/290"),
		"the default binary honoured a retired self-test env variable:\n%s", retiredEvidence)
}

func TestWrapperForwardsArgumentsAndStatus(t *testing.T) {
	ws := newWorkspace(t)
	healthy := runCase(t, ws, runSpec{Name: "wrapper-healthy", UseWrapper: true})
	require(t, healthy.status == 0, "the wrapper run failed\n%s", healthy.describe(""))
	require(t, strings.Contains(healthy.output, "PASS layer=rust-dev platform="+suite.hostPlatform),
		"the wrapper run printed no PASS line\n%s", healthy.describe(""))
	require(t, catFile(t, filepath.Join(healthy.evid, "cleanup.txt")) == "completed status=0",
		"the wrapper run did not clean up\n%s", healthy.describe(""))
	usageEvid := filepath.Join(ws.root, "evidence", "wrapper-usage")
	if err := os.MkdirAll(usageEvid, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(usageEvid, "verdicts.txt"), "KEEP\n", 0o644)
	usage := runCase(t, ws, runSpec{
		Name: "wrapper-usage", UseWrapper: true, ExtraArgs: []string{"--no-such-option"},
	})
	require(t, usage.status == 2, "the wrapper did not forward the usage status: status %d\n%s", usage.status, usage.describe(""))
	require(t, catFile(t, filepath.Join(usageEvid, "verdicts.txt")) == "KEEP",
		"the wrapper's usage error touched the evidence\n%s", usage.describe(""))
}

func TestRunsFromNonRootWorkingDirectory(t *testing.T) {
	ws := newWorkspace(t)
	scratch := filepath.Join(ws.root, "scratch-repo")
	caller := filepath.Join(scratch, "caller")
	for _, directory := range []string{
		caller,
		filepath.Join(scratch, "script", "test"),
		filepath.Join(scratch, "examples", "layers", "rust-dev"),
		filepath.Join(scratch, "target", "avm-ci-bin"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(scratch, "go.mod"), "module scratch\n\ngo 1.27.0\n", 0o644)
	copyTreeFile := func(relative, destination string) {
		t.Helper()
		copyExecutable(t, filepath.Join(suite.repoRoot, relative), destination)
	}
	copyTreeFile("script/test/host-watchdog.py", filepath.Join(scratch, "script", "test", "host-watchdog.py"))
	copyTreeFile("script/test/require-daemon-builder.sh", filepath.Join(scratch, "script", "test", "require-daemon-builder.sh"))
	copyTreeFile("script/test/network_requests.py", filepath.Join(scratch, "script", "test", "network_requests.py"))
	copyTreeFile("script/test/network-requests-egress.sh", filepath.Join(scratch, "script", "test", "network-requests-egress.sh"))
	copyTreeFile("examples/layers/rust-dev/Dockerfile", filepath.Join(scratch, "examples", "layers", "rust-dev", "Dockerfile"))
	args := []string{"--layer", "rust-dev", "--platform", suite.hostPlatform, "--evidence-dir"}
	relativeEvid := filepath.Join("target", "pin-suite", "layerbuild-cwd", fmt.Sprintf("run-%d", time.Now().UnixNano()))
	args = append(args, relativeEvid)
	scratchBinary := filepath.Join(scratch, "target", "avm-ci-bin", "avm-ci")
	copyExecutable(t, suite.avmCI, scratchBinary)
	argv := append([]string{scratchBinary, "layer-build"}, args...)
	parent := fakeParentFor(t, "rust-dev")
	labelsPath := filepath.Join(ws.root, "labels", "cwd.json")
	writeTestFile(t, labelsPath, suite.rustDevLabels, 0o644)
	stateDir := filepath.Join(ws.root, "state", "cwd")
	env := map[string]string{
		"PATH":                          ws.bin + ":" + os.Getenv("PATH"),
		"DOCKER_HOST":                   selftestDockerHost,
		"FAKE_DOCKER_MODE":              "healthy",
		"FAKE_DOCKER_STATE":             stateDir,
		"FAKE_DAEMON_PLATFORM":          suite.hostPlatform,
		"FAKE_IMAGE_LABELS":             labelsPath,
		"FAKE_PARENT":                   parent,
		"FAKE_EGRESS_MODE":              "healthy",
		"DOCKER":                        filepath.Join(ws.bin, "docker"),
		"LAYERBUILD_REAL_GIT":           suite.realGit,
		"LAYERBUILD_REAL_EGRESS_RUNNER": suite.realEgressRunner,
	}
	logPath := filepath.Join(ws.root, "cwd.log")
	status, output := runChild(t, argv, caller, env, logPath)
	result := &caseResult{status: status, output: output}
	expectedEvid := filepath.Join(scratch, relativeEvid)
	require(t, status == 0, "the scratch checkout run failed: status %d\n%s", status, output)
	evidenceBody := readTestFile(t, filepath.Join(expectedEvid, "evidence.txt"))
	require(t, strings.Contains(evidenceBody, "context=examples/layers/rust-dev"),
		"the evidence context is wrong:\n%s", evidenceBody)
	buildArgv := readTestFile(t, filepath.Join(stateDir, "build-argv"))
	require(t, strings.HasSuffix(strings.TrimSpace(buildArgv), "examples/layers/rust-dev"),
		"the build argv does not carry the relative context:\n%s", buildArgv)
	_, callerErr := os.Stat(filepath.Join(caller, "target"))
	require(t, os.IsNotExist(callerErr),
		"evidence landed relative to the caller's cwd instead of the checkout\n%s", result.describe(""))

	// The default evidence directory is checkout-relative and --flag=VALUE is
	// part of the accepted argument grammar.
	defaultArgs := []string{"--layer=rust-dev", "--platform=" + suite.hostPlatform}
	defaultArgv := append([]string{scratchBinary, "layer-build"}, defaultArgs...)
	defaultLog := filepath.Join(ws.root, "cwd-default.log")
	defaultState := filepath.Join(ws.root, "state", "cwd-default")
	defaultEnv := map[string]string{}
	for key, value := range env {
		defaultEnv[key] = value
	}
	defaultEnv["FAKE_DOCKER_STATE"] = defaultState
	defaultStatus, defaultOutput := runChild(t, defaultArgv, caller, defaultEnv, defaultLog)
	require(t, defaultStatus == 0, "the default-evidence run failed: status %d\n%s", defaultStatus, defaultOutput)
	defaultRoot := filepath.Join(scratch, "target", "layer-build")
	entries, err := os.ReadDir(defaultRoot)
	require(t, err == nil && len(entries) == 1,
		"the default evidence directory is not under the checkout: %v %v\n%s", defaultRoot, err, defaultOutput)
	defaultEvid := filepath.Join(defaultRoot, entries[0].Name())
	defaultEvidence := readTestFile(t, filepath.Join(defaultEvid, "evidence.txt"))
	require(t, strings.Contains(defaultEvidence, "context=examples/layers/rust-dev"),
		"the default evidence context is wrong:\n%s", defaultEvidence)
	require(t, strings.Contains(defaultOutput, "layer-build: PASS layer=rust-dev platform="+suite.hostPlatform+
		" parent="+parent+" evidence="+defaultEvid),
		"the PASS line did not name the default evidence directory:\n%s", defaultOutput)
	_, callerErr = os.Stat(filepath.Join(caller, "target"))
	require(t, os.IsNotExist(callerErr),
		"the default evidence directory landed relative to the caller's cwd instead of the checkout\n%s", defaultOutput)
}
