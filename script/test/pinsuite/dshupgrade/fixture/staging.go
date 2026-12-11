package fixture

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixturenames"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// inputs are the four files the publication rewrites, in the order the pins file
// lists them; the fifth target is the image's Dockerfile.
var inputs = []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"}

// The five files the publication rewrites, by the case-relative name a row names them
// with. They are names, not paths: Read and Write resolve them in the case doing the work.
const (
	Manifest   = "images/tools/dsh/" + "package.json"
	Lock       = "images/tools/dsh/" + "pnpm-lock.yaml"
	Workspace  = "images/tools/dsh/" + "pnpm-workspace.yaml"
	Pins       = "images/tools/dsh/" + "pnpm-inputs.sha256"
	Dockerfile = "images/standard/Dockerfile"
)

// PrepareLock is the preparation child the writer runs when the selection did not move, by
// the case-relative name a row names it with.
const PrepareLock = "images/tools/dsh/" + "prepare-lock.sh"

// ReviewedOverrides is the reviewed Cordis map the committed fixture carries, in the
// order the fixture was written in: the order is the map's bytes, and the map is
// published.
func ReviewedOverrides() *orderedjson.Object {
	reviewed := orderedjson.New()
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis", orderedjson.Value("4.0.2"))
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-loader", orderedjson.Value("1.0.3"))
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer", orderedjson.Value("1.1.4"))
	reviewed.Set("@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-include", orderedjson.Value("1.0.7"))
	return reviewed
}

// TimerSelector is the one family the mode fixtures move: every cordis case and
// every tentative resolution is about a newer timer beside the reviewed 1.1.4.
const TimerSelector = "@deepseek-ai/dsh>@deepseek-ai/cordis-plugin-timer"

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
// the funnel's rule (see Run): a run that reaches the publication carries the
// configured gate's own line.
const fastGate = `#!/usr/bin/env bash
# Publication-only fixture: see the fast_gate note in fixture/staging.go.
set -euo pipefail
printf 'fast-gate-consumers: %s docker-config=%s\n' "$*" "${DOCKER_CONFIG-<unset>}"
`

// Case is one disposable copy of the dsh sources plus the fake tools.
//
// The checkout is the Python case's `__init__` in the same order, because the
// bytes it stages are the bytes the publication rewrites: a seed encoded
// differently would be a different subject, which is what the differential's
// pre-run census proved while it existed.
//
// Every field is this package's: a row names a case file through Write, Read,
// Remove, Mkdir, Absent, Present or Mode, and names a place in an argv word, an
// environment value or a working directory with Name, which carries CaseToken and
// is resolved at use. No field is exported and no accessor returns one.
type Case struct {
	t    *testing.T
	root string
	// records is this case's record directory: the event log, the fake docker state, the
	// capture and the markers a child writes. It sits outside the case root, so no
	// case-relative name a row can say resolves to it.
	records string
	prefix  string
	// targets are the five files the publication may rewrite, and before is
	// their committed content before the run.
	targets []string
	before  [][]byte
	capture string
	log     string
	state   string
	graph   string
	// nativeContract is the composed helper directory the staged project is
	// authorized against; CleanCheckout moves it.
	nativeContract string
	contract       string
	tools          string
	env            map[string]string
	// copiesBefore is the copy log's identity before a run: unexported state of one
	// invocation, used to tell "this run published" from "a previous leg did".
	copiesBefore os.FileInfo
	// fail is where a require helper reports. It is the case's *testing.T in a case,
	// and a recorder in the control that drives requireClean with a bad state on
	// purpose -- so the control exercises the public wrapper, not a seam beside it.
	fail reporter
}

// scaffoldingNames are the suite tree's own directories: a case sits directly beside them, so
// these names are not available to a case. `records` especially: a case named `records` would
// make the constructor's cleanup delete every case's records.
var scaffoldingNames = map[string]string{
	".harness":      "harness directory",
	"records":       "record tree",
	"operator-home": "operator's home",
	"bare-home":     "bare home",
}

