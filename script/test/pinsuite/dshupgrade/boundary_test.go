package dshupgrade

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixturenames"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// requireClosedPath is the case's PATH boundary, proved rather than assumed.
//
// The PATH a case hands its children has exactly one element, the case's own bin
// directory. Every name the fixture answers and every host program the suite needs is
// installed there; a name that is in neither is *not found* rather than "the host's".
// That is the property: an open PATH let a host `npx` run four times, once on a leg
// that asserts no fixture-mediated child started, and no list named it because the list only
// enumerated what it expected.
func requireClosedPath(t *testing.T) {
	t.Helper()
	fixture := newCase(t, "path-boundary")
	path := fixture.env["PATH"]
	if fields := strings.Split(path, string(os.PathListSeparator)); len(fields) != 1 {
		t.Fatalf("the case's PATH has %d elements (%q), want exactly one", len(fields), path)
	}
	if path != fixture.tools {
		t.Fatalf("the case's PATH is %q, not its own bin directory %q", path, fixture.tools)
	}
	// Identity, not location: `filepath.Dir` of a link is the link's own directory, so
	// a name pointing at /usr/bin/true passed the location test. Each name must *be*
	// the fixture binary -- a link whose target is the copy in this directory, or, for
	// the manager seam's second copy, the same bytes as it.
	installed := filepath.Join(fixture.tools, "upgrade-tools")
	for _, name := range fixtureNames {
		path := filepath.Join(fixture.tools, name)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("the fixture name %s is not installed in %s: %v", name, fixture.tools, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				t.Fatalf("cannot read the link %s: %v", path, err)
			}
			if target != "upgrade-tools" {
				t.Fatalf("%s is a link to %q, not to the fixture binary %s", name, target, installed)
			}
			continue
		}
		// The regular-file copy (the manager seam refuses symlink executables) must be
		// the same bytes as the binary, so it is the fixture and not something else.
		if info.Mode().IsRegular() {
			if string(harness.ReadFile(t, path)) != string(harness.ReadFile(t, installed)) {
				t.Fatalf("%s is a regular file that is not the fixture binary %s", name, installed)
			}
			continue
		}
		t.Fatalf("%s is neither a link to the fixture nor a copy of it", name)
	}
	for _, name := range hostTools {
		resolved, err := exec.LookPath(filepath.Join(fixture.tools, name))
		if err != nil {
			t.Fatalf("the host tool %s is not linked into %s: %v", name, fixture.tools, err)
		}
		if filepath.Dir(resolved) != fixture.tools {
			t.Fatalf("the host tool %s resolves to %s, outside the case's bin directory", name, resolved)
		}
	}
	// The registry's exact roster, by name: deleting a name from it must redden here
	// rather than silently shrink what is checked.
	want := []string{"pnpm-fixture", "npm", "go", "git", "cp", "rm", "docker", "python3",
		"avm-pin", "recipe-build", "pnpm", "npx"}
	for _, name := range want {
		found := false
		for _, declared := range fixturenames.All() {
			if declared == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("the fixture registry no longer declares %q", name)
		}
	}
	if len(fixturenames.All()) != len(want) {
		t.Fatalf("the fixture registry declares %d names, want exactly the %d reviewed ones: %v",
			len(fixturenames.All()), len(want), fixturenames.All())
	}
	if len(fixtureNames) == 0 || len(hostTools) == 0 {
		t.Fatalf("one of the two lists is empty, so the boundary is not enumerated")
	}
	declared := map[string]bool{}
	for _, name := range append(append([]string{}, fixtureNames...), hostTools...) {
		if declared[name] {
			t.Fatalf("%s is declared twice (fixture and host, or twice in one list)", name)
		}
		declared[name] = true
	}
	for _, name := range []string{"curl", "wget", "openssl", "nc"} {
		if declared[name] {
			t.Fatalf("%s is declared, so it cannot be the not-found case", name)
		}
		// `command -v` asks the question a child asks: can this name be resolved on this
		// PATH? `exec.Command` cannot be asked, because Go resolves the name against the
		// *current* process's PATH at construction time.
		probe := exec.Command("/bin/sh", "-c", "command -v "+name)
		probe.Env = []string{"PATH=" + path}
		if output, err := probe.Output(); err == nil {
			t.Fatalf("%s resolves on the closed PATH (%s) to %q: the boundary is open", name, path, strings.TrimSpace(string(output)))
		}
	}
}

