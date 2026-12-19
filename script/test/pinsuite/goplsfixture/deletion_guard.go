package goplsfixture

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// DeletionTable is one prohibition table: what must not come back, and where it
// is looked for.
type DeletionTable struct {
	Files          []string
	Names          []string
	Modules        []string
	Definitions    []string
	Digests        []string
	Machinery      []string
	MachineryScope []string
	MachineryLabel string
	ExemptionOwner string
	ExemptionStart string
	ExemptionEnd   string
}

// Finding is one rule broken, with the files that broke it.
type Finding struct {
	Rule  string
	Paths []string
}

func (f Finding) String() string {
	shown := f.Paths
	if len(shown) > 6 {
		shown = shown[:6]
	}
	return fmt.Sprintf("%s (%v)", f.Rule, shown)
}

// Tracked lists every tracked path relative to root. A failing git is an error.
func Tracked(root string) ([]string, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git ls-files failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var paths []string
	for _, name := range strings.Split(stdout.String(), "\x00") {
		if name != "" {
			paths = append(paths, name)
		}
	}
	return paths, nil
}

// WithoutRegion cuts the table's own exemption region out of the one file that
// owns the table.
func WithoutRegion(relative, body, owner, start, end string) string {
	if filepath.ToSlash(filepath.Clean(relative)) != filepath.ToSlash(filepath.Clean(owner)) {
		return body
	}
	first := strings.Index(body, start)
	if first < 0 {
		return body
	}
	lastIndex := strings.Index(body[first+len(start):], end)
	if lastIndex < 0 {
		return body
	}
	last := first + len(start) + lastIndex
	return body[:first] + body[last:]
}

func without(relative, body string, table DeletionTable) string {
	if table.ExemptionOwner == "" {
		return body
	}
	return WithoutRegion(relative, body, table.ExemptionOwner, table.ExemptionStart, table.ExemptionEnd)
}

// Scan applies one table to one file set and returns findings.
func Scan(files [][2]string, table DeletionTable) []Finding {
	listing := map[string]bool{}
	for _, file := range files {
		listing[file[0]] = true
	}
	findings := []Finding{}
	for _, path := range table.Files {
		if listing[path] {
			findings = append(findings, Finding{Rule: path + " is not in the tracked listing", Paths: []string{path}})
		}
	}
	bodies := make([][2]string, 0, len(files))
	for _, file := range files {
		bodies = append(bodies, [2]string{file[0], without(file[0], file[1], table)})
	}
	for _, name := range table.Names {
		broken := []string{}
		for _, file := range bodies {
			if strings.Contains(file[1], name) {
				broken = append(broken, file[0])
			}
		}
		if len(broken) > 0 {
			findings = append(findings, Finding{
				Rule: fmt.Sprintf("no tracked file names '%s'", name), Paths: broken})
		}
	}
	imports := map[string][]string{}
	definitions := map[string][]string{}
	for _, name := range table.Modules {
		imports[name] = nil
	}
	for _, name := range table.Definitions {
		definitions[name] = nil
	}
	unreadable := []string{}
	for _, file := range bodies {
		if !strings.HasSuffix(file[0], ".py") {
			continue
		}
		modules, defined, ok := PythonNames(file[1])
		if !ok {
			unreadable = append(unreadable, file[0])
			continue
		}
		for _, name := range table.Modules {
			if modules[name] {
				imports[name] = append(imports[name], file[0])
			}
		}
		for _, name := range table.Definitions {
			if defined[name] {
				definitions[name] = append(definitions[name], file[0])
			}
		}
	}
	if (len(table.Modules) > 0 || len(table.Definitions) > 0) && len(unreadable) > 0 {
		findings = append(findings, Finding{
			Rule:  "every tracked Python file parses, so the import scan covers it",
			Paths: unreadable})
	}
	for _, name := range table.Modules {
		if len(imports[name]) > 0 {
			findings = append(findings, Finding{
				Rule:  fmt.Sprintf("no tracked Python file imports '%s'", name),
				Paths: imports[name]})
		}
	}
	for _, name := range table.Definitions {
		if len(definitions[name]) > 0 {
			findings = append(findings, Finding{
				Rule:  fmt.Sprintf("no tracked Python file defines '%s'", name),
				Paths: definitions[name]})
		}
	}
	if len(table.Digests) > 0 {
		wanted := map[string]bool{}
		for _, digest := range table.Digests {
			wanted[digest] = true
		}
		copied := []string{}
		for _, file := range bodies {
			if wanted[SHA256Hex([]byte(file[1]))] {
				copied = append(copied, file[0])
			}
		}
		if len(copied) > 0 {
			findings = append(findings, Finding{
				Rule:  "no tracked file is a byte copy of a deleted file",
				Paths: copied})
		}
	}
	if len(table.Machinery) > 0 {
		scoped := [][2]string{}
		for _, file := range files {
			matched := false
			for _, prefix := range table.MachineryScope {
				if strings.HasPrefix(file[0], prefix) {
					matched = true
					break
				}
			}
			if matched {
				scoped = append(scoped, [2]string{file[0], without(file[0], file[1], table)})
			}
		}
		for _, name := range table.Machinery {
			broken := []string{}
			for _, file := range scoped {
				if strings.Contains(file[1], name) {
					broken = append(broken, file[0])
				}
			}
			if len(broken) > 0 {
				findings = append(findings, Finding{
					Rule:  fmt.Sprintf("%s do not name '%s'", table.MachineryLabel, name),
					Paths: broken})
			}
		}
	}
	return findings
}

