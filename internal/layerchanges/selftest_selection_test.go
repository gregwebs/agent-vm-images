package layerchanges

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelfTestFixtureRemote(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	remotes := strings.Fields(f.git("remote"))
	s.expect("the fixture has exactly one remote", remotes, []string{"origin"})
	for _, remote := range remotes {
		url := strings.TrimSpace(f.git("remote", "get-url", remote))
		s.expect("the fixture remote "+remote+" would open a socket, not read a path",
			opensSocket(url), false)
		got, err := filepath.EvalSymlinks(url)
		if err != nil {
			t.Fatalf("cannot resolve the fixture remote URL %q: %v", url, err)
		}
		want, err := filepath.EvalSymlinks(f.origin)
		if err != nil {
			t.Fatalf("cannot resolve the scratch origin: %v", err)
		}
		s.expect("the fixture remote "+remote+" is the scratch bare repository", got, want)
	}
	rewrites := []string{}
	for _, line := range pythonSplitLines(f.git("config", "--list")) {
		if strings.HasPrefix(line, "url.") {
			rewrites = append(rewrites, line)
		}
	}
	s.expect("the fixture rewrites no remote URL", rewrites, []string{})
}

func TestSelfTestValidatedValues(t *testing.T) {
	s := &selfTest{t: t}
	sha := strings.Repeat("a", 40)
	refused := func(label string, parse func() error) {
		s.t.Helper()
		err := parse()
		s.expect(label, err != nil, true)
	}
	refused("a layer name with a trailing newline is refused", func() error {
		_, err := ParseLayerName("rust-dev\n")
		return err
	})
	refused("a layer name with a trailing space is refused", func() error {
		_, err := ParseLayerName("rust-dev ")
		return err
	})
	refused("a SHA with a trailing newline is refused", func() error {
		_, err := ParseSha(sha + "\n")
		return err
	})
	refused("a SHA with a trailing space is refused", func() error {
		_, err := ParseSha(sha + " ")
		return err
	})
	refused("a 12-hex abbreviation is refused", func() error {
		_, err := ParseSha(sha[:12])
		return err
	})
	validSha, err := ParseSha(sha)
	if err != nil {
		t.Fatalf("cannot parse the valid SHA: %v", err)
	}
	s.expect("a validated SHA prints as its bare hex", validSha.String(), sha)
	layer, err := ParseLayerName("rust-dev")
	if err != nil {
		t.Fatalf("cannot parse the valid layer: %v", err)
	}
	s.expect("a validated layer name keeps its bare value", string(layer), "rust-dev")
	segment, isLayer := layerSegment("examples/layers/rust-dev\n/file")
	s.expect("a path segment with a trailing newline is not a layer",
		[2]any{segment, isLayer}, [2]any{"", false})
}