// TestDockerStateShapes is the control for requireClean's shape check: `{}`, a file
// missing one member, `{"containers":[]}`, an empty file and malformed JSON are all
// refused, each naming what is wrong.
func requireDockerStateShapes(t *testing.T) {
	t.Helper()
	fixture := newCase(t, "state-shapes")
	rows := []struct {
		name  string
		body  string
		want  string
		clean bool
	}{
		{"clean", `{"commands": [], "containers": [], "volume": null, "network": null}`, "", true},
		{"empty-object", `{}`, "no `containers` member", false},
		{"only-containers", `{"containers": []}`, "no `volume` member", false},
		{"zero-containers-key", `{"containers": [], "volume": null, "network": null}`, "", true},
		{"empty-file", ``, "not a JSON object", false},
		{"malformed", `{"containers": `, "not a JSON object", false},
		{"wrong-type", `{"containers": 3, "volume": null}`, "not a list", false},
		{"container-left", `{"containers": [{"id": "x"}], "volume": null}`, "left 1 container", false},
		{"volume-left", `{"containers": [], "volume": "v"}`, "left a volume behind", false},
	}
	for _, row := range rows {
		// Through requireClean itself -- the function the rows call -- so the control is
		// not exercising a helper its caller might not reach. A read-and-discard inside
		// requireClean must redden here.
		harness.WriteFile(t, fixture.state, []byte(row.body))
		recorder := &recordingReporter{}
		fixture.fail = recorder
		fixture.requireClean()
		problems := recorder.messages
		if row.clean {
			if len(problems) != 0 {
				t.Fatalf("%s: a clean state was refused: %v", row.name, problems)
			}
			continue
		}
		if len(problems) == 0 {
			t.Fatalf("%s: %s was accepted", row.name, row.body)
		}
		if !strings.Contains(strings.Join(problems, " "), row.want) {
			t.Fatalf("%s: the refusal %v does not name %q", row.name, problems, row.want)
		}
	}
}

// recordingReporter is a reporter that keeps what a require helper refused, so a
// control can drive the helper's *caller* with a bad artefact and read the refusal.
type recordingReporter struct{ messages []string }

func (r *recordingReporter) Helper() {}

func (r *recordingReporter) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

// personaKind is the event kind each persona writes when its call is answered. A
// violation is an event too, so the kind alone is not the claim: removing a persona's
// normal recorder and leaving its refusal would otherwise satisfy "records something".
var personaKind = map[string]eventlog.Kind{
	"pnpm-fixture": eventlog.KindPNPM,
	"npm":          eventlog.KindNPM,
	"go":           eventlog.KindGo,
	"git":          eventlog.KindGit,
	"cp":           eventlog.KindCP,
	"rm":           eventlog.KindRM,
	"docker":       eventlog.KindDocker,
	"python3":      eventlog.KindPython3,
	"avm-pin":      eventlog.KindAVMPin,
	"recipe-build": eventlog.KindRecipeBuild,
}

// probeValue is one value a probe's call passes: a casePath, which resolves and verifies
// itself at every use, or one of the declared literals. There is no third arm and no bare
// string, so a path the case does not own has no representation in the table -- which a
// lexical scan of the argv cannot say, because the scan is a second reading of path
// syntax rather than a proof of ownership. text names a value for a message; nothing
// executes it.
type probeValue interface {
	text() string
}

// probeLiteral is a word a probe passes that is not a path.
type probeLiteral string

func (l probeLiteral) text() string { return string(l) }

