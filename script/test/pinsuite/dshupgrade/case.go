package dshupgrade

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixturenames"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// inputs are the four files the publication rewrites, in the order the pins file
// lists them; the fifth target is the image's Dockerfile.
var inputs = []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"}

// overrides is the reviewed Cordis map the committed fixture carries, in the
// order the fixture was written in: the order is the map's bytes, and the map is
// published.
func overrides() *orderedjson.Object {
	reviewed := orderedjson.New()
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis", orderedjson.Value("4.0.2"))
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-loader", orderedjson.Value("1.0.3"))
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer", orderedjson.Value("1.1.4"))
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-include", orderedjson.Value("1.0.7"))
	return reviewed
}

// timerSelector is the one family the mode fixtures move: every cordis case and
// every tentative resolution is about a newer timer beside the reviewed 1.1.4.
const timerSelector = "@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer"

// fastGate is the trivial consumer harness for cases whose subject is not the
// focused gate.
//
// It is used only for cases whose subject is derivation/publication ordering
// after the gate: the real harness ordering proof is asserted by the `default`
// success case and the two gate-failure cases, so repeating it in every one of
// the twenty publish/rollback positions would cost ~25 s each for no coverage.
//
// Declared limit: a fast-gate row asserts nothing about the focused gate. The one
// thing it must still prove is that the gate it configured ran at all, which is
// the funnel's rule (see run): a run that reaches the publication carries the
// configured gate's own line.
const fastGate = `#!/usr/bin/env bash
# Publication-only fixture: see the fast_gate note in dshupgrade/case.go.
set -euo pipefail
printf 'fast-gate-consumers: %s docker-config=%s\n' "$*" "${DOCKER_CONFIG-<unset>}"
`

// caseFixture is one disposable copy of the dsh sources plus the fake tools.
//
// The checkout is the Python case's `__init__` in the same order, because the
// bytes it stages are the bytes the publication rewrites: a seed encoded
// differently would be a different subject, which is what the differential's
// pre-run census proved while it existed.
type caseFixture struct {
	t      *testing.T
	name   string
	root   string
	prefix string
	// targets are the five files the publication may rewrite, and before is
	// their committed content before the run.
	targets []string
	before  [][]byte
	capture string
	log     string
	state   string
	graph   string
	// nativeContract is the composed helper directory the staged project is
	// authorized against; cleanCheckout moves it.
	nativeContract string
	contract       string
	tools          string
	env            map[string]string
	// realRoot is the root with its links resolved, computed on first use: it is what
	// "inside the case" is measured against, so a symlinked case directory cannot
	// stand for a path outside it.
	realRoot string
	// copiesBefore is the copy log's identity before a run: unexported state of one
	// invocation, used to tell "this run published" from "a previous leg did".
	copiesBefore os.FileInfo
	// fail is where a require helper reports. It is the case's *testing.T in a case,
	// and a recorder in the control that drives requireClean with a bad state on
	// purpose -- so the control exercises the public wrapper, not a seam beside it.
	fail reporter
}

