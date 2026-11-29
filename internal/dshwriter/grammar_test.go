package dshwriter

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGrammar is the argv table: the wrapper's `--project`, then VERSION, --pnpm at
// most once, one Cordis option, and an option-looking value refused. Each case names
// the rule it holds; the shell oracle's statuses were 0 (help), 2 (usage).
func TestGrammar(t *testing.T) {
	for _, vector := range []struct {
		name string
		args []string
		want Arguments
		err  error
	}{
		{name: "empty", args: []string{"--project", "/checkout/images/tools/dsh"}},
		{name: "version", args: []string{"--project", "/d", "1.2.3"},
			want: Arguments{Version: "1.2.3"}},
		{name: "tag-and-pnpm", args: []string{"--project", "/d", "next", "--pnpm", "11.11.0"},
			want: Arguments{Version: "next", Pnpm: "11.11.0"}},
		{name: "propose", args: []string{"--project", "/d", "--propose-cordis-overrides", "p.json"},
			want: Arguments{Proposal: "p.json"}},
		{name: "approved", args: []string{"--project", "/d", "--cordis-overrides", "a.json"},
			want: Arguments{Approved: "a.json"}},
		{name: "help", args: []string{"--project", "/d", "--help"}, err: ErrHelp},
		{name: "short-help", args: []string{"--project", "/d", "-h"}, err: ErrHelp},
		{name: "no-project", args: []string{"1.2.3"}, err: &UsageError{}},
		{name: "relative-project", args: []string{"--project", "dsh"}, err: &UsageError{}},
		{name: "project-again", args: []string{"--project", "/d", "--project", "/e"}, err: &UsageError{}},
		{name: "two-versions", args: []string{"--project", "/d", "1.2.3", "1.2.4"}, err: &UsageError{}},
		{name: "empty-version", args: []string{"--project", "/d", ""}, err: &UsageError{}},
		{name: "pnpm-twice", args: []string{"--project", "/d", "--pnpm", "11.11.0", "--pnpm", "11.11.0"},
			err: &UsageError{}},
		{name: "pnpm-option-value", args: []string{"--project", "/d", "--pnpm", "--cordis-overrides"},
			err: &UsageError{}},
		// `--pnpm ''` was accepted as "not given" by the script this replaces, and the
		// documented interface says empty-or-base. Parity keeps it, Pnpm empty.
		{name: "pnpm-empty-value", args: []string{"--project", "/d", "--pnpm", ""},
			want: Arguments{}},
		{name: "pnpm-missing-value", args: []string{"--project", "/d", "--pnpm"}, err: &UsageError{}},
		{name: "both-cordis-options", args: []string{"--project", "/d", "--cordis-overrides", "a",
			"--propose-cordis-overrides", "b"}, err: &UsageError{}},
		{name: "cordis-twice", args: []string{"--project", "/d", "--cordis-overrides", "a",
			"--cordis-overrides", "a"}, err: &UsageError{}},
		{name: "cordis-option-value", args: []string{"--project", "/d", "--cordis-overrides",
			"--pnpm"}, err: &UsageError{}},
		{name: "unknown-option", args: []string{"--project", "/d", "--bad"}, err: &UsageError{}},
		{name: "single-dash", args: []string{"--project", "/d", "-x"}, err: &UsageError{}},
	} {
		invocation, err := Parse(vector.args)
		switch {
		case vector.err == nil && err != nil:
			t.Errorf("%s: %v", vector.name, err)
		case vector.err != nil && err == nil:
			t.Errorf("%s: accepted %q", vector.name, vector.args)
		case vector.err != nil && err != ErrHelp && err.Error() != Usage:
			t.Errorf("%s: refusal is %q, want the usage line", vector.name, err)
		case vector.err == nil && invocation.Arguments != vector.want:
			t.Errorf("%s = %+v, want %+v", vector.name, invocation.Arguments, vector.want)
		}
	}
}