// probeLiterals is every literal a probe may pass, each with the reason it is not a
// path. The set is closed: a literal it does not name reddens as undeclared, so a row
// cannot pass `--output=/tmp/escape` or any other path-shaped string, and adding a key
// here is a reviewed change with its justification in the same place.
var probeLiterals = map[probeLiteral]string{
	"--version":                   "the manager's version query",
	"version":                     "go's subcommand, and the manager's role for the same query",
	"view":                        "npm's read-only query verb",
	"@deepseek-ai/dsh":            "the npm package name the selection query names; a scope separator is not a path separator",
	"dist-tags":                   "the npm query's member",
	"versions":                    "the npm query's member",
	"--json":                      "npm's reply format",
	"https://registry.npmjs.org/": "the reviewed registry URL; a URL is not a filesystem path",
	"status":                      "git's tracked-state query",
	"-f":                          "rm's force flag, so a missing target is not an error",
	"-c":                          "python3's flag: the next argument is the program",
	"pass":                        "the program python3 runs; it does nothing",
	"context":                     "docker's subcommand",
	"show":                        "docker context's subcommand",
	"--help":                      "the writer's help request, which writes nothing",
}

// personaVariable is one variable a call adds to the case's environment. Its value is a
// probeValue like any other, so a path in an environment value is a case path too: an
// argv-only check cannot see one, and npm reads its configuration file's path from there.
type personaVariable struct {
	name  string
	value probeValue
}

// personaVariables is every variable a probe may add, with the reason it is set. The name
// is reviewed like the value: an undeclared name changes the child as much as an
// undeclared value does, and a declared literal value under a name like PATH or HOME would
// otherwise pass.
var personaVariables = map[string]string{
	"npm_config_registry":     "the reviewed registry the npm persona requires the query to be made against",
	"npm_config_userconfig":   "the user configuration file the npm persona requires to exist and be empty",
	"npm_config_globalconfig": "the global configuration file the npm persona requires to exist and be empty",
}

// personaCall is one call a persona answers: the directory it runs in, what it passes,
// and the variables it needs on top of the case's own environment.
type personaCall struct {
	dir  casePath
	argv []probeValue
	env  []personaVariable
}

// spec builds the child from this call: the persona on PATH, its arguments, the case's
// environment plus the call's own, and nothing else. The call is validated here, once,
// and the Spec this returns is the one that runs -- a row cannot stage against one
// value and run another, because the row is built once.
func (c personaCall) spec(r reporter, fixture *caseFixture, persona string) harness.Spec {
	r.Helper()
	argv := make([]string, 0, len(c.argv)+1)
	argv = append(argv, filepath.Join(fixture.tools, persona))
	for index, value := range c.argv {
		argv = append(argv, callText(r, fixture, persona, fmt.Sprintf("argument %d", index+1), value))
	}
	environment := make(map[string]string, len(fixture.env)+len(c.env))
	for name, value := range fixture.env {
		environment[name] = value
	}
	for _, variable := range c.env {
		if _, declared := personaVariables[variable.name]; !declared {
			r.Fatalf("the persona %s passes the undeclared variable %q: a variable's name shapes the child as much as its value, so personaVariables is where one is reviewed",
				persona, variable.name)
			continue
		}
		environment[variable.name] = callText(r, fixture, persona, variable.name, variable.value)
	}
	// The persona's behaviour must not depend on a knob in the developer's
	// environment: the case harness pins these, so the probe does too.
	environment["DSH_TEST_MODE"] = ""
	environment["AVM_FAKE_CASE"] = "positive"
	return harness.Spec{
		Argv:  argv,
		Dir:   callText(r, fixture, persona, "its working directory", c.dir),
		Env:   environment,
		Clean: true,
	}
}

