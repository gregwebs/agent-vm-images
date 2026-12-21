package fixture

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// CommitFixture creates a fixture repository with the maintenance and fsmonitor
// pins every disposable checkout needs.
func CommitFixture(r harness.Reporter, repo string) string {
	r.Helper()
	commands := [][]string{
		{"git", "-C", repo, "init", "-q"},
		{"git", "-C", repo, "config", "maintenance.auto", "false"},
		{"git", "-C", repo, "config", "gc.auto", "0"},
		{"git", "-C", repo, "config", "core.fsmonitor", "false"},
		{"git", "-C", repo, "add", "."},
		{"git", "-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
			"commit", "-qm", "fixture"},
	}
	for _, argv := range commands {
		result := harness.Run(r, harness.Spec{Argv: argv})
		if result.Status != 0 {
			r.Fatalf("fixture git command failed\n%s", result.Report())
		}
	}
	result := harness.Run(r, harness.Spec{Argv: []string{"git", "-C", repo, "rev-parse", "HEAD"}})
	if result.Status != 0 {
		r.Fatalf("fixture git rev-parse failed\n%s", result.Report())
	}
	return strings.TrimSpace(result.Stdout)
}

type traceEvent struct {
	Event string   `json:"event"`
	Argv  []string `json:"argv"`
}

// Trace2Children reads child_start events whose argv[1:2] names one of the
// subcommands. A missing, empty, or malformed trace fails the case.
func Trace2Children(r harness.Reporter, trace string, names ...string) [][]string {
	r.Helper()
	body, err := os.ReadFile(trace)
	if err != nil {
		r.Fatalf("cannot read trace2 file %s: %v", trace, err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		r.Fatalf("trace2 file %s is empty", trace)
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lines := 0
	children := make([][]string, 0)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			r.Fatalf("trace2 file %s has a blank event line", trace)
		}
		lines++
		var event traceEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			r.Fatalf("malformed trace2 event in %s: %v", trace, err)
		}
		if event.Event == "child_start" && len(event.Argv) >= 2 && allowed[event.Argv[1]] {
			children = append(children, event.Argv)
		}
	}
	if err := scanner.Err(); err != nil {
		r.Fatalf("cannot read trace2 file %s: %v", trace, err)
	}
	if lines == 0 {
		r.Fatalf("trace2 file %s has no event lines", trace)
	}
	return children
}

func FsmonitorDaemonBuiltin(r harness.Reporter) bool {
	r.Helper()
	result := harness.Run(r, harness.Spec{Argv: []string{"git", "version", "--build-options"}})
	if result.Status != 0 {
		r.Fatalf("git version --build-options failed\n%s", result.Report())
	}
	for _, line := range strings.Split(result.Stdout, "\n") {
		if line == "feature: fsmonitor--daemon" {
			return true
		}
	}
	return false
}

const fsmonitorCommandTimeout = 10 * time.Second

func FsmonitorDaemon(r harness.Reporter, repo, subcommand string) (status int, stdout, stderr string, timedOut bool) {
	r.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), fsmonitorCommandTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, "git", "-C", repo, "fsmonitor--daemon", subcommand)
	var outBuffer, errBuffer bytes.Buffer
	command.Stdout = &outBuffer
	command.Stderr = &errBuffer
	err := command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return 0, outBuffer.String(), errBuffer.String(), true
	}
	if err == nil {
		return 0, outBuffer.String(), errBuffer.String(), false
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), outBuffer.String(), errBuffer.String(), false
	}
	r.Fatalf("cannot run git fsmonitor--daemon %s: %v", subcommand, err)
	return 0, "", "", false
}