// caseNameProblem is the constructor's rule: a case is one directory directly under the
// suite root, named by a single component that is not the suite's own scaffolding.
func caseNameProblem(name string) string {
	switch {
	case name == "":
		return "a case name is a single directory name, and it is empty"
	case name == "." || name == "..":
		return fmt.Sprintf("the case name %q names a directory relative to the suite root, and a case is a name inside it", name)
	case filepath.IsAbs(name):
		return fmt.Sprintf("the case name %q is absolute, and a case is a name inside the suite root", name)
	case strings.ContainsRune(name, filepath.Separator):
		return fmt.Sprintf("the case name %q contains a separator, and a case is one directory directly under the suite root", name)
	}
	if what, taken := scaffoldingNames[name]; taken {
		return fmt.Sprintf("the case name %q is the fixture's %s, and a case is not one of the suite's own directories", name, what)
	}
	return ""
}

// New stages one case directory. The directory is removed first, with 0700
// restored on anything a previous rotation locked, so `-count=2` re-creates it.
//
// The name is the one argument a row supplies before any value exists, so it is checked
// before anything is removed or staged: a name that is empty, absolute, contains a
// separator, climbs or is one of the suite's own scaffolding names is refused by the
// constructor, and a name the suite root already holds as a link is refused before the
// cleanup too. The refusal is a refusal of the name, not of the join.
func New(t *testing.T, name string) *Case {
	t.Helper()
	return newCase(t, t, name)
}

// newCase is New against a reporter, so the control over the name rule puts its rows to the
// constructor a row calls and reads the refusal without failing the test.
func newCase(t *testing.T, r reporter, name string) *Case {
	t.Helper()
	if problem := caseNameProblem(name); problem != "" {
		r.Fatalf("the case will not be created: %s", problem)
		return nil
	}
	fixture := &Case{
		t:       t,
		root:    filepath.Join(suite.root, name),
		records: filepath.Join(suite.records, name),
	}
	// A syntax-clean name is still refused when the suite root holds a link there: a case is
	// a directory this suite created, and staging through the link would write outside it.
	if info, err := os.Lstat(fixture.root); err == nil && info.Mode()&os.ModeSymlink != 0 {
		r.Fatalf("the case will not be created: the suite root already holds the link %s, and a case is a directory this suite created", fixture.root)
		return nil
	}
	removeCase(t, fixture.root)
	removeCase(t, fixture.records)
	for _, directory := range []string{fixture.root, fixture.records} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("cannot create %s: %v", directory, err)
		}
	}
	fixture.log = filepath.Join(fixture.records, "events.jsonl")
	fixture.state = filepath.Join(fixture.records, dockerStateFile)
	// What the publication was handed, and the order in which it copied.
	fixture.capture = filepath.Join(fixture.records, "capture")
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
	fixture.fail = t
	fixture.env = fixture.caseEnv()
	return fixture
}

