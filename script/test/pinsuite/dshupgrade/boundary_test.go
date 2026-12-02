package dshupgrade

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// requireClosedPath is the case's PATH boundary, proved rather than assumed.
//
// The PATH a case hands its children has exactly one element, the case's own bin
// directory. Every name the fixture answers and every host program the suite needs is
// installed there; a name that is in neither is *not found* rather than "the host's".
// That is the property: an open PATH let a host `npx` run four times, once on a leg
// that asserts no child started, and no list named it because the list only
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
	for _, name := range fixtureNames {
		resolved, err := exec.LookPath(filepath.Join(fixture.tools, name))
		if err != nil {
			t.Fatalf("the fixture name %s is not installed in %s: %v", name, fixture.tools, err)
		}
		if filepath.Dir(resolved) != fixture.tools {
			t.Fatalf("the fixture name %s resolves to %s, outside the case's bin directory", name, resolved)
		}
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
		problems := dockerStateProblems([]byte(row.body))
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