func StopFsmonitorDaemons(r harness.Reporter, repos ...string) []string {
	r.Helper()
	problems := make([]string, 0)
	for _, repo := range repos {
		info, err := os.Stat(filepath.Join(repo, ".git"))
		if err != nil || !info.IsDir() {
			continue
		}
		status, stdout, stderr, timedOut := FsmonitorDaemon(r, repo, "status")
		if timedOut {
			problems = append(problems, fmt.Sprintf("%s: git -C %s fsmonitor--daemon status exceeded %s",
				repo, repo, fsmonitorCommandTimeout))
			problems = append(problems, terminateFsmonitorProcesses(repo)...)
			continue
		}
		if status == 0 {
			stopStatus, _, stopStderr, stopTimedOut := FsmonitorDaemon(r, repo, "stop")
			if stopTimedOut {
				problems = append(problems, fmt.Sprintf("%s: git -C %s fsmonitor--daemon stop exceeded %s",
					repo, repo, fsmonitorCommandTimeout))
				problems = append(problems, terminateFsmonitorProcesses(repo)...)
				continue
			}
			if stopStatus != 0 {
				problems = append(problems, fmt.Sprintf("%s: stop exited %d: %s",
					repo, stopStatus, strings.TrimSpace(stopStderr)))
				problems = append(problems, terminateFsmonitorProcesses(repo)...)
				continue
			}
			status, stdout, stderr, timedOut = FsmonitorDaemon(r, repo, "status")
			if timedOut {
				problems = append(problems, fmt.Sprintf("%s: git -C %s fsmonitor--daemon status exceeded %s",
					repo, repo, fsmonitorCommandTimeout))
				problems = append(problems, terminateFsmonitorProcesses(repo)...)
				continue
			}
		}
		if status != 1 {
			detail := fmt.Sprintf("%d %s%s", status, strings.TrimSpace(stdout), strings.TrimSpace(stderr))
			problems = append(problems, fmt.Sprintf("%s: not confirmed unwatched: %s", repo, detail))
		}
		problems = append(problems, terminateFsmonitorProcesses(repo)...)
	}
	return problems
}

// terminateFsmonitorProcesses is a host backstop for git builds whose
// fsmonitor--daemon stop reports success but leaves the detached daemon alive
// (Apple Git 2.54 does this). It only targets processes holding this fixture's
// own IPC socket, and does nothing when lsof is unavailable.
func terminateFsmonitorProcesses(repo string) []string {
	socket := filepath.Join(repo, ".git", "fsmonitor--daemon.ipc")
	if _, err := os.Stat(socket); err != nil {
		return nil
	}
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		return nil
	}
	output, err := exec.Command(lsof, "-t", socket).Output()
	if err != nil {
		return nil
	}
	problems := make([]string, 0)
	for _, field := range strings.Fields(string(output)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			problems = append(problems, fmt.Sprintf("%s: cannot signal fsmonitor daemon %d: %v", repo, pid, err))
			continue
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && syscall.Kill(pid, 0) == nil {
			time.Sleep(20 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			time.Sleep(50 * time.Millisecond)
			if syscall.Kill(pid, 0) == nil {
				problems = append(problems, fmt.Sprintf("%s: fsmonitor daemon %d survived SIGKILL", repo, pid))
			}
		}
	}
	return problems
}

type Exemption struct {
	Count  int
	Reason string
}

var HandRolledExempt = map[string]Exemption{
	"script/test/ci-boot-bind.sh": {
		3, "pins both repositories itself, by value and by effect (#85, #92)",
	},
	"script/test/base-inputs.py": {
		2, "commits in setUp and is removed only with the whole fixture, not next to a commit",
	},
	"script/test/parent-pins.py": {
		3, "commits while the fixture is still in use; no commit sits next to its removal",
	},
	"script/test/pinsuite/parentpins/fixture.go": {
		1, "per-case commit helper snapshots mutations after pinning maintenance.auto=false, gc.auto=0 and core.fsmonitor=false",
	},
	"script/test/recipe-contract-oracle.py": {
		1, "init only: a repository with no commit starts no maintenance child",
	},
	"script/test/pinsuite/release/fixture_repo_test.go": {
		2, "the #85 maintenance/fsmonitor control calls that must re-enable maintenance and leave fsmonitor unpinned to prove both directions",
	},
}

