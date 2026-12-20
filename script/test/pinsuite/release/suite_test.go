// Package release is the black-box owning suite for the release verification,
// preflight and subprocess entry points, ported from the Python release oracle (#386).
//
// Every case in this package is one graded name: the 17 ported controls and the
// permanent suite controls are frozen in the roster below, together with every named
// subtest. A case registers when its body starts and completes only when its body and
// subtests return without failing or skipping; a non-fsmonitor skip therefore cannot
// satisfy the roster. Each -count rotation is graded on its own, so a later rotation
// cannot pay for a name missing from an earlier one. The only allowed omission is
// TestGlobalFsmonitorStartsNoDaemonInFixture on a host with no builtin fsmonitor
// backend or a fsmonitor--daemon status timeout, recorded with the documented reason
// before the skip.
//
// A filtered run (-run, -skip or -list) is not a gate: it fails unless
// AGENT_VM_RELEASE_ALLOW_PARTIAL_RUN=1 acknowledges it, and a run that grades no case
// always fails. TestMain arms a permanent Python tripwire: python, python3 and
// python3.8 through python3.20 shims log argv and exit 97 first on PATH, and any
// observed invocation fails the run after m.Run. The interface case's fixture python3
// role shadows those shims only because its case bin comes first on PATH.
package release

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/release/fixture"
)

const partialRunAcknowledgement = "AGENT_VM_RELEASE_ALLOW_PARTIAL_RUN"

const (
	fsmonitorMissingBackendSkip = "git has no builtin fsmonitor--daemon, so core.fsmonitor=true cannot spawn one"
	fsmonitorTimeoutSkip        = "git fsmonitor--daemon did not return on this host"
)

var roster = []string{
	"TestChangedRecordedDraftStopsBeforeSigningOrUpload",
	"TestChangedRecordedDraftStopsBeforeSigningOrUpload/draft-assets",
	"TestChangedRecordedDraftStopsBeforeSigningOrUpload/draft-false",
	"TestChangedRecordedDraftStopsBeforeSigningOrUpload/draft-tag",
	"TestChangedRecordedDraftStopsBeforeSigningOrUpload/draft-target",
	"TestCleanCommittedEntrypointNeedsNoBytecodeEnvironment",
	"TestDeletedPythonHarnessAbsent",
	"TestFixtureCommitLeavesNoBackgroundMaintenance",
	"TestFixtureRepositoriesAreCreatedOnlyByCommitFixture",
	"TestGlobalFsmonitorStartsNoDaemonInFixture",
	"TestHTTPControlsWrapperPasses",
	"TestNestedDockerJSONAndMissingBuildxAreClassified",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/context-index-0",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/context-index-1",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/context-index-2",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/context-index-3",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/context-index-4",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/context-index-5",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/daemon-index-0",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/daemon-index-1",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/daemon-index-2",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/daemon-index-3",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/plugins-empty",
	"TestNestedDockerJSONAndMissingBuildxAreClassified/plugins-unrelated",
	"TestPlatformTagReplacementAndDeletionBlockFinalVerifier",
	"TestPlatformTagReplacementAndDeletionBlockFinalVerifier/platform-tag-changed",
	"TestPlatformTagReplacementAndDeletionBlockFinalVerifier/platform-tag-deleted",
	"TestPrepareFailuresStopContinuationAndSuccessSignsAndPublishes",
	"TestPrepareFailuresStopContinuationAndSuccessSignsAndPublishes/draft",
	"TestPrepareFailuresStopContinuationAndSuccessSignsAndPublishes/index",
	"TestPrepareFailuresStopContinuationAndSuccessSignsAndPublishes/success",
	"TestPreflightSigtermAuthScratchIsOutsideArtifactRoot",
	"TestPublicDownloadExactURLAndMissingAssetFails",
	"TestPublishPlatformPreservesDigestsAndNeverBuilds",
	"TestPublishPlatformRefusesOccupiedRef",
	"TestPublishRejectsSameSourceForeignRunOrAttemptBeforeAnyClient",
	"TestPublishRejectsSameSourceForeignRunOrAttemptBeforeAnyClient/run-264-attempt-2",
	"TestPublishRejectsSameSourceForeignRunOrAttemptBeforeAnyClient/run-265-attempt-1",
	"TestPublishSignatureUploadAndIndexControlsStopPublication",
	"TestPublishSignatureUploadAndIndexControlsStopPublication/index-changed",
	"TestPublishSignatureUploadAndIndexControlsStopPublication/platform-tag-changed",
	"TestPublishSignatureUploadAndIndexControlsStopPublication/platform-tag-deleted",
	"TestPublishSignatureUploadAndIndexControlsStopPublication/publish-signature",
	"TestPublishSignatureUploadAndIndexControlsStopPublication/success",
	"TestPublishSignatureUploadAndIndexControlsStopPublication/upload",
	"TestSuccessfulVerifierInterfaceIsIsolatedBuildFreeAndHashBound",
	"TestVerifierLateFailuresNeverEmitSuccess",
	"TestVerifierLateFailuresNeverEmitSuccess/evidence-write",
	"TestVerifierLateFailuresNeverEmitSuccess/import",
	"TestVerifierLateFailuresNeverEmitSuccess/signature",
	"TestVerifyShellSignatureFailureHasNoBuildOrSuccessRecord",
}

