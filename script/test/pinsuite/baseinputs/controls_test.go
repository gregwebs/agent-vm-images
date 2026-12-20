package baseinputs

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
		entries, err := os.ReadDir(".")
		if err != nil {
			t.Fatalf("cannot read .: %v", err)
		}
		scanned := 0
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			body, err := os.ReadFile(filepath.Join(".", entry.Name()))
			if err != nil {
				t.Fatalf("cannot read %s: %v", entry.Name(), err)
			}
			problems, err := scanSuiteSource(entry.Name(), body)
			if err != nil {
				t.Fatalf("cannot parse %s: %v", entry.Name(), err)
			}
			scanned++
			for _, problem := range problems {
				t.Errorf("%s", problem)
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
			{"internal-import", "package p\nimport \"github.com/gregwebs/agent-vm-images/internal/baseinputs\"\n", "imports internal package"},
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