// TestResolveCallerPathIsAbsoluteOnce: the tracked-collision check and the write use one
// spelling, so a relative path from another directory is the caller's file in both.
func TestResolveCallerPathIsAbsoluteOnce(t *testing.T) {
	directory := t.TempDir()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(directory); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	resolved, err := resolveCallerPath("reviewed.json")
	if err != nil {
		t.Fatal(err)
	}
	resolvedDir, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(resolvedDir, "reviewed.json")
	if string(resolved) != want {
		t.Fatalf("resolveCallerPath = %q, want %q", resolved, want)
	}
	// An absolute spelling is already the caller's file and is not re-based.
	resolved, err = resolveCallerPath(want)
	if err != nil || string(resolved) != want {
		t.Fatalf("absolute resolveCallerPath = %q, %v", resolved, err)
	}
	// An empty option stays empty: "no option" is not a path.
	resolved, err = resolveCallerPath("")
	if err != nil || resolved != "" {
		t.Fatalf("empty resolveCallerPath = %q, %v", resolved, err)
	}
}

// TestChildArgv holds each child's argv where a fixture parses it: the resolver's
// positional package and version, the manager's policy flags, the label helper's four
// arguments, the gate's staged inputs, and the staging verbs' proof grammar.
func TestChildArgv(t *testing.T) {
	root := "/repo"
	resolver := resolverArgv(root, "next")
	if len(resolver) != 6 || resolver[0] != "bash" || resolver[1] != "-c" ||
		resolver[4] != "/repo/script/build/npm-pin.sh" || resolver[5] != "next" {
		t.Errorf("resolver argv = %q", resolver)
	}
	label := labelArgv(root, "/work/Dockerfile", "1.2.3")
	if label[0] != "bash" || label[1] != "-c" || label[4] != "/repo/script/build/dockerfile-label.sh" ||
		label[5] != "/work/Dockerfile" || label[6] != "1.2.3" || len(label) != 7 {
		t.Errorf("label argv = %q", label)
	}
	gate := gateArgv(root, "agent-vm-base:local", "1.2.3", "/work/final")
	if gate[0] != "bash" || gate[1] != "/repo/script/test/standard-node-consumers.sh" ||
		gate[2] != "agent-vm-base:local" || gate[3] != "--consumer" || gate[4] != "dsh" ||
		gate[5] != "--version" || gate[6] != "1.2.3" || gate[7] != "--inputs" ||
		gate[8] != "/work/final" || len(gate) != 9 {
		t.Errorf("gate argv = %q", gate)
	}
	version := managerVersionArgv([]string{"/fake/pnpm"})
	if version[0] != "/fake/pnpm" || version[1] != "--version" ||
		version[len(version)-1] != "--registry=https://registry.npmjs.org/" || len(version) != 6 {
		t.Errorf("manager version argv = %q", version)
	}
	install := installArgv("/contract", []string{"/fake/pnpm"}, "/work/tentative.ndjson", "/work/store")
	if install[0] != "sh" || install[1] != "/contract/run-pnpm.sh" ||
		install[2] != "/work/tentative.ndjson" || install[3] != "--" || install[4] != "/fake/pnpm" ||
		install[5] != "install" || install[6] != "--lockfile-only" || install[7] != "--no-frozen-lockfile" {
		t.Errorf("install argv = %q", install)
	}
	for _, flag := range []string{"--config.minimum-release-age=1440",
		"--config.minimum-release-age-strict=true",
		"--config.minimum-release-age-ignore-missing-time=false",
		"--config.trust-policy=no-downgrade", "--ignore-scripts", "--ignore-pnpmfile",
		"--pm-on-fail=error", "--config.update-notifier=false",
		"--registry=https://registry.npmjs.org/", "--package-import-method=copy"} {
		if !contains(install, flag) {
			t.Errorf("install argv is missing %q: %q", flag, install)
		}
	}
	if install[len(install)-2] != "--store-dir" || install[len(install)-1] != "/work/store" {
		t.Errorf("install argv store = %q", install[len(install)-2:])
	}
	if stage := stageArgv("/contract/recipe-contract", "tentative", "/d", "/work/tentative", "1.2.3"); stage[1] != "dsh-upgrade-stage" || stage[2] != "tentative" || stage[3] != "/d" ||
		stage[4] != "/work/tentative" || stage[5] != "1.2.3" {
		t.Errorf("stage argv = %q", stage)
	}
	if proof := stageProofArgv("/k", "check-final", "/d", "/work/final", "/work/proof.json", ""); len(proof) != 6 {
		t.Errorf("check-final argv without a reviewed map = %q", proof)
	}
	if proof := stageProofArgv("/k", "final", "/d", "/work/final", "/work/proof.json", "/reviewed.json"); proof[len(proof)-1] != "/reviewed.json" || len(proof) != 7 {
		t.Errorf("final argv with a reviewed map = %q", proof)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
