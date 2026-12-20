package release

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/release/fixture"
)

type interfaceSuite struct {
	t        *testing.T
	tools    *fixture.InterfaceTools
	checkout string
	arch     string
	sha      string
	repoRoot string
}

func newInterfaceSuite(t *testing.T) *interfaceSuite {
	t.Helper()
	repoRoot := harness.Repository(t)
	root := harness.TempDir(t, "interface.")
	checkout := filepath.Join(root, "checkout")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatalf("cannot create checkout: %v", err)
	}
	fixture.CopySuiteCheckout(t, repoRoot, checkout)
	fixture.InstallFixtureBinary(t, checkout)
	sha := fixture.CommitFixture(t, checkout)
	arch := archName(t)
	tools := fixture.NewInterfaceTools(t, root, checkout, arch, sha)
	return &interfaceSuite{t: t, tools: tools, checkout: checkout, arch: arch, sha: sha, repoRoot: repoRoot}
}

type checkRecord struct {
	Status          int      `json:"status"`
	DurationSeconds float64  `json:"duration_seconds"`
	Logs            []string `json:"logs"`
}

type verificationRecord struct {
	Checks         map[string]checkRecord `json:"checks"`
	ReleaseSubject string                 `json:"release_subject"`
	Platform       json.RawMessage        `json:"platform"`
	IndexDigest    string                 `json:"index_digest"`
	Logs           []fixture.Part         `json:"logs"`
}

type msbStateLog struct {
	MSBHome             string   `json:"MSB_HOME"`
	InitialCacheEntries []string `json:"initial_cache_entries"`
	DockerOnPath        bool     `json:"docker_on_path"`
}

type authConfig struct {
	Auths *map[string]json.RawMessage `json:"auths"`
}

type stateFile struct {
	Files []string `json:"files"`
}

func (s *interfaceSuite) recordPath() string {
	s.t.Helper()
	records := findFiles(s.t, s.tools.Assets(), "verification-"+s.arch+".json")
	if len(records) != 1 {
		s.t.Fatalf("verification records = %v, want exactly one", records)
	}
	return records[0]
}

func copyTestFile(t *testing.T, source, destination string) {
	t.Helper()
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("cannot read %s: %v", source, err)
	}
	if err := os.WriteFile(destination, body, 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", destination, err)
	}
}

func envValue(call fixture.Call, name string) *string {
	value, present := call.Env[name]
	if !present {
		return nil
	}
	return value
}

func requireNoCredentials(t *testing.T, call fixture.Call) {
	t.Helper()
	if len(call.CredentialVariables) != 0 {
		t.Fatalf("credential variables leaked to %s: %v", call.Tool, call.CredentialVariables)
	}
}

func requireEmptyAuthConfig(t *testing.T, call fixture.Call) {
	t.Helper()
	configDirectory := envValue(call, "DOCKER_CONFIG")
	if configDirectory == nil {
		t.Fatalf("%s call has no DOCKER_CONFIG: %+v", call.Tool, call)
	}
	var config authConfig
	jsonFile(t, filepath.Join(*configDirectory, "config.json"), &config)
	if config.Auths == nil {
		t.Fatalf("%s call auth config lacks an auths member", call.Tool)
	}
	if len(*config.Auths) != 0 {
		t.Fatalf("%s call auth config not empty: %v", call.Tool, *config.Auths)
	}
}

