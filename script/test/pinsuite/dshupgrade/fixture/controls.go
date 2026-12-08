package fixture

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixturenames"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// The controls live here because a row can no longer construct the values they are about:
// a case path, a case fixture or a suite root. Each is one line from the row that keeps its
// case, and each still counts once toward the floor.
//
// The discipline the rows below keep is the one that made them work:
//
//   - a proof derives its subject from the value under test, never from a name typed a
//     second time;
//   - a refusal names the operation that met it, so a row about the constructor cannot pass
//     on the write's sentence and a row about the write cannot pass on the constructor's;
//   - the mutation each row is witnessed by reddens only that row.

// ClosedPathControl is the case's PATH boundary, proved rather than assumed.
//
// The PATH a case hands its children has exactly one element, the case's own bin
// directory. Every name the fixture answers and every host program the suite needs is
// installed there; a name that is in neither is *not found* rather than "the host's".
// That is the property: an open PATH let a host `npx` run four times, once on a leg
// that asserts no fixture-mediated child started, and no list named it because the list only
// enumerated what it expected.
func ClosedPathControl(t *testing.T) {
	t.Helper()
	fixture := New(t, "path-boundary")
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
		"avm-pin", "recipe-build", "bash", "pnpm", "npx"}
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
	// The entry interpreter is not a name the case PATH exposes: it is the program the
	// kernel execs to run the entry point, added to the allowance from entryInterpreter.
	// It is therefore checked where the allowance is built (requireAllowanceRoster), not
	// as a host tool the closed PATH would have to carry.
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