func TestSelfTestOwnPaths(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	type ownCase struct {
		label   string
		layer   string
		changes map[string]*string
	}
	cases := make([]ownCase, 0, len(selfTestLayers)+2)
	for _, layer := range selfTestLayers {
		cases = append(cases, ownCase{
			label: "own path selects only " + layer,
			layer: layer,
			changes: map[string]*string{
				"examples/layers/" + layer + "/Dockerfile": put("FROM scratch\n# changed\n"),
			},
		})
	}
	cases = append(cases,
		ownCase{
			label: "a docs-only change selects nothing",
			layer: "",
			changes: map[string]*string{
				"README.md":                 put("# changed\n"),
				"examples/layers/README.md": put("# changed\n"),
			},
		},
		ownCase{
			label:   "a product recipe alone selects nothing",
			layer:   "",
			changes: map[string]*string{"images/Dockerfile": put("FROM x\n")},
		},
	)
	for _, testCase := range cases {
		head := f.branch(strings.ReplaceAll(testCase.label, " ", "-"), testCase.changes)
		selection := s.selectPayload(pullRequestPayload(f.base, head), "pull_request")
		expected := []string{}
		if testCase.layer != "" {
			expected = []string{testCase.layer}
		}
		s.expect(testCase.label, layersOf(selection), expected)
		expectedRows := 0
		if testCase.layer != "" {
			expectedRows = 2
		}
		s.expect(testCase.label+": rows", len(selection.Jobs()), expectedRows)
		if testCase.layer == "" {
			continue
		}
		rows := rowsOf(selection)
		s.expect(testCase.label+": native rows", archRunners(rows), [][2]string{
			{"amd64", "ubuntu-24.04"},
			{"arm64", "ubuntu-24.04-arm"},
		})
		// Literals on purpose: the test checks the constants instead of restating
		// them. The names are facts about this fixture tree.
		rowTimeout := []int{160}
		if testCase.layer == "chrome-devtools" {
			rowTimeout = []int{235}
		} else if contains(selfTestEgressLayers, testCase.layer) {
			rowTimeout = []int{185}
		}
		s.expect(testCase.label+": row timeout", rowTimeouts(rows), rowTimeout)
		buildTimeout := []int{80}
		if contains(selfTestEgressLayers, testCase.layer) {
			buildTimeout = []int{105}
		}
		s.expect(testCase.label+": cold-build timeout", rowBuildTimeouts(rows), buildTimeout)
	}
	// A lookalike name is a different context, not a prefix match for its neighbour.
	head := f.branch("lookalike", map[string]*string{
		"examples/layers/rust-dev-extra/extra.txt": put("x\n"),
	})
	s.expect("a lookalike name does not select its neighbour",
		layersOf(s.selectPayload(pullRequestPayload(f.base, head), "pull_request")),
		[]string{"rust-dev-extra"})
	head = f.branch("union", map[string]*string{
		"examples/layers/go-dev/a.txt":         put("x\n"),
		"examples/layers/wirenboard-cpp/b.txt": put("x\n"),
		"examples/layers/go-dev/c.txt":         put("x\n"),
	})
	selection := s.selectPayload(pullRequestPayload(f.base, head), "pull_request")
	s.expect("several changed layers are listed once each", layersOf(selection),
		[]string{"go-dev", "wirenboard-cpp"})
	s.expect("several changed layers produce one row pair each", len(selection.Jobs()), 4)
}

func TestSelfTestSharedInputs(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	for _, entry := range []struct{ path, reason string }{
		{"script/test/host-watchdog.py", "shared build input: script/test/host-watchdog.py"},
		{"script/test/contracts.sh", "shared build input: script/test/contracts.sh"},
		{"images/parent-pins.json", "shared build input: images/parent-pins.json"},
		{"script/ci/layer-changes.sh", "shared build input: script/ci/layer-changes.sh"},
		{"script/ci/layer-build.sh", "shared build input: script/ci/layer-build.sh"},
		{"script/ci/assert-go-toolchain.sh", "shared build input: script/ci/assert-go-toolchain.sh"},
		{"go.mod", "shared build input: go.mod"},
		{"go.sum", "shared build input: go.sum"},
		{"script/test/image-sources/tests/image_sources.rs", "shared parent inventory or source policy: script/test/image-sources/tests/image_sources.rs"},
		{"script/test/network_requests.py", "shared build input: script/test/network_requests.py"},
		{"script/test/reviewed-args.txt", "shared build input: script/test/reviewed-args.txt"},
		{".github/workflows/chrome-example.yml", "shared build input: .github/workflows/chrome-example.yml"},
		{"cmd/avm-ci/main.go", "shared CI binary source: cmd/avm-ci/main.go"},
		{"internal/layerbuild/runner.go", "shared CI binary source: internal/layerbuild/runner.go"},
		{"vendor/modules.txt", "shared build input: vendor/modules.txt"},
		{"internal/layerchanges/model.go", "shared selector source: internal/layerchanges/model.go"},
	} {
		path := entry.path
		head := f.branch("shared-"+strings.ReplaceAll(path, "/", "-"),
			map[string]*string{path: put("changed\n")})
		selection := s.selectPayload(pullRequestPayload(f.base, head), "pull_request")
		s.expect("shared input "+path+" selects every layer", len(selection.Layers),
			len(selfTestLayers))
		s.expect("shared input "+path+" rows", len(selection.Jobs()), 2*len(selfTestLayers))
		s.expect("shared input "+path+" reason",
			contains(selection.Reasons, entry.reason), true)
	}
	head := f.branch("chrome-only", map[string]*string{
		"script/test/chrome-example.sh": put("changed\n"),
		"script/test/host-watchdog.py":  put("x\n"),
	})
	s.expect("shared input wins over the Chrome-only routing",
		layersOf(s.selectPayload(pullRequestPayload(f.base, head), "pull_request")),
		sortedCopy(selfTestLayers))
	head = f.branch("chrome-helper", map[string]*string{
		"script/test/chrome-example-watchdog.sh": put("x\n"),
	})
	s.expect("a Chrome runtime helper selects Chrome only",
		layersOf(s.selectPayload(pullRequestPayload(f.base, head), "pull_request")),
		[]string{"chrome-devtools"})
	dispatched := s.selectPayload(map[string]any{}, "workflow_dispatch")
	s.expect("dispatch selects every layer", len(dispatched.Layers), len(selfTestLayers))
	zeroes := strings.Repeat("0", 40)
	bootstrap := s.selectPayload(map[string]any{
		"before": zeroes,
		"after":  f.rev("main"),
	}, "push")
	s.expect("a push without a before commit selects every layer",
		len(bootstrap.Layers), len(selfTestLayers))
}