func TestSuccessfulVerifierInterfaceIsIsolatedBuildFreeAndHashBound(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	result := s.tools.Invoke(t, "verify", "", nil)
	requireStatus(t, result, 0)
	requireNoCrash(t, result)
	recordPath := s.recordPath()
	var record verificationRecord
	jsonFile(t, recordPath, &record)
	expectedChecks := []string{
		"metadata-signature", "platform-signatures", "public-assets", "anonymous-index",
		"anonymous-platform", "registry-archive-graph", "docker-artifact",
		"msb-registry-inspect", "msb-archive-inspect", "msb-registry-boot", "msb-archive-boot",
		"corrupt-archive", "missing-asset", "wrong-architecture", "fixture-corrupt-blob",
		"fixture-corrupt-archive", "fixture-wrong-architecture", "runtime-doctor",
	}
	if len(record.Checks) != len(expectedChecks) {
		t.Fatalf("check count = %d, want %d", len(record.Checks), len(expectedChecks))
	}
	for _, name := range expectedChecks {
		if _, present := record.Checks[name]; !present {
			t.Fatalf("verification record lacks check %s", name)
		}
	}
	releaseSubject, _ := fixture.HashFile(t, filepath.Join(s.tools.Assets(), "release.json"))
	if record.ReleaseSubject != releaseSubject {
		t.Fatalf("release_subject = %q, want %q", record.ReleaseSubject, releaseSubject)
	}
	requireJSONRawEqual(t, record.Platform, s.tools.Platform(s.arch), "record platform")
	if record.IndexDigest != s.tools.IndexDigest() {
		t.Fatalf("index_digest = %q, want %q", record.IndexDigest, s.tools.IndexDigest())
	}
	recordDir := filepath.Dir(recordPath)
	var registryState, archiveState msbStateLog
	jsonFile(t, filepath.Join(recordDir, s.arch+"-registry-state.log"), &registryState)
	jsonFile(t, filepath.Join(recordDir, s.arch+"-archive-state.log"), &archiveState)
	if registryState.MSBHome == archiveState.MSBHome {
		t.Fatalf("registry and archive routes share MSB_HOME %q", registryState.MSBHome)
	}
	if len(registryState.InitialCacheEntries) != 0 {
		t.Fatalf("initial cache entries = %v, want empty", registryState.InitialCacheEntries)
	}
	if registryState.DockerOnPath {
		t.Fatalf("docker_on_path = true, want false")
	}
	names := make(map[string]bool, len(record.Logs))
	for _, log := range record.Logs {
		names[log.Name] = true
	}
	if len(names) <= 50 {
		t.Fatalf("verification logs = %d unique names, want >50", len(names))
	}
	for _, log := range record.Logs {
		digest, size := fixture.HashFile(t, filepath.Join(recordDir, log.Name))
		if size != log.Size || digest != log.SHA256 {
			t.Fatalf("log %s size/hash mismatch: got %d %s want %d %s", log.Name, size, digest, log.Size, log.SHA256)
		}
	}
	for name, check := range record.Checks {
		if check.Status != 0 {
			t.Fatalf("check %s status = %d", name, check.Status)
		}
		if len(check.Logs) == 0 {
			t.Fatalf("check %s has no logs", name)
		}
		for _, logName := range check.Logs {
			if !names[logName] {
				t.Fatalf("check %s names unknown log %s", name, logName)
			}
		}
	}
	calls := s.tools.Calls(t)
	requireNoBuildPruneExactArgv(t, calls)
	sawArtifactBash, sawDockerPull, sawReleaseDownload := false, false, false
	states := map[string]bool{}
	for _, call := range calls {
		if call.Tool == "bash" && containsArg(call.Argv, "--artifact") {
			sawArtifactBash = true
		}
		if call.Tool == "docker" && len(call.Argv) > 0 && call.Argv[0] == "pull" {
			sawDockerPull = true
		}
		if call.Tool == "curl" && len(call.Argv) > 0 && strings.Contains(call.Argv[len(call.Argv)-1], "/releases/download/") {
			sawReleaseDownload = true
		}
		if home := envValue(call, "MSB_HOME"); home != nil && *home != "" {
			states[*home] = true
		}
	}
	if !sawArtifactBash {
		t.Fatalf("no bash --artifact call observed")
	}
	if !sawDockerPull {
		t.Fatalf("no docker pull call observed")
	}
	if !sawReleaseDownload {
		t.Fatalf("no curl release download call observed")
	}
	if len(states) < 10 {
		t.Fatalf("MSB_HOME states = %d, want >=10", len(states))
	}
	for _, call := range calls {
		if home := envValue(call, "MSB_HOME"); home != nil && *home != "" {
			requireNoCredentials(t, call)
			if strings.HasPrefix(filepath.Base(filepath.Dir(*home)), "av264-") {
				if envValue(call, "DOCKER_CONFIG") != nil {
					t.Fatalf("av264 msb child kept DOCKER_CONFIG: %+v", call)
				}
				if envValue(call, "DOCKER_HOST") != nil {
					t.Fatalf("av264 msb child kept DOCKER_HOST: %+v", call)
				}
				path := envValue(call, "PATH")
				if path == nil || strings.Contains(*path, s.tools.BinaryDir()) {
					t.Fatalf("av264 msb child PATH carries fixture bin: %v", path)
				}
			} else {
				requireEmptyAuthConfig(t, call)
			}
		}
		if call.Tool == "curl" {
			requireNoCredentials(t, call)
			if len(call.Argv) > 0 && strings.Contains(call.Argv[len(call.Argv)-1], "/releases/download/") {
				home := envValue(call, "HOME")
				if home == nil || *home != "/nonexistent" {
					t.Fatalf("release download HOME = %v, want /nonexistent", home)
				}
				if len(call.Argv) < 3 || call.Argv[0] != "-q" || call.Argv[1] != "--netrc-file" || call.Argv[2] != "/dev/null" {
					t.Fatalf("release download argv prefix = %v", call.Argv)
				}
			}
		}
		if call.Tool == "skopeo" || (call.Tool == "docker" && len(call.Argv) > 0 && call.Argv[0] == "pull") {
			requireNoCredentials(t, call)
			requireEmptyAuthConfig(t, call)
		}
	}
	assertCleanCheckout(t, s.checkout)
}

