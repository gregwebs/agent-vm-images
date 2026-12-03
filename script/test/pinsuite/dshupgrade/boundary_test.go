package dshupgrade

import (
	"errors"
	"fmt"
	"io/fs"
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

// personaCall is one call a persona answers: the directory it runs in, its argv, and
// the variables it needs on top of the case's own environment.
type personaCall struct {
	Dir  string
	Argv []string
	Env  map[string]string
}

// personaProbeRow is how one persona is asked a call it answers, what that call
// exits with, and what an answered call must have done to the case's files.
//
// Every argument that names a path is a path this case created, and the working
// directory is inside the case root, so a probe run on a shared host reaches nothing
// the case does not own. That rule is invisible in the table, which is why
// requireProbePathsOwned is a control over it.
type personaProbeRow struct {
	call func(t *testing.T, fixture *caseFixture) personaCall
	// status is what the answered call exits with. A discarded status left the old
	// npm, cp and docker probes green while each exited 1.
	status int
	// check is what the answered call must have done to the case's files, for the
	// probes that hand the work to the real program: their status alone does not tell
	// an answered call from a refusal. Nil where the status is the whole evidence.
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
			return personaCall{Dir: fixture.root, Argv: []string{"--version"}}
		},
	},
	// npm answers only in a directory whose package.json is private and beside two
	// empty configuration files, so the probe stages those in the case and runs there.
	// The row proves the dist-tags reply was answered and recorded; nothing about a
	// real npm, which this suite never runs.
	"npm": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			dir := probeDirectory(t, fixture, "npm")
			harness.WriteFile(t, filepath.Join(dir, "package.json"), []byte(`{"private": true}`))
			userConfig := filepath.Join(dir, "npmrc")
			harness.WriteFile(t, userConfig, nil)
			globalConfig := filepath.Join(dir, "npmrc-global")
			harness.WriteFile(t, globalConfig, nil)
			return personaCall{
				Dir:  dir,
				Argv: []string{"view", "@deepseek-ai/dsh", "dist-tags", "versions", "--json"},
				Env: map[string]string{
					"npm_config_registry":     "https://registry.npmjs.org/",
					"npm_config_userconfig":   userConfig,
					"npm_config_globalconfig": globalConfig,
				},
			}
		},
	},
	// go is asked its version of a binary the case created; the persona only prints the
	// argument. The row proves the version answer was recorded, not that anything was
	// compiled -- the fixture refuses a build by design.
	"go": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			binary := filepath.Join(probeDirectory(t, fixture, "go"), "consumer-binary")
			harness.WriteFile(t, binary, []byte("fixture consumer binary\n"))
			return personaCall{Dir: fixture.root, Argv: []string{"version", binary}}
		},
	},
	// git answers `status` with no output and no repository work: the row proves the
	// status role was recorded under the persona's own kind.
	"git": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{Dir: fixture.root, Argv: []string{"status"}}
		},
	},
	// cp records the pair and then becomes /bin/cp. The row proves the recorder fired
	// and the copy ran -- a source the case did not create would exit 1 -- and the
	// check reads the bytes back. It does not prove the product stages anything.
	"cp": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			dir := probeDirectory(t, fixture, "cp")
			source := filepath.Join(dir, "source.txt")
			harness.WriteFile(t, source, []byte(probeSource))
			return personaCall{Dir: fixture.root, Argv: []string{source, filepath.Join(dir, "destination.txt")}}
		},
		check: func(t *testing.T, fixture *caseFixture) {
			destination := filepath.Join(fixture.root, "persona-probe", "cp", "destination.txt")
			if copied := string(harness.ReadFile(t, destination)); copied != probeSource {
				t.Fatalf("the cp probe's destination holds %q, not the source %q it was asked to copy", copied, probeSource)
			}
		},
	},
	// rm records the invocation and then becomes /bin/rm, so the row proves the recorder
	// fired and the removal ran -- on a file the case created, never on a fixed path
	// outside it. `-f` exits 0 whether or not the path exists, which is why the check
	// requires the file gone rather than trusting the status.
	"rm": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			victim := filepath.Join(probeDirectory(t, fixture, "rm"), "scratch.txt")
			harness.WriteFile(t, victim, []byte(probeSource))
			return personaCall{Dir: fixture.root, Argv: []string{"-f", victim}}
		},
		check: func(t *testing.T, fixture *caseFixture) {
			victim := filepath.Join(fixture.root, "persona-probe", "rm", "scratch.txt")
			switch _, err := os.Lstat(victim); {
			case err == nil:
				t.Fatalf("the rm probe's file %s survived: the recorder fired and the removal did nothing", victim)
			case !errors.Is(err, fs.ErrNotExist):
				t.Fatalf("cannot tell whether the rm probe removed %s: %v", victim, err)
			}
		},
	},
	// docker records the call and hands over to the consumers' self-test fake, which
	// reads the case's own state file. The row proves the recorder fired and the
	// handover answered `context show`; it does not prove a daemon ran.
	"docker": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			harness.WriteFile(t, fixture.state, []byte(cleanDockerState))
			return personaCall{Dir: fixture.root, Argv: []string{"context", "show"}}
		},
	},
	// python3 records the call and hands over to the same self-test's fake python,
	// which execs the real interpreter for `-c pass`. The row proves the recorder fired
	// and the handover ran; it does not prove anything about the fake's oracle.
	"python3": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{Dir: fixture.root, Argv: []string{"-c", "pass"}}
		},
	},
	// avm-pin records the publication and becomes the fixture writer, which prints its
	// help and exits 0 for `--help`. The row proves the recorder fired and the writer
	// answered; it does not prove a pin was written.
	"avm-pin": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			return personaCall{Dir: fixture.root, Argv: []string{"--help"}}
		},
	},
	// recipe-build is handed the real adapter first -- that is how it knows what to run
	// -- and records the caller's arguments after it. The probe hands it a script the
	// case created, so the bash handover runs without a build: the row proves the
	// recorder and the handover, not the adapter.
	"recipe-build": {
		call: func(t *testing.T, fixture *caseFixture) personaCall {
			adapter := filepath.Join(probeDirectory(t, fixture, "recipe-build"), "adapter.sh")
			harness.WriteFile(t, adapter, []byte("#!/usr/bin/env bash\nset -euo pipefail\nprintf 'fixture adapter\\n'\n"))
			return personaCall{Dir: fixture.root, Argv: []string{adapter}}
		},
	},
}

