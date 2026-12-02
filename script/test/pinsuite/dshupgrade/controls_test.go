package dshupgrade

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// The five controls. Each is a case in the roster because it is a claim this
// package makes about itself: the skip scan, the scan's own control, the event
// log's grammar, the owner-line accessor, and the offline scan over the fake.
// None of them runs the entry point, and all five stay green under the witness
// stub -- which is why they are witnessed by mutating the rule they check
// instead (see the mutation table in the PR).

// skipSelectors are the testing.T methods and harness helpers that stop a case
// without failing it. The scan looks for the selector, not for a call: `skip :=
// t.Skip; skip("probe")` skips the case while a scan that looks for `.Skip(` sees
// nothing, because the selector is in the assignment.
//
// RequireTools is here because reaching a skip through the harness is still a
// skip: it stops the case without failing it, so the floor would pay for a case
// that never ran.
var skipSelectors = map[string]bool{"Skip": true, "Skipf": true, "SkipNow": true, "RequireTools": true}

// TestNoSkipCalls is the package-wide prohibition: this suite has no case that
// may skip, so a skip at any depth is red, whether it is written as a call, as a
// method value, or reached through reflection (which is refused as an import).
//
// It is a syntax scan because a nested skip is invisible to the case above it --
// Go reports SKIP on the subtest and PASS on its parent, and the outer case then
// counts itself as having run -- and because a skip inside a helper would be
// invisible to every case but the one that called it. Reading the AST rather than
// the text is what makes a method value, a raw-string import and a selector
// spanning two lines visible; the scan's own table holds the names as strings, so
// it cannot match itself.
func TestNoSkipCalls(t *testing.T) {
	runCase(t, func(t *testing.T) {
		_, thisFile, _, ok := runtime.Caller(0)
		if !ok {
			t.Fatal("cannot locate this package's own source")
		}
		directory := filepath.Dir(thisFile)
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("cannot read this package: %v", err)
		}
		scanned := 0
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(directory, entry.Name())
			problems, err := skipProblems(path, harness.ReadFile(t, path))
			if err != nil {
				t.Fatalf("cannot parse %s: %v", path, err)
			}
			scanned++
			for _, problem := range problems {
				t.Errorf("%s", problem)
			}
		}
		if scanned == 0 {
			t.Fatal("the scan read no source, so it is green over nothing")
		}
		// The PATH boundary is this case's other half: a fake that is offline cannot
		// reach the network, and a case whose PATH is closed cannot reach a host program
		// that is neither the fixture nor a declared tool.
		requireClosedPath(t)
		// And the state file's shape: a decoder that accepts `{}` makes "no state left
		// behind" green over a state file the fixture never wrote.
		requireDockerStateShapes(t)
		// And that the fixture's own claim -- every fixture call is recorded -- is a fact
		// this suite checks. `rm` recorded nothing until a mutation found it.
		requireEveryPersonaRecorded(t)
	})
}

// TestSkipScan is the control for the package scan. It feeds the scanner sources
// with the four ways a skip can be written and one clean source, and requires the
// first four to be reported and the last to pass. Without it, "no skip calls"
// would be a claim about a scanner nobody had tested with a skip in it.
func TestSkipScan(t *testing.T) {
	runCase(t, func(t *testing.T) {
		rows := []struct {
			name    string
			source  string
			problem string
		}{
			{"call", "package p\nfunc f(t *testing.T) { t.Skip(\"why\") }\n", "Skip on t"},
			{"method-value", "package p\nfunc f(t *testing.T) { skip := t.Skip; skip(\"why\") }\n", "Skip on t"},
			{"require-tools", "package p\nfunc f(t *testing.T) { harness.RequireTools(t, \"bash\") }\n", "RequireTools on harness"},
			{"raw-string-import", "package p\nimport `reflect`\nvar _ = reflect.ValueOf\n", "imports reflect"},
			{"quoted-import", "package p\nimport \"reflect\"\nvar _ = reflect.ValueOf\n", "imports reflect"},
			{"clean", "package p\nimport \"testing\"\nfunc f(t *testing.T) { t.Log(\"fine\") }\n", ""},
		}
		for _, row := range rows {
			problems, err := skipProblems(row.name+".go", []byte(row.source))
			if err != nil {
				t.Fatalf("%s: cannot parse the control source: %v", row.name, err)
			}
			switch {
			case row.problem == "" && len(problems) != 0:
				t.Fatalf("%s: the clean source must pass the scan, and it reported %v", row.name, problems)
			case row.problem != "" && len(problems) != 1:
				t.Fatalf("%s: the scan must report the skip or the import and nothing else, and it reported %v",
					row.name, problems)
			case row.problem != "" && !strings.Contains(problems[0], row.problem):
				t.Fatalf("%s: the scan reported %q, and the finding is %q", row.name, problems[0], row.problem)
			}
		}
	})
}