var repositoryWritingSubcommands = map[string]bool{"init": true, "commit": true}

type repositoryStatement struct {
	line  int
	words []string
}

var (
	siteWord    = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_.-]*`)
	siteQuoted  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'[^']*'`)
	siteComment = regexp.MustCompile(`(^|\s)#.*$`)
)

func literalWordsBody(body string) []string {
	words := strings.Fields(body)
	if len(words) == 1 || (len(words) > 0 && words[0] == "git") {
		return words
	}
	return nil
}

func literalWordsToken(raw string) []string {
	body := strings.TrimLeft(raw, "rbuRBUfF")
	if len(body) > 0 && (body[0] == '"' || body[0] == '\'') {
		index := strings.LastIndexByte(body, body[0])
		if index > 0 {
			body = body[1:index]
		} else {
			body = ""
		}
	}
	return literalWordsBody(body)
}

func shellStatements(r harness.Reporter, path string) []repositoryStatement {
	r.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("cannot read %s: %v", path, err)
	}
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	statements := make([]repositoryStatement, 0)
	words := make([]string, 0)
	start := 0
	for number, line := range strings.Split(text, "\n") {
		lineNumber := number + 1
		if start == 0 {
			if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
				continue
			}
			start = lineNumber
		}
		stripped := siteComment.ReplaceAllString(line, "")
		stripped = siteQuoted.ReplaceAllString(stripped, " ")
		words = append(words, siteWord.FindAllString(stripped, -1)...)
		if !strings.HasSuffix(strings.TrimRightFunc(line, unicode.IsSpace), "\\") {
			statements = append(statements, repositoryStatement{line: start, words: words})
			words = nil
			start = 0
		}
	}
	if len(words) > 0 {
		statements = append(statements, repositoryStatement{line: start, words: words})
	}
	return statements
}

func pythonStatements(r harness.Reporter, path string) []repositoryStatement {
	r.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("cannot read %s: %v", path, err)
	}
	text := string(body)
	position := 0
	line := 1
	depth := 0
	startLine := 0
	words := make([]string, 0)
	statements := make([]repositoryStatement, 0)
	finish := func() {
		if len(words) > 0 {
			statements = append(statements, repositoryStatement{line: startLine, words: words})
		}
		words = nil
		startLine = 0
	}
	add := func(tokenLine int, tokenWords []string) {
		if startLine == 0 {
			startLine = tokenLine
		}
		words = append(words, tokenWords...)
	}
	for position < len(text) {
		char := text[position]
		switch {
		case char == '#':
			for position < len(text) && text[position] != '\n' {
				position++
			}
		case char == '\\' && position+1 < len(text) && text[position+1] == '\n':
			position += 2
			line++
		case char == '\n':
			position++
			if depth == 0 {
				finish()
			}
			line++
		case char == ' ' || char == '\t' || char == '\r' || char == '\f':
			position++
		case char == '(' || char == '[' || char == '{':
			depth++
			position++
		case char == ')' || char == ']' || char == '}':
			if depth > 0 {
				depth--
			}
			position++
		case char == '"' || char == '\'':
			end, newlines, raw := scanPythonString(text, position)
			add(line, literalWordsToken(raw))
			line += newlines
			position = end
		default:
			runeValue, size := utf8.DecodeRuneInString(text[position:])
			if isPythonIdentStart(runeValue) {
				if prefix, quoteIndex, ok := pythonStringPrefix(text, position); ok {
					if strings.ContainsAny(prefix, "fF") {
						end, newlines, tokens := scanFString(text, position, quoteIndex)
						for _, token := range tokens {
							add(line+token.line, token.words)
						}
						line += newlines
						position = end
						break
					}
					end, newlines, raw := scanPythonString(text, quoteIndex)
					add(line, literalWordsToken(text[position:quoteIndex]+raw))
					line += newlines
					position = end
					break
				}
				end := position + size
				for end < len(text) {
					next, nextSize := utf8.DecodeRuneInString(text[end:])
					if !isPythonIdentContinue(next) {
						break
					}
					end += nextSize
				}
				add(line, []string{text[position:end]})
				position = end
			} else {
				position += size
			}
		}
	}
	if len(words) > 0 {
		statements = append(statements, repositoryStatement{line: startLine, words: words})
	}
	return statements
}