func TestVerifierLateFailuresNeverEmitSuccess(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	failures := []struct {
		name     string
		expected string
	}{
		{"signature", "invocation"},
		{"import", "av264-standard:archive"},
		{"evidence-write", "verification-"},
	}
	for _, failure := range failures {
		t.Run(failure.name, func(t *testing.T) {
			startCase(t)
			s.tools.ResetCase(t)
			result := s.tools.Invoke(t, "verify", failure.name, nil)
			requireStatus(t, result, 1)
			requireContains(t, result.Stderr, failure.expected)
			if records := findFiles(t, s.tools.Assets(), "verification-*.json"); len(records) != 0 {
				t.Fatalf("verification record written despite failure: %v", records)
			}
			calls := s.tools.Calls(t)
			requireNoBuildExactArgv(t, calls)
			requireNoCrash(t, result)
			requireNotContains(t, result.Stdout, "completed verification-")
			switch failure.name {
			case "signature":
				sawCreate, sawPull := false, false
				for _, call := range calls {
					if call.Tool == "msb" && len(call.Argv) > 0 && call.Argv[0] == "create" {
						sawCreate = true
					}
					if call.Tool == "docker" && len(call.Argv) > 0 && call.Argv[0] == "pull" {
						sawPull = true
					}
				}
				if !sawCreate {
					t.Fatalf("signature failure did not reach msb create")
				}
				if sawPull {
					t.Fatalf("signature failure reached docker pull")
				}
			case "import":
				sawPull, sawArchive := false, false
				for _, call := range calls {
					if call.Tool == "docker" && len(call.Argv) > 0 && call.Argv[0] == "pull" {
						sawPull = true
					}
					if call.Tool == "msb" && containsArg(call.Argv, "av264-standard:archive") {
						sawArchive = true
					}
				}
				if !sawPull || !sawArchive {
					t.Fatalf("import failure side effects: pull=%v archive=%v", sawPull, sawArchive)
				}
			case "evidence-write":
				remote := s.tools.RemoteState(t)
				if remote.Removes != 7 {
					t.Fatalf("remote removes = %d, want 7", remote.Removes)
				}
				info, err := os.Stat(filepath.Join(remote.VerifyRoot, "verification-"+s.arch+".json"))
				if err != nil || !info.IsDir() {
					t.Fatalf("evidence-write obstruction is not a directory: %v %v", info, err)
				}
			}
		})
	}
}