// newCase stages one case directory. The directory is removed first, with 0700
// restored on anything a previous rotation locked, so `-count=2` re-creates it.
func newCase(t *testing.T, name string) *caseFixture {
	t.Helper()
	fixture := &caseFixture{t: t, name: name, root: filepath.Join(suite.root, name)}
	removeCase(t, fixture.root)
	if err := os.MkdirAll(fixture.root, 0o755); err != nil {
		t.Fatalf("cannot create the case directory: %v", err)
	}
	repository := harness.Repository(t)
	for _, source := range []string{"images/tools/dsh", "images/pnpm", "script/build"} {
		harness.CopyTree(t, filepath.Join(repository, source), filepath.Join(fixture.root, source))
	}
	// The dsh sources are adapters over the shared project module: a scratch
	// checkout has to carry both, exactly as the Docker mount topology does.
	for _, shared := range []string{"pnpm-project.py", "pnpm-host-manager.py"} {
		harness.CopyFile(t, filepath.Join(repository, "images/tools", shared),
			filepath.Join(fixture.root, "images/tools", shared))
	}
	for _, source := range []string{"script/test/standard-node-consumers.sh",
		"script/test/standard-node-consumers.py", "script/test/standard-node-dsh.py",
		"script/test/host-watchdog.py"} {
		harness.CopyFile(t, filepath.Join(repository, source), filepath.Join(fixture.root, source))
	}
	harness.CopyFile(t, filepath.Join(repository, "images/standard/Dockerfile"),
		filepath.Join(fixture.root, "images/standard/Dockerfile"))
	harness.CopyFile(t, filepath.Join(repository, "images/pnpm/pin.json"),
		filepath.Join(fixture.root, "pnpm/pin.json"))
	fixture.prefix = filepath.Join(fixture.root, "images/tools/dsh")
	fixture.stageDerivation(repository)
	fixture.stageTools()
	// A developer upgrade authorizes its composed helper directory before the
	// first graph check, so this scratch checkout carries a real one. Copying it
	// here, before the fake `go` enters PATH, keeps the helper authentic.
	fixture.nativeContract = filepath.Join(fixture.root, "native-contract")
	harness.CopyTree(t, filepath.Join(suite.helper, "out"), fixture.nativeContract)
	// The focused consumer harness mounts a composed helper directory and execs
	// `recipe-contract` from it. A fixture stands in for the Linux cross-build, so
	// these cases neither compile Go nor mount the source-only module.
	fixture.contract = filepath.Join(fixture.root, "contexts", "linux-arm64")
	if err := os.MkdirAll(filepath.Join(fixture.contract, "out"), 0o755); err != nil {
		t.Fatalf("cannot create the fixture context: %v", err)
	}
	harness.WriteFile(t, filepath.Join(fixture.contract, "out", "recipe-contract"), []byte("fixture helper"))
	harness.WriteFile(t, filepath.Join(fixture.contract, "out", "run-install.sh"), []byte("fixture run-install\n"))
	fixture.targets = []string{
		filepath.Join(fixture.prefix, inputs[0]), filepath.Join(fixture.prefix, inputs[1]),
		filepath.Join(fixture.prefix, inputs[2]), filepath.Join(fixture.prefix, inputs[3]),
		filepath.Join(fixture.root, "images/standard/Dockerfile"),
	}
	for _, target := range fixture.targets {
		fixture.before = append(fixture.before, harness.ReadFile(t, target))
	}
	fixture.log = filepath.Join(fixture.root, "events.jsonl")
	fixture.state = filepath.Join(fixture.root, dockerStateFile)
	// What the publication was handed, and the order in which it copied.
	fixture.capture = filepath.Join(fixture.root, "capture")
	fixture.fail = t
	fixture.env = fixture.caseEnv()
	return fixture
}

// stageDerivation writes the seeded derivation project: the manifest, the
// workspace with the reviewed map, the lock, their pins, and the graph the
// fixture manager edits.
func (f *caseFixture) stageDerivation(repository string) {
	seed := filepath.Join(repository, "script/test/fixtures/pnpm-lock/derivation")
	manifest := readObject(f.t, filepath.Join(seed, "package.json"))
	workspace := readObject(f.t, filepath.Join(seed, "pnpm-workspace.yaml"))
	graph := readObject(f.t, filepath.Join(seed, "pnpm-lock.yaml"))
	workspace.Set("overrides", overrides())
	graph.Set("overrides", overrides())
	snapshots, err := objectMember(graph, "snapshots")
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	declarationsValue, found := snapshots.Get("declarations@1.0.0")
	if !found {
		f.t.Fatalf("the committed derivation graph has no declarations snapshot")
	}
	declarations, err := orderedjson.ObjectValue(declarationsValue, "the declarations snapshot")
	if err != nil {
		f.t.Fatalf("%v", err)
	}
	edges := orderedjson.New()
	edges.Set("@deepseek-ai/cordis", orderedjson.Value("4.0.2"))
	edges.Set("@deepseek-ai/cordis-plugin-loader", orderedjson.Value("1.0.3(@deepseek-ai/cordis@4.0.2)"))
	edges.Set("@deepseek-ai/cordis-plugin-timer", orderedjson.Value("1.1.4"))
	edges.Set("@deepseek-ai/cordis-plugin-include", orderedjson.Value("1.0.7"))
	declarations.Set("dependencies", edges)
	writeIndented(f.t, filepath.Join(f.prefix, "package.json"), manifest)
	writeIndented(f.t, filepath.Join(f.prefix, "pnpm-workspace.yaml"), workspace)
	writeIndented(f.t, filepath.Join(f.prefix, "pnpm-lock.yaml"), graph)
	writePins(f.t, f.prefix)
	f.graph = filepath.Join(f.root, "graph.json")
	if err := os.WriteFile(f.graph, orderedjson.Compact(graph), 0o644); err != nil {
		f.t.Fatalf("cannot write the fixture graph: %v", err)
	}
}

