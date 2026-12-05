package fixture_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// diagnosticProblems is the exactness rule as values: every diagnostic line the compiler
// printed must be one of the wanted `undefined: <identifier>` lines, each wanted identifier once,
// and nothing else. A build that failed for an unrelated reason -- an extra undefined name, a
// type error, a moved package -- is a problem rather than a diagnostic this control tolerates.
func diagnosticProblems(output string, want []string) []string {
	wanted := map[string]bool{}
	for _, line := range want {
		wanted[line] = true
	}
	seen := map[string]int{}
	var problems []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "# ") {
			continue
		}
		index := strings.Index(line, "undefined: ")
		if index < 0 || !strings.Contains(line[:index], ".go:") {
			problems = append(problems, "a diagnostic that is not one of the expected undefined names: "+line)
			continue
		}
		name := strings.TrimSpace(line[index+len("undefined: "):])
		if !wanted["undefined: "+name] {
			problems = append(problems, "an unexpected undefined name: "+name)
			continue
		}
		seen["undefined: "+name]++
	}
	for _, line := range want {
		if seen[line] == 0 {
			problems = append(problems, "the build did not name "+line)
		}
		if seen[line] > 1 {
			problems = append(problems, "the build named "+line+" more than once")
		}
	}
	return problems
}

// TestCompileControl is what keeps this package a boundary rather than a renamed convention.
//
// The three expressions #284 reproduced -- a case fixture built by literal, a case path
// built by literal, and the suite root as a settable field -- were in-package expressions, so
// "unexported" was the only thing that had to hold and a row could simply not hold it. Here
// they are a checked-in file the compiler is asked to refuse *in the row package's
// namespace*, and a correct row is a package it is asked to accept: a boundary proven only by
// a failure could be a build that never ran.
//
// The failure text differs from slice 1's. There the types were exported and the field names
// were the missing identifiers; here the type is not exported at all, so the compiler says
// only that the name is undefined, and this control requires exactly that and no more.
func TestCompileControl(t *testing.T) {
	// Both paths are resolved, and that is not tidiness. The overlay's keys must match the
	// package file paths the go command derives, and on a host where the worktree is
	// reached through a link (/tmp -> /private/tmp on macOS) a key spelled the other way is
	// silently ignored: the build then succeeds because the bypass file was never added.
	// The failure mode is a control that passes over nothing.
	root, err := filepath.EvalSymlinks(harness.Repository(t))
	if err != nil {
		t.Fatalf("cannot resolve the repository root: %v", err)
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this package's own source")
	}
	resolve := func(path string) string {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("cannot resolve %s: %v", path, err)
		}
		return resolved
	}
	build := func(t *testing.T, args ...string) (string, error) {
		t.Helper()
		command := exec.Command("go", args...)
		command.Dir = root
		// The child builds the package the way this suite's gates do, without PWD: PWD is
		// the shell's spelling of the directory and may name a link (/tmp is
		// /private/tmp here), while the overlay's keys must match the paths the go command
		// derives from the resolved directory. With PWD passed through, a key spelled the
		// other way is ignored and the bypass build succeeds.
		environment := []string{}
		for _, entry := range os.Environ() {
			if strings.HasPrefix(entry, "PWD=") || strings.HasPrefix(entry, "OLDPWD=") {
				continue
			}
			environment = append(environment, entry)
		}
		command.Env = append(environment, "GOFLAGS=-mod=vendor", "GOTOOLCHAIN=go1.27.3")
		output, err := command.CombinedOutput()
		return string(output), err
	}
	// bypasses builds one checked-in file into the row package and returns the compiler's
	// output. The overlay is the mechanism that makes this a proof about the row package rather
	// than about a package that merely shares its name: the checked-in file is compiled as a
	// file of ./script/test/pinsuite/dshupgrade, so the compiler answers for that namespace. A
	// testdata package built on its own could keep passing while the row package still held the
	// three types.
	bypasses := func(t *testing.T, source string) string {
		t.Helper()
		target := filepath.Join(root, "script/test/pinsuite/dshupgrade", "zz_bypasses_control.go")
		overlay := filepath.Join(t.TempDir(), "overlay.json")
		body, err := json.Marshal(map[string]map[string]string{
			"Replace": {target: resolve(source)},
		})
		if err != nil {
			t.Fatalf("cannot encode the overlay: %v", err)
		}
		if err := os.WriteFile(overlay, body, 0o644); err != nil {
			t.Fatalf("cannot write the overlay: %v", err)
		}
		// The premise: the overlay really adds the file. Without this, a build that ignored
		// the overlay would succeed and the control would believe the boundary held.
		listed, err := build(t, "list", "-overlay", overlay, "-f", "{{.GoFiles}}", "./script/test/pinsuite/dshupgrade")
		if err != nil {
			t.Fatalf("cannot list the row package with the overlay: %v\n%s", err, listed)
		}
		if !strings.Contains(listed, "zz_bypasses_control.go") {
			t.Fatalf("the overlay did not add the bypass file to the row package, so this control would be green over nothing:\n%s", listed)
		}
		output, err := build(t, "build", "-overlay", overlay, "./script/test/pinsuite/dshupgrade")
		if err == nil {
			t.Fatalf("the expressions must not compile in the row package, and they built:\n%s", output)
		}
		return output
	}
	want := []string{"undefined: caseFixture", "undefined: casePath", "undefined: suite"}
	t.Run("bypasses", func(t *testing.T) {
		output := bypasses(t, filepath.Join(filepath.Dir(thisFile), "testdata/bypasses/bypasses.go"))
		// Exactly the three expected diagnostics, not three substrings among others: a build
		// that also failed for an unrelated reason would otherwise pass this control.
		if problems := diagnosticProblems(output, want); len(problems) != 0 {
			t.Fatalf("the build must fail naming exactly %v, and it reported: %v\n%s", want, problems, output)
		}
	})
	t.Run("extra-diagnostic", func(t *testing.T) {
		// The negative control: the same file with one unrelated missing identifier. The rule
		// that accepted it would be the substring check this one replaced, so the same function
		// must reject it.
		output := bypasses(t, filepath.Join(filepath.Dir(thisFile), "testdata/bypasses-extra/bypasses.go"))
		problems := diagnosticProblems(output, want)
		if len(problems) == 0 {
			t.Fatalf("the exact-diagnostics rule accepted a fourth, unrelated error, so it is a substring check again:\n%s", output)
		}
		if !strings.Contains(strings.Join(problems, "; "), "unrelatedMissingIdentifier") {
			t.Fatalf("the rule rejected the build for another reason, and it must name the extra identifier: %v\n%s", problems, output)
		}
	})
	t.Run("rows", func(t *testing.T) {
		output, err := build(t, "build", "./script/test/pinsuite/dshupgrade/fixture/testdata/rows")
		if err != nil {
			t.Fatalf("an equivalent correct row must build: %v\n%s", err, output)
		}
		if output != "" {
			t.Fatalf("a correct row must build with no diagnostic:\n%s", output)
		}
	})
}