// callText is the string a child receives for one value: a case path verified now for the
// case whose call is using it, or a literal the declared set names. A case path built by
// hand inside this package is therefore inert -- the string it holds is never executed --
// a path built for another case is refused here, and a literal has to be reviewed in
// probeLiterals.
func callText(r reporter, active *caseFixture, persona, position string, value probeValue) string {
	r.Helper()
	switch typed := value.(type) {
	case casePath:
		return typed.verify(r, active)
	case probeLiteral:
		if _, declared := probeLiterals[typed]; !declared {
			r.Fatalf("the persona %s passes %s the literal %q, which the declared set does not name: a path belongs in a case path inside the case root, and a literal needs its justification in probeLiterals",
				persona, position, string(typed))
		}
		return string(typed)
	default:
		r.Fatalf("the persona %s passes %s a %T, which is neither a case path nor a declared literal",
			persona, position, value)
		return ""
	}
}

// personaProbeRow is how one persona is asked a call it answers, what that call exits
// with, and what an answered call must have done to the case's files.
type personaProbeRow struct {
	// call builds the answered call, and building it is what validates it: every path is a
	// casePath that verified itself when it was made and verifies again when it is used,
	// and every staging write goes through one, so nothing is written before the path that
	// names it is verified.
	call func(t *testing.T, fixture *caseFixture) personaCall
	// before asserts the call's precondition immediately before it runs, so an answer
	// that did nothing is distinguishable from one that did the work whatever the
	// staging left behind.
	before func(t *testing.T, fixture *caseFixture)
	// status is what the answered call exits with. Every persona here answers with 0,
	// which is exactly what a discarded result used to hide: npm, cp and docker each
	// recorded an event and exited 1, and the row passed.
	status int
	// check is what the answered call must have done to the case's files. Nil where the
	// status is the whole evidence.
	check func(t *testing.T, fixture *caseFixture)
}

// probeSource is the file the copying and removing probes stage. A check reads the
// same bytes, so a destination the real program did not copy cannot be reported as
// copied.
const probeSource = "persona probe source\n"