// census counts completed cases one rotation at a time. A name registered twice
// means the previous rotation finished, so each -count iteration answers for itself.
type census struct {
	mu             sync.Mutex
	filtered       bool
	registered     map[string]bool
	completed      []string
	omissions      map[string]string
	graded         int
	rotations      int
	totalCompleted int
	failures       []error
}

func (c *census) setFiltered(value bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.filtered = value
}

var suiteCensus = &census{}

func allowedCapabilityOmission(name, reason string) bool {
	return name == "TestGlobalFsmonitorStartsNoDaemonInFixture" &&
		(reason == fsmonitorMissingBackendSkip || reason == fsmonitorTimeoutSkip)
}

func (c *census) register(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.registered == nil {
		c.registered = map[string]bool{}
	}
	if c.filtered {
		c.registered[name] = true
		return
	}
	if c.registered[name] {
		c.gradeLocked()
	}
	c.registered[name] = true
}

func (c *census) complete(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.completed = append(c.completed, name)
	c.totalCompleted++
}

func (c *census) omit(name, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.omissions == nil {
		c.omissions = map[string]string{}
	}
	c.omissions[name] = reason
	if !allowedCapabilityOmission(name, reason) {
		c.failures = append(c.failures, fmt.Errorf("disallowed capability omission %s (%s)", name, reason))
	}
}

func (c *census) gradeLocked() {
	c.rotations++
	c.graded = len(c.completed)
	if c.graded == 0 {
		c.failures = append(c.failures, fmt.Errorf("rotation %d recorded zero graded cases", c.rotations))
	}
	completedSet := make(map[string]bool, len(c.completed))
	for _, name := range c.completed {
		completedSet[name] = true
	}
	rosterSet := make(map[string]bool, len(roster))
	for _, name := range roster {
		rosterSet[name] = true
	}
	missing := make([]string, 0)
	for _, name := range roster {
		if completedSet[name] {
			continue
		}
		if name == "TestGlobalFsmonitorStartsNoDaemonInFixture" {
			if reason, ok := c.omissions[name]; ok && allowedCapabilityOmission(name, reason) {
				continue
			}
		}
		missing = append(missing, name)
	}
	unexpected := make([]string, 0)
	for _, name := range c.completed {
		if !rosterSet[name] {
			unexpected = append(unexpected, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	if len(missing) > 0 || len(unexpected) > 0 {
		c.failures = append(c.failures, fmt.Errorf("rotation %d: the cases that ran were not the roster: missing %v, unexpected %v",
			c.rotations, missing, unexpected))
	}
	c.registered = map[string]bool{}
	c.completed = nil
	c.omissions = map[string]string{}
}

func (c *census) finish() (int, int, []error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.registered) > 0 {
		c.gradeLocked()
	}
	if c.rotations == 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"no rotation ran: nothing graded %d roster names", len(roster)))
	}
	failures := append([]error(nil), c.failures...)
	return c.graded, c.rotations, failures
}

func (c *census) finishFiltered() (int, []error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.totalCompleted == 0 {
		c.failures = append(c.failures, fmt.Errorf("the run recorded zero graded cases"))
	}
	failures := append([]error(nil), c.failures...)
	return c.totalCompleted, failures
}

var tripwireLog string

// startCase registers the active case for this rotation and records completion
// only when its body and subtests return without failing or skipping.
func startCase(t *testing.T) {
	t.Helper()
	name := t.Name()
	suiteCensus.register(name)
	t.Cleanup(func() {
		if !t.Failed() && !t.Skipped() {
			suiteCensus.complete(name)
		}
	})
}

