package layerchanges

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var selfTestLayers = []string{
	"chrome-devtools", "go-dev", "new-layer", "rust-dev",
	"rust-dev-extra", "wirenboard-cpp",
}

// The fixture tree in this scratch repository has an egress fixture for these two
// layers only, so the ceiling cases can tell discovery from a name list.
var selfTestEgressLayers = []string{"go-dev", "rust-dev"}

func put(text string) *string { return &text }

type fixture struct {
	t      *testing.T
	root   string
	repo   string
	origin string
	home   string
	base   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	temp := t.TempDir()
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		t.Fatalf("cannot resolve the fixture root: %v", err)
	}
	f := &fixture{
		t:      t,
		root:   root,
		repo:   filepath.Join(root, "repo"),
		origin: filepath.Join(root, "origin.git"),
		home:   filepath.Join(root, "home"),
	}
	for key, value := range map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_SYSTEM":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME":     "fixture",
		"GIT_AUTHOR_EMAIL":    "fixture@example.invalid",
		"GIT_COMMITTER_NAME":  "fixture",
		"GIT_COMMITTER_EMAIL": "fixture@example.invalid",
		"GIT_AUTHOR_DATE":     "2026-01-01T00:00:00+0000",
		"GIT_COMMITTER_DATE":  "2026-01-01T00:00:00+0000",
		"HOME":                f.home,
	} {
		t.Setenv(key, value)
	}
	if err := os.Mkdir(f.home, 0o755); err != nil {
		t.Fatalf("cannot create the fixture home: %v", err)
	}
	if err := os.Mkdir(f.repo, 0o755); err != nil {
		t.Fatalf("cannot create the fixture repo: %v", err)
	}
	f.git("init", "--quiet", "--initial-branch=main")
	files := map[string]*string{
		"README.md":                        put("# fixture\n"),
		"examples/layers/README.md":        put("# layers\n"),
		"examples/layers/go-dev/notes.txt": put("notes\n"),
		"images/Dockerfile":                put("FROM scratch\n"),
		"script/test/contracts.sh":         put("#!/bin/sh\n"),
		"script/ci/layer-build.sh":         put("#!/bin/sh\n"),
		"script/ci/assert-go-toolchain.sh": put("#!/bin/sh\n"),
		"go.mod":                           put("module fixture\n"),
		"go.sum":                           put(""),
		"internal/layerbuild/runner.go":    put("package layerbuild\n"),
		"vendor/modules.txt":               put("# fixture\n"),
		"script/test/chrome-example.sh":    put("#!/bin/sh\n"),
		"script/test/fixtures/network-requests/run-in-image.sh": put("#!/bin/sh\n"),
	}
	for _, layer := range selfTestEgressLayers {
		files[filepath.ToSlash(filepath.Join("script/test/fixtures/network-requests", layer, "smoke.sh"))] = put("#!/bin/sh\n")
	}
	for _, layer := range selfTestLayers {
		files[filepath.ToSlash(filepath.Join("examples/layers", layer, "Dockerfile"))] = put("FROM scratch\n")
	}
	f.commit("base", files)
	f.base = f.rev("HEAD")
	fixtureGit(t, root, "init", "--quiet", "--bare", f.origin)
	f.git("remote", "add", "origin", f.origin)
	f.git("push", "--quiet", "origin", "main")
	return f
}

func fixtureGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	if len(args) == 0 {
		t.Fatal("fixture git needs a verb")
	}
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("fixture git %s failed: %v (%s)", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String()
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	return fixtureGit(f.t, f.repo, args...)
}

func (f *fixture) rev(reference string) string {
	f.t.Helper()
	return strings.TrimSpace(f.git("rev-parse", reference))
}

func (f *fixture) commit(message string, changes map[string]*string) {
	f.t.Helper()
	for path, text := range changes {
		if text == nil {
			f.git("rm", "--quiet", "-r", "--", path)
			continue
		}
		target := filepath.Join(f.repo, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			f.t.Fatalf("cannot create the directory for %s: %v", path, err)
		}
		if err := os.WriteFile(target, []byte(*text), 0o644); err != nil {
			f.t.Fatalf("cannot write %s: %v", path, err)
		}
	}
	f.git("add", "-A")
	f.git("commit", "--quiet", "-m", message)
}