// DockerStateControl is the control for requireClean's shape check: `{}`, a file missing one
// member, `{"containers":[]}`, an empty file and malformed JSON are all refused, each naming
// what is wrong.
func DockerStateControl(t *testing.T) {
	t.Helper()
	fixture := New(t, "state-shapes")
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
	"bash":         eventlog.KindBash,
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
	"time":                        "the registry's publish-time member the cooldown reads",
	"--json":                      "npm's reply format",
	"https://registry.npmjs.org/": "the reviewed registry URL; a URL is not a filesystem path",
	"status":                      "git's tracked-state query",
	"-f":                          "rm's force flag, so a missing target is not an error",
	"-c":                          "python3's and bash's flag: the next argument is the program",
	"pass":                        "the program python3 runs; it does nothing",
	"exit 7":                      "the program bash runs: a status only the handed-over bash produces",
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
func (c personaCall) spec(r reporter, fixture *Case, persona string) harness.Spec {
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
func callText(r reporter, active *Case, persona, position string, value probeValue) string {
	r.Helper()
	switch typed := value.(type) {
	case casePath:
		resolved, ok := typed.verify(r, active)
		if !ok {
			// The refusal is already reported; the call has no value to pass, and says so
			// rather than handing on the empty string as if it were one.
			return ""
		}
		return resolved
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
	// and every staging write goes through the fixture with one, so nothing is written
	// before the path that names it is verified in the case doing the write.
	call func(t *testing.T, fixture *Case) personaCall
	// before asserts the call's precondition immediately before it runs, so an answer
	// that did nothing is distinguishable from one that did the work whatever the
	// staging left behind.
	before func(t *testing.T, fixture *Case)
	// status is what the answered call exits with. Every persona here answers with 0,
	// which is exactly what a discarded result used to hide: npm, cp and docker each
	// recorded an event and exited 1, and the row passed.
	status int
	// check is what the answered call must have done to the case's files. Nil where the
	// status is the whole evidence.
	check func(t *testing.T, fixture *Case)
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
		call: func(t *testing.T, fixture *Case) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("--version")}}
		},
	},
	// npm answers only in a directory whose package.json is private and beside two empty
	// configuration files, so the probe stages those in the case and runs there. The
	// files are case paths and so are the two variables that name them. The row proves
	// the dist-tags reply was answered and recorded; nothing about a real npm, which this
	// suite never runs.
	"npm": {
		call: func(t *testing.T, fixture *Case) personaCall {
			dir := fixture.own(t, "persona-probe/npm", beingCreated)
			fixture.mkdir(t, dir)
			fixture.write(t, fixture.own(t, "persona-probe/npm/package.json", beingCreated), []byte(`{"private": true}`))
			userConfig := fixture.own(t, "persona-probe/npm/npmrc", beingCreated)
			fixture.write(t, userConfig, nil)
			globalConfig := fixture.own(t, "persona-probe/npm/npmrc-global", beingCreated)
			fixture.write(t, globalConfig, nil)
			return personaCall{
				dir: dir,
				argv: []probeValue{probeLiteral("view"), probeLiteral("@deepseek-ai/dsh"),
					probeLiteral("dist-tags"), probeLiteral("versions"), probeLiteral("time"),
					probeLiteral("--json")},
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
		call: func(t *testing.T, fixture *Case) personaCall {
			binary := fixture.own(t, "persona-probe/go/consumer-binary", beingCreated)
			fixture.write(t, binary, []byte("fixture consumer binary\n"))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("version"), binary}}
		},
	},
	// git answers `status` with no output and no repository work: the row proves the
	// status role was recorded under the persona's own kind.
	"git": {
		call: func(t *testing.T, fixture *Case) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("status")}}
		},
	},
	// cp records the pair and then becomes /bin/cp. The row proves the recorder fired and
	// the copy ran, and the check reads the bytes back. The destination must be absent
	// before the copy: a destination the row had already filled would let a no-op copy
	// hold the expected bytes. It does not prove the product stages anything.
	"cp": {
		call: func(t *testing.T, fixture *Case) personaCall {
			source := fixture.own(t, "persona-probe/cp/source.txt", beingCreated)
			fixture.write(t, source, []byte(probeSource))
			destination := fixture.own(t, "persona-probe/cp/destination.txt", beingCreated)
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{source, destination}}
		},
		before: func(t *testing.T, fixture *Case) {
			destination := fixture.own(t, "persona-probe/cp/destination.txt", beingCreated)
			if fixture.present(t, destination) {
				t.Fatalf("the cp probe's destination %s already exists before the copy: a copy that did nothing would hold whatever it holds", destination.text())
			}
		},
		check: func(t *testing.T, fixture *Case) {
			destination := fixture.own(t, "persona-probe/cp/destination.txt", beingCreated)
			if copied := string(fixture.read(t, destination)); copied != probeSource {
				t.Fatalf("the cp probe's destination holds %q, not the source %q it was asked to copy", copied, probeSource)
			}
		},
	},
	// rm records the invocation and then becomes /bin/rm, so the row proves the recorder
	// fired and the removal ran -- on a file the case created, never on a fixed path
	// outside it. `-f` exits 0 whether or not the path exists, which is why the file must
	// be there before the call and gone after it.
	"rm": {
		call: func(t *testing.T, fixture *Case) personaCall {
			victim := fixture.own(t, "persona-probe/rm/scratch.txt", beingCreated)
			fixture.write(t, victim, []byte(probeSource))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("-f"), victim}}
		},
		before: func(t *testing.T, fixture *Case) {
			victim := fixture.own(t, "persona-probe/rm/scratch.txt", beingCreated)
			if !fixture.present(t, victim) {
				t.Fatalf("the rm probe's file %s is already gone before the call: a removal that did nothing would be unobservable", victim.text())
			}
		},
		check: func(t *testing.T, fixture *Case) {
			victim := fixture.own(t, "persona-probe/rm/scratch.txt", beingCreated)
			if fixture.present(t, victim) {
				t.Fatalf("the rm probe's file %s survived: the recorder fired and the removal did nothing", victim.text())
			}
		},
	},
	// docker records the call and hands over to the consumers' self-test fake, which
	// reads the case's own state file. The row proves the recorder fired and the
	// handover answered `context show`; it does not prove a daemon ran.
	"docker": {
		call: func(t *testing.T, fixture *Case) personaCall {
			harness.WriteFile(t, fixture.state, []byte(cleanDockerState))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("context"), probeLiteral("show")}}
		},
	},
	// python3 records the call and hands over to the same self-test's fake python, which
	// execs the real interpreter for `-c pass`. The row proves the recorder fired and the
	// handover ran; it does not prove anything about the fake's oracle.
	"python3": {
		call: func(t *testing.T, fixture *Case) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("-c"), probeLiteral("pass")}}
		},
	},
	// avm-pin records the publication and becomes the fixture writer, which prints its
	// help and exits 0 for `--help`. The row proves the recorder fired and the writer
	// answered; it does not prove a pin was written.
	"avm-pin": {
		call: func(t *testing.T, fixture *Case) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("--help")}}
		},
	},
	// recipe-build is handed the real adapter first -- that is how it knows what to run --
	// and records the caller's arguments after it. The probe hands it a script the case
	// created, so the bash handover runs without a build: the row proves the recorder and
	// the handover, not the adapter.
	"recipe-build": {
		call: func(t *testing.T, fixture *Case) personaCall {
			adapter := fixture.own(t, "persona-probe/recipe-build/adapter.sh", beingCreated)
			fixture.write(t, adapter, []byte("#!/usr/bin/env bash\nset -euo pipefail\nprintf 'fixture adapter\\n'\n"))
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{adapter}}
		},
	},
	// bash records the call and becomes the host's shell with argv unchanged. The status
	// is the half the recorder alone would not prove: 7 is the program the persona was
	// asked to run, so a persona that recorded and then did nothing (or exited 0) reddens
	// here instead of passing on its event.
	"bash": {
		call: func(t *testing.T, fixture *Case) personaCall {
			return personaCall{dir: fixture.ownRoot(t), argv: []probeValue{probeLiteral("-c"), probeLiteral("exit 7")}}
		},
		status: 7,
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

// PathRefusalsControl is the negative table over the case path: every way a probe path
// was found to escape in review, each with the refusal this package now gives it. A rule
// stated only in a comment is what failed here three times, so the cases are the rule --
// and each case that was once accepted is a row, not prose.
//
// A row drives the function a probe uses with a recording reporter, so the refusal is the
// one a row would get. Where the point is that nothing happened, the row attempts the
// prohibited operation through the value that must be refused and then proves the target
// untouched -- an absence check over an attempt that never happened proves nothing.
func PathRefusalsControl(t *testing.T) {
	t.Helper()
	fixture := New(t, "path-refusals")
	home := fixture.resolvedRoot(t)
	sibling := New(t, "path-refusals-sibling")
	siblingVictim := sibling.own(t, "victim.txt", beingCreated)
	sibling.write(t, siblingVictim, []byte("sibling bytes"))
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "sentinel"), []byte("outside bytes"), 0o600); err != nil {
		t.Fatalf("cannot write the outside sentinel: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, "inner"), 0o755); err != nil {
		t.Fatalf("cannot create the case's inner directory: %v", err)
	}
	// The outside target a link would reach. It is named once, here, where the setup creates
	// the means to reach it; a proof reads its subject back from the value under test instead
	// of writing this name a second time (see linkTarget).
	leakedFile := filepath.Join(outside, "created-through-a-link")
	for _, link := range []struct{ name, target string }{
		{"out-link", outside},
		{"in-link", filepath.Join(home, "inner")},
		{"dangling", leakedFile},
	} {
		if err := os.Symlink(link.target, filepath.Join(home, link.name)); err != nil {
			t.Fatalf("cannot create the %s link: %v", link.name, err)
		}
	}
	aFile := fixture.own(t, "inner/a-file", beingCreated)
	fixture.write(t, aFile, []byte("a file, so a child below it is ENOTDIR"))
	siblingDirectory := sibling.own(t, "made-elsewhere", beingCreated)
	// The values the proofs are about: each is the thing the row attempts, and every proof
	// derives its subject from one of these rather than from a name typed again.
	escape := casePath{fixture: fixture, relative: "../staging"}
	escapeTarget := filepath.Join(home, escape.text())
	forged := &Case{root: outside}
	forgedStaging := casePath{fixture: forged, relative: "staging"}
	forgedStagingTarget := filepath.Join(forged.root, forgedStaging.text())
	dangling := casePath{fixture: fixture, relative: "dangling"}
	laterDangling := casePath{fixture: fixture, relative: "later-dangling"}
	rows := []struct {
		name    string
		want    []string
		attempt func(r reporter)
		// proof asserts the attempt left its target untouched. Absence is decided by
		// absenceProblem, so an error that is not ENOENT reddens instead of counting.
		proof func(t *testing.T)
	}{
		{
			"forged-absolute", []string{"the call cannot use the case path", "is not a case-relative name"},
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "/etc/passwd"})
			},
			nil,
		},
		{
			// Refused by name, before resolution: "a case-relative name never climbs" is the
			// rule, so a climbing component is the defect whether or not it would land back
			// inside after resolution.
			"forged-dotdot", []string{"is not a case-relative name", "a name never climbs"},
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: ".."})
			},
			nil,
		},
		{
			"forged-unclean", []string{"is not a case-relative name", "a name never climbs"},
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "../outside"})
			},
			nil,
		},
		{
			// The spelling that resolves back inside the case: `Read("images/../graph.json")`
			// passed an earlier version that resolved first and looked at the result, and the
			// sentence said "never climbs". This row is the sentence.
			"inside-dotdot", []string{"is not a case-relative name", "a name never climbs"},
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "images/../graph.json"})
			},
			nil,
		},
		{
			// The round-2 prefix test accepted this and the copy ran, reading a file
			// outside the case.
			"forged-symlink-argument", []string{"the call cannot use the case path", "has the link"},
			func(r reporter) {
				callText(r, fixture, "review", "argument 1", casePath{fixture: fixture, relative: "out-link/sentinel"})
			},
			nil,
		},
		{
			"forged-write", []string{"the write to the case path", "a name never climbs"},
			func(r reporter) {
				fixture.write(r, escape, []byte("written outside"))
			},
			func(t *testing.T) {
				if problem := absenceProblem(escapeTarget); problem != "" {
					t.Fatalf("the forged case path wrote outside the case: %s", problem)
				}
			},
		},
		{
			// A path built for one case is a real file there; the other case's call must
			// not be able to delete it.
			"sibling-case-path", []string{"the call cannot use the case path", "only usable where it was built"},
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), argv: []probeValue{siblingVictim}}.spec(r, fixture, "rm")
			},
			func(t *testing.T) {
				if body := string(sibling.read(t, siblingVictim)); body != "sibling bytes" {
					t.Fatalf("the sibling case's file holds %q after the refusal, not the bytes it was written with", body)
				}
			},
		},
		{
			// The write is a fixture method, so its receiver is the active case: a path
			// that verifies in its own case is still refused here.
			"sibling-case-write", []string{"the write to the case path", "only usable where it was built"},
			func(r reporter) { fixture.write(r, siblingVictim, []byte("case b wrote case a")) },
			func(t *testing.T) {
				if body := string(sibling.read(t, siblingVictim)); body != "sibling bytes" {
					t.Fatalf("the sibling case's file holds %q, not the bytes it was written with", body)
				}
			},
		},
		{
			// The read is a fixture method too: another case's file is not readable from
			// here, and the attempt returning bytes at all would be the leak.
			"sibling-case-read", []string{"the read of the case path", "only usable where it was built"},
			func(r reporter) {
				if body := fixture.read(r, siblingVictim); len(body) != 0 {
					r.Fatalf("the read returned %q from another case", body)
				}
			},
			func(t *testing.T) {
				if body := string(sibling.read(t, siblingVictim)); body != "sibling bytes" {
					t.Fatalf("the sibling case's file holds %q after the refusal, not the bytes it was written with", body)
				}
			},
		},
		{
			// And the directory: it is the receiver that decides which case a directory is
			// made in, so this must not appear in the sibling.
			"sibling-case-mkdir", []string{"the case will not make the directory", "only usable where it was built"},
			func(r reporter) { fixture.mkdir(r, siblingDirectory) },
			func(t *testing.T) {
				// The proof cannot borrow the row's recorder -- it has to fail the test -- so it
				// collects the refusal here and fails with it, rather than testing a subject it
				// could not resolve.
				refused := &recordingReporter{}
				subject, ok := siblingDirectory.verify(refused, sibling)
				if !ok {
					t.Fatalf("the proof's subject could not be verified: %s", strings.Join(refused.messages, "; "))
				}
				if problem := absenceProblem(subject); problem != "" {
					t.Fatalf("the sibling case gained a directory: %s", problem)
				}
			},
		},
		{
			// And the inspection: whether a path exists is not a question another case's
			// file may answer.
			"sibling-case-present", []string{"the case will not inspect the path", "only usable where it was built"},
			func(r reporter) {
				if fixture.present(r, siblingVictim) {
					r.Fatalf("the inspection reported another case's file present")
				}
			},
			func(t *testing.T) {
				if body := string(sibling.read(t, siblingVictim)); body != "sibling bytes" {
					t.Fatalf("the sibling case's file holds %q after the refusal, not the bytes it was written with", body)
				}
			},
		},
		{
			// The root is resolved on every use, so the ordinary forged fixture cannot
			// hand itself a root the suite did not create -- the write is what is attempted,
			// because that is what the proof below is about.
			"forged-case-root", []string{"the write to the case path", "is not under the suite root"},
			func(r reporter) {
				forged.write(r, forgedStaging, []byte("escaped"))
			},
			func(t *testing.T) {
				if problem := absenceProblem(forgedStagingTarget); problem != "" {
					t.Fatalf("a forged case root wrote outside the suite: %s", problem)
				}
			},
		},
		{
			"literal-argument", []string{"argument 1", "does not name"},
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), argv: []probeValue{probeLiteral("undeclared-argument")}}.spec(r, fixture, "git")
			},
			nil,
		},
		{
			"literal-variable-value", []string{"npm_config_registry", "does not name"},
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
			"literal-working-directory", []string{"its working directory", "does not name"},
			func(r reporter) {
				callText(r, fixture, "git", "its working directory", probeLiteral("undeclared-directory"))
			},
			nil,
		},
		{
			// A declared literal under an undeclared name changes the child as surely as
			// an undeclared value does.
			"undeclared-variable-name", []string{"undeclared variable", "PATH"},
			func(r reporter) {
				personaCall{dir: fixture.ownRoot(r), env: []personaVariable{
					{"PATH", probeLiteral("pass")},
				}}.spec(r, fixture, "git")
			},
			nil,
		},
		{
			"own-existing-link-outside", []string{"the case will not construct the path", "has the link"},
			func(r reporter) { fixture.own(r, "out-link/sentinel", mustExist) },
			nil,
		},
		{
			// A link that points inside is still a link: what it points at can change
			// between the check and the use.
			"own-parent-link-inside", []string{"the case will not construct the path", "has the link"},
			func(r reporter) { fixture.own(r, "in-link/new", beingCreated) },
			nil,
		},
		{
			"own-missing-root", []string{"the case will not construct the path", "must exist and resolve"},
			func(r reporter) {
				(&Case{root: filepath.Join(outside, "missing-root")}).own(r, "child", beingCreated)
			},
			nil,
		},
		{
			// The constructor alone: round 2 read the link as "not created yet" and a
			// later write repeated the expected sentence, which is how bypassing this
			// guard left the suite green. It has its own voice now.
			"own-dangling-link", []string{"the case will not construct the path", "has the link"},
			func(r reporter) { fixture.own(r, dangling.text(), beingCreated) },
			func(t *testing.T) {
				if problem := absenceProblem(linkTarget(t, dangling)); problem != "" {
					t.Fatalf("the refused construction created something outside the case: %s", problem)
				}
			},
		},
		{
			// The write alone, on a path the constructor accepted before the link appeared:
			// the constructor's row cannot pass because of this message, and this row cannot
			// pass because of the constructor's.
			"write-dangling-link", []string{"the write to the case path", "has the link"},
			func(r reporter) {
				path := fixture.own(r, laterDangling.text(), beingCreated)
				if err := os.Symlink(leakedFile, filepath.Join(home, laterDangling.text())); err != nil {
					r.Fatalf("cannot put the link in place: %v", err)
					return
				}
				fixture.write(r, path, []byte("escaped"))
			},
			func(t *testing.T) {
				if problem := absenceProblem(linkTarget(t, laterDangling)); problem != "" {
					t.Fatalf("the write followed the link outside the case: %s", problem)
				}
			},
		},
		{
			// The same signal without the component walk: resolveChain is what a future
			// caller of it gets, so its guard is a row too.
			"chain-dangling-link", []string{"is a link whose target does not exist"},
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
			"notdir-is-not-absence", []string{"cannot tell whether", "not a directory"},
			func(r reporter) {
				subject, ok := aFile.verify(r, fixture)
				if !ok {
					r.Fatalf("the proof's subject could not be verified: %s", aFile.text())
					return
				}
				if problem := absenceProblem(filepath.Join(subject, "child")); problem == "" {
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
			t.Fatalf("%s: the attempt was accepted, and it must be refused with messages naming %v", row.name, row.want)
		}
		refusal := strings.Join(recorder.messages, "; ")
		for _, want := range row.want {
			if !strings.Contains(refusal, want) {
				t.Fatalf("%s: the refusal is %q, and it must name %q", row.name, recorder.messages, want)
			}
		}
		if row.proof != nil {
			row.proof(t)
		}
	}
	// The one shape a creating call must still name: a chain of directories it is about to
	// create, written through the path, and therefore inside the case. If this stops
	// working the table above has started refusing too much.
	created := fixture.own(t, "missing/parents/child.txt", beingCreated)
	fixture.write(t, created, []byte("inside"))
	if got := string(fixture.read(t, created)); got != "inside" {
		t.Fatalf("a creating path's write holds %q, want %q", got, "inside")
	}

	// The constructor's name rule. The name is the one row-supplied value that arrives before
	// any validated value exists, so these rows are about the refusal happening before the
	// cleanup: each one would otherwise delete or stage through the joined path, and each
	// proof checks that the thing the join would have reached is still there.
	twin := filepath.Join(filepath.Dir(suite.root), filepath.Base(suite.root)+"-name-twin")
	removeCase(t, twin)
	if err := os.MkdirAll(twin, 0o755); err != nil {
		t.Fatalf("cannot create the constructor control's outside directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(twin, "sentinel"), []byte("keep"), 0o600); err != nil {
		t.Fatalf("cannot write the constructor control's sentinel: %v", err)
	}
	t.Cleanup(func() { removeCase(t, twin) })
	nameRows := []struct {
		name    string
		attempt func(r reporter)
		wants   []string
		proof   func(t *testing.T)
	}{
		{
			"case-name-empty", func(r reporter) { newCase(t, r, "") },
			[]string{"the case will not be created", "and it is empty"}, nil,
		},
		{
			"case-name-absolute", func(r reporter) { newCase(t, r, filepath.Join(twin, "child")) },
			[]string{"the case will not be created", "is absolute"}, nil,
		},
		{
			"case-name-separator", func(r reporter) { newCase(t, r, "a/b") },
			[]string{"the case will not be created", "contains a separator"},
			func(t *testing.T) {
				if _, err := os.Lstat(filepath.Join(suite.root, "a")); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("the refused name created %s in the suite root", filepath.Join(suite.root, "a"))
				}
			},
		},
		{
			// The one that reproduced on the merged tree: `../<twin>` joined to the suite root
			// is a real directory beside it, and the constructor's cleanup removed it before
			// any validation.
			"case-name-climb", func(r reporter) { newCase(t, r, "../"+filepath.Base(twin)) },
			[]string{"the case will not be created", "contains a separator"},
			func(t *testing.T) {
				// Absent is the failure: the sentinel must still be there.
				if problem := absenceProblem(filepath.Join(twin, "sentinel")); problem == "" {
					t.Fatalf("the refused case name deleted the outside directory")
				}
			},
		},
		{
			"case-name-scaffolding", func(r reporter) { newCase(t, r, "records") },
			[]string{"the case will not be created", "the fixture's record tree"},
			func(t *testing.T) {
				info, err := os.Lstat(suite.records)
				if err != nil || !info.IsDir() {
					t.Fatalf("the refused scaffolding name removed the record tree: %v", err)
				}
			},
		},
		{
			// A link at the name would stage through it into the outside directory, so it is
			// refused before the cleanup, and the cleanup does not remove it either.
			"case-name-link", func(r reporter) { newCase(t, r, "case-name-link") },
			[]string{"the case will not be created", "already holds the link"},
			func(t *testing.T) {
				if problem := absenceProblem(filepath.Join(twin, "sentinel")); problem == "" {
					t.Fatalf("the refused case name wrote through the link")
				}
			},
		},
	}
	linkName := filepath.Join(suite.root, "case-name-link")
	if err := os.Symlink(twin, linkName); err != nil {
		t.Fatalf("cannot plant the constructor control's link: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(linkName) })
	for _, row := range nameRows {
		recorder := &recordingReporter{}
		row.attempt(recorder)
		if len(recorder.messages) == 0 {
			t.Fatalf("%s: the constructor accepted the name, and it must be refused with messages naming %v", row.name, row.wants)
		}
		refusal := strings.Join(recorder.messages, "; ")
		for _, want := range row.wants {
			if !strings.Contains(refusal, want) {
				t.Fatalf("%s: the refusal is %q, and it must name %q", row.name, recorder.messages, want)
			}
		}
		if row.proof != nil {
			row.proof(t)
		}
	}
}

// EnvironmentControl is the control over the environment reservation: a row may not set or
// remove a name the fixture composes, at the case level or at the call level, because the
// event log, the capture and the fake's state are the destinations the validator reads and a
// redirected recorder is a green run over an empty log. The two setters are put to the
// functions the rows reach: Case.Env/UnsetEnv directly, and the call-level check that Run's
// spec calls before it builds the child.
func EnvironmentControl(t *testing.T) {
	t.Helper()
	fixture := New(t, "environment-reservation")
	rows := []struct {
		name    string
		attempt func(r reporter)
		want    []string
	}{
		{
			"case-set-reserved", func(r reporter) {
				fixture.fail = r
				fixture.Env("DSH_TEST_LOG", "{case}/redirected.jsonl")
			},
			[]string{"case", "DSH_TEST_LOG", "reserved", "the event log the validator reads"},
		},
		{
			"case-unset-reserved", func(r reporter) {
				fixture.fail = r
				fixture.UnsetEnv("AVM_FAKE_STATE")
			},
			[]string{"case", "AVM_FAKE_STATE", "reserved", "the fake docker client's state"},
		},
		{
			"case-set-proxy", func(r reporter) {
				fixture.fail = r
				fixture.Env("HTTPS_PROXY", "http://127.0.0.1:1")
			},
			[]string{"case", "HTTPS_PROXY", "reserved"},
		},
		{
			// The setter itself, not the composition: the refusal fires where the row writes
			// the name, which is what the PR body and Call.Env's doc say.
			"call-set-reserved", func(r reporter) {
				fixture.fail = r
				fixture.Call().Env("DSH_TEST_LOG", "{case}/redirected.jsonl")
			},
			[]string{"call's", "DSH_TEST_LOG", "reserved", "the event log the validator reads"},
		},
		{
			"call-unset-reserved", func(r reporter) {
				fixture.fail = r
				fixture.Call().Unset("AVM_PIN_FIXTURE_CAPTURE")
			},
			[]string{"call's", "AVM_PIN_FIXTURE_CAPTURE", "reserved", "the publication's capture directory"},
		},
		{
			// The second guard, where the environment is composed: a Call whose fields were
			// assembled without the setters is still refused when spec builds the child. This
			// row is what the reviewer proved by emptying checkCallEnvironment.
			"call-compose-reserved", func(r reporter) {
				call := fixture.Call()
				call.env = map[string]string{"AVM_FAKE_STATE": "{case}/state"}
				fixture.checkCallEnvironment(r, call)
			},
			[]string{"call's", "AVM_FAKE_STATE", "reserved", "the fake docker client's state"},
		},
	}
	for _, row := range rows {
		recorder := &recordingReporter{}
		row.attempt(recorder)
		if len(recorder.messages) == 0 {
			t.Fatalf("%s: the reserved name was accepted, and it must be refused with messages naming %v", row.name, row.want)
		}
		refusal := strings.Join(recorder.messages, "; ")
		for _, want := range row.want {
			if !strings.Contains(refusal, want) {
				t.Fatalf("%s: the refusal is %q, and it must name %q", row.name, recorder.messages, want)
			}
		}
	}
	// The other direction: a name the fixture does not own is accepted, and a Marker value
	// the child writes resolves inside the record directory and nowhere a case file is read.
	fixture.fail = t
	fixture.Env("DSH_TEST_READY", Marker("manager-ready.json"))
	resolved := fixture.tokenPath(t, fixture.env["DSH_TEST_READY"], "the control's marker")
	if !strings.HasPrefix(resolved, suite.records+string(filepath.Separator)) {
		t.Fatalf("a marker resolved to %q, outside the record tree %q", resolved, suite.records)
	}
	if problem := absenceProblem(filepath.Join(fixture.root, "manager-ready.json")); problem != "" {
		t.Fatalf("a marker name is also a case file: %s", problem)
	}
}

// linkTarget is what the link a case path names points at, read from the link itself. A proof
// about what a link would have written outside must name the link's own target, not a second
// copy of the name: a proof that recomputes its subject proves nothing.
func linkTarget(t *testing.T, p casePath) string {
	t.Helper()
	target, err := os.Readlink(filepath.Join(p.fixture.resolvedRoot(t), p.text()))
	if err != nil {
		t.Fatalf("cannot read the link %s: %v", p.text(), err)
	}
	return target
}

// PersonaControl is the control that makes the fixture's own claim true: `every fixture
// call is recorded` is a fact this checks, not a sentence it repeats. Each persona in the
// registry is invoked once with a call it answers, built from paths the case verified it
// owns, and that call must exit with the status the answer has and leave exactly one event,
// the persona's own. `rm` was the counterexample twice: it exec'd the real program and
// recorded nothing, then recorded a call whose probe named a fixed path no case owned.
func PersonaControl(t *testing.T) {
	t.Helper()
	requirePersonaTablesAgree(t)
	// The grammar the rows are written in is exercised before the rows: a probe path that
	// escapes has to be refused, not merely unrepresentable.
	PathRefusalsControl(t)
	fixture := New(t, "persona-events")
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

// OwnerLinesControl is the control over the owner-line accessor: zero, one and two
// lines of each kind, a relative path, and a prefix that appears mid-line.
func OwnerLinesControl(t *testing.T) {
	t.Helper()
	rows := []struct {
		name     string
		output   string
		retained string
		owner    string
		problems []string
	}{
		{"none", "==> pinned @deepseek-ai/dsh@0.1.5-rc.2\n", "", "", nil},
		{"one-of-each", "recovery material retained at /a/b\nowner scratch retained at /c/d\n", "/a/b", "/c/d", nil},
		{"two-retained", "recovery material retained at /a/b\nrecovery material retained at /c/d\n", "", "",
			[]string{`two "recovery material retained at " lines must be refused`}},
		{"two-owners", "owner scratch retained at /a/b\nowner scratch retained at /c/d\n", "", "",
			[]string{`two "owner scratch retained at " lines must be refused`}},
		{"relative", "recovery material retained at a/b\n", "", "",
			[]string{"does not name an absolute directory"}},
		{"mid-line", "note: recovery material retained at /a/b\n", "", "", nil},
		{"cleanup", "owner scratch cleanup failed (directory not empty; /e/f left behind)\n", "", "", nil},
	}
	for _, row := range rows {
		report, problems := ownerLines(row.output)
		if row.name == "cleanup" {
			if len(report.cleanup) != 1 || !strings.Contains(report.cleanup[0], "/e/f left behind") {
				t.Fatalf("the cleanup line was not read: %+v", report)
			}
			continue
		}
		if len(row.problems) == 0 && (report.retained != row.retained || report.owner != row.owner) {
			t.Fatalf("%s: report %+v, want retained %q owner %q", row.name, report, row.retained, row.owner)
		}
		if len(problems) != len(row.problems) {
			t.Fatalf("%s: problems %v, want %v", row.name, problems, row.problems)
		}
		for index, want := range row.problems {
			if !strings.Contains(problems[index], want) {
				t.Fatalf("%s: problem %q, want %q", row.name, problems[index], want)
			}
		}
	}
}

// ScratchControl is the control over the two scratch readers: a log that names no scratch
// is refused, two scratches are two entries, one named twice is one, the entries are
// absolute, and a scratch that survived is named.
func ScratchControl(t *testing.T) {
	t.Helper()
	fixture := New(t, "scratch-control")
	publication := eventlog.Event{Kind: eventlog.KindAVMPin, Value: json.RawMessage(`["dsh-upgrade --project /nowhere"]`)}
	if problems := scratchProblems(t, []eventlog.Event{publication}, "/nowhere"); len(problems) != 1 ||
		!strings.Contains(problems[0], "named no scratch directory") {
		t.Fatalf("a log without a scratch was accepted: %v", problems)
	}
	// The survival direction is exercised over an absolute scratch under a temporary
	// root, in exactly the shape a row passes: a directory that exists, named by an event
	// as a full path. A control built from a relative name would pass while measuring
	// nothing -- which is the defect this accessor had.
	root := fixture.root
	named := eventlog.Event{Kind: eventlog.KindPNPM, Value: json.RawMessage(
		`{"args": [], "cwd": "` + root + `/dsh-upgrade.7", "env": {}}`)}
	// Gone.
	if problems := scratchProblems(t, []eventlog.Event{named}, root); len(problems) != 0 {
		t.Fatalf("a scratch that is gone must read as gone: %v", problems)
	}
	// Survived.
	survivor := filepath.Join(root, "dsh-upgrade.7")
	if err := os.MkdirAll(survivor, 0o755); err != nil {
		t.Fatalf("cannot create the control's scratch: %v", err)
	}
	problems := scratchProblems(t, []eventlog.Event{named}, root)
	if len(problems) != 1 || !strings.Contains(problems[0], "survived") ||
		!strings.Contains(problems[0], survivor) {
		t.Fatalf("a surviving scratch was accepted, or the path is not the run's: %v", problems)
	}
	// Two entries for two scratches, one entry for one named twice, and the entries
	// are absolute: a dedupe by basename, or a relative entry, is the defect this
	// accessor had.
	other := eventlog.Event{Kind: eventlog.KindPNPM, Value: json.RawMessage(
		`{"args": [], "cwd": "` + root + `/dsh-upgrade.8", "env": {}}`)}
	if got := observedScratch(t, []eventlog.Event{named, other}, root); len(got) != 2 {
		t.Fatalf("two scratches are %d entries, want two: %v", len(got), got)
	}
	if got := observedScratch(t, []eventlog.Event{named, named}, root); len(got) != 1 {
		t.Fatalf("one scratch named twice is %d entries, want one: %v", len(got), got)
	}
	for _, path := range observedScratch(t, []eventlog.Event{named}, root) {
		if !filepath.IsAbs(path) || path != survivor {
			t.Fatalf("the entry is %q, want the absolute %q", path, survivor)
		}
	}
}

// ConfinementControl is the OS exec boundary, measured from both sides.
//
// The claim the confined rows make is that a child started by absolute path is prevented.
// That claim is only a measurement if the mutant is known to be live, so every leg here
// runs its mutant twice: unconfined (the witness appears, and the refusal is reached with
// the mutant invisible) and confined (the witness does not appear, and the row reddens with
// the mutant's own program named in the failure). A mutation that cannot run proves nothing
// when confinement refuses it, and a launcher that starts nothing would otherwise read as a
// boundary -- which is why ProbeConfinement also requires the confined script's nonce.
//
// The declared limits, the unrecorded allowance and the unconfined invisibility are
// witnessed here too, from both sides, because each is data whose direction can stop being
// true: see declaredLimits, unrecordedAllowances and unconfinedInvisibilities. The
// allowance's own blind spots are read before the mutants, because they are properties of
// the composition the roster just fixed: the interpreter the allowance must permit and no
// event records, and the `bash` name that is recorded instead (#333). A mutant legs a
// boundary whose composition is already in question.
func ConfinementControl(t *testing.T) {
	t.Helper()
	fixture := New(t, "confinement")
	fixture.requireAllowanceRoster(t)
	fixture.controlUnrecordedAllowances(t)
	fixture.controlRecordedBash(t)
	fixture.controlMutants(t)
	fixture.controlDeclaredLimits(t)
	fixture.controlUnconfinedInvisibilities(t)
}

// mutationAnchor is the line the control's mutants are inserted before: the entry point's
// hand-over to the writer, after every check the script makes itself.
const mutationAnchor = `exec "$avm_pin" dsh-upgrade --project "$dir" "$@"`

// mutateSubject injects one line into the case's own copy of the entry point. The
// repository's reviewed bytes are read and only the case tree is rewritten: the pinned
// directory never carries a program, and no row can call this. The anchor must occur
// exactly once, so a mutant that silently landed nowhere reddens instead of passing.
func (f *Case) mutateSubject(line string) {
	f.t.Helper()
	body := harness.ReadFile(f.t, filepath.Join(harness.Repository(f.t), "images/tools/dsh/upgrade-dsh.sh"))
	if count := strings.Count(string(body), mutationAnchor); count != 1 {
		f.t.Fatalf("the mutation did not apply: the anchor %q occurs %d times in the entry point", mutationAnchor, count)
		return
	}
	mutated := strings.Replace(string(body), mutationAnchor, f.mutationLine(line)+"\n"+mutationAnchor, 1)
	f.write(f.t, f.own(f.t, "images/tools/dsh/upgrade-dsh.sh", beingCreated), []byte(mutated))
}

// mutationLine resolves the record-relative witness a mutant names. Marker carries a token
// rather than a path, and this is the one place a mutant's witness becomes one, resolved by
// the same record rule the fixture reads markers through.
func (f *Case) mutationLine(line string) string {
	f.t.Helper()
	for {
		at := strings.Index(line, RecordToken)
		if at < 0 {
			return line
		}
		rest := line[at+len(RecordToken):]
		word := rest
		if end := strings.IndexAny(rest, " \t;|&"); end >= 0 {
			word = rest[:end]
		}
		resolved, problem := f.resolveRecord(strings.TrimPrefix(word, "/"))
		if problem != "" {
			f.t.Fatalf("the mutant's witness will not resolve: %s", problem)
			return line
		}
		line = line[:at] + resolved + rest[len(word):]
	}
}

// requireAllowanceRoster requires the allowance a refused run gets to be exactly the three
// identities it needs, derived from the same values the run uses: the interpreter the call
// is started with, the fixture binary and the writer. A fourth entry would be a program
// nobody reviewed for the confined rows. Since #333 `dirname` and the host `bash` are in
// none of them: the product starts no host tool by name before the hand-over, and `bash` by
// name is the fixture binary itself.
func (f *Case) requireAllowanceRoster(t *testing.T) {
	t.Helper()
	spec, argv := f.spec(f.Call().Args("--pnpm", "12.0.0"))
	allowance := f.refusedRunAllowance(argv, spec.Dir)
	// The premise of the three identities below: the run starts the declared interpreter.
	// Without this, dropping entryInterpreter from the allowance or changing the argv the
	// run starts with would redden the unrecorded-allowance leg with "the allowance
	// changed" instead of naming the program the run actually starts.
	if argv[0] != entryInterpreter {
		t.Fatalf("the refused run starts %s, not the declared interpreter %s", argv[0], entryInterpreter)
	}
	var want []string
	paths := []string{argv[0], filepath.Join(f.tools, "upgrade-tools"), suite.writer}
	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("the allowance's expected identity %s does not resolve: %v", path, err)
		}
		want = append(want, path+" -> "+resolved)
	}
	var got []string
	for _, executable := range allowance.Executables {
		got = append(got, executable.Identity())
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the refused run's allowance is\n%s\nwant exactly the three identities\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if strings.Join(allowance.Writable, "\n") != strings.Join([]string{f.root, f.records}, "\n") {
		t.Fatalf("the refused run's writable paths are %v, want the case root and its records", allowance.Writable)
	}
	if len(allowance.Present) != 1 || allowance.Present[0] != spec.Dir {
		t.Fatalf("the refused run's present directories are %v, want exactly its working directory %s", allowance.Present, spec.Dir)
	}
}

// controlMutants is the issue's three mutants (#288): an absolute program, an absolute
// program that writes, and a host tool reached through the closed PATH. Each row names the
// program the confined failure must name, so a row that reddened for another reason does
// not pass.
func (f *Case) controlMutants(t *testing.T) {
	t.Helper()
	rows := []struct {
		name    string
		mutant  string
		program string
		witness string
	}{
		{"true", "/usr/bin/true", "/usr/bin/true", ""},
		{"absolute", "/usr/bin/touch " + Marker("escaped-absolute"), "/usr/bin/touch", "escaped-absolute"},
		{"linked", "touch " + Marker("escaped-linked"), "touch", "escaped-linked"},
	}
	for _, row := range rows {
		f.clearWitness(t, row.witness)
		f.mutateSubject(row.mutant)
		out := f.Run(f.Call().Args("--pnpm", "12.0.0"))
		unconfined := &recordingReporter{}
		f.pnpm12Refusal(unconfined, out)
		if len(unconfined.messages) != 0 {
			t.Fatalf("%s: the unconfined run must reach the pnpm12 refusal with the mutant invisible, and the row reported %v\n%s",
				row.name, unconfined.messages, out.Output())
		}
		if row.witness != "" && !f.recordPresent(t, row.witness) {
			t.Fatalf("%s: the mutant is not live on this host, so preventing it would prove nothing: %s was not written\n%s",
				row.name, row.witness, out.Output())
		}

		f.clearWitness(t, row.witness)
		f.mutateSubject(row.mutant)
		out = f.Run(f.Call().Args("--pnpm", "12.0.0").Confined())
		confined := &recordingReporter{}
		f.pnpm12Refusal(confined, out)
		f.requireOnlyEntryPointEvents(confined, out)
		if len(confined.messages) == 0 {
			t.Fatalf("%s: the confined run passed the pnpm12 row with %q in the subject, so confinement is not a boundary",
				row.name, row.mutant)
		}
		if refusal := strings.Join(confined.messages, "; "); !strings.Contains(refusal, row.program) {
			t.Fatalf("%s: the confined failure %q does not name %s, so it reddened for a reason that is not the exec",
				row.name, refusal, row.program)
		}
		if row.witness != "" && f.recordPresent(t, row.witness) {
			t.Fatalf("%s: the confined run wrote the witness %s, so the exec was not denied", row.name, row.witness)
		}
	}
}

// limitLeg is one declared limit's mutant at one boundary: what the declared claim said,
// and whether the mutant's own child got to write its witness.
type limitLeg struct {
	messages []string
	witness  bool
}

// controlDeclaredLimits witnesses every entry in declaredLimits from both sides: the mutant
// is live where the claim is read (and the claim stays green, so the limit is real), and it
// is prevented beyond that boundary while the claim still cannot be read there. A leg whose
// answer contradicts claimHolds reddens: the declaration is over.
func (f *Case) controlDeclaredLimits(t *testing.T) {
	t.Helper()
	for _, limit := range declaredLimits {
		unconfined := f.limitLeg(t, limit, false)
		confined := f.limitLeg(t, limit, true)
		if !unconfined.witness {
			t.Fatalf("%s: the declared limit's mutant %q is not live unconfined, so the limit measures nothing: %s was not written",
				limit.claim, limit.mutant, limit.witness)
		}
		if confined.witness {
			t.Fatalf("%s: the confined run wrote the witness %s, so confinement did not prevent the mutant", limit.claim, limit.witness)
		}
		declared, other := unconfined, confined
		if limit.confined {
			declared, other = confined, unconfined
		}
		holds := len(declared.messages) == 0
		if holds != limit.claimHolds {
			t.Fatalf("the declared limit on %s no longer holds over the %s run: the claim %s, and declaredLimits says claimHolds=%t (%s); delete the entry and strengthen the claim",
				limit.claim, boundaryWord(limit.confined), passWord(holds), limit.claimHolds, limit.reason)
		}
		// The claim is unreadable at the other boundary, and the refusal there is the
		// premise, not an accident: the declaration names the boundary it is about.
		premise := "the no-child claim is read only over a confined run"
		if !limit.confined {
			premise = "the declaration is over"
		}
		if refusal := strings.Join(other.messages, "; "); !strings.Contains(refusal, premise) {
			t.Fatalf("%s: over the %s run the claim must be refused naming %q, and it reported %q",
				limit.claim, boundaryWord(!limit.confined), premise, refusal)
		}
	}
}

// limitLeg runs one declared limit's mutant at one boundary and returns the declared
// claim's answer and whether the mutant's witness survived.
func (f *Case) limitLeg(t *testing.T, limit declaredLimit, confined bool) limitLeg {
	t.Helper()
	f.clearWitness(t, limit.witness)
	f.mutateSubject(limit.mutant)
	call := f.Call().Args("--pnpm", "12.0.0")
	if confined {
		call = call.Confined()
	}
	out := f.Run(call)
	recorder := &recordingReporter{}
	f.pnpm12Refusal(recorder, out)
	switch limit.claim {
	case "RequireNoDockerChild":
		f.requireNoDockerChild(recorder, out)
	case "RequireOnlyEntryPointEvents":
		f.requireOnlyEntryPointEvents(recorder, out)
	default:
		t.Fatalf("the declared limit names the claim %q, which this control cannot read, so the declaration is unchecked", limit.claim)
	}
	return limitLeg{messages: recorder.messages, witness: f.recordPresent(t, limit.witness)}
}

// controlUnconfinedInvisibilities witnesses every entry in unconfinedInvisibilities from
// both sides, over the same measuring run the other declarations use: unconfined, the
// mutant writes its witness while the declared claim reports nothing (the child ran and the
// log cannot hold it), and confined, the mutant writes nothing -- the boundary prevented it
// -- while the claim still reports nothing, so the first leg's silence is the absence of a
// boundary and not a mutant that never ran. A mutant that is dead unconfined proves nothing,
// and a claim that reports it there is a blind spot the suite has closed: the declaration
// is then to delete, not to weaken.
func (f *Case) controlUnconfinedInvisibilities(t *testing.T) {
	t.Helper()
	for _, invisibility := range unconfinedInvisibilities {
		unconfined := f.invisibilityLeg(t, invisibility, false)
		confined := f.invisibilityLeg(t, invisibility, true)
		if !unconfined.witness {
			t.Fatalf("%s: the mutant %q is not live unconfined, so its invisibility proves nothing: %s was not written\n%s",
				invisibility.claim, invisibility.mutant, invisibility.witness, unconfined.output)
		}
		if refusal := strings.Join(unconfined.messages, "; "); len(unconfined.messages) != 0 {
			t.Fatalf("%s: over the unconfined run the claim must report nothing while the mutant %q is live and unrecorded beside it, and it reported %q: the blind spot this declaration names has closed -- delete the entry and read the claim (%s)",
				invisibility.claim, invisibility.mutant, refusal, invisibility.reason)
		}
		if confined.witness {
			t.Fatalf("%s: the confined run wrote the witness %s, so the boundary did not prevent the mutant and the unconfined leg above measured nothing: %s\n%s",
				invisibility.claim, invisibility.witness, invisibility.reason, confined.output)
		}
		if refusal := strings.Join(confined.messages, "; "); len(confined.messages) != 0 {
			t.Fatalf("%s: over the confined run the claim must still report nothing, and it reported %q",
				invisibility.claim, refusal)
		}
	}
}

// invisibilityLeg runs one declaration's mutant at one boundary and returns the declared
// claim's answer, whether the mutant's own child wrote its witness, and the run's output,
// because an absent witness is a failure a reader has to be able to see the reason for.
// The premise is the claim's own: the mutant runs before the hand-over, so a run that never
// reached the entry point would be reddened by the claim rather than read as "nothing ran
// before it".
func (f *Case) invisibilityLeg(t *testing.T, invisibility unconfinedInvisibility, confined bool) declarationLeg {
	t.Helper()
	f.clearWitness(t, invisibility.witness)
	f.mutateSubject(invisibility.mutant)
	call := f.Call().Args("--pnpm", "12.0.0")
	if confined {
		call = call.Confined()
	}
	out := f.Run(call)
	// The premise in its own recorder: a measuring run that did not reach the refusal is a
	// failure of the measurement, and reading it as "the claim reported something" would
	// diagnose a closed blind spot over a run that never happened.
	premise := &recordingReporter{}
	f.pnpm12Refusal(premise, out)
	if len(premise.messages) != 0 {
		t.Fatalf("the measuring run for %s did not reach the pnpm12 refusal, so the declaration is unread: %v\n%s",
			invisibility.claim, premise.messages, out.Output())
	}
	recorder := &recordingReporter{}
	switch invisibility.claim {
	case "RequireFirstEventIsEntryPoint":
		f.requireFirstEventIsEntryPoint(recorder, "the limit's run", out)
	default:
		t.Fatalf("the unconfined invisibility names the claim %q, which this control cannot read, so the declaration is unchecked", invisibility.claim)
	}
	return declarationLeg{messages: recorder.messages, witness: f.recordPresent(t, invisibility.witness), output: out.Output()}
}

// declarationLeg is one boundary's reading of one declaration: what the declared claim
// reported, whether the mutant's own child got to write its witness, and the run's own
// output, because an absent witness is a failure a reader has to be able to see the reason
// for ("Operation not permitted" versus "command not found").
type declarationLeg struct {
	messages []string
	witness  bool
	output   string
}

// controlUnrecordedAllowances witnesses every entry in unrecordedAllowances from both
// sides: unconfined, the mutant is live and the claim cannot be read there; confined, the
// mutant's witness is *written* and the claim still reports nothing. That last reading is
// the declaration -- permitted, live and invisible -- and the witness is what makes it a
// measurement: a leg where the mechanism starts preventing the tool reddens saying the
// allowance changed, because a shrunken allowance makes this declaration stale rather than
// true.
//
// The register is also not allowed to be silent about the allowance's own unrecorded
// program: the legs below witness a declaration, so a deleted declaration would leave the
// residual undeclared and everything above green -- the defect #333 is about. The premise is
// read before the legs, because it is about the register rather than about a boundary.
func (f *Case) controlUnrecordedAllowances(t *testing.T) {
	t.Helper()
	declaredInterpreter := false
	for _, allowance := range unrecordedAllowances {
		for _, tool := range allowance.tools {
			if tool == entryInterpreter {
				declaredInterpreter = true
			}
		}
	}
	if !declaredInterpreter {
		t.Fatalf("the refused allowance starts the entry interpreter %s and no unrecordedAllowance declares it, so a child started by its absolute path is permitted and invisible while the register says nothing: the declaration is what keeps the narrowing visible",
			entryInterpreter)
	}
	answered := map[string]bool{}
	for _, name := range fixtureNames {
		answered[name] = true
	}
	for _, allowance := range unrecordedAllowances {
		if !allowance.confined {
			t.Fatalf("%s: the unrecorded allowance on %v is declared over the unconfined run, where every program is permitted: the declaration is about the confined boundary",
				allowance.claim, allowance.tools)
		}
		// The tools are unrecorded because the fixture answers none of them. A name that
		// became a persona would record its call, and this declaration would be over.
		for _, tool := range allowance.tools {
			if answered[tool] {
				t.Fatalf("%s: the allowed program %q is a name the fixture answers, so the claim sees a child started through it: the declaration is over -- delete the entry and read the claim",
					allowance.claim, tool)
			}
		}
		unconfined := f.unrecordedLeg(t, allowance, false)
		confined := f.unrecordedLeg(t, allowance, true)
		if !unconfined.witness {
			t.Fatalf("%s: the mutant %q is not live unconfined, so permitting it confined would prove nothing: %s was not written",
				allowance.claim, allowance.mutant, allowance.witness)
		}
		// The claim is unreadable at the other boundary, and the refusal there is the
		// premise, not an accident: the declaration names the boundary it is about.
		premise := "the no-child claim is read only over a confined run"
		if refusal := strings.Join(unconfined.messages, "; "); !strings.Contains(refusal, premise) {
			t.Fatalf("%s: over the unconfined run the claim must be refused naming %q, and it reported %q",
				allowance.claim, premise, refusal)
		}
		if !confined.witness {
			t.Fatalf("%s: the confined run did not write the witness %s, so the allowance no longer permits a child through %v: the allowance changed and this declaration must be revisited\n%s",
				allowance.claim, allowance.witness, allowance.tools, confined.output)
		}
		if refusal := strings.Join(confined.messages, "; "); len(confined.messages) != 0 {
			t.Fatalf("%s: over the confined run the claim must report nothing while a child started through the allowed, unrecorded %v is live beside it, and it reported %q: the declaration is over -- delete the entry and read the claim (%s)",
				allowance.claim, allowance.tools, refusal, allowance.reason)
		}
		// Last, because it is the coherence of the declaration rather than a reading of
		// the boundary: a mutant that starts something the declaration does not name can
		// still be permitted, and then the legs above would pass over a declaration that
		// witnesses the wrong tool.
		f.requireMutantStartsDeclaredTool(t, allowance)
	}
}

// controlRecordedBash is #333's bar: a child started through `bash` by name is a recorded
// event, so the no-child claim reddens naming it rather than a declaration saying the
// boundary permits what the claim cannot see. The mutant is the issue's own, and the event it
// must find is the persona's record of exactly the argv the product passed -- a persona that
// shifted or dropped an argument would be a different program passing the claim.
//
// Whether the persona's onward exec then runs is the host's, and it is read rather than
// assumed: the host's bash is permitted under confinement exactly when it is the same file
// as the interpreter. On a host where it is what the interpreter is (Linux, `/bin` linked to
// `usr/bin`), the exec runs and writes the witness; where it is a different file (this Mac,
// Homebrew bash), the exec is denied and the witness is absent. Both outcomes are the same
// rule, and this leg compares the witness with the file identity it measured rather than
// with either expectation.
func (f *Case) controlRecordedBash(t *testing.T) {
	t.Helper()
	const witness = "escaped-builtin"
	mutant := "bash -c 'printf x > " + Marker(witness) + "'"
	resolved, problem := f.resolveRecord(witness)
	if problem != "" {
		t.Fatalf("%s", problem)
		return
	}

	// The mutant has to be live where no boundary is read: a confined leg alone would not
	// tell a recorded call from a call that never happened.
	f.clearWitness(t, witness)
	f.mutateSubject(mutant)
	out := f.Run(f.Call().Args("--pnpm", "12.0.0"))
	live := &recordingReporter{}
	f.pnpm12Refusal(live, out)
	if len(live.messages) != 0 {
		t.Fatalf("bash: the unconfined run must reach the pnpm12 refusal with the mutant live, and it reported %v\n%s",
			live.messages, out.Output())
	}
	if !f.recordPresent(t, witness) {
		t.Fatalf("bash: the mutant %q is not live unconfined, so recording it would prove nothing: %s was not written\n%s",
			mutant, witness, out.Output())
	}

	f.clearWitness(t, witness)
	f.mutateSubject(mutant)
	out = f.Run(f.Call().Args("--pnpm", "12.0.0").Confined())
	// The full argv, per #292's rule: a prefix match would accept a persona that recorded
	// the name and handed the host shell something else.
	want := []string{"-c", "printf x > " + resolved}
	recorded := -1
	for index, event := range out.events {
		if event.Kind != eventlog.KindBash {
			continue
		}
		var argv []string
		if err := json.Unmarshal(event.Value, &argv); err != nil {
			continue
		}
		if slices.Equal(argv, want) {
			recorded = index
			break
		}
	}
	if recorded < 0 {
		t.Fatalf("bash: the confined run recorded no bash event with the mutant's argv %q, so the call by name was not recorded: events %s\n%s",
			want, eventList(out.events), out.Output())
		return
	}
	named := string(out.events[recorded].Kind) + " " + string(out.events[recorded].Value)

	// The claim itself, not a reading of the log: what #333 asks for is that the row reddens
	// and that its failure names the recorded exec.
	recorder := &recordingReporter{}
	f.requireOnlyEntryPointEvents(recorder, out)
	if len(recorder.messages) == 0 {
		t.Fatalf("RequireOnlyEntryPointEvents: the confined run recorded %s and the claim reported nothing, so a child started through bash is invisible to it\n%s",
			named, out.Output())
	}
	if refusal := strings.Join(recorder.messages, "; "); !strings.Contains(refusal, named) {
		t.Fatalf("RequireOnlyEntryPointEvents: the confined failure %q does not name the recorded exec %s, so it reddened for a reason that is not the call\n%s",
			refusal, named, out.Output())
	}

	// The onward exec, read against file identity rather than against a host assumption.
	shell, err := os.Stat(suite.bash)
	if err != nil {
		t.Fatalf("cannot stat the host bash %s: %v", suite.bash, err)
		return
	}
	interpreter, err := os.Stat(entryInterpreter)
	if err != nil {
		t.Fatalf("cannot stat the entry interpreter %s: %v", entryInterpreter, err)
		return
	}
	permitted := os.SameFile(shell, interpreter)
	if f.recordPresent(t, witness) != permitted {
		identity, outcome := "is a different file from", "denied, so the witness must be absent"
		if permitted {
			identity, outcome = "is the same file as", "permitted, so the witness must be written"
		}
		t.Fatalf("bash: the host's bash %s %s the entry interpreter %s, so the persona's onward exec is %s under confinement, and the witness %s says otherwise\n%s",
			suite.bash, identity, entryInterpreter, outcome, witness, out.Output())
	}
}

// requireMutantStartsDeclaredTool refuses a declaration whose mutant's program is not one of
// the tools it declares, so the leg cannot witness a tool the declaration does not name.
func (f *Case) requireMutantStartsDeclaredTool(t *testing.T, allowance unrecordedAllowance) {
	t.Helper()
	program := ""
	if fields := strings.Fields(allowance.mutant); len(fields) > 0 {
		program = fields[0]
	}
	for _, tool := range allowance.tools {
		if program == tool {
			return
		}
	}
	t.Fatalf("%s: the mutant runs %q, which is not one of the declared tools %v, so the leg would not witness what the declaration says: the declaration must name the tool it starts",
		allowance.claim, program, allowance.tools)
}

// unrecordedLeg runs one declaration's mutant at one boundary and returns the declared
// claim's answer, whether the mutant's own child wrote its witness, and the run's output.
// The premise is the claim's own: RequireOnlyEntryPointEvents requires the entry point's
// event, so a run that never reached the hand-over fails there rather than passing as "no
// child".
func (f *Case) unrecordedLeg(t *testing.T, allowance unrecordedAllowance, confined bool) declarationLeg {
	t.Helper()
	f.clearWitness(t, allowance.witness)
	f.mutateSubject(allowance.mutant)
	call := f.Call().Args("--pnpm", "12.0.0")
	if confined {
		call = call.Confined()
	}
	out := f.Run(call)
	recorder := &recordingReporter{}
	f.requireOnlyEntryPointEvents(recorder, out)
	return declarationLeg{messages: recorder.messages, witness: f.recordPresent(t, allowance.witness), output: out.Output()}
}

// pnpm12Refusal is the pnpm12 row's assertions without its no-child claim: the refusal
// happened, the entry point was invoked, and the fake state is clean. The no-child claim is
// asked separately, because a boundary is what makes it readable.
func (f *Case) pnpm12Refusal(r reporter, out Outcome) {
	r.Helper()
	if out.Status() != 1 {
		r.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
	}
	if !strings.Contains(out.Output(), "--pnpm must equal the reviewed base pin") {
		r.Fatalf("the output does not carry %q\n%s", "--pnpm must equal the reviewed base pin", out.Output())
	}
	f.requireEntryPointRecorded(r, out)
	f.requireCleanWith(r)
}

// recordPresent reports whether a child-written record file is there, refusing every error
// but absence: a permission error read as "gone" would make an absent witness believe
// itself.
func (f *Case) recordPresent(t *testing.T, name string) bool {
	t.Helper()
	path, problem := f.resolveRecord(name)
	if problem != "" {
		t.Fatalf("%s", problem)
		return false
	}
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true
	case errors.Is(err, fs.ErrNotExist):
		return false
	default:
		t.Fatalf("cannot inspect the record %s: %v", name, err)
		return false
	}
}

// clearWitness removes a witness a previous leg wrote, so the next leg's absence is a
// measurement of that leg.
func (f *Case) clearWitness(t *testing.T, name string) {
	t.Helper()
	if name == "" {
		return
	}
	path, problem := f.resolveRecord(name)
	if problem != "" {
		t.Fatalf("%s", problem)
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("cannot clear the witness %s: %v", name, err)
	}
}

func boundaryWord(confined bool) string {
	if confined {
		return "confined"
	}
	return "unconfined"
}

func passWord(passes bool) string {
	if passes {
		return "passes"
	}
	return "fails"
}
