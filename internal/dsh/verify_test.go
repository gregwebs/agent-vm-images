package dsh

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestVerifyRefusesAProductionFixtureChildEnvironment is the gate's own half of the
// seam the probe states: a production capability refuses the fixture child environment
// rather than ignoring it, and it does so as soon as the capability is known. The
// fixture prefix here has no manifest, so a check placed any later would report that
// instead -- and the same invocation under a fixture capability does report it, which
// is what keeps the production row from passing on a refusal of everything.
func TestVerifyRefusesAProductionFixtureChildEnvironment(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		production bool
		want       string
	}{
		{"production", true, "production runtime does not accept a fixture child environment"},
		{"fixture", false, "selects no dsh version"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			source, contract, prefix := stagingGateProject(t, testCase.production)
			err := Verify(context.Background(), VerifyOptions{
				Source:          source,
				Contract:        contract,
				Prefix:          prefix,
				Command:         filepath.Join(prefix, "bin", "dsh"),
				StatusDir:       filepath.Join(prefix, "status"),
				FixtureChildEnv: []string{"DSH_WEB_FIXTURE_CASE=valid"},
				Out:             io.Discard,
				Err:             io.Discard,
			})
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("Verify = %v, want a refusal containing %q", err, testCase.want)
			}
			var refusal *Refusal
			if !errors.As(err, &refusal) || statusOf(err) != 1 {
				t.Fatalf("Verify = %v, want a refusal (status 1)", err)
			}
		})
	}
}

// stagingGateProject builds the smallest thing this gate authorizes against: the two
// helpers it looks for, an executable composed helper directory, and a `python3` that
// answers the shared project module's guard and authorize verbs. No host interpreter
// and no reviewed module takes part, so a failure here is about the gate's own order.
func stagingGateProject(t *testing.T, production bool) (source, contract, prefix string) {
	t.Helper()
	root := t.TempDir()
	prefix = filepath.Join(root, "prefix")
	source = filepath.Join(root, "source")
	contract = filepath.Join(root, "contract")
	pin := filepath.Join(root, "pin.json")
	for _, directory := range []string{prefix, source, contract} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(pin, []byte(`{"version":"11.7.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, helper := range []string{filepath.Join(source, "project.py"),
		filepath.Join(source, "check-runtime.mjs")} {
		if err := os.WriteFile(helper, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(contract, "recipe-contract"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	// The verbs the gate reaches before the seam: guard authorizes the environment and
	// authorize names the capability. Everything after the seam is a child program, so
	// the stub answers no further verb and a later check cannot pass by accident.
	stub := `#!/bin/sh
case "$2" in
guard) exit 0 ;;
authorize)
    printf '{"prefix":"%s","root":"/fixture","basePin":"%s","production":%s,"consumer":"dsh"}\n' \
        "$3" "$DSH_STUB_PIN" "$DSH_STUB_PRODUCTION"
    ;;
*) exit 1 ;;
esac
`
	interpreter := t.TempDir()
	if err := os.WriteFile(filepath.Join(interpreter, "python3"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", interpreter+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DSH_STUB_PIN", pin)
	t.Setenv("DSH_STUB_PRODUCTION", map[bool]string{true: "true", false: "false"}[production])
	for _, key := range []string{"NODE_OPTIONS", "NODE_PATH", "BUN_OPTIONS"} {
		t.Setenv(key, "")
	}
	return source, contract, prefix
}
