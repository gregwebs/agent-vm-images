package release

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/release/fixture"
)

const (
	repoSlug  = "gregwebs/agent-vm-images"
	imageName = "ghcr.io/gregwebs/agent-vm-standard"
)

type operationFixture struct {
	tools    *fixture.SimpleTools
	root     string
	layout   string
	metadata string
	authdir  string
	env      map[string]string
}

func newOperationFixture(t *testing.T) *operationFixture {
	t.Helper()
	root := harness.TempDir(t, "operations.")
	tools := fixture.NewSimpleTools(t, root)
	layout := filepath.Join(root, "layout")
	graph := fixture.MakeLayout(t, fixture.BuildFixtureRelease(t), layout, "arm64")
	manifestBlob := filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(graph.Manifest.Digest, "sha256:"))
	body, err := os.ReadFile(manifestBlob)
	if err != nil {
		t.Fatalf("cannot read manifest blob: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), body, 0o644); err != nil {
		t.Fatalf("cannot write manifest fixture: %v", err)
	}
	metadata := filepath.Join(root, "platform.json")
	fixture.WriteJSONAtomic(t, metadata, fixture.MakeInventory(graph, "arm64", "264", "1"))
	authdir := filepath.Join(root, "docker-config")
	if err := os.MkdirAll(authdir, 0o755); err != nil {
		t.Fatalf("cannot create auth directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(authdir, "config.json"), []byte(`{"auths":{}}`), 0o644); err != nil {
		t.Fatalf("cannot write auth config: %v", err)
	}
	env := tools.Env()
	env["GITHUB_REPOSITORY"] = repoSlug
	env["GITHUB_REF"] = "refs/heads/main"
	env["GITHUB_SHA"] = strings.Repeat("a", 40)
	env["GITHUB_RUN_ID"] = "264"
	env["GITHUB_RUN_ATTEMPT"] = "1"
	env["GITHUB_ACTOR"] = "fixture"
	env["GITHUB_TOKEN"] = "fixture-token"
	env["GHCR_PACKAGE_INVENTORY_TOKEN"] = "fixture-inventory"
	env["DOCKER_CONFIG"] = authdir
	return &operationFixture{tools: tools, root: root, layout: layout, metadata: metadata, authdir: authdir, env: env}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("cannot encode fixture reply: %v", err)
	}
	return string(body)
}

func absentReply(t *testing.T) fixture.CurlReply {
	return fixture.CurlReply{
		Status:  404,
		Headers: map[string]string{},
		Body:    mustJSON(t, map[string]any{"errors": []any{map[string]any{"code": "MANIFEST_UNKNOWN"}}}),
	}
}

func (f *operationFixture) responses(t *testing.T) map[string]fixture.CurlReply {
	absent := absentReply(t)
	return map[string]fixture.CurlReply{
		"https://api.github.com/repos/" + repoSlug: {Status: 200, Body: mustJSON(t, map[string]string{"full_name": repoSlug})},
		"https://api.github.com/user": {Status: 200, Headers: map[string]string{"x-oauth-scopes": "read:packages"},
			Body: mustJSON(t, map[string]string{"login": "gregwebs"})},
		"https://api.github.com/users/gregwebs/packages?package_type=container&per_page=100": {
			Status: 200, Headers: map[string]string{}, Body: "[]"},
		"https://api.github.com/users/gregwebs/packages/container/agent-vm-standard": {
			Status: 404, Headers: map[string]string{}, Body: mustJSON(t, map[string]string{"message": "Package not found."})},
		"https://ghcr.io/token?service=ghcr.io&scope=repository:gregwebs/agent-vm-standard:pull,push": {
			Status: 200, Headers: map[string]string{}, Body: mustJSON(t, map[string]string{"token": "fixture"})},
		"https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0":       absent,
		"https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0-amd64": absent,
		"https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0-arm64": absent,
	}
}

func (f *operationFixture) publish(t *testing.T) harness.Result {
	t.Helper()
	root := harness.Repository(t)
	return runHarness(t, harness.Spec{
		Argv: []string{"bash", filepath.Join(root, "script", "release", "publish-standard.sh"),
			"--layout", f.layout, "--image", imageName, "--tag", "v0.1.0-arm64", "--arch", "arm64",
			"--metadata", f.metadata},
		Dir: root,
		Env: f.env,
	})
}

func flagValue(argv []string, flag string) string {
	for index, value := range argv {
		if value == flag && index+1 < len(argv) {
			return argv[index+1]
		}
	}
	return ""
}

