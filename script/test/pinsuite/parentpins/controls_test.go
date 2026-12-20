package parentpins

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

var skipSelectors = map[string]bool{
	"Skip": true, "Skipf": true, "SkipNow": true, "RequireTools": true,
}

func scanSuiteSource(path string, source []byte) ([]string, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, imported := range parsed.Imports {
		decoded, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			problems = append(problems, files.Position(imported.Pos()).String()+" has an unreadable import path")
			continue
		}
		if decoded == "reflect" {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports reflect")
		}
		if decoded == "internal" || strings.HasPrefix(decoded, "internal/") ||
			strings.HasPrefix(decoded, "github.com/gregwebs/agent-vm-images/internal/") {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports internal package "+decoded)
		}
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		selector, isSelector := node.(*ast.SelectorExpr)
		if !isSelector || !skipSelectors[selector.Sel.Name] {
			return true
		}
		var printed bytes.Buffer
		if err := printer.Fprint(&printed, token.NewFileSet(), selector.X); err != nil {
			printed.WriteString("expression")
		}
		problems = append(problems, files.Position(selector.Sel.Pos()).String()+": "+selector.Sel.Name+" on "+printed.String())
		return true
	})
	return problems, nil
}

func TestNoSkipCalls(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		directories := []string{".", filepath.Join(".", "tools")}
		scanned := 0
		for _, directory := range directories {
			entries, err := os.ReadDir(directory)
			if err != nil {
				t.Fatalf("cannot read %s: %v", directory, err)
			}
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
					continue
				}
				path := filepath.Join(directory, entry.Name())
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("cannot read %s: %v", path, err)
				}
				problems, err := scanSuiteSource(path, body)
				if err != nil {
					t.Fatalf("cannot parse %s: %v", path, err)
				}
				scanned++
				for _, problem := range problems {
					t.Errorf("%s", problem)
				}
			}
		}
		if scanned == 0 {
			t.Fatal("the scan read no source, so it is green over nothing")
		}
	})
}

func TestSkipScan(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		rows := []struct {
			name    string
			source  string
			problem string
		}{
			{"skip", "package p\nfunc f(t *testing.T) { t.Skip(\"why\") }\n", "Skip on t"},
			{"skipf", "package p\nfunc f(t *testing.T) { t.Skipf(\"why\") }\n", "Skipf on t"},
			{"skipnow", "package p\nfunc f(t *testing.T) { t.SkipNow() }\n", "SkipNow on t"},
			{"method-value", "package p\nfunc f(t *testing.T) { skip := t.Skip; skip(\"why\") }\n", "Skip on t"},
			{"require-tools", "package p\nfunc f(t *testing.T) { harness.RequireTools(t, \"bash\") }\n", "RequireTools on harness"},
			{"internal-import", "package p\nimport \"github.com/gregwebs/agent-vm-images/internal/parentpins\"\n", "imports internal package"},
			{"reflect-import", "package p\nimport `reflect`\nvar _ = reflect.ValueOf\n", "imports reflect"},
			{"clean", "package p\nimport \"testing\"\nfunc f(t *testing.T) { t.Log(\"fine\") }\n", ""},
		}
		for _, row := range rows {
			problems, err := scanSuiteSource(row.name+".go", []byte(row.source))
			if err != nil {
				t.Fatalf("%s: cannot parse: %v", row.name, err)
			}
			if row.problem == "" {
				if len(problems) != 0 {
					t.Fatalf("%s: clean source reported %v", row.name, problems)
				}
				continue
			}
			found := false
			for _, problem := range problems {
				if strings.Contains(problem, row.problem) {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: problems %v do not contain %q", row.name, problems, row.problem)
			}
		}
	})
}

func TestParentPinsToolsRefuseUnexpectedInvocation(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		root := harness.TempDir(t, "parentpins-tools-control.")
		bin := filepath.Join(root, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		harness.CopyFile(t, toolsBinaryPath, filepath.Join(bin, "tools"))
		if err := os.Chmod(filepath.Join(bin, "tools"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("tools", filepath.Join(bin, "docker")); err != nil {
			t.Fatal(err)
		}
		harness.WriteFile(t, filepath.Join(root, "state.json"), []byte(`{"registry":{},"images":{},"downloads":"","attest":{},"failures":{},"hooks":[]}`+"\n"))
		result := harness.Run(t, harness.Spec{
			Argv: []string{filepath.Join(bin, "docker"), "not-a-docker-command"},
			Env:  map[string]string{"PARENT_PINS_FIXTURE_CASE": root},
		})
		if result.Status == 0 {
			t.Fatalf("the fixture tools accepted an unexpected invocation:\n%s", result.Report())
		}
		logBody := harness.ReadFile(t, filepath.Join(root, "events.jsonl"))
		if !bytes.Contains(logBody, []byte(`"kind":"violation"`)) {
			t.Fatalf("the fixture tools recorded no violation event: %s", logBody)
		}
		check := &Case{t: t, root: root}
		if err := check.violations(); err == nil {
			t.Fatal("the run funnel did not fail on a violation event")
		}
		// The funnel reads the log, not the product status: the same violation
		// stays red when the product exits with the status a healthy run can have.
		if err := check.violations(); err == nil {
			t.Fatalf("the funnel changed its verdict: %v", err)
		}
		_ = fmt.Sprint(result.Status)
	})
}