// skipProblems is the scan: every selector in `skipSelectors` wherever it is
// written, and any import whose decoded path is `reflect`, which is the one
// ordinary way to reach `Skip` without naming it. A case deliberately built to
// hide its own content is out of scope for a source scan; this is the limit,
// stated where the scan lives.
func skipProblems(path string, source []byte) ([]string, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, imported := range parsed.Imports {
		// The decoded path, not the literal: a raw-string import (`reflect`) is the
		// same package and would otherwise walk around this scan.
		decoded, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			problems = append(problems, strings.Join([]string{files.Position(imported.Pos()).String(),
				"has an unreadable import path", imported.Path.Value + ":", err.Error()}, " "))
			continue
		}
		if decoded == "reflect" {
			problems = append(problems, strings.Join([]string{files.Position(imported.Pos()).String(),
				"imports reflect, which is the one way to call Skip without naming it, and no case in this suite may skip"}, " "))
		}
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		selector, isSelector := node.(*ast.SelectorExpr)
		if !isSelector || !skipSelectors[selector.Sel.Name] {
			return true
		}
		problems = append(problems, strings.Join([]string{files.Position(selector.Sel.Pos()).String() + ":",
			selector.Sel.Name, "on", renderExpression(selector.X),
			"stops a case without failing it, and no case in this suite may skip"}, " "))
		return true
	})
	return problems, nil
}

// renderExpression prints the receiver of a skip selector, so the diagnostic names
// the value being skipped rather than only the method.
func renderExpression(expression ast.Expr) string {
	var printed bytes.Buffer
	if err := printer.Fprint(&printed, token.NewFileSet(), expression); err != nil {
		return "an unprintable expression"
	}
	return printed.String()
}