func recordCapabilityOmission(t *testing.T, reason string) {
	t.Helper()
	suiteCensus.omit(t.Name(), reason)
}

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "release-tripwire.")
	if err != nil {
		fmt.Fprintf(os.Stderr, "release: cannot create the Python tripwire directory: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	tripwireLog = filepath.Join(dir, "tripwire.log")
	shim := "#!/bin/sh\n" +
		"printf '%s' \"$0\" >> " + shellQuoteArgument(tripwireLog) + "\n" +
		"for argument in \"$@\"; do printf ' %s' \"$argument\" >> " + shellQuoteArgument(tripwireLog) + "; done\n" +
		"printf '\\n' >> " + shellQuoteArgument(tripwireLog) + "\n" +
		"exit 97\n"
	shims := []string{"python", "python3"}
	for major := 8; major <= 20; major++ {
		shims = append(shims, fmt.Sprintf("python3.%d", major))
	}
	for _, name := range shims {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(shim), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "release: cannot write tripwire shim %s: %v\n", name, err)
			return 1
		}
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		fmt.Fprintf(os.Stderr, "release: cannot arm the Python tripwire: %v\n", err)
		return 1
	}
	missing := make([]string, 0)
	for _, tool := range []string{"go", "bash", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	curlInfo, curlErr := os.Stat("/usr/bin/curl")
	if curlErr != nil || !curlInfo.Mode().IsRegular() || curlInfo.Mode().Perm()&0o111 == 0 {
		missing = append(missing, "/usr/bin/curl")
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "release: missing prerequisites: %s\n", strings.Join(missing, ", "))
		return 1
	}
	buildErr := harness.Command(func(r harness.Reporter) {
		fixture.FakeToolsBinary(r)
		fixture.BuildFixtureRelease(r)
	})
	if buildErr != nil {
		fmt.Fprintf(os.Stderr, "release: cannot build the release fixtures: %v\n", buildErr)
		return 1
	}
	flag.Parse()
	filtered := selectedSubset()
	suiteCensus.setFiltered(filtered)
	status := m.Run()
	if body, err := os.ReadFile(tripwireLog); err == nil && len(bytes.TrimSpace(body)) > 0 {
		fmt.Fprintf(os.Stderr, "release: the Python tripwire observed host Python invocation:\n%s", body)
		status = 1
	} else if err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "release: cannot read the Python tripwire log: %v\n", err)
		status = 1
	}
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"release: %s selected a subset, so the roster was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			filteredBy(), partialRunAcknowledgement)
		status = 1
	case filtered:
		completed, failures := suiteCensus.finishFiltered()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "release: %v\n", failure)
			status = 1
		}
		fmt.Printf("release: filtered run completed %d graded names (roster %d)\n", completed, len(roster))
	default:
		completed, rotations, failures := suiteCensus.finish()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "release: %v\n", failure)
			status = 1
		}
		if rotations > 1 {
			fmt.Printf("release: completed %d graded names (roster %d) in %d rotations\n", completed, len(roster), rotations)
		} else {
			fmt.Printf("release: completed %d graded names (roster %d)\n", completed, len(roster))
		}
	}
	return status
}

var subsetFlags = []string{"run", "skip", "list"}

func selectedSubset() bool {
	for _, name := range subsetFlags {
		selected := flag.Lookup("test." + name)
		if selected == nil || selected.Value.String() == "" {
			continue
		}
		if name == "run" && selected.Value.String() == ".*" {
			continue
		}
		return true
	}
	return false
}

func filteredBy() string {
	for _, name := range subsetFlags {
		selected := flag.Lookup("test." + name)
		if selected != nil && selected.Value.String() != "" {
			if name == "run" && selected.Value.String() == ".*" {
				continue
			}
			return "-" + name
		}
	}
	return "a filter"
}