func TestSelfTestEgress(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	selectionFor := func(name string, changes map[string]*string) Selection {
		return s.selectPayload(pullRequestPayload(f.base, f.branch(name, changes)), "pull_request")
	}
	selectionOnBranch := func(name string, changes map[string]*string) Selection {
		f.git("checkout", "--quiet", "-b", name, f.base)
		f.commit(name, changes)
		selection := s.selectPayload(pullRequestPayload(f.base, f.rev("HEAD")), "pull_request")
		f.git("checkout", "--quiet", "main")
		return selection
	}
	shared := []struct{ label, path string }{
		{"the reused addon", "script/test/fixtures/installer-egress/addon.py"},
		{"the proxy pin", "script/test/fixtures/installer-egress/mitmproxy-image.ref"},
		{"the runner", "script/test/network-requests-egress.sh"},
		{"the in-image helper", "script/test/fixtures/network-requests/run-in-image.sh"},
		{"the destination probe", "script/test/fixtures/network-requests/destination-probe.py"},
	}
	for _, entry := range shared {
		selection := selectionFor("egress-"+strings.ReplaceAll(entry.path, "/", "-"),
			map[string]*string{entry.path: put("changed\n")})
		s.expect(entry.label+" selects every layer with a fixture",
			layersOf(selection), selfTestEgressLayers)
		s.expect(entry.label+": rows", len(selection.Jobs()), 2*len(selfTestEgressLayers))
		rows := rowsOf(selection)
		s.expect(entry.label+": row timeout", rowTimeouts(rows), []int{185})
		s.expect(entry.label+": cold-build timeout", rowBuildTimeouts(rows), []int{105})
	}

	selection := selectionFor("egress-rust-fixture", map[string]*string{
		"script/test/fixtures/network-requests/rust-dev/Cargo.toml": put("x\n"),
	})
	s.expect("a layer fixture change selects only that layer", layersOf(selection), []string{"rust-dev"})
	s.expect("a layer fixture change keeps the other layers out", len(selection.Jobs()), 2)

	// A shared input still wins: every layer, not only the ones with a fixture.
	selection = selectionFor("egress-shared-wins", map[string]*string{
		"script/test/contracts.sh":               put("changed\n"),
		"script/test/network-requests-egress.sh": put("changed\n"),
	})
	s.expect("a shared input still selects every layer", layersOf(selection), sortedCopy(selfTestLayers))
	s.expect("a shared input records its reason",
		contains(selection.Reasons, "shared build input: script/test/contracts.sh"), true)

	selection = selectionOnBranch("egress-unknown-fixture", map[string]*string{
		"script/test/fixtures/network-requests/ghost/smoke.sh": put("x\n"),
	})
	s.expect("a fixture for an unknown layer selects nothing", layersOf(selection), []string{})
	s.expect("a fixture for an unknown layer is recorded, not built",
		removedOf(selection), []string{"ghost"})

	selection = selectionOnBranch("egress-wirenboard-fixture", map[string]*string{
		"script/test/fixtures/network-requests/wirenboard-cpp/smoke.sh": put("x\n"),
	})
	s.expect("a new fixture selects its own layer", layersOf(selection), []string{"wirenboard-cpp"})
	s.expect("a new fixture raises the row timeout", rowTimeouts(rowsOf(selection)), []int{185})
	s.expect("a new fixture raises the cold-build timeout",
		rowBuildTimeouts(rowsOf(selection)), []int{105})

	selection = selectionOnBranch("egress-chrome-fixture", map[string]*string{
		"script/test/fixtures/network-requests/chrome-devtools/smoke.sh": put("x\n"),
	})
	s.expect("a runtime-suite layer with a fixture keeps its larger row",
		rowTimeouts(rowsOf(selection)), []int{260})
	s.expect("a runtime-suite layer with a fixture gets the larger cold build",
		rowBuildTimeouts(rowsOf(selection)), []int{105})

	for _, testCase := range []struct {
		label  string
		layer  string
		budget [2]int
	}{
		{"a layer without a fixture", "wirenboard-cpp", [2]int{160, 80}},
		{"a runtime-suite layer without a fixture", "chrome-devtools", [2]int{235, 80}},
	} {
		selection = selectionOnBranch("egress-"+testCase.layer, map[string]*string{
			"examples/layers/" + testCase.layer + "/Dockerfile": put("FROM scratch\n# changed\n"),
		})
		s.expect(testCase.label+" keeps its timeouts",
			rowBudgets(rowsOf(selection)), [][2]int{testCase.budget})
	}

	// The summary line carries both so a reviewer sees which ceiling a row took.
	record := Record{Event: "pull_request", Matrix: &Matrix{Include: rowsOf(selection)}}
	s.expect("the summary prints both ceilings", strings.Contains(Summarize(record), "build 80m"), true)
}