// stageDerivation writes the seeded derivation project: the manifest, the
// workspace with the reviewed map, the lock, their pins, and the graph the
// fixture manager edits.
func (f *Case) stageDerivation(repository string) {
	seed := filepath.Join(repository, "script/test/fixtures/pnpm-lock/derivation")
	manifest := readObject(f.t, filepath.Join(seed, "package.json"))
	workspace := readObject(f.t, filepath.Join(seed, "pnpm-workspace.yaml"))
	graph := readObject(f.t, filepath.Join(seed, "pnpm-lock.yaml"))
	workspace.Set("overrides", ReviewedOverrides())
	graph.Set("overrides", ReviewedOverrides())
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
// and exit 9. A name not here is a host tool the product genuinely needs (jq, timeout, ps,
// sleep, sha256sum); that list is declared in `hostTools` and a control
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
// these by name, and a wrapper would change `$0` and the argv the program sees -- a `#!`
// wrapper cannot even restore argv[0]; `bash` is the one host program answered as a
// persona, a compiled exec that keeps argv whole (#333).
//
// A name in neither this list nor fixtureNames is *not found* on a case's PATH: the
// PATH has exactly one element, the case's bin directory.
var hostTools = []string{
	"awk", "basename", "cat", "chmod", "cmp", "cut", "date", "diff", "dirname", "sh",
	"env", "expr", "find", "grep", "head", "id", "jq", "ln", "ls", "mkdir", "mktemp",
	"mv", "printf", "ps", "pwd", "readlink", "sed", "seq", "sha256sum", "sleep", "sort",
	"stat", "tail", "tee", "timeout", "touch", "tr", "uname", "wc", "xargs",
}

// stageTools installs the one fake binary and the names it answers under.
func (f *Case) stageTools() {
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
func (f *Case) caseEnv() map[string]string {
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
	// One element, the case's own bin directory: a name that is not in it is not found, so
	// every child the fixture answers is one the fixture answered on purpose. What this
	// bounds is name lookup, not execution, and the claim a row makes over it is stated
	// once on Children in evidence.go; the exec boundary itself is confinement.go (#288).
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
	environment["DSH_TEST_BASH"] = suite.bash
	// A product fetch reached by a mistake must fail closed instead of leaving the
	// host, so the three proxy variables point at a closed port.
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY"} {
		environment[name] = "http://127.0.0.1:9"
	}
	return environment
}

// ---- the surface a row uses ---------------------------------------------------------------

// Write stages bytes at a case-relative name, creating its directory.
func (f *Case) Write(t *testing.T, relative string, body []byte) {
	t.Helper()
	f.write(t, f.own(t, relative, beingCreated), body)
}

// Append adds text to a case-relative file, creating it.
func (f *Case) Append(t *testing.T, relative, body string) {
	t.Helper()
	path, ok := f.own(t, relative, beingCreated).usable(t, f, fmt.Sprintf("the append to the case path %q was refused", relative))
	if !ok {
		return
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		t.Fatalf("cannot append to %s: %v", path, err)
		return
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(body); err != nil {
		t.Fatalf("cannot append to %s: %v", path, err)
	}
}

// Read is the bytes at a case-relative name.
func (f *Case) Read(t *testing.T, relative string) []byte {
	t.Helper()
	return f.read(t, f.own(t, relative, beingCreated))
}

// Remove deletes a case-relative file or directory and everything below it.
func (f *Case) Remove(t *testing.T, relative string) {
	t.Helper()
	path, ok := f.own(t, relative, beingCreated).usable(t, f, fmt.Sprintf("the removal of the case path %q was refused", relative))
	if !ok {
		return
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("cannot remove %s: %v", path, err)
	}
}

// Mkdir creates a case-relative directory.
func (f *Case) Mkdir(t *testing.T, relative string) {
	t.Helper()
	f.mkdir(t, f.own(t, relative, beingCreated))
}

// Absent reports whether a case-relative name is not there, refusing every error but
// absence.
func (f *Case) Absent(t *testing.T, relative string) bool {
	t.Helper()
	return !f.present(t, f.own(t, relative, beingCreated))
}

// Present reports whether a case-relative name is there.
func (f *Case) Present(t *testing.T, relative string) bool {
	t.Helper()
	return f.present(t, f.own(t, relative, beingCreated))
}

// Mode is a case-relative name's file mode.
func (f *Case) Mode(t *testing.T, relative string) os.FileMode {
	t.Helper()
	path, ok := f.own(t, relative, mustExist).usable(t, f, fmt.Sprintf("the case will not inspect the mode of %q", relative))
	if !ok {
		return 0
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("cannot inspect the case path %q: %v", relative, err)
		return 0
	}
	return info.Mode()
}

// RequireAbsent requires a case-relative name not to be there, naming what that means.
func (f *Case) RequireAbsent(t *testing.T, relative, what string) {
	t.Helper()
	if f.present(t, f.own(t, relative, beingCreated)) {
		t.Fatalf("%s: the case path %q is there", what, relative)
	}
}

// FastGate substitutes the trivial harness for the real focused one.
func (f *Case) FastGate() {
	harness.WriteFile(f.t, filepath.Join(f.root, "script/test/standard-node-consumers.sh"), []byte(fastGate))
}

// prepareLockStatus is the stand-in preparation child: it returns one status and does
// nothing else. See PrepareLockStatus for what that substitution is and is not.
const prepareLockStatus = `#!/bin/sh
# Stand-in preparation child: see PrepareLockStatus in staging.go.
exit %d
`

// PrepareLockStatus replaces the case's preparation child with one that returns status and
// nothing else.
//
// The subject of #351's row is the *writer's* handling of prepare-lock.sh's retained
// status: it prints the path it kept and concludes. The real child returns 3 only for an
// incomplete rollback inside the Python four-input publication, which has no seam, and
// whose destinations are in the invocation scratch this writer only creates at run time --
// so a case cannot stage that failure without naming a directory it does not have yet. The
// status is therefore substituted at the child boundary the writer itself reads, the way
// FastGate substitutes the focused harness for cases that are not about it.
//
// Declared limit: a row that uses this says nothing about how prepare-lock.sh reaches 3,
// and everything about what the writer does with it. What the retained directory holds is
// the writer's own staging, so it is still a real measurement.
func (f *Case) PrepareLockStatus(t *testing.T, status int) {
	t.Helper()
	f.Write(t, PrepareLock, []byte(fmt.Sprintf(prepareLockStatus, status)))
}

// recordAdapter makes the native adapter invocation an event, then runs the real
// adapter.
//
// The focused harness's `go version` is not a build, so a floor over `go` alone
// cannot witness that the recipe-contract build is observable. This wrapper logs
// the adapter call a moved refusal would reach and then execs the same script.
func (f *Case) recordAdapter() {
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

// RecordAdapter is recordAdapter for a row whose subject is the adapter seam.
func (f *Case) RecordAdapter(t *testing.T) {
	t.Helper()
	f.recordAdapter()
}

// cleanCheckout models a source checkout: no AGENT_VM_CONTRACT_DIR, only a
// composed build.
//
// The fixture's `go` refuses to build, so the adapter's offline reuse form
// (RECIPE_CONTRACT_CONTEXT in script/build/recipe-contract.sh) stands in for the
// compile a host checkout would run. What the case proves is that upgrade-dsh.sh
// reaches that adapter at all: while the fallback sat below the guard, the guard
// refused this environment before the build written for exactly this case.
func (f *Case) cleanCheckout() {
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

// CleanCheckout is cleanCheckout for a row whose subject is the host checkout.
func (f *Case) CleanCheckout(t *testing.T) {
	t.Helper()
	f.cleanCheckout()
}

// UseCheckoutContext is the checkout's reuse context, after a row has removed it: the
// adapter resolves the composed helper from there instead of building one.
func (f *Case) UseCheckoutContext() {
	f.env["RECIPE_CONTRACT_CONTEXT"] = filepath.Dir(f.nativeContract)
}

// ForgetCheckoutContext removes the reuse context, so a leg reaches the adapter without one.
func (f *Case) ForgetCheckoutContext() {
	delete(f.env, "RECIPE_CONTRACT_CONTEXT")
}

// readOnlyScratch makes the fast gate leave a directory the publisher cannot
// empty inside the invocation scratch.
//
// #138's observed cause: a read-only directory holding a file, so the writer's
// own scratch removal fails after a decided success. A read-only *file* would not
// fail a root-run test; this case is run as a normal user, as #138 was.
func (f *Case) readOnlyScratch() {
	script := fmt.Sprintf(`#!/usr/bin/env bash
# Publication-only fixture: see the fast_gate note in fixture/staging.go.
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

// ReadOnlyScratch is readOnlyScratch for the P6 row.
func (f *Case) ReadOnlyScratch(t *testing.T) {
	t.Helper()
	f.readOnlyScratch()
}

// DockerfileWithLabel is the original Dockerfile with its dsh label fallback set
// by the helper itself.
//
// The subject is the helper the run uses, not a copy of its rule: the suite runs
// `dockerfile-label.sh` on the original bytes, so a hand-written regex here
// cannot agree with a broken helper.
func (f *Case) DockerfileWithLabel(version string) []byte {
	probe := filepath.Join(f.root, "expected-Dockerfile")
	harness.WriteFile(f.t, probe, f.before[4])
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
func (f *Case) unchanged() {
	f.t.Helper()
	for index, target := range f.targets {
		body := harness.ReadFile(f.t, target)
		if string(body) != string(f.before[index]) {
			f.t.Fatalf("%s changed: %s", filepath.Base(target), diffBody(f.before[index], body))
		}
	}
}

// Unchanged is the five targets still holding the committed bytes.
func (f *Case) Unchanged(t *testing.T) {
	t.Helper()
	f.unchanged()
}

// snapshot re-reads the targets as the new committed bytes, for a case that edits
// one of them before it runs.
func (f *Case) snapshot() {
	f.t.Helper()
	f.before = nil
	for _, target := range f.targets {
		f.before = append(f.before, harness.ReadFile(f.t, target))
	}
}

// Snapshot is snapshot for a row that edits a target before it runs.
func (f *Case) Snapshot(t *testing.T) {
	t.Helper()
	f.snapshot()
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
func (f *Case) reviewedMap(name, timer string) {
	f.t.Helper()
	reviewed := ReviewedOverrides()
	reviewed.Set(TimerSelector, orderedjson.Value(timer))
	f.write(f.t, f.own(f.t, name, beingCreated), []byte(string(orderedjson.Compact(reviewed))))
}

// ReviewedMap writes a reviewed override map under a case-relative name. The row
// hands it to a child with Name(name); this method never returns a path.
func (f *Case) ReviewedMap(t *testing.T, name, timer string) {
	t.Helper()
	f.reviewedMap(name, timer)
}

// editDerivation rewrites the staged manifest through the mutator and re-pins it:
// a case that changes the manifest must change its pins, or the product refuses the
// pins as stale and the row measures the wrong rule.
func (f *Case) editDerivation(mutate func(manifest *orderedjson.Object)) {
	f.t.Helper()
	manifest := readObject(f.t, filepath.Join(f.prefix, "package.json"))
	mutate(manifest)
	writeIndented(f.t, filepath.Join(f.prefix, "package.json"), manifest)
	writePins(f.t, f.prefix)
}

// EditDerivation is editDerivation for a row that changes the staged manifest.
func (f *Case) EditDerivation(t *testing.T, mutate func(manifest *orderedjson.Object)) {
	t.Helper()
	f.editDerivation(mutate)
}

// setPin rewrites images/pnpm/pin.json, the reviewed base manager.
func (f *Case) setPin(version string) {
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

// SetPin is setPin for a row about the reviewed base manager.
func (f *Case) SetPin(t *testing.T, version string) {
	t.Helper()
	f.setPin(version)
}

// reservedEnvironment is every name the fixture composes when it builds a child. A row may
// neither set nor remove one, and the rule is stated here, at the single place the names are
// listed, because the alternative was tried and is not one: letting a row override a name
// looked harmless while the child was the only reader, but the validator reads the event log,
// the capture and the fake's state, and a row that set `DSH_TEST_LOG` pointed the recorder at
// a file `validate` never opened -- a green run over an empty log (found in review, #308).
// Removing one is the same defect from the other side: an absent event log reads as "no
// events". The product must read these destinations from the environment, because that is how
// the shipped entry point is configured, so the boundary is the refusal rather than a value
// baked into a program.
var reservedEnvironment = map[string]string{
	"PATH":                    "the case's closed PATH",
	"TMPDIR":                  "the case's scratch root",
	"AGENT_VM_FIXTURE_ROOT":   "the fixture root the product authorizes",
	"AGENT_VM_FIXTURE_PNPM":   "the fixture manager seam",
	"AGENT_VM_CONTRACT_DIR":   "the composed helper directory",
	"RECIPE_CONTRACT_CONTEXT": "the adapter's reuse context",
	"DSH_TEST_REPO":           "the repository the fake is given",
	"DSH_TEST_GRAPH":          "the fake manager's graph input",
	"DSH_TEST_LOG":            "the event log the validator reads",
	"DSH_TEST_AVM_PIN":        "the writer the entry point finds",
	"AVM_PIN_FIXTURE_CAPTURE": "the publication's capture directory",
	"AVM_FAKE_STATE":          "the fake docker client's state",
	"DSH_TEST_PYTHON":         "the interpreter the fixture hands over to",
	"DSH_TEST_BASH":           "the host bash the bash persona becomes",
	"HTTPS_PROXY":             "one of the sealed proxies a fetch must fail against",
	"HTTP_PROXY":              "one of the sealed proxies a fetch must fail against",
	"ALL_PROXY":               "one of the sealed proxies a fetch must fail against",
	"DSH_TEST_MODE":           "the fixture mode the child is shaped by",
	"AVM_FAKE_CASE":           "the fake's gate case",
	"DSH_TEST_UPSTREAM":       "the fake registry's reply",
	"AVM_PIN_FIXTURE_SEAMS":   "the fixture's pause and injection seams",
}

// reservedEnvProblem is "" for a name a row may set, and the refusal otherwise. scope names
// the setter the row reached, so a case-level edit and a call-level edit do not borrow each
// other's text.
func (f *Case) reservedEnvProblem(scope, name string) string {
	what, reserved := reservedEnvironment[name]
	if !reserved {
		return ""
	}
	return fmt.Sprintf("the %s environment name %q is reserved: it names %s, which the fixture builds for every child, and a row that set or removed it would move a destination the validator reads or a seam the case depends on; a row that needs a child to write somewhere names it with Marker",
		scope, name, what)
}

// Env sets one variable in the case's environment. A value may carry CaseToken or
// RecordToken in a leading component, resolved at use; a value without one is passed through
// untouched. A reserved name is refused, for the reason the table above states.
func (f *Case) Env(name, value string) {
	if problem := f.reservedEnvProblem("case", name); problem != "" {
		f.fail.Fatalf("%s", problem)
		return
	}
	f.env[name] = value
}

// SetEnv sets several variables. Each name is checked by Env, so one refusal reports once.
func (f *Case) SetEnv(values map[string]string) {
	for name, value := range values {
		f.Env(name, value)
	}
}

// UnsetEnv removes variables from the case's environment. A reserved name is refused: an
// absent event log reads as "no events", which is the same false green as redirecting it.
func (f *Case) UnsetEnv(names ...string) {
	for _, name := range names {
		if problem := f.reservedEnvProblem("case", name); problem != "" {
			f.fail.Fatalf("%s", problem)
			continue
		}
		delete(f.env, name)
	}
}

// UseHostManager models CI's real manager: the two variables that make the product accept
// the fixture manager are removed together, because removing one of them by hand is a row
// editing a fixture seam rather than a case about the manager.
func (f *Case) UseHostManager() {
	delete(f.env, "AGENT_VM_FIXTURE_PNPM")
	delete(f.env, "AGENT_VM_FIXTURE_ROOT")
}

// checkCallEnvironment is the composition-time guard: a Call's setters already refuse a
// reserved name, so through the public surface this cannot fire, and spec runs it anyway so an
// in-package caller that assembled the fields directly is refused where the environment is
// composed rather than handing the child a redirected destination. It is a method taking a
// reporter so the control drives the same check the run does.
func (f *Case) checkCallEnvironment(r reporter, call *Call) {
	r.Helper()
	for name := range call.env {
		if problem := f.reservedEnvProblem("call's", name); problem != "" {
			r.Fatalf("%s", problem)
			return
		}
	}
	for _, name := range call.unset {
		if problem := f.reservedEnvProblem("call's", name); problem != "" {
			r.Fatalf("%s", problem)
			return
		}
	}
}

// UseOperatorHome runs the child with the operator's HOME: the directory the suite
// created once, carrying a `.docker/config.json` the gate must keep reading.
func (f *Case) UseOperatorHome() {
	f.env["HOME"] = suite.operatorHome
	f.UnsetEnv("DOCKER_CONFIG")
}

// UseBareHome runs the child with a HOME that has no `.docker`: the docker-config-absent
// row's premise.
func (f *Case) UseBareHome() {
	f.env["HOME"] = suite.bareHome
	f.UnsetEnv("DOCKER_CONFIG")
}