// probeDirectory stages one probe's inputs inside the case and returns the directory.
func probeDirectory(t *testing.T, fixture *caseFixture, persona string) string {
	t.Helper()
	dir := filepath.Join(fixture.root, "persona-probe", persona)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("cannot create the %s probe's directory: %v", persona, err)
	}
	return dir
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

// requireProbePathsOwned is the control over the probe table: an argument that names a
// path may only name a path the case created. The rule cannot be read off the table, so
// it is measured -- `rm` carried a fixed path under /tmp that no case owned, and a
// real /bin/rm would have deleted whatever another process kept there, while `cp`
// carried two relative names resolved against whatever root it was started in.
func requireProbePathsOwned(t *testing.T, fixture *caseFixture) {
	t.Helper()
	root := fixture.root
	for _, persona := range fixturenames.Personas {
		call := personaProbe[persona].call(t, fixture)
		if call.Dir == "" || !insideCaseRoot(root, call.Dir) {
			t.Fatalf("the %s probe runs in %q, which is not a directory inside the case root %q", persona, call.Dir, root)
		}
		for _, argument := range call.Argv {
			if !pathShaped(argument) {
				continue
			}
			resolved := argument
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(call.Dir, resolved)
			}
			if !insideCaseRoot(root, resolved) {
				t.Fatalf("the %s probe carries %q, which resolves to %q outside the case root %q: a probe may only name a path the case created",
					persona, argument, resolved, root)
			}
		}
	}
}

// pathShaped reports whether a probe argument looks like a filesystem path rather than
// a flag or a bare word. A flag is not a path (the probes carry --version, -c and -f),
// and a bare word is a name the program resolves itself.
func pathShaped(argument string) bool {
	if argument == "" || strings.HasPrefix(argument, "-") {
		return false
	}
	return filepath.IsAbs(argument) || strings.ContainsRune(argument, filepath.Separator)
}

// insideCaseRoot reports whether a path resolves inside the case root. Cleaning is what
// makes a relative argument unable to walk out with "..".
func insideCaseRoot(root, path string) bool {
	resolved := filepath.Clean(path)
	if !filepath.IsAbs(resolved) {
		return false
	}
	return resolved == root || strings.HasPrefix(resolved, root+string(filepath.Separator))
}

// requireEveryPersonaRecorded is the control that makes the fixture's own claim true:
// `every fixture call is recorded` (fixture.go's header) is a fact this checks, not a
// sentence it repeats. Each persona in the registry is invoked once with a call it
// answers, and that call must exit with the status the answer has and leave exactly one
// event, the persona's own: a refused probe proves nothing about the calls the fixture
// answers, and a persona that records its own event and then a violation must redden
// rather than pass on its first event. `rm` was the counterexample twice: it exec'd the
// real program and recorded nothing, then recorded a call whose probe named a fixed path
// no case owned.
func requireEveryPersonaRecorded(t *testing.T) {
	t.Helper()
	requirePersonaTablesAgree(t)
	fixture := newCase(t, "persona-events")
	// The table is checked before any probe runs: a probe naming a path outside the case
	// would otherwise be run, not caught.
	requireProbePathsOwned(t, fixture)
	for _, persona := range fixturenames.Personas {
		harness.WriteFile(t, fixture.log, nil)
		row := personaProbe[persona]
		call := row.call(t, fixture)
		environment := make(map[string]string, len(fixture.env)+len(call.Env))
		for name, value := range fixture.env {
			environment[name] = value
		}
		for name, value := range call.Env {
			environment[name] = value
		}
		// The persona's behaviour must not depend on a knob in the developer's
		// environment: the case harness pins these, so the probe does too.
		environment["DSH_TEST_MODE"] = ""
		environment["AVM_FAKE_CASE"] = "positive"
		result := harness.Run(t, harness.Spec{
			Argv:  append([]string{filepath.Join(fixture.tools, persona)}, call.Argv...),
			Dir:   call.Dir,
			Env:   environment,
			Clean: true,
		})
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
		if len(log.Events) != 1 {
			t.Fatalf("the persona %s recorded %d events, want exactly one %q event: a persona that records its own call and then a violation must redden rather than pass on its first event",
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