// A probe that the persona refuses is not the claim being checked: "every fixture call
// is recorded" is about the calls the fixture *answers*, so each probe is a call the
// persona answers, and the status below is what that answer exits with.
var personaProbe = map[string]personaProbeRow{
	// The manager records its version check and prints it; it hands over to nothing.
	"pnpm-fixture": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("--version")}}
		},
	},
	// npm answers only in a directory whose package.json is private and beside two empty
	// configuration files, so the probe stages those in the case and runs there. The
	// files are case paths and so are the two variables that name them. The row proves
	// the dist-tags reply was answered and recorded; nothing about a real npm, which this
	// suite never runs.
	"npm": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			dir := fixture.own(t, "persona-probe/npm", beingCreated)
			dir.mkdir(t)
			fixture.own(t, "persona-probe/npm/package.json", beingCreated).write(t, []byte(`{"private": true}`))
			userConfig := fixture.own(t, "persona-probe/npm/npmrc", beingCreated)
			userConfig.write(t, nil)
			globalConfig := fixture.own(t, "persona-probe/npm/npmrc-global", beingCreated)
			globalConfig.write(t, nil)
			return personaCall{
				dir: dir,
				argv: []probeValue{probeLiteral("view"), probeLiteral("@deepseek-ai/dsh"),
					probeLiteral("dist-tags"), probeLiteral("versions"), probeLiteral("--json")},
				env: []personaVariable{
					{"npm_config_registry", probeLiteral("https://registry.npmjs.org/")},
					{"npm_config_userconfig", userConfig},
					{"npm_config_globalconfig", globalConfig},
				},
			}
		},
	},
	// go is asked its version of a binary the case created; the persona only prints the
	// argument. The row proves the version answer was recorded, not that anything was
	// compiled -- the fixture refuses a build by design.
	"go": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			binary := fixture.own(t, "persona-probe/go/consumer-binary", beingCreated)
			binary.write(t, []byte("fixture consumer binary\n"))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("version"), binary}}
		},
	},
	// git answers `status` with no output and no repository work: the row proves the
	// status role was recorded under the persona's own kind.
	"git": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("status")}}
		},
	},
	// cp records the pair and then becomes /bin/cp. The row proves the recorder fired and
	// the copy ran, and the check reads the bytes back. The destination must be absent
	// before the copy: a destination the row had already filled would let a no-op copy
	// hold the expected bytes. It does not prove the product stages anything.
	"cp": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			source := fixture.own(t, "persona-probe/cp/source.txt", beingCreated)
			source.write(t, []byte(probeSource))
			destination := fixture.own(t, "persona-probe/cp/destination.txt", beingCreated)
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{source, destination}}
		},
		before: func(t *testing.T, fixture *caseFixture) {
			destination := fixture.own(t, "persona-probe/cp/destination.txt", beingCreated)
			if destination.present(t) {
				t.Fatalf("the cp probe's destination %s already exists before the copy: a copy that did nothing would hold whatever it holds", destination.text())
			}
		},
		check: func(t *testing.T, fixture *caseFixture) {
			destination := fixture.own(t, "persona-probe/cp/destination.txt", beingCreated)
			if copied := string(destination.read(t)); copied != probeSource {
				t.Fatalf("the cp probe's destination holds %q, not the source %q it was asked to copy", copied, probeSource)
			}
		},
	},
	// rm records the invocation and then becomes /bin/rm, so the row proves the recorder
	// fired and the removal ran -- on a file the case created, never on a fixed path
	// outside it. `-f` exits 0 whether or not the path exists, which is why the file must
	// be there before the call and gone after it.
	"rm": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			victim := fixture.own(t, "persona-probe/rm/scratch.txt", beingCreated)
			victim.write(t, []byte(probeSource))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("-f"), victim}}
		},
		before: func(t *testing.T, fixture *caseFixture) {
			victim := fixture.own(t, "persona-probe/rm/scratch.txt", beingCreated)
			if !victim.present(t) {
				t.Fatalf("the rm probe's file %s is already gone before the call: a removal that did nothing would be unobservable", victim.text())
			}
		},
		check: func(t *testing.T, fixture *caseFixture) {
			victim := fixture.own(t, "persona-probe/rm/scratch.txt", beingCreated)
			if victim.present(t) {
				t.Fatalf("the rm probe's file %s survived: the recorder fired and the removal did nothing", victim.text())
			}
		},
	},
	// docker records the call and hands over to the consumers' self-test fake, which
	// reads the case's own state file. The row proves the recorder fired and the
	// handover answered `context show`; it does not prove a daemon ran.
	"docker": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			fixture.statePath(t).write(t, []byte(cleanDockerState))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("context"), probeLiteral("show")}}
		},
	},
	// python3 records the call and hands over to the same self-test's fake python, which
	// execs the real interpreter for `-c pass`. The row proves the recorder fired and the
	// handover ran; it does not prove anything about the fake's oracle.
	"python3": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("-c"), probeLiteral("pass")}}
		},
	},
	// avm-pin records the publication and becomes the fixture writer, which prints its
	// help and exits 0 for `--help`. The row proves the recorder fired and the writer
	// answered; it does not prove a pin was written.
	"avm-pin": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("--help")}}
		},
	},
	// recipe-build is handed the real adapter first -- that is how it knows what to run --
	// and records the caller's arguments after it. The probe hands it a script the case
	// created, so the bash handover runs without a build: the row proves the recorder and
	// the handover, not the adapter.
	"recipe-build": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			adapter := fixture.own(t, "persona-probe/recipe-build/adapter.sh", beingCreated)
			adapter.write(t, []byte("#!/usr/bin/env bash\nset -euo pipefail\nprintf 'fixture adapter\\n'\n"))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{adapter}}
		},
	},
}