// fixtureNames are every name a case's PATH must answer with the fixture, so that no
// host executable can stand in for one: the fake's personas, the manager seam's
// second copy, and the two manager sentinels (`pnpm`, `npx`) that record a violation
// and exit 9. A name not here is a host tool the product genuinely needs (bash, jq,
// timeout, ps, sleep, sha256sum); that list is declared in `hostTools` and a control
// asserts the two lists are disjoint and that each fixture name resolves inside the
// case's own bin directory.
// fixtureNames is the registry's list, not a second copy of it: a persona declared
// there is installed here, and the boundary control checks every one. Deleting a name
// from a hand-written copy would have made it unchecked while the control still passed.
var fixtureNames = fixturenames.All()

// hostTools are the host programs a case's PATH exposes *inside* the fixture bin. The
// list is a record of what the suite needed, not holes punched in a boundary: each one
// is resolved once with exec.LookPath on the saved host PATH and symlinked into the
// case's bin directory. A symlink rather than a wrapper because the product invokes
// these by name, and a wrapper would change `$0` and the argv the program sees.
//
// A name in neither this list nor fixtureNames is *not found* on a case's PATH: the
// PATH has exactly one element, the case's bin directory.
var hostTools = []string{
	"awk", "bash", "basename", "cat", "chmod", "cmp", "cut", "date", "diff", "dirname", "sh",
	"env", "expr", "find", "grep", "head", "id", "jq", "ln", "ls", "mkdir", "mktemp",
	"mv", "printf", "ps", "pwd", "readlink", "sed", "seq", "sha256sum", "sleep", "sort",
	"stat", "tail", "tee", "timeout", "touch", "tr", "uname", "wc", "xargs",
}

// stageTools installs the one fake binary and the names it answers under.
func (f *caseFixture) stageTools() {
	f.tools = filepath.Join(f.root, "bin")
	if err := os.MkdirAll(f.tools, 0o755); err != nil {
		f.t.Fatalf("cannot create the fixture bin directory: %v", err)
	}
	installed := filepath.Join(f.tools, "upgrade-tools")
	copyRegular(f.t, suite.tools, installed)
	for _, tool := range fixtureNames {
		if err := os.Symlink("upgrade-tools", filepath.Join(f.tools, tool)); err != nil {
			f.t.Fatalf("cannot install %s: %v", tool, err)
		}
	}
	// The host programs this suite legitimately needs, resolved once from the real host
	// PATH and linked into this bin directory. A name the host lacks is a fixture
	// failure that names the tool: the list is what the product needs, so a missing one
	// must say so here rather than let a row fail for a reason no row is about.
	for _, tool := range hostTools {
		resolved, err := exec.LookPath(tool)
		if err != nil {
			f.t.Fatalf("the suite needs %s on the host PATH: %v", tool, err)
		}
		if err := os.Symlink(resolved, filepath.Join(f.tools, tool)); err != nil {
			f.t.Fatalf("cannot expose %s in the case's bin directory: %v", tool, err)
		}
	}
	// The authorized manager seam refuses symlink executables, so the manager is
	// a second regular-file copy rather than a link.
	if err := os.Remove(filepath.Join(f.tools, "pnpm-fixture")); err != nil {
		f.t.Fatalf("cannot replace the manager link: %v", err)
	}
	copyRegular(f.t, installed, filepath.Join(f.tools, "pnpm-fixture"))
}