func isPythonIdentStart(value rune) bool {
	return value == '_' || unicode.IsLetter(value)
}

func isPythonIdentContinue(value rune) bool {
	return value == '_' || unicode.IsLetter(value) || unicode.IsDigit(value)
}

func pythonStringPrefix(text string, position int) (string, int, bool) {
	end := position
	for end < len(text) && end-position < 2 && strings.ContainsRune("rbuRBUfF", rune(text[end])) {
		end++
	}
	if end < len(text) && (text[end] == '"' || text[end] == '\'') {
		return text[position:end], end, true
	}
	return "", 0, false
}

type pythonToken struct {
	line  int
	words []string
}

func appendPythonToken(tokens *[]pythonToken, line int, words []string) {
	if len(words) > 0 {
		*tokens = append(*tokens, pythonToken{line: line, words: words})
	}
}

func scanFString(text string, prefixStart, quoteIndex int) (int, int, []pythonToken) {
	_ = prefixStart
	quote := text[quoteIndex]
	position := quoteIndex + 1
	triple := position+1 < len(text) && text[position] == quote && text[position+1] == quote
	if triple {
		position += 2
	}
	newlines := 0
	tokens := make([]pythonToken, 0)
	for position < len(text) {
		if triple {
			if text[position] == quote && position+2 < len(text) &&
				text[position+1] == quote && text[position+2] == quote {
				return position + 3, newlines, tokens
			}
		} else if text[position] == quote {
			return position + 1, newlines, tokens
		}
		char := text[position]
		switch {
		case char == '\\' && position+1 < len(text):
			if text[position+1] == '\n' {
				newlines++
			}
			position += 2
		case char == '\n':
			newlines++
			position++
		case char == '{':
			if position+1 < len(text) && text[position+1] == '{' {
				position += 2
				continue
			}
			offset := newlines
			position = scanFExpression(text, position+1, &offset, &tokens)
			newlines = offset
		case char == '}':
			if position+1 < len(text) && text[position+1] == '}' {
				position += 2
				continue
			}
			position++
		default:
			position++
		}
	}
	return position, newlines, tokens
}

func scanFExpression(text string, position int, offset *int, tokens *[]pythonToken) int {
	depth := 0
	for position < len(text) {
		char := text[position]
		switch {
		case char == '\n':
			*offset++
			position++
		case char == '#':
			for position < len(text) && text[position] != '\n' {
				position++
			}
		case char == '(' || char == '[' || char == '{':
			depth++
			position++
		case char == ')' || char == ']':
			if depth > 0 {
				depth--
			}
			position++
		case char == '}':
			if depth == 0 {
				return position + 1
			}
			depth--
			position++
		case char == ':' && depth == 0:
			return scanFFormatSpec(text, position+1, offset, tokens)
		case char == '"' || char == '\'':
			end, newlines, raw := scanPythonString(text, position)
			appendPythonToken(tokens, *offset, literalWordsToken(raw))
			*offset += newlines
			position = end
		default:
			runeValue, size := utf8.DecodeRuneInString(text[position:])
			if !isPythonIdentStart(runeValue) {
				position += size
				continue
			}
			if prefix, quoteIndex, ok := pythonStringPrefix(text, position); ok {
				if strings.ContainsAny(prefix, "fF") {
					end, newlines, nested := scanFString(text, position, quoteIndex)
					for _, token := range nested {
						appendPythonToken(tokens, *offset+token.line, token.words)
					}
					*offset += newlines
					position = end
					continue
				}
				end, newlines, raw := scanPythonString(text, quoteIndex)
				appendPythonToken(tokens, *offset, literalWordsToken(prefix+raw))
				*offset += newlines
				position = end
				continue
			}
			end := position + size
			for end < len(text) {
				next, nextSize := utf8.DecodeRuneInString(text[end:])
				if !isPythonIdentContinue(next) {
					break
				}
				end += nextSize
			}
			appendPythonToken(tokens, *offset, []string{text[position:end]})
			position = end
		}
	}
	return position
}