func TestSelfTestContextLifecycle(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	onBranch := func(name string, change func()) Selection {
		f.git("checkout", "--quiet", "-b", name, f.base)
		change()
		f.commit(name, map[string]*string{})
		selection := s.selectPayload(pullRequestPayload(f.base, f.rev("HEAD")), "pull_request")
		f.git("checkout", "--quiet", "main")
		return selection
	}

	selection := onBranch("rename-file", func() {
		f.git("mv", "examples/layers/go-dev/notes.txt", "examples/layers/rust-dev/go-dev-notes.txt")
	})
	s.expect("a cross-layer rename selects both contexts", layersOf(selection),
		[]string{"go-dev", "rust-dev"})

	selection = onBranch("rename-context", func() {
		f.git("mv", "examples/layers/new-layer", "examples/layers/renamed-layer")
	})
	s.expect("a context rename selects the new name", layersOf(selection), []string{"renamed-layer"})
	s.expect("a context rename records the old name as removed", removedOf(selection), []string{"new-layer"})

	selection = onBranch("remove-context", func() {
		f.git("rm", "--quiet", "-r", "examples/layers/new-layer")
	})
	s.expect("a removed context has no row", layersOf(selection), []string{})
	s.expect("a removed context is recorded, not built", removedOf(selection), []string{"new-layer"})

	layout := filepath.Join(f.root, "layout")
	if err := os.MkdirAll(filepath.Join(layout, "examples/layers/rust-dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout, "examples/layers/rust-dev/Dockerfile"),
		[]byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	discovered, err := DiscoverLayers(layout)
	if err != nil {
		t.Fatalf("cannot discover the valid layout: %v", err)
	}
	names := make([]string, 0, len(discovered))
	for _, layer := range discovered {
		names = append(names, string(layer))
	}
	s.expect("a valid layout discovers its contexts", names, []string{"rust-dev"})

	discoveryRefusal := func(label, expected string, prepare func()) {
		s.t.Helper()
		prepare()
		_, err := DiscoverLayers(layout)
		if err == nil {
			s.expect(label, "accepted", "refused")
			return
		}
		s.expect(label, strings.Contains(err.Error(), expected), true)
	}
	discoveryRefusal("a surviving context without a Dockerfile fails", "go-dev", func() {
		if err := os.Mkdir(filepath.Join(layout, "examples/layers/go-dev"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	discoveryRefusal("a symlinked context fails", "go-dev", func() {
		if err := os.Remove(filepath.Join(layout, "examples/layers/go-dev")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(layout, "elsewhere"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(layout, "elsewhere"),
			filepath.Join(layout, "examples/layers/go-dev")); err != nil {
			t.Fatal(err)
		}
	})
	discoveryRefusal("a symlinked recipe fails", "go-dev", func() {
		if err := os.Remove(filepath.Join(layout, "examples/layers/go-dev")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(layout, "examples/layers/go-dev"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(layout, "recipe"), []byte("FROM scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(layout, "recipe"),
			filepath.Join(layout, "examples/layers/go-dev/Dockerfile")); err != nil {
			t.Fatal(err)
		}
	})
	discoveryRefusal("an invalid layer name fails", "invalid example layer name", func() {
		if err := os.Remove(filepath.Join(layout, "examples/layers/go-dev/Dockerfile")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(layout, "examples/layers/go-dev")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(layout, "examples/layers/Bad Name"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(layout, "examples/layers/Bad Name/Dockerfile"),
			[]byte("FROM scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSelfTestHistory(t *testing.T) {
	f := newFixture(t)
	s := &selfTest{t: t, fixture: f}
	// A PR whose relevant change is not its last commit, against a base that moved
	// independently: only the merge-base diff selects the right layer.
	f.git("checkout", "--quiet", "-b", "pr-branch", f.base)
	f.commit("pr", map[string]*string{
		"examples/layers/rust-dev/Dockerfile": put("FROM scratch\n# rust\n"),
	})
	f.commit("pr", map[string]*string{"README.md": put("# docs last\n")})
	tip := f.rev("HEAD")
	f.git("checkout", "--quiet", "main")
	f.commit("base moved", map[string]*string{
		"examples/layers/go-dev/Dockerfile": put("FROM scratch\n# go\n"),
	})
	movedBase := f.rev("main")
	selection := s.selectPayload(pullRequestPayload(movedBase, tip), "pull_request")
	s.expect("a PR uses the merge-base diff, not its last commit", layersOf(selection),
		[]string{"rust-dev"})
	selection = s.selectPayload(map[string]any{"before": f.base, "after": tip}, "push")
	s.expect("a push compares both endpoints", layersOf(selection), []string{"rust-dev"})

	// A comparison commit the checkout has never seen is fetched once from origin.
	clone := filepath.Join(f.root, "clone")
	fixtureGit(t, f.root, "clone", "--quiet", "--branch", "main", f.origin, clone)
	if err := os.WriteFile(filepath.Join(clone, "examples/layers/wirenboard-cpp/new.txt"),
		[]byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, clone, "add", "-A")
	fixtureGit(t, clone, "commit", "--quiet", "-m", "elsewhere")
	fixtureGit(t, clone, "push", "--quiet", "origin", "HEAD:elsewhere")
	unpublished := strings.TrimSpace(fixtureGit(t, clone, "rev-parse", "HEAD"))
	selection = s.selectPayload(pullRequestPayload(f.base, unpublished), "pull_request")
	s.expect("a missing commit is obtained from the scratch origin", layersOf(selection),
		[]string{"wirenboard-cpp"})

	// NUL-delimited names: a newline inside a path is one entry, not two.
	awkward := "examples/layers/rust-dev/odd name\nwith newline"
	head := f.branch("awkward", map[string]*string{awkward: put("x\n")})
	event, err := ParseEvent("pull_request", pullRequestPayload(f.base, head))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := ChangedPaths(t.Context(), f.repo, event)
	if err != nil {
		t.Fatal(err)
	}
	s.expect("an unusual filename is one changed path", len(paths), 1)
	layers, err := DiscoverLayers(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	selection, err = SelectLayers(layers, paths, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.expect("an unusual filename still selects its layer", layersOf(selection), []string{"rust-dev"})
}