// caseEnv is the Python suite's `Case.env`, key by key: start from this process's
// environment, drop the ambient package-manager and Node settings, then name this
// case's own paths.
func (f *caseFixture) caseEnv() map[string]string {
	environment := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "npm_config_") || strings.HasPrefix(lower, "pnpm_config_") ||
			strings.HasPrefix(lower, "corepack_") {
			continue
		}
		switch name {
		case "NODE_OPTIONS", "NODE_PATH", "BUN_OPTIONS", "NODE_EXTRA_CA_CERTS",
			"AGENT_VM_DSH_PNPM_PACKAGE", "AGENT_VM_FIXTURE_BASE_PNPM", "DSH_TEST_UPSTREAM", "NO_PROXY":
			continue
		}
		environment[name] = value
	}
	// One element, the case's own bin directory: a name that is not in it is not found,
	// which is what makes "no fixture-mediated child started" measurable rather than
	// hopeful: a name is answered by the case's own copy or it is not found. A linked
	// host tool is not a persona, so its invocation is not recorded at all -- that is
	// the limit stated on `children` in evidence.go, not a claim that no program ran.
	// It does not bound execution by absolute path either: see #288.
	environment["PATH"] = f.tools
	environment["TMPDIR"] = f.root
	environment["AGENT_VM_FIXTURE_ROOT"] = f.root
	environment["AGENT_VM_FIXTURE_PNPM"] = filepath.Join(f.tools, "pnpm-fixture")
	environment["AGENT_VM_CONTRACT_DIR"] = f.nativeContract
	environment["RECIPE_CONTRACT_CONTEXT"] = f.contract
	environment["DSH_TEST_REPO"] = harness.Repository(f.t)
	environment["DSH_TEST_GRAPH"] = f.graph
	environment["DSH_TEST_LOG"] = f.log
	environment["DSH_TEST_AVM_PIN"] = suite.writer
	environment["AVM_PIN_FIXTURE_CAPTURE"] = f.capture
	environment["AVM_FAKE_STATE"] = f.state
	environment["DSH_TEST_PYTHON"] = suite.python
	// A product fetch reached by a mistake must fail closed instead of leaving the
	// host, so the three proxy variables point at a closed port.
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY"} {
		environment[name] = "http://127.0.0.1:9"
	}
	return environment
}

// fastGate substitutes the trivial harness for the real focused one.
func (f *caseFixture) fastGate() {
	harness.WriteFile(f.t, filepath.Join(f.root, "script/test/standard-node-consumers.sh"), []byte(fastGate))
}

// recordAdapter makes the native adapter invocation an event, then runs the real
// adapter.
//
// The focused harness's `go version` is not a build, so a floor over `go` alone
// cannot witness that the recipe-contract build is observable. This wrapper logs
// the adapter call a moved refusal would reach and then execs the same script.
func (f *caseFixture) recordAdapter() {
	script := filepath.Join(f.root, "script/build/recipe-contract.sh")
	real := filepath.Join(f.root, "script/build/recipe-contract-real.sh")
	if err := os.Rename(script, real); err != nil {
		f.t.Fatalf("cannot move the adapter: %v", err)
	}
	wrapper := fmt.Sprintf("#!/usr/bin/env bash\nset -euo pipefail\nexec -a recipe-build %s %s \"$@\"\n",
		filepath.Join(f.tools, "upgrade-tools"), real)
	harness.WriteFile(f.t, script, []byte(wrapper))
	if err := os.Chmod(script, 0o755); err != nil {
		f.t.Fatalf("cannot make the adapter wrapper executable: %v", err)
	}
}

// cleanCheckout models a source checkout: no AGENT_VM_CONTRACT_DIR, only a
// composed build.
//
// The fixture's `go` refuses to build, so the adapter's offline reuse form
// (RECIPE_CONTRACT_CONTEXT in script/build/recipe-contract.sh) stands in for the
// compile a host checkout would run. What the case proves is that upgrade-dsh.sh
// reaches that adapter at all: while the fallback sat below the guard, the guard
// refused this environment before the build written for exactly this case.
func (f *caseFixture) cleanCheckout() {
	context := filepath.Join(f.root, "host-build")
	if err := os.MkdirAll(context, 0o755); err != nil {
		f.t.Fatalf("cannot create the checkout context: %v", err)
	}
	moved := filepath.Join(context, "out")
	if err := os.Rename(f.nativeContract, moved); err != nil {
		f.t.Fatalf("cannot move the composed helper: %v", err)
	}
	f.nativeContract = moved
	delete(f.env, "AGENT_VM_CONTRACT_DIR")
	f.env["RECIPE_CONTRACT_CONTEXT"] = context
}

// readOnlyScratch makes the fast gate leave a directory the publisher cannot
// empty inside the invocation scratch.
//
// #138's observed cause: a read-only directory holding a file, so the writer's
// own scratch removal fails after a decided success. A read-only *file* would not
// fail a root-run test; this case is run as a normal user, as #138 was.
func (f *caseFixture) readOnlyScratch() {
	script := fmt.Sprintf(`#!/usr/bin/env bash
# Publication-only fixture: see the fast_gate note in dshupgrade/case.go.
set -euo pipefail
for scratch in %s/dsh-upgrade.*; do
  mkdir -p "$scratch/locked"
  : >"$scratch/locked/entry"
  chmod 0500 "$scratch/locked"
done
printf 'fast-gate-consumers: %%s docker-config=%%s\n' "$*" "${DOCKER_CONFIG-<unset>}"
`, f.root)
	// No chmod: the gate is invoked through bash, and the copied file keeps its mode.
	harness.WriteFile(f.t, filepath.Join(f.root, "script/test/standard-node-consumers.sh"), []byte(script))
}