// TestEventLogControl is the control over the event grammar and the two premise
// helpers a negative is read through.
//
// Every refusal `eventlog.Read` makes is exercised here, because the funnel is
// where a refusal becomes a run's failure: a reader that skipped a malformed line
// would let a run with an unreadable log compare as a run that did nothing.
func TestEventLogControl(t *testing.T) {
	runCase(t, func(t *testing.T) {
		write := func(body string) string {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			harness.WriteFile(t, path, []byte(body))
			return path
		}
		rows := []struct {
			name  string
			body  string
			want  string
			reads bool
		}{
			{"valid", "{\"kind\": \"pnpm\", \"role\": \"resolve\", \"value\": [\"install\"]}\n", "", true},
			{"valid-unclassified", "{\"kind\": \"cp\", \"value\": [\"a\", \"b\"]}\n", "", true},
			{"violation", "{\"kind\": \"violation\", \"value\": \"a refusal\"}\n", "", true},
			{"not-json", "this is not json\n", "not JSON", false},
			{"unknown-kind", "{\"kind\": \"curl\", \"value\": []}\n", "unknown kind", false},
			{"foreign-role", "{\"kind\": \"go\", \"role\": \"resolve\", \"value\": []}\n", "does not have", false},
			{"missing-role", "{\"kind\": \"pnpm\", \"value\": []}\n", "does not have", false},
			{"no-value", "{\"kind\": \"npm\", \"role\": \"metadata\"}\n", "without a value", false},
		}
		for _, row := range rows {
			log, err := eventlog.Read(write(row.body))
			if row.reads {
				if err != nil {
					t.Fatalf("%s: the log was refused: %v", row.name, err)
				}
				if row.name == "violation" && (len(log.Violations) != 1 || log.Violations[0] != "a refusal") {
					t.Fatalf("%s: the violation was not collected: %v", row.name, log.Violations)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("%s: the refusal %v does not name %q", row.name, err, row.want)
			}
		}
		// A premise a negative is read through must fail on an empty log, and on a
		// log that names no scratch: otherwise "nothing survived" is green over a
		// run that named nothing.
		empty := write("")
		if _, err := eventlog.Read(empty); err != nil {
			t.Fatalf("an empty log must read as no events, not as a defect: %v", err)
		}
		publication := eventlog.Event{Kind: eventlog.KindAVMPin, Value: json.RawMessage(`["dsh-upgrade --project /nowhere"]`)}
		if problems := scratchProblems(t, []eventlog.Event{publication}, "/nowhere"); len(problems) != 1 ||
			!strings.Contains(problems[0], "named no scratch directory") {
			t.Fatalf("a log without a scratch was accepted: %v", problems)
		}
		// The survival direction is exercised over an absolute scratch under a
		// temporary root, in exactly the shape a row passes: a directory that exists,
		// named by an event as a full path. A control built from a relative name would
		// pass while measuring nothing -- which is the defect this accessor had.
		root := t.TempDir()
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
	})
}

// TestOwnerLinesControl is the control over the owner-line accessor: zero, one and
// two lines of each kind, a relative path, and a prefix that appears mid-line.
func TestOwnerLinesControl(t *testing.T) {
	runCase(t, func(t *testing.T) {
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
	})
}

// TestFixtureToolsAreOffline is the first of the fake's two offline rules: the
// fixture binary imports no network package, so no persona can reach the network
// however it is called.
//
// It parses the package's own files and refuses one that imports `net`, a
// `net/*` package or `crypto/tls`. The control rows feed it a quoted import and a
// raw-string import, because a scan that read only the literal byte of a quoted
// path would miss the same package written in backticks.
func TestFixtureToolsAreOffline(t *testing.T) {
	runCase(t, func(t *testing.T) {
		// The closure, not this package's files: a blank `net/http` import in a package
		// the binary links (the registry, say) is a network import too. `go list -deps`
		// answers the question about the *closure*, and `-f '{{.ImportPath}}'` keeps the
		// answer to one path per line, so there is no stream decoding to get wrong.
		repository := harness.Repository(t)
		command := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}",
			"./script/test/pinsuite/dshupgrade/upgradetools")
		command.Dir = repository
		command.Env = append(os.Environ(), "GOFLAGS=-mod=vendor", "GOTOOLCHAIN=go1.27.3")
		output, err := command.Output()
		if err != nil {
			t.Fatalf("cannot list the fixture binary's dependencies: %v", err)
		}
		packages := strings.Fields(string(output))
		if len(packages) == 0 {
			t.Fatal("the closure scan read no package, so it is green over nothing")
		}
		for _, path := range packages {
			if path == "net" || strings.HasPrefix(path, "net/") || path == "crypto/tls" {
				t.Errorf("the fixture binary links %s, and it is offline: no persona may reach the network", path)
			}
		}

		// The source scan stays as the control over the closure scan: the same
		// question asked of a file, so a scan that stopped reading reddens here.
		_, thisFile, _, ok := runtime.Caller(0)
		if !ok {
			t.Fatal("cannot locate this package's own source")
		}
		directory := filepath.Join(filepath.Dir(thisFile), "upgradetools")
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("cannot read the fake's package: %v", err)
		}
		files := 0
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(directory, entry.Name())
			imported, err := networkImports(path, harness.ReadFile(t, path))
			if err != nil {
				t.Fatalf("cannot parse %s: %v", path, err)
			}
			files++
			for _, problem := range imported {
				t.Errorf("%s", problem)
			}
		}
		if files == 0 {
			t.Fatal("the source scan read no source, so it is green over nothing")
		}

		// The PATH boundary is this case's other half.
		requireClosedPath(t)
		requireDockerStateShapes(t)
		// And that the fixture's own claim -- every fixture call is recorded -- is a fact
		// this suite checks. `rm` recorded nothing until a mutation found it.
		requireEveryPersonaRecorded(t)

		// The control rows for the source scan.
		rows := []struct {
			name   string
			source string
			want   string
		}{
			{"quoted", "package p\nimport \"net/http\"\nvar _ = http.Get\n", "net/http"},
			{"raw-string", "package p\nimport `net/http`\nvar _ = http.Get\n", "net/http"},
			{"net-root", "package p\nimport \"net\"\nvar _ = net.Dial\n", "\"net\""},
			{"tls", "package p\nimport \"crypto/tls\"\nvar _ = tls.Config{}\n", "crypto/tls"},
			{"clean", "package p\nimport \"os\"\nvar _ = os.Getpid\n", ""},
		}
		for _, row := range rows {
			problems, err := networkImports(row.name+".go", []byte(row.source))
			if err != nil {
				t.Fatalf("%s: cannot parse the control source: %v", row.name, err)
			}
			if row.want == "" {
				if len(problems) != 0 {
					t.Fatalf("%s: the clean source must pass the scan, and it reported %v", row.name, problems)
				}
				continue
			}
			if len(problems) != 1 || !strings.Contains(problems[0], row.want) {
				t.Fatalf("%s: the scan reported %v, want one finding naming %q", row.name, problems, row.want)
			}
		}
	})
}

// networkImports is the offline scan: every import whose decoded path is `net`, a
// `net/*` package or `crypto/tls`.
func networkImports(path string, source []byte) ([]string, error) {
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
		if decoded == "net" || strings.HasPrefix(decoded, "net/") || decoded == "crypto/tls" {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports "+
				strconv.Quote(decoded)+", and the fixture binary is offline: no persona may reach the network")
		}
	}
	return problems, nil
}