func TestPublishPlatformPreservesDigestsAndNeverBuilds(t *testing.T) {
	startCase(t)
	f := newOperationFixture(t)
	f.tools.WriteResponses(f.responses(t))
	result := f.publish(t)
	requireStatus(t, result, 0)
	calls := f.tools.Calls()
	for _, call := range calls {
		if call[0] == "docker" {
			t.Fatalf("publish invoked docker: %v", call)
		}
	}
	requireNoBuildSubstringJoinedArgv(t, calls)
	copies := make([][]string, 0)
	for _, call := range calls {
		if call[0] == "skopeo" && containsArg(call, "copy") {
			copies = append(copies, call)
		}
	}
	if len(copies) != 1 {
		t.Fatalf("skopeo copy calls = %d, want 1", len(copies))
	}
	if !containsArg(copies[0], "--preserve-digests") {
		t.Fatalf("skopeo copy lacks --preserve-digests: %v", copies[0])
	}
	if !containsArg(copies[0], "docker://"+imageName+":v0.1.0-arm64") {
		t.Fatalf("skopeo copy lacks target ref: %v", copies[0])
	}
	expectedAuth, err := filepath.EvalSymlinks(filepath.Join(f.authdir, "config.json"))
	if err != nil {
		t.Fatalf("cannot resolve auth path: %v", err)
	}
	if got := flagValue(copies[0], "--authfile"); got != expectedAuth {
		t.Fatalf("authfile = %q, want %q", got, expectedAuth)
	}
	inspections := 0
	for _, call := range calls {
		if call[0] == "skopeo" && containsArg(call, "inspect") && containsArg(call, "--raw") {
			inspections++
		}
	}
	if inspections != 2 {
		t.Fatalf("skopeo raw inspections = %d, want 2", inspections)
	}
}

func TestPublishPlatformRefusesOccupiedRef(t *testing.T) {
	startCase(t)
	f := newOperationFixture(t)
	mapping := f.responses(t)
	bodyBytes, err := os.ReadFile(filepath.Join(f.root, "manifest.json"))
	if err != nil {
		t.Fatalf("cannot read manifest fixture: %v", err)
	}
	body := string(bodyBytes)
	mapping["https://ghcr.io/v2/gregwebs/agent-vm-standard/manifests/v0.1.0"] = fixture.CurlReply{
		Status:  200,
		Headers: map[string]string{"docker-content-digest": "sha256:" + harness.SHA256Hex([]byte(body))},
		Body:    body,
	}
	f.tools.WriteResponses(mapping)
	result := f.publish(t)
	requireStatus(t, result, 1)
	for _, call := range f.tools.Calls() {
		if call[0] == "skopeo" && containsArg(call, "copy") {
			t.Fatalf("occupied ref still copied: %v", call)
		}
	}
}

func TestPublicDownloadExactURLAndMissingAssetFails(t *testing.T) {
	startCase(t)
	f := newOperationFixture(t)
	assets := filepath.Join(f.root, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatalf("cannot create assets: %v", err)
	}
	version := "0.1.0"
	archive := "agent-vm-standard-v0.1.0-linux-arm64.oci.tar"
	url := fixture.SourceURL + "/releases/download/v" + version + "/" + archive
	f.tools.WriteResponses(map[string]fixture.CurlReply{
		url: {Status: 200, Headers: map[string]string{}, Body: "archive-bytes"},
	})
	env := f.tools.Env()
	binary := fixture.BuildFixtureRelease(t)
	root := harness.Repository(t)
	result := runHarness(t, harness.Spec{
		Argv: []string{binary, "public-download", "--name", archive, "--version", version, "--out", assets},
		Dir:  root,
		Env:  env,
	})
	requireStatus(t, result, 0)
	body, err := os.ReadFile(filepath.Join(assets, archive))
	if err != nil {
		t.Fatalf("cannot read downloaded archive: %v", err)
	}
	if string(body) != "archive-bytes" {
		t.Fatalf("downloaded body = %q", body)
	}
	curlURLs := func() []string {
		urls := make([]string, 0)
		for _, call := range f.tools.Calls() {
			if call[0] == "curl" {
				urls = append(urls, call[len(call)-1])
			}
		}
		return urls
	}
	first := curlURLs()
	if len(first) == 0 || first[len(first)-1] != url {
		t.Fatalf("downloaded URL = %v, want last %s", first, url)
	}
	f.tools.WriteResponses(map[string]fixture.CurlReply{})
	missing := "agent-vm-standard-v0.1.0-linux-arm64.spdx.json"
	result = runHarness(t, harness.Spec{
		Argv: []string{binary, "public-download", "--name", missing, "--version", version, "--out", assets},
		Dir:  root,
		Env:  env,
	})
	requireStatus(t, result, 1)
	attempted := curlURLs()
	if len(attempted) == 0 || attempted[len(attempted)-1] != fixture.SourceURL+"/releases/download/v"+version+"/"+missing {
		t.Fatalf("attempted URLs = %v", attempted)
	}
	seen := map[string]bool{}
	for _, attemptedURL := range attempted {
		if seen[attemptedURL] {
			t.Fatalf("attempted URL repeated: %v", attempted)
		}
		seen[attemptedURL] = true
	}
}

func TestHTTPControlsWrapperPasses(t *testing.T) {
	startCase(t)
	root := harness.Repository(t)
	result := runHarness(t, harness.Spec{
		Argv: []string{"bash", filepath.Join(root, "script", "release", "avm-release.sh"), "http-controls"},
		Dir:  root,
	})
	requireStatus(t, result, 0)
	requireNoCrash(t, result)
}