func TestPublishRejectsSameSourceForeignRunOrAttemptBeforeAnyClient(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	for _, values := range [][3]string{
		{"run-265-attempt-1", "265", "1"},
		{"run-264-attempt-2", "264", "2"},
	} {
		t.Run(values[0], func(t *testing.T) {
			startCase(t)
			result := s.tools.Invoke(t, "publish", "", map[string]string{
				"GITHUB_RUN_ID": values[1], "GITHUB_RUN_ATTEMPT": values[2],
			})
			requireStatus(t, result, 1)
			requireContains(t, result.Stderr, "another run/attempt")
			if calls := s.tools.Calls(t); len(calls) != 0 {
				t.Fatalf("foreign run/attempt started clients: %+v", calls)
			}
		})
	}
}

func TestPublishSignatureUploadAndIndexControlsStopPublication(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	for _, failure := range []string{"publish-signature", "upload", "index-changed", "platform-tag-changed", "platform-tag-deleted", "success"} {
		t.Run(failure, func(t *testing.T) {
			startCase(t)
			s.tools.ResetCase(t)
			failureValue := failure
			if failure == "success" {
				failureValue = ""
			}
			result := s.tools.Invoke(t, "publish", failureValue, nil)
			wantStatus := 1
			if failureValue == "" {
				wantStatus = 0
			}
			requireStatus(t, result, wantStatus)
			calls := s.tools.Calls(t)
			edited := false
			for _, call := range calls {
				if argvStartsWith(call.Argv, "release", "edit") {
					edited = true
				}
			}
			if edited != (failureValue == "") {
				t.Fatalf("release edit called = %v, want %v", edited, failureValue == "")
			}
			switch failureValue {
			case "publish-signature":
				requireContains(t, result.Stderr, "invocation/SPDX mismatch")
				for _, call := range calls {
					if argvStartsWith(call.Argv, "release", "upload") {
						t.Fatalf("publish-signature failure uploaded: %+v", call)
					}
				}
			case "upload":
				uploaded := false
				for _, call := range calls {
					if argvStartsWith(call.Argv, "release", "upload") {
						uploaded = true
					}
				}
				if !uploaded {
					t.Fatalf("upload failure did not reach upload")
				}
			case "":
				remote := s.tools.RemoteState(t)
				if !remote.Published {
					t.Fatalf("remote not published")
				}
				var state stateFile
				jsonFile(t, filepath.Join(s.tools.Assets(), "state.json"), &state)
				if len(remote.Uploads) != len(state.Files) {
					t.Fatalf("uploads = %d, want %d", len(remote.Uploads), len(state.Files))
				}
			}
			requireNoBuildExactArgv(t, calls)
		})
	}
}