// requirePersonaTablesAgree is the registry against both tables, both ways: a persona
// the registry declares needs a probe and a kind, and an entry naming a persona the
// registry does not declare is a claim nothing can hold. One direction was missing and
// a stray row would have checked a name the fixture cannot answer.
func requirePersonaTablesAgree(t *testing.T) {
	t.Helper()
	declared := map[string]bool{}
	for _, persona := range fixturenames.Personas {
		declared[persona] = true
		if _, present := personaProbe[persona]; !present {
			t.Fatalf("the registry declares the persona %s and the probe table has no call for it: the claim it records is unchecked", persona)
		}
		if _, present := personaKind[persona]; !present {
			t.Fatalf("the registry declares the persona %s and the kind table has no event kind for it: any event it records would be accepted", persona)
		}
	}
	for _, table := range []struct {
		name     string
		personas []string
	}{
		{"probe", tableNames(personaProbe)},
		{"kind", tableNames(personaKind)},
	} {
		for _, persona := range table.personas {
			if !declared[persona] {
				t.Fatalf("the %s table names the persona %s, which dshupgrade/fixturenames does not declare: a call the fixture cannot answer proves nothing",
					table.name, persona)
			}
		}
	}
}

// tableNames is a table's keys, sorted, so a failure text does not depend on Go's map
// order.
func tableNames[V any](table map[string]V) []string {
	names := make([]string, 0, len(table))
	for name := range table {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// requirePathRefusals is the negative table over the case path: every way a probe path
// was found to escape in review, each with the refusal this package now gives it. A rule
// requirePathRefusals is the negative table over the case path: every way a probe path
// was found to escape in review, each with the refusal this package now gives it. A rule
// stated only in a comment is what failed here three times, so the cases are the rule --
// and each case that was once accepted is a row, not prose.
//
// A row drives the function a probe uses with a recording reporter, so the refusal is the
// one a row would get. Where the point is that nothing happened, the row attempts the
// prohibited operation through the value that must be refused and then proves the target
// untouched -- an absence check over an attempt that never happened proves nothing.
func requirePathRefusals(t *testing.T) {
	t.Helper()
	fixture := newCase(t, "path-refusals")
	home := fixture.resolvedRoot(t)
	sibling := newCase(t, "path-refusals-sibling")
	siblingVictim := sibling.own(t, "victim.txt", beingCreated)
	siblingVictim.write(t, []byte("sibling bytes"))
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "sentinel"), []byte("outside bytes"), 0o600); err != nil {
		t.Fatalf("cannot write the outside sentinel: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "inner"), 0o755); err != nil {
		t.Fatalf("cannot create the case's inner directory: %v", err)
	}
	for _, link := range []struct{ name, target string }{
		{"out-link", outside},
		{"in-link", filepath.Join(home, "inner")},
		{"dangling", filepath.Join(outside, "created-through-a-link")},
	} {
		if err := os.Symlink(link.target, filepath.Join(home, link.name)); err != nil {
			t.Fatalf("cannot create the %s link: %v", link.name, err)
		}
	}
	aFile := fixture.own(t, "inner/a-file", beingCreated)
	aFile.write(t, []byte("a file, so a child below it is ENOTDIR"))
	outsideStaging := filepath.Join(filepath.Dir(home), "staging")
	forged := &caseFixture{root: outside}
	rows := []struct {
		name    string
		want    string
		attempt func(r reporter)
		// proof asserts the attempt left its target untouched. Absence is decided by
		// absenceProblem, so an error that is not ENOENT reddens instead of counting.
		proof func(t *testing.T)
	}{
		{
			"forged-absolute", "is not a case-relative name",
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "/etc/passwd"})
			},
			nil,
		},
		{
			"forged-dotdot", "outside the case root",
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: ".."})
			},
			nil,
		},
		{
			"forged-unclean", "outside the case root",
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "../outside"})
			},
			nil,
		},
		{
			// The round-2 prefix test accepted this and the copy ran, reading a file
			// outside the case.
			"forged-symlink-argument", "has the link",
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "out-link/sentinel"})
			},
			nil,
		},
		{
			"forged-write", "outside the case root",
			func(r reporter) {
				casePath{fixture: fixture, relative: "../staging"}.write(r, []byte("written outside"))
			},
			func(t *testing.T) {
				if problem := absenceProblem(outsideStaging); problem != "" {
					t.Fatalf("the forged case path wrote outside the case: %s", problem)
				}
			},
		},
		{
			// A path built for one case is a real file there; the other case's call must
			// not be able to delete it.
			"sibling-case-path", "only usable where it was built",
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), argv: []probeValue{siblingVictim}}.spec(r, fixture, "rm")
			},
			func(t *testing.T) {
				if body := string(siblingVictim.read(t)); body != "sibling bytes" {
					t.Fatalf("the sibling case's file holds %q after the refusal, not the bytes it was written with", body)
				}
			},
		},
		{
			// The root is resolved on every use, so a forged fixture cannot hand itself a
			// root the suite did not create -- the write is what is attempted, because that
			// is what the proof below is about.
			"forged-case-root", "is not under the suite root",
			func(r reporter) {
				casePath{fixture: forged, relative: "staging"}.write(r, []byte("escaped"))
			},
			func(t *testing.T) {
				if problem := absenceProblem(filepath.Join(outside, "staging")); problem != "" {
					t.Fatalf("a forged case root wrote outside the suite: %s", problem)
				}
			},
		},
		{
			"literal-argument", "does not name",
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), argv: []probeValue{probeLiteral("undeclared-argument")}}.spec(r, fixture, "git")
			},
			nil,
		},
		{
			"literal-variable-value", "does not name",
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), env: []personaVariable{
					{"npm_config_registry", probeLiteral("undeclared-value")},
				}}.spec(r, fixture, "npm")
			},
			nil,
		},
		{
			// personaCall's directory is statically a casePath, so a literal cannot be put
			// in the typed Dir: this row exercises the same callText arm through the
			// directory position, not through spec.
			"literal-working-directory", "does not name",
			func(r reporter) {
				callText(r, fixture, "git", "its working directory", probeLiteral("undeclared-directory"))
			},
			nil,
		},
		{
			// A declared literal under an undeclared name changes the child as surely as
			// an undeclared value does.
			"undeclared-variable-name", "undeclared variable",
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), env: []personaVariable{
					{"PATH", probeLiteral("pass")},
				}}.spec(r, fixture, "git")
			},
			nil,
		},
		{
			"own-existing-link-outside", "has the link",
			func(r reporter) { fixture.own(r, "out-link/sentinel", mustExist) },
			nil,
		},
		{
			// A link that points inside is still a link: what it points at can change
			// between the check and the use.
			"own-parent-link-inside", "has the link",
			func(r reporter) { fixture.own(r, "in-link/new", beingCreated) },
			nil,
		},
		{
			"own-missing-root", "must exist and resolve",
			func(r reporter) {
				(&caseFixture{root: filepath.Join(outside, "missing-root")}).own(r, "child", beingCreated)
			},
			nil,
		},
		{
			// Round 2 read the link as "not created yet" and the write followed it.
			"own-dangling-link", "has the link",
			func(r reporter) {
				fixture.own(r, "dangling", beingCreated)
				casePath{fixture: fixture, relative: "dangling"}.write(r, []byte("escaped"))
			},
			func(t *testing.T) {
				if problem := absenceProblem(filepath.Join(outside, "created-through-a-link")); problem != "" {
					t.Fatalf("the dangling link created a file outside the case: %s", problem)
				}
			},
		},
		{
			// The same signal without the component walk: resolveChain is what a future
			// caller of it gets, so its guard is a row too.
			"chain-dangling-link", "is a link whose target does not exist",
			func(r reporter) {
				_, err := resolveChain(filepath.Join(home, "dangling"))
				if err == nil {
					r.Fatalf("resolveChain accepted a link whose target does not exist")
					return
				}
				r.Fatalf("%v", err)
			},
			nil,
		},
		{
			// A proof's absence check must not read a permission or type error as "gone":
			// Lstat under a file is ENOTDIR, which is not absence.
			"notdir-is-not-absence", "cannot tell whether",
			func(r reporter) {
				if problem := absenceProblem(filepath.Join(aFile.verify(r, fixture), "child")); problem == "" {
					r.Fatalf("a non-ENOENT error was read as absence")
					return
				} else {
					r.Fatalf("%s", problem)
				}
			},
			nil,
		},
	}
	for _, row := range rows {
		recorder := &recordingReporter{}
		row.attempt(recorder)
		if len(recorder.messages) == 0 {
			t.Fatalf("%s: the attempt was accepted, and it must be refused with a message naming %q", row.name, row.want)
		}
		if !strings.Contains(strings.Join(recorder.messages, "; "), row.want) {
			t.Fatalf("%s: the refusal is %q, and it must name %q", row.name, recorder.messages, row.want)
		}
		if row.proof != nil {
			row.proof(t)
		}
	}
	// The one shape a creating call must still name: a chain of directories it is about to
	// create, written through the path, and therefore inside the case. If this stops
	// working the table above has started refusing too much.
	created := fixture.own(t, "missing/parents/child.txt", beingCreated)
	created.write(t, []byte("inside"))
	if got := string(created.read(t)); got != "inside" {
		t.Fatalf("a creating path's write holds %q, want %q", got, "inside")
	}
}