func scanFFormatSpec(text string, position int, offset *int, tokens *[]pythonToken) int {
	for position < len(text) {
		char := text[position]
		switch char {
		case '}':
			return position + 1
		case '{':
			if position+1 < len(text) && text[position+1] == '{' {
				position += 2
				continue
			}
			position = scanFExpression(text, position+1, offset, tokens)
		case '\n':
			*offset++
			position++
		default:
			position++
		}
	}
	return position
}

// scanPythonString starts at the opening quote and returns the end offset, the
// newlines consumed, and the raw token including the opening quote and closing
// quote (without prefix).
func scanPythonString(text string, quoteIndex int) (int, int, string) {
	quote := text[quoteIndex]
	position := quoteIndex + 1
	newlines := 0
	triple := position+1 < len(text) && text[position] == quote && text[position+1] == quote
	if triple {
		position += 2
	}
	for position < len(text) {
		char := text[position]
		if char == '\\' && position+1 < len(text) {
			if text[position+1] == '\n' {
				newlines++
			}
			position += 2
			continue
		}
		if char == '\n' {
			newlines++
			position++
			continue
		}
		if triple {
			if char == quote && position+2 < len(text) && text[position+1] == quote && text[position+2] == quote {
				position += 3
				return position, newlines, text[quoteIndex:position]
			}
			position++
			continue
		}
		if char == quote {
			position++
			return position, newlines, text[quoteIndex:position]
		}
		position++
	}
	return position, newlines, text[quoteIndex:position]
}

func goStatements(r harness.Reporter, path, relative string) []repositoryStatement {
	r.Helper()
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, path, nil, 0)
	if err != nil {
		r.Fatalf("cannot parse %s: %v", path, err)
	}
	const helperPath = "script/test/pinsuite/release/fixture/repo.go"
	var helperStart, helperEnd token.Pos
	if relative == helperPath {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if ok && function.Name.Name == "CommitFixture" {
				helperStart, helperEnd = function.Pos(), function.End()
			}
		}
	}
	statements := make([]repositoryStatement, 0)
	skipHelper := func(node ast.Node) bool {
		return !helperStart.IsValid() || node.Pos() < helperStart || node.End() > helperEnd
	}
	ast.Inspect(file, func(node ast.Node) bool {
		stmt, ok := node.(ast.Stmt)
		if !ok || !skipHelper(node) {
			return true
		}
		words := goStatementWords(stmt)
		if len(words) > 0 {
			statements = append(statements, repositoryStatement{line: fileSet.Position(stmt.Pos()).Line, words: words})
		}
		return true
	})
	for _, declaration := range file.Decls {
		gen, ok := declaration.(*ast.GenDecl)
		if !ok || (gen.Tok != token.VAR && gen.Tok != token.CONST) {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			words := collectGoWords(valueSpec)
			if len(words) > 0 {
				statements = append(statements, repositoryStatement{
					line: fileSet.Position(valueSpec.Pos()).Line, words: words,
				})
			}
		}
	}
	return statements
}