type pyToken struct {
	kind string // ident, string, number, op, newline, semicolon
	text string
}

// tokenizePython is a lightweight lexical pass: it removes comments and string
// contents so import and definition detection sees only code, and detects an
// unterminated string or bracket. It is a lexical guard, not a full grammar.
func tokenizePython(body string) ([]pyToken, bool) {
	var tokens []pyToken
	runes := []rune(body)
	n := len(runes)
	i := 0
	for i < n {
		c := runes[i]
		switch {
		case c == '#':
			for i < n && runes[i] != '\n' {
				i++
			}
		case c == '\n':
			tokens = append(tokens, pyToken{"newline", "\n"})
			i++
		case c == '\\' && i+1 < n && runes[i+1] == '\n':
			i += 2
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '"' || c == '\'':
			quote := c
			triple := i+2 < n && runes[i+1] == quote && runes[i+2] == quote
			if triple {
				i += 3
			} else {
				i++
			}
			closed := false
			for i < n {
				if runes[i] == '\\' {
					i += 2
					continue
				}
				if triple {
					if i+2 < n && runes[i] == quote && runes[i+1] == quote && runes[i+2] == quote {
						i += 3
						closed = true
						break
					}
					i++
				} else {
					if runes[i] == quote {
						i++
						closed = true
						break
					}
					if runes[i] == '\n' {
						break
					}
					i++
				}
			}
			if !closed {
				return nil, false
			}
			tokens = append(tokens, pyToken{"string", ""})
		case c == ';':
			tokens = append(tokens, pyToken{"semicolon", ";"})
			i++
		case c >= '0' && c <= '9':
			start := i
			for i < n && ((runes[i] >= '0' && runes[i] <= '9') || runes[i] == '.' ||
				runes[i] == '_' || runes[i] == 'x' || (runes[i] >= 'a' && runes[i] <= 'f') ||
				(runes[i] >= 'A' && runes[i] <= 'F')) {
				i++
			}
			tokens = append(tokens, pyToken{"number", string(runes[start:i])})
		case isIdentStart(c):
			start := i
			for i < n && isIdentPart(runes[i]) {
				i++
			}
			tokens = append(tokens, pyToken{"ident", string(runes[start:i])})
		default:
			// Multi-character operators are irrelevant for the scanner except == etc.
			tokens = append(tokens, pyToken{"op", string(c)})
			i++
		}
	}
	// Bracket balance. Curly braces appear in dicts/sets and f-string contents were
	// consumed as strings; they must still balance in valid source.
	stack := []rune{}
	for _, token := range tokens {
		if token.kind != "op" {
			continue
		}
		switch token.text {
		case "(", "[", "{":
			stack = append(stack, rune(token.text[0]))
		case ")", "]", "}":
			if len(stack) == 0 {
				return nil, false
			}
			open := stack[len(stack)-1]
			expected := map[rune]rune{'(': ')', '[': ']', '{': '}'}[open]
			if rune(token.text[0]) != expected {
				return nil, false
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) != 0 {
		return nil, false
	}
	return tokens, true
}

func isIdentStart(c rune) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c > 127
}

func isIdentPart(c rune) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// PythonNames reads one Python file's imported roots and defined names.
func PythonNames(body string) (map[string]bool, map[string]bool, bool) {
	tokens, ok := tokenizePython(body)
	if !ok {
		return nil, nil, false
	}
	imported := map[string]bool{}
	defined := map[string]bool{}
	// Drop newlines inside brackets for statement scanning.
	var flat []pyToken
	depth := 0
	for _, token := range tokens {
		if token.kind == "op" {
			switch token.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		if token.kind == "newline" && depth > 0 {
			continue
		}
		flat = append(flat, token)
	}
	// Split into statements on newline/semicolon at depth zero.
	statements := [][]pyToken{}
	current := []pyToken{}
	depth = 0
	for _, token := range flat {
		if token.kind == "op" {
			switch token.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		if (token.kind == "newline" || token.kind == "semicolon") && depth == 0 {
			if len(current) > 0 {
				statements = append(statements, current)
				current = nil
			}
			continue
		}
		current = append(current, token)
	}
	if len(current) > 0 {
		statements = append(statements, current)
	}
	for _, statement := range statements {
		identAt := func(index int) string {
			if index >= 0 && index < len(statement) && statement[index].kind == "ident" {
				return statement[index].text
			}
			return ""
		}
		first := identAt(0)
		if first == "import" {
			// Split on commas at bracket depth zero; first identifier of each part.
			for _, part := range splitTopLevel(statement[1:], ",") {
				if name := firstIdent(part); name != "" {
					imported[name] = true
				}
			}
			continue
		}
		if first == "from" {
			// Module between from and import.
			importIndex := -1
			for index, token := range statement {
				if token.kind == "ident" && token.text == "import" {
					importIndex = index
					break
				}
			}
			if importIndex > 1 {
				for _, token := range statement[1:importIndex] {
					if token.kind == "ident" {
						imported[token.text] = true
						break
					}
				}
			}
			if importIndex >= 0 && importIndex+1 < len(statement) {
				for _, part := range splitTopLevel(statement[importIndex+1:], ",") {
					if name := firstIdent(part); name != "" && name != "*" {
						imported[name] = true
					}
				}
			}
			continue
		}
		if first == "async" && identAt(1) == "def" {
			if name := identAt(2); name != "" {
				defined[name] = true
			}
			continue
		}
		if first == "def" || first == "class" {
			if name := identAt(1); name != "" {
				defined[name] = true
			}
			continue
		}
	}
	return imported, defined, true
}

func firstIdent(tokens []pyToken) string {
	for _, token := range tokens {
		if token.kind == "ident" {
			return token.text
		}
		if token.kind == "string" {
			continue
		}
	}
	return ""
}

func splitTopLevel(tokens []pyToken, separator string) [][]pyToken {
	parts := [][]pyToken{}
	current := []pyToken{}
	depth := 0
	for _, token := range tokens {
		if token.kind == "op" {
			switch token.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		if depth == 0 && token.kind == "op" && token.text == separator {
			parts = append(parts, current)
			current = nil
			continue
		}
		current = append(current, token)
	}
	parts = append(parts, current)
	return parts
}

// SortedFindingRules returns sorted rule names for diagnostics.
func SortedFindingRules(findings []Finding) []string {
	rules := make([]string, 0, len(findings))
	for _, finding := range findings {
		rules = append(rules, finding.Rule)
	}
	sort.Strings(rules)
	return rules
}