func (f *fixture) branch(name string, changes map[string]*string) string {
	f.t.Helper()
	f.git("checkout", "--quiet", "-b", name, f.base)
	f.commit(name, changes)
	f.git("checkout", "--quiet", "main")
	return f.rev(name)
}

type selfTest struct {
	t       *testing.T
	fixture *fixture
	checks  int
}

func (s *selfTest) expect(label string, actual, expected any) {
	s.t.Helper()
	s.checks++
	if !reflect.DeepEqual(actual, expected) {
		s.t.Errorf("%s: expected %#v, got %#v", label, expected, actual)
	}
}

func (s *selfTest) event(payload any) string {
	s.t.Helper()
	path := filepath.Join(s.fixture.root, "event-"+strconv.Itoa(s.checks)+".json")
	body, err := json.Marshal(payload)
	if err != nil {
		s.t.Fatalf("cannot encode the fixture event: %v", err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		s.t.Fatalf("cannot write the fixture event: %v", err)
	}
	return path
}

func (s *selfTest) selectPayload(payload any, kind string) Selection {
	s.t.Helper()
	event, err := ParseEvent(kind, payload)
	if err != nil {
		s.t.Fatalf("cannot parse %s event: %v", kind, err)
	}
	layers, err := DiscoverLayers(s.fixture.repo)
	if err != nil {
		s.t.Fatalf("cannot discover layers: %v", err)
	}
	paths, err := ChangedPaths(context.Background(), s.fixture.repo, event)
	if err != nil {
		s.t.Fatalf("cannot diff the fixture: %v", err)
	}
	selection, err := SelectLayers(layers, paths, event.AllLayers,
		DiscoverEgressLayers(s.fixture.repo, layers))
	if err != nil {
		s.t.Fatalf("cannot select layers: %v", err)
	}
	return selection
}

func pullRequestPayload(base, head string) map[string]any {
	return map[string]any{
		"pull_request": map[string]any{
			"base": map[string]any{"sha": base},
			"head": map[string]any{"sha": head},
		},
	}
}

func layersOf(selection Selection) []string {
	names := make([]string, 0, len(selection.Layers))
	for _, layer := range selection.Layers {
		names = append(names, string(layer))
	}
	return names
}

func removedOf(selection Selection) []string {
	names := make([]string, 0, len(selection.Removed))
	for _, layer := range selection.Removed {
		names = append(names, string(layer))
	}
	return names
}

func rowsOf(selection Selection) []Row {
	return MatrixFor(selection).Include
}

func archRunners(rows []Row) [][2]string {
	pairs := make([][2]string, 0, len(rows))
	for _, row := range rows {
		pairs = append(pairs, [2]string{row.Arch, row.Runner})
	}
	return pairs
}

func uniqueInts(rows []Row, value func(Row) int) []int {
	set := map[int]struct{}{}
	for _, row := range rows {
		set[value(row)] = struct{}{}
	}
	values := make([]int, 0, len(set))
	for key := range set {
		values = append(values, key)
	}
	sort.Ints(values)
	return values
}

func rowTimeouts(rows []Row) []int {
	return uniqueInts(rows, func(row Row) int { return row.Timeout })
}

func rowBuildTimeouts(rows []Row) []int {
	return uniqueInts(rows, func(row Row) int { return row.BuildTimeout })
}

func rowBudgets(rows []Row) [][2]int {
	set := map[[2]int]struct{}{}
	for _, row := range rows {
		set[[2]int{row.Timeout, row.BuildTimeout}] = struct{}{}
	}
	budgets := make([][2]int, 0, len(set))
	for key := range set {
		budgets = append(budgets, key)
	}
	sort.Slice(budgets, func(i, j int) bool {
		if budgets[i][0] != budgets[j][0] {
			return budgets[i][0] < budgets[j][0]
		}
		return budgets[i][1] < budgets[j][1]
	})
	return budgets
}

func sortedCopy(values []string) []string {
	copied := append([]string{}, values...)
	sort.Strings(copied)
	return copied
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func readText(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	return string(body)
}

func missing(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func opensSocket(url string) bool {
	scheme, _, hasScheme := strings.Cut(url, "://")
	if hasScheme {
		return strings.ToLower(scheme) != "file"
	}
	host, remainder, hasColon := strings.Cut(url, ":")
	return hasColon && remainder != "" && !strings.Contains(host, "/")
}