// goStatementWords collects the words a statement contributes itself, without the
// nested statement lists. Compound-statement headers (conditions, range expressions,
// switch tags, case lists and outer call arguments around function literals) belong
// to the statement, while its nested statements and FuncLit bodies are scanned
// independently when the AST walk reaches them. Inits and posts that are statements
// are visited as statements in their own right, so scanning them here would double
// count.
func goStatementWords(stmt ast.Stmt) []string {
	switch value := stmt.(type) {
	case *ast.BlockStmt, *ast.CommClause, *ast.TypeSwitchStmt, *ast.LabeledStmt, *ast.SelectStmt:
		return nil
	case *ast.IfStmt:
		return collectGoWords(value.Cond)
	case *ast.ForStmt:
		return collectGoWords(value.Cond)
	case *ast.RangeStmt:
		return collectGoWords(value.X)
	case *ast.SwitchStmt:
		return collectGoWords(value.Tag)
	case *ast.CaseClause:
		words := make([]string, 0)
		for _, expression := range value.List {
			words = append(words, collectGoWords(expression)...)
		}
		return words
	default:
		return collectGoWords(stmt)
	}
}

func collectGoWords(node ast.Node) []string {
	if node == nil {
		return nil
	}
	words := make([]string, 0)
	selectorIdents := map[*ast.Ident]bool{}
	ast.Inspect(node, func(child ast.Node) bool {
		switch value := child.(type) {
		case nil:
			return false
		case *ast.FuncLit:
			return false
		case *ast.SelectorExpr:
			if value.Sel.Name == "git" {
				selectorIdents[value.Sel] = true
				words = append(words, "git")
			}
		case *ast.Ident:
			if value.Name == "git" && !selectorIdents[value] {
				words = append(words, "git")
			}
		case *ast.BasicLit:
			if value.Kind == token.STRING {
				decoded, err := strconv.Unquote(value.Value)
				if err != nil {
					decoded = strings.Trim(value.Value, "\"`")
				}
				words = append(words, literalWordsBody(decoded)...)
			}
		}
		return true
	})
	return words
}

func statementNamesRepositoryWrite(words []string) bool {
	for index, word := range words {
		if word != "git" {
			continue
		}
		for _, later := range words[index+1:] {
			if repositoryWritingSubcommands[later] {
				return true
			}
		}
	}
	return false
}

func HandRolledRepositorySites(r harness.Reporter, root string) map[string][]int {
	r.Helper()
	base := filepath.Join(root, "script", "test")
	paths := make([]string, 0)
	err := filepath.WalkDir(base, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "target" || entry.Name() == "__pycache__" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".py", ".sh", ".go":
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		r.Fatalf("cannot walk %s: %v", base, err)
	}
	sort.Strings(paths)
	sites := map[string][]int{}
	for _, path := range paths {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			r.Fatalf("cannot relativize %s: %v", path, err)
		}
		name := filepath.ToSlash(relative)
		var statements []repositoryStatement
		switch filepath.Ext(path) {
		case ".sh":
			statements = shellStatements(r, path)
		case ".py":
			statements = pythonStatements(r, path)
		default:
			statements = goStatements(r, path, name)
		}
		for _, statement := range statements {
			if statementNamesRepositoryWrite(statement.words) {
				sites[name] = append(sites[name], statement.line)
			}
		}
	}
	return sites
}

func CensusProblems(r harness.Reporter, root string, exempt map[string]Exemption) []string {
	r.Helper()
	sites := HandRolledRepositorySites(r, root)
	names := make([]string, 0, len(sites))
	for name := range sites {
		names = append(names, name)
	}
	sort.Strings(names)
	problems := make([]string, 0)
	for _, name := range names {
		lines := sites[name]
		reviewed, ok := exempt[name]
		reason := "no reviewed exemption"
		if ok {
			reason = reviewed.Reason
		} else {
			reviewed = Exemption{}
		}
		if len(lines) != reviewed.Count {
			lineTexts := make([]string, 0, len(lines))
			for _, line := range lines {
				lineTexts = append(lineTexts, strconv.Itoa(line))
			}
			problems = append(problems, fmt.Sprintf("%s: %s (reviewed %d: %s)",
				name, strings.Join(lineTexts, ", "), reviewed.Count, reason))
		}
	}
	return problems
}