func shellQuoteArgument(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func archName(t *testing.T) string {
	t.Helper()
	switch runtime.GOARCH {
	case "arm64", "aarch64":
		return "arm64"
	case "amd64", "x86_64":
		return "amd64"
	default:
		t.Fatalf("unsupported host architecture %s", runtime.GOARCH)
		return ""
	}
}

func runHarness(t *testing.T, spec harness.Spec) harness.Result {
	t.Helper()
	return harness.Run(t, spec)
}

func requireStatus(t *testing.T, result harness.Result, want int) {
	t.Helper()
	if result.Status != want {
		t.Fatalf("status %d, want %d\n%s", result.Status, want, result.Report())
	}
}

func requireContains(t *testing.T, value, needle string) {
	t.Helper()
	if !strings.Contains(value, needle) {
		t.Fatalf("%q not found in:\n%s", needle, value)
	}
}

func requireNotContains(t *testing.T, value, needle string) {
	t.Helper()
	if strings.Contains(value, needle) {
		t.Fatalf("%q unexpectedly found in:\n%s", needle, value)
	}
}

func requireNoCrash(t *testing.T, result harness.Result) {
	t.Helper()
	for _, needle := range []string{"Traceback", "panic:", "goroutine "} {
		if strings.Contains(result.Stderr, needle) || strings.Contains(result.Stdout, needle) {
			t.Fatalf("output carries %q\n%s", needle, result.Report())
		}
	}
}

func requireNoBuildSubstringJoinedArgv(t *testing.T, calls [][]string) {
	t.Helper()
	joined := make([]string, 0)
	for _, call := range calls {
		joined = append(joined, call...)
	}
	if strings.Contains(strings.Join(joined, " "), "build") {
		t.Fatalf("forbidden build substring in call argv: %v", calls)
	}
}

func requireNoBuildSubstringLog(t *testing.T, log string) {
	t.Helper()
	if strings.Contains(log, "build") {
		t.Fatalf("forbidden build substring in log:\n%s", log)
	}
}

func requireNoBuildPruneExactArgv(t *testing.T, calls []fixture.Call) {
	t.Helper()
	for _, call := range calls {
		for _, arg := range call.Argv {
			if arg == "build" || arg == "prune" {
				t.Fatalf("forbidden %s element in call: %+v", arg, call)
			}
		}
	}
}

func requireNoBuildExactArgv(t *testing.T, calls []fixture.Call) {
	t.Helper()
	for _, call := range calls {
		for _, arg := range call.Argv {
			if arg == "build" {
				t.Fatalf("forbidden build element in call: %+v", call)
			}
		}
	}
}

func assertCleanCheckout(t *testing.T, checkout string) {
	t.Helper()
	result := runHarness(t, harness.Spec{
		Argv: []string{"git", "-C", checkout, "status", "--porcelain"},
	})
	requireStatus(t, result, 0)
	if strings.TrimSpace(result.Stdout) != "" {
		t.Fatalf("fixture checkout is not clean:\n%s", result.Stdout)
	}
}

func findFiles(t *testing.T, root, pattern string) []string {
	t.Helper()
	matches := make([]string, 0)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root || !entry.Type().IsRegular() {
			return nil
		}
		matched, err := filepath.Match(pattern, entry.Name())
		if err != nil {
			return err
		}
		if matched {
			matches = append(matches, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("cannot walk %s: %v", root, err)
	}
	sort.Strings(matches)
	return matches
}

func findEntries(t *testing.T, root, pattern string) []string {
	t.Helper()
	matches := make([]string, 0)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		matched, err := filepath.Match(pattern, entry.Name())
		if err != nil {
			return err
		}
		if matched {
			matches = append(matches, path)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("cannot walk %s: %v", root, err)
	}
	sort.Strings(matches)
	return matches
}

func treeAbsentOrEmpty(t *testing.T, root string) bool {
	t.Helper()
	if _, err := os.Lstat(root); err != nil {
		if os.IsNotExist(err) {
			return true
		}
		t.Fatalf("cannot stat %s: %v", root, err)
	}
	empty := true
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path != root {
			empty = false
		}
		return nil
	})
	if err != nil {
		t.Fatalf("cannot walk %s: %v", root, err)
	}
	return empty
}

func requireNoPythonBytecode(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && entry.Name() == "__pycache__" {
			t.Fatalf("found __pycache__ at %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("cannot walk %s: %v", root, err)
	}
}

func canonicalJSON(t *testing.T, raw []byte, label string) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("cannot decode %s: %v", label, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		t.Fatalf("%s has trailing data after its JSON value: %v", label, err)
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("cannot encode %s: %v", label, err)
	}
	return body
}

func requireJSONRawEqual(t *testing.T, got []byte, want any, label string) {
	t.Helper()
	wantBody, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("cannot encode %s expectation: %v", label, err)
	}
	gotCanonical := canonicalJSON(t, got, label)
	wantCanonical := canonicalJSON(t, wantBody, label+" expectation")
	if !bytes.Equal(gotCanonical, wantCanonical) {
		t.Fatalf("%s differs:\ngot:  %s\nwant: %s", label, gotCanonical, wantCanonical)
	}
}

func jsonFile(t *testing.T, path string, target any) {
	t.Helper()
	fixture.ReadJSON(t, path, target)
}

func containsArg(argv []string, want string) bool {
	for _, arg := range argv {
		if arg == want {
			return true
		}
	}
	return false
}

func argvStartsWith(argv []string, prefix ...string) bool {
	if len(argv) < len(prefix) {
		return false
	}
	for index, value := range prefix {
		if argv[index] != value {
			return false
		}
	}
	return true
}
