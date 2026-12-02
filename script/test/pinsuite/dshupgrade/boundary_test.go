package dshupgrade

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// requireEveryPersonaRecorded is the control that makes the fixture's own claim true:
// `every fixture call is recorded` (fixture.go's header) is a fact this checks, not a
// sentence it repeats. Each persona in the registry is invoked once with a trivial
// argv and must write at least one event -- a violation counts, because a refused call
// is still a recorded call. `rm` was the counterexample: it exec'd the real program
// and recorded nothing, so a fixture-mediated `rm` before a refusal was invisible.
// personaKind is the event kind each persona writes when its call is answered. A
// violation is an event too, so the control also requires the kind: removing a persona's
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

// personaProbe is an argv each persona answers with its own recorder. A probe that the
// persona refuses is not the claim being checked: "every fixture call is recorded" is
// about the calls the fixture *answers*.
var personaProbe = map[string][]string{
	"pnpm-fixture": {"--version"},
	"npm":          {"view", "@deepseek-ai/dsh", "dist-tags", "versions", "--json"},
	"go":           {"version", "/x/go1.27.3"},
	"git":          {"status"},
	"cp":           {"a", "b"},
	"rm":           {"-f", "/tmp/nonexistent-267"},
	"docker":       {"context", "show"},
	"python3":      {"-c", "pass"},
	"avm-pin":      {"--help"},
	"recipe-build": {"--help"},
}

func requireEveryPersonaRecorded(t *testing.T) {
	t.Helper()
	fixture := newCase(t, "persona-events")
	for _, persona := range fixturenames.Personas {
		harness.WriteFile(t, fixture.log, nil)
		probe, known := personaProbe[persona]
		if !known {
			t.Fatalf("the persona %s has no probe, so the claim it records is unchecked", persona)
		}
		harness.Run(t, harness.Spec{
			Argv:  append([]string{filepath.Join(fixture.tools, persona)}, probe...),
			Dir:   fixture.root,
			Env:   fixture.env,
			Clean: true,
		})
		log, err := eventlog.Read(fixture.log)
		if err != nil {
			t.Fatalf("%s: the fixture's log is unreadable: %v", persona, err)
		}
		if len(log.Events) == 0 {
			t.Fatalf("the persona %s recorded nothing: a fixture-mediated call that leaves no event is invisible to every row", persona)
		}
		want := personaKind[persona]
		if got := log.Events[0].Kind; got != want {
			t.Fatalf("the persona %s recorded a %q event (%s), want %q: the trivial probe must exercise the persona's own recorder, not its refusal",
				persona, got, string(log.Events[0].Value), want)
		}
	}
}