// requireEveryPersonaRecorded is the control that makes the fixture's own claim true:
// `every fixture call is recorded` (fixture.go's header) is a fact this checks, not a
// sentence it repeats. Each persona in the registry is invoked once with a call it
// answers, built from paths the case verified it owns, and that call must exit with the
// status the answer has and leave exactly one event, the persona's own. `rm` was the
// counterexample twice: it exec'd the real program and recorded nothing, then recorded a
// call whose probe named a fixed path no case owned.
func requireEveryPersonaRecorded(t *testing.T) {
	t.Helper()
	requirePersonaTablesAgree(t)
	// The grammar the rows are written in is exercised before the rows: a probe path that
	// escapes has to be refused, not merely unrepresentable.
	requirePathRefusals(t)
	fixture := newCase(t, "persona-events")
	for _, persona := range fixturenames.Personas {
		harness.WriteFile(t, fixture.log, nil)
		row := personaProbe[persona]
		// One build, validated, is the value that runs: a row cannot stage against one
		// call and hand this loop another.
		call := row.call(t, fixture)
		spec := call.spec(t, fixture, persona)
		if row.before != nil {
			row.before(t, fixture)
		}
		result := harness.Run(t, spec)
		// The status is the half the old control discarded: npm, cp and docker each
		// recorded an event and exited 1, and the row passed.
		result.RequireStatus(t, row.status)
		log, err := eventlog.Read(fixture.log)
		if err != nil {
			t.Fatalf("%s: the fixture's log is unreadable: %v", persona, err)
		}
		want := personaKind[persona]
		if len(log.Violations) != 0 {
			t.Fatalf("the persona %s recorded a violation (%s): the claim is about the calls the fixture answers, and a refusal is not one",
				persona, strings.Join(log.Violations, "; "))
		}
		// One event describes this trivial invocation only. npm legitimately records
		// `dist-tags` and `metadata` as two separate calls when the product asks both,
		// and recipe-build runs a child adapter that records its own calls: a probe here
		// asks one question, so a second event is a persona answering something nobody
		// asked.
		if len(log.Events) != 1 {
			t.Fatalf("the persona %s recorded %d events, want exactly one %q event for this one invocation: a persona that records its own call and then something else must redden rather than pass on its first event",
				persona, len(log.Events), want)
		}
		if got := log.Events[0].Kind; got != want {
			t.Fatalf("the persona %s recorded a %q event (%s), want %q: the trivial probe must exercise the persona's own recorder, not its refusal",
				persona, got, string(log.Events[0].Value), want)
		}
		if row.check != nil {
			row.check(t, fixture)
		}
	}
}