// dockerfileWithLabel is the original Dockerfile with its dsh label fallback set
// by the helper itself.
//
// The subject is the helper the run uses, not a copy of its rule: the suite runs
// `dockerfile-label.sh` on the original bytes, so a hand-written regex here
// cannot agree with a broken helper.
func (f *caseFixture) dockerfileWithLabel(version string) []byte {
	probe := filepath.Join(f.root, "expected-Dockerfile")
	harness.WriteFile(f.t, probe, f.before[len(f.before)-1])
	source := filepath.Join(harness.Repository(f.t), "script/build/dockerfile-label.sh")
	result := harness.Run(f.t, harness.Spec{
		Argv: []string{"bash", "-c", `. "$1"; set_version_label "$2" dsh AGENT_VERSION_DSH "$3"`, "_",
			source, probe, version},
		Env: map[string]string{"PATH": os.Getenv("PATH")},
	})
	if result.Status != 0 {
		f.t.Fatalf("the label helper failed\n%s", result.Report())
	}
	return harness.ReadFile(f.t, probe)
}

// unchanged is the five targets still holding the committed bytes.
func (f *caseFixture) unchanged() {
	f.t.Helper()
	for index, target := range f.targets {
		body := harness.ReadFile(f.t, target)
		if string(body) != string(f.before[index]) {
			f.t.Fatalf("%s changed: %s", filepath.Base(target), diffBody(f.before[index], body))
		}
	}
}

// snapshot re-reads the targets as the new committed bytes, for a case that edits
// one of them before it runs.
func (f *caseFixture) snapshot() {
	f.t.Helper()
	f.before = nil
	for _, target := range f.targets {
		f.before = append(f.before, harness.ReadFile(f.t, target))
	}
}

// diffBody is the first line two bodies disagree on, so a failure names the text.
func diffBody(want, got []byte) string {
	wantLines := strings.Split(string(want), "\n")
	gotLines := strings.Split(string(got), "\n")
	for index := 0; index < len(wantLines) || index < len(gotLines); index++ {
		var wantLine, gotLine string
		if index < len(wantLines) {
			wantLine = wantLines[index]
		}
		if index < len(gotLines) {
			gotLine = gotLines[index]
		}
		if wantLine != gotLine {
			return fmt.Sprintf("line %d is %q, want %q", index+1, gotLine, wantLine)
		}
	}
	return "the bytes differ and the lines do not"
}

// removeCase deletes one case directory, restoring 0700 on anything a previous
// rotation's P6 locked so the removal can proceed.
func removeCase(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Lstat(root); err != nil {
		return
	}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("cannot remove %s: %v", root, err)
	}
}

// readObject decodes a committed fixture file.
func readObject(t *testing.T, path string) *orderedjson.Object {
	t.Helper()
	value, err := orderedjson.Decode(harness.ReadFile(t, path))
	if err != nil {
		t.Fatalf("%s is not JSON: %v", path, err)
	}
	object, err := orderedjson.ObjectValue(value, path)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return object
}

// objectMember is one member that must be an object.
func objectMember(object *orderedjson.Object, name string) (*orderedjson.Object, error) {
	value, found := object.Get(name)
	if !found {
		return nil, fmt.Errorf("the committed derivation fixture has no %q member", name)
	}
	return orderedjson.ObjectValue(value, name)
}

// writeIndented writes one fixture file the way the Python suite wrote it.
func writeIndented(t *testing.T, path string, value *orderedjson.Object) {
	t.Helper()
	harness.WriteFile(t, path, append(orderedjson.Indent2(value), '\n'))
}

// writePins writes the derivation project's own pins file.
func writePins(t *testing.T, prefix string) {
	t.Helper()
	builder := &strings.Builder{}
	for _, name := range inputs[:3] {
		body := harness.ReadFile(t, filepath.Join(prefix, name))
		fmt.Fprintf(builder, "%s  %s\n", harness.SHA256Hex(body), name)
	}
	harness.WriteFile(t, filepath.Join(prefix, inputs[3]), []byte(builder.String()))
}