func TestPrepareFailuresStopContinuationAndSuccessSignsAndPublishes(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	for _, failure := range []string{"index", "draft"} {
		t.Run(failure, func(t *testing.T) {
			startCase(t)
			if err := os.RemoveAll(s.tools.Assembled()); err != nil {
				t.Fatalf("cannot remove assembled: %v", err)
			}
			s.tools.ResetCase(t)
			result := s.tools.Invoke(t, "prepare", failure, nil)
			requireStatus(t, result, 1)
			if failure == "index" {
				requireContains(t, result.Stderr, "imagetools")
			} else {
				requireContains(t, result.Stderr, "POST")
			}
			for _, name := range []string{"state.json", "result.json"} {
				if _, err := os.Stat(filepath.Join(s.tools.Assembled(), name)); err == nil {
					t.Fatalf("assembled/%s exists after failure", name)
				}
			}
			calls := s.tools.Calls(t)
			for _, call := range calls {
				if argvStartsWith(call.Argv, "release", "upload") {
					t.Fatalf("prepare failure uploaded: %+v", call)
				}
			}
			if failure == "index" {
				for _, call := range calls {
					if containsArg(call.Argv, "--method") {
						t.Fatalf("index failure posted draft metadata: %+v", call)
					}
				}
			} else {
				saw := false
				for _, call := range calls {
					if call.Tool == "docker" && containsArg(call.Argv, "imagetools") {
						saw = true
					}
				}
				if !saw {
					t.Fatalf("draft failure did not reach docker imagetools")
				}
			}
		})
	}
	t.Run("success", func(t *testing.T) {
		startCase(t)
		if err := os.RemoveAll(s.tools.Assembled()); err != nil {
			t.Fatalf("cannot remove assembled before success: %v", err)
		}
		s.tools.ResetCase(t)
		result := s.tools.Invoke(t, "prepare", "", nil)
		requireStatus(t, result, 0)
		assembled := s.tools.Assembled()
		fixture.Bundle(t, s.tools.Assets(), "release-metadata.sigstore.json",
			[]fixture.Subject{
				fixture.FileSubject(filepath.Join(assembled, "release.json")),
				fixture.FileSubject(filepath.Join(assembled, "SHA256SUMS")),
			}, nil)
		fixture.Bundle(t, s.tools.Assets(), "release-index.sigstore.json",
			[]fixture.Subject{fixture.DigestSubject(s.tools.IndexDigest())}, nil)
		for _, name := range []string{"release-metadata.sigstore.json", "release-index.sigstore.json"} {
			copyTestFile(t, filepath.Join(s.tools.Assets(), name), filepath.Join(assembled, name))
		}
		result = s.tools.PublishAssembled(t, filepath.Join(assembled, "state.json"))
		requireStatus(t, result, 0)
		remote := s.tools.RemoteState(t)
		if !remote.Published {
			t.Fatalf("assembled release not published")
		}
		var state stateFile
		jsonFile(t, filepath.Join(assembled, "state.json"), &state)
		if len(remote.Uploads) != len(state.Files) {
			t.Fatalf("uploads = %d, want %d", len(remote.Uploads), len(state.Files))
		}
		calls := s.tools.Calls(t)
		requireNoBuildExactArgv(t, calls)
		postCalls := 0
		for _, call := range calls {
			if call.Tool == "gh" && containsArg(call.Argv, "--method") {
				postCalls++
			}
		}
		if postCalls != 1 {
			t.Fatalf("gh --method calls = %d, want 1", postCalls)
		}
		for _, arch := range []string{"amd64", "arm64"} {
			found := false
			for _, call := range calls {
				if call.Tool == "skopeo" && len(call.Argv) > 0 &&
					strings.HasSuffix(call.Argv[len(call.Argv)-1], ":v0.1.0-"+arch) {
					found = true
				}
			}
			if !found {
				t.Fatalf("no skopeo copy target for %s", arch)
			}
		}
	})
}

func TestPlatformTagReplacementAndDeletionBlockFinalVerifier(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	for _, failure := range []string{"platform-tag-changed", "platform-tag-deleted"} {
		t.Run(failure, func(t *testing.T) {
			startCase(t)
			s.tools.ResetCase(t)
			result := s.tools.Invoke(t, "verify", failure, nil)
			requireStatus(t, result, 1)
			if records := findFiles(t, s.tools.Assets(), "verification-*.json"); len(records) != 0 {
				t.Fatalf("verification record written despite platform tag failure: %v", records)
			}
			inspected := false
			for _, call := range s.tools.Calls(t) {
				if call.Tool == "skopeo" && len(call.Argv) > 0 &&
					strings.HasSuffix(call.Argv[len(call.Argv)-1], ":v0.1.0-"+s.arch) {
					inspected = true
				}
			}
			if !inspected {
				t.Fatalf("platform tag was not inspected for %s", failure)
			}
		})
	}
}

func TestNestedDockerJSONAndMissingBuildxAreClassified(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	contexts := []string{
		`[]`,
		`[null]`,
		`[{}]`,
		`[{"Endpoints":[]}]`,
		`[{"Endpoints":{"docker":[]}}]`,
		`[{"Endpoints":{"docker":{"Host":[]}}}]`,
	}
	for index, raw := range contexts {
		t.Run(fmt.Sprintf("context-index-%d", index), func(t *testing.T) {
			startCase(t)
			s.tools.SetContext(t, raw)
			storage := []string{s.tools.ReleaseBin(), "storage", "--scratch", s.tools.Root(),
				"--output", filepath.Join(s.tools.Root(), "storage.json")}
			transports := []string{s.tools.ReleaseBin(), "transports", "--arch", s.arch,
				"--scratch-root", s.tools.Root()}
			for _, command := range []struct {
				argv   []string
				prefix string
			}{
				{storage, "storage:"},
				{transports, "transport:"},
			} {
				result := runHarness(t, harness.Spec{Argv: command.argv, Dir: s.repoRoot, Env: s.tools.Env()})
				requireStatus(t, result, 1)
				requireContains(t, result.Stderr, command.prefix)
				requireContains(t, result.Stderr, "Docker context")
				requireNoCrash(t, result)
			}
			result := s.tools.Invoke(t, "verify", "", nil)
			requireStatus(t, result, 1)
			requireContains(t, result.Stderr, "verify-release: Docker context")
			requireNoCrash(t, result)
		})
	}
	s.tools.ClearContext(t)
	plugin := fmt.Sprintf(`[{"Name":"unrelated","Path":%s}]`, strconv.Quote(filepath.Join(s.tools.BinaryDir(), "docker")))
	for _, pluginCase := range []struct {
		name string
		raw  string
	}{
		{"plugins-unrelated", plugin},
		{"plugins-empty", `[]`},
	} {
		t.Run(pluginCase.name, func(t *testing.T) {
			startCase(t)
			s.tools.SetPlugins(t, pluginCase.raw)
			result := s.tools.Invoke(t, "verify", "", nil)
			requireStatus(t, result, 1)
			requireContains(t, result.Stderr, "exactly one named buildx plugin required")
			requireNoCrash(t, result)
		})
	}
	s.tools.ClearPlugins(t)
	daemons := []string{
		`{"DriverStatus":{}}`,
		`{"DriverStatus":[null]}`,
		`{"DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]],"ID":[],"DockerRootDir":"/fake"}`,
		`{"DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]],"ID":"fake","DockerRootDir":"/fake","Containerd":[]}`,
	}
	for index, raw := range daemons {
		t.Run(fmt.Sprintf("daemon-index-%d", index), func(t *testing.T) {
			startCase(t)
			s.tools.SetDaemon(t, raw)
			result := runHarness(t, harness.Spec{
				Argv: []string{s.tools.ReleaseBin(), "storage", "--scratch", s.tools.Root(),
					"--output", filepath.Join(s.tools.Root(), "storage.json")},
				Dir: s.repoRoot,
				Env: s.tools.Env(),
			})
			requireStatus(t, result, 1)
			requireContains(t, result.Stderr, "storage: daemon")
			requireNoCrash(t, result)
		})
	}
	s.tools.ClearDaemon(t)
}

func TestChangedRecordedDraftStopsBeforeSigningOrUpload(t *testing.T) {
	startCase(t)
	s := newInterfaceSuite(t)
	cases := []struct {
		name   string
		change func(*fixture.DraftState)
	}{
		{"draft-false", func(draft *fixture.DraftState) { draft.Draft = false }},
		{"draft-assets", func(draft *fixture.DraftState) {
			draft.Assets = []json.RawMessage{json.RawMessage(`{"id":1}`)}
		}},
		{"draft-target", func(draft *fixture.DraftState) { draft.TargetCommitish = strings.Repeat("b", 40) }},
		{"draft-tag", func(draft *fixture.DraftState) { draft.TagName = "v0.2.0" }},
	}
	for _, draftCase := range cases {
		t.Run(draftCase.name, func(t *testing.T) {
			startCase(t)
			s.tools.ResetCase(t)
			draft := fixture.DraftState{
				ID:              264,
				Draft:           true,
				TagName:         "v0.1.0",
				TargetCommitish: s.sha,
				Assets:          []json.RawMessage{},
			}
			draftCase.change(&draft)
			s.tools.SeedRemote(t, draft)
			result := s.tools.Invoke(t, "publish", "", nil)
			requireStatus(t, result, 1)
			requireContains(t, result.Stderr, "recorded draft changed")
			if calls := s.tools.Calls(t); len(calls) != 1 {
				t.Fatalf("calls = %d, want exactly 1", len(calls))
			}
		})
	}
}