// copyRegular copies one file and makes it executable by its own mode, refusing a
// symlink: the manager seam's refusal is a property of the subject, so the
// fixture must not accidentally satisfy it.
func copyRegular(t *testing.T, source, destination string) {
	t.Helper()
	info, err := os.Lstat(source)
	if err != nil {
		t.Fatalf("cannot stat %s: %v", source, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file, so a case would stage a link", source)
	}
	harness.WriteFile(t, destination, harness.ReadFile(t, source))
	if err := os.Chmod(destination, 0o755); err != nil {
		t.Fatalf("cannot make %s executable: %v", destination, err)
	}
}

// reviewedMap writes a Cordis map: the committed overrides with one timer value
// substituted, in the committed order. It is the file the reviewed routes are
// handed, so every cordis case builds it the same way.
func (f *caseFixture) reviewedMap(name, timer string) string {
	f.t.Helper()
	reviewed := overrides()
	reviewed.Set(timerSelector, orderedjson.Value(timer))
	path := filepath.Join(f.root, name)
	harness.WriteFile(f.t, path, []byte(string(orderedjson.Compact(reviewed))))
	return path
}

// editDerivation rewrites the staged manifest through the mutator and re-pins it:
// a case that changes the manifest must change its pins, or the product refuses the
// pins as stale and the row measures the wrong rule.
func (f *caseFixture) editDerivation(mutate func(manifest *orderedjson.Object)) {
	f.t.Helper()
	manifest := readObject(f.t, filepath.Join(f.prefix, "package.json"))
	mutate(manifest)
	writeIndented(f.t, filepath.Join(f.prefix, "package.json"), manifest)
	writePins(f.t, f.prefix)
}

// setPin rewrites images/pnpm/pin.json, the reviewed base manager.
func (f *caseFixture) setPin(version string) {
	f.t.Helper()
	pin := orderedjson.New()
	pin.Set("version", orderedjson.Value(version))
	// The case carries two copies of this file, as the Python checkout did: the one
	// the copied `images/pnpm` tree brings, and the staged `<case>/pnpm/pin.json`.
	// The product reads the image tree's, which is the one a rule about the base
	// manager is about; writing the staged one would leave the effective pin alone
	// and the row would measure a different refusal.
	harness.WriteFile(f.t, filepath.Join(f.root, "images/pnpm/pin.json"), append(orderedjson.Indent2(pin), '\n'))
}

// mapValue is one string member of one map member, for a map the product wrote.
func mapValue(t *testing.T, object *orderedjson.Object, member, key string) string {
	t.Helper()
	mapObject, err := objectMember(object, member)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return stringValue(t, mapObject, key)
}

// stringValue is one member that must be a string.
func stringValue(t *testing.T, object *orderedjson.Object, key string) string {
	t.Helper()
	value, found := object.Get(key)
	if !found {
		t.Fatalf("the map carries no %q", key)
	}
	text, isString := value.(string)
	if !isString {
		t.Fatalf("%q is %s, not a string", key, orderedjson.Kind(value))
	}
	return text
}

// orderedjsonCompactOf is a map's bytes as the fixture writes them.
func orderedjsonCompactOf(object *orderedjson.Object) []byte { return orderedjson.Compact(object) }

// withTimer is the committed map with the timer substituted.
func withTimer(object *orderedjson.Object, timer string) *orderedjson.Object {
	copied := orderedjson.New()
	for _, member := range object.Members {
		if member.Key == timerSelector {
			copied.Set(member.Key, orderedjson.Value(timer))
			continue
		}
		copied.Set(member.Key, member.Value)
	}
	return copied
}

// withExtra is the committed map with one key the reviewed set does not have.
func withExtra(object *orderedjson.Object) *orderedjson.Object {
	copied := withTimer(object, "1.1.5")
	copied.Set("unexpected", orderedjson.Value("1.0.0"))
	return copied
}

// entryPointArgv is the argv the policy hands the recorder: `dsh-upgrade --project
// <prefix>` and then the caller's own arguments. A case knows it because it builds it,
// so the refusal rows can require the recorder was invoked *that* way and no other.
func (f *caseFixture) entryPointArgv(args []string) []string {
	return append([]string{"dsh-upgrade", "--project", f.prefix}, args...)
}

// entryPointOf is that argv as the recorder joins it.
func (f *caseFixture) entryPointOf(args []string) string {
	return strings.Join(f.entryPointArgv(args), " ")
}
