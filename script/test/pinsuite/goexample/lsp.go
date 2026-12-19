package goexample

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	workspaceURI      = "file:///work"
	closeReason       = "the session closed before answering"
	defaultDeadline   = 60.0
	expectedFormatted = "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(greeting())\n}\n"
)

type lspError struct{ reason string }

func (e *lspError) Error() string { return e.reason }

func failf(format string, args ...any) error {
	return &lspError{fmt.Sprintf(format, args...)}
}

// RunFakeGopls is the deliberately unreliable LSP server fixture.
func RunFakeGopls(mode, project string, stdin io.Reader, stdout, stderr io.Writer) int {
	valid := map[string]bool{"healthy": true, "no-diagnostics": true,
		"wrong-definition": true, "corrupt-formatting": true, "hang": true, "crash": true}
	if !valid[mode] {
		_, _ = fmt.Fprintf(stderr, "fake-gopls: unknown mode %q\n", mode)
		return 2
	}
	if mode == "crash" {
		_, _ = fmt.Fprintln(stderr, "fake-gopls: crashing on purpose")
		return 1
	}
	greetBody, err := os.ReadFile(joinPath(project, "greet.go"))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fake-gopls: %v\n", err)
		return 1
	}
	definitionLine := 0
	for index, line := range strings.Split(string(greetBody), "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "func greeting(") {
			definitionLine = index
			break
		}
	}
	reader := bufio.NewReader(stdin)
	for {
		message, err := readMessage(reader)
		if err != nil || message == nil {
			return 0
		}
		method, _ := message["method"].(string)
		if method == "" {
			continue
		}
		if method == "exit" {
			return 0
		}
		if _, hasID := message["id"]; !hasID {
			if method == "textDocument/didChange" {
				params, _ := message["params"].(map[string]any)
				changes, _ := params["contentChanges"].([]any)
				if len(changes) > 0 {
					change, _ := changes[0].(map[string]any)
					text, _ := change["text"].(string)
					textDocument, _ := params["textDocument"].(map[string]any)
					uri, _ := textDocument["uri"].(string)
					if strings.Contains(text, "var _ int") && mode != "no-diagnostics" {
						_ = writeMessage(stdout, map[string]any{
							"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
							"params": map[string]any{
								"uri": uri,
								"diagnostics": []any{map[string]any{
									"range": map[string]any{
										"start": map[string]any{"line": 7, "character": 0},
										"end":   map[string]any{"line": 7, "character": 16},
									},
									"severity": 1,
									"source":   "fake-gopls",
									"message":  "cannot use \"x\" (untyped string constant) as int value in variable declaration",
								}},
							},
						})
					}
				}
			}
			continue
		}
		if mode == "hang" {
			time.Sleep(3600 * time.Second)
		}
		var result any
		switch method {
		case "initialize":
			result = map[string]any{"capabilities": map[string]any{
				"textDocumentSync": 2, "definitionProvider": true,
				"hoverProvider": true, "documentFormattingProvider": true,
			}}
		case "textDocument/definition":
			target := "greet.go"
			line := definitionLine
			if mode == "wrong-definition" {
				target = "main.go"
				line = 0
			}
			result = map[string]any{
				"uri": "file:///work/" + target,
				"range": map[string]any{
					"start": map[string]any{"line": line, "character": 0},
					"end":   map[string]any{"line": line, "character": 20},
				},
			}
		case "textDocument/hover":
			result = map[string]any{"contents": map[string]any{
				"kind": "markdown", "value": "```go\nfunc greeting() string\n```"}}
		case "textDocument/formatting":
			newText := "\tfmt.Println(greeting())\n"
			if mode == "corrupt-formatting" {
				newText = ""
			}
			result = []any{map[string]any{
				"range": map[string]any{
					"start": map[string]any{"line": 5, "character": 0},
					"end":   map[string]any{"line": 6, "character": 0},
				},
				"newText": newText,
			}}
		}
		_ = writeMessage(stdout, map[string]any{
			"jsonrpc": "2.0", "id": message["id"], "result": result})
	}
}

func joinPath(directory, name string) string {
	if strings.HasSuffix(directory, string(os.PathSeparator)) {
		return directory + name
	}
	return directory + string(os.PathSeparator) + name
}

func readMessage(reader *bufio.Reader) (map[string]any, error) {
	length := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return nil, io.EOF
		}
		stripped := strings.TrimSpace(line)
		if stripped == "" {
			break
		}
		name, value, found := strings.Cut(stripped, ":")
		if found && strings.EqualFold(strings.TrimSpace(name), "content-length") {
			parsed := 0
			for _, digit := range strings.TrimSpace(value) {
				if digit < '0' || digit > '9' {
					return nil, fmt.Errorf("malformed content-length")
				}
				parsed = parsed*10 + int(digit-'0')
			}
			length = parsed
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("no content-length")
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}
	var message map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.UseNumber()
	if err := decoder.Decode(&message); err != nil {
		return nil, err
	}
	return message, nil
}

func writeMessage(stream io.Writer, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stream, "Content-Length: %d\r\n\r\n", len(body))
	if err != nil {
		return err
	}
	_, err = stream.Write(body)
	return err
}

type lspClient struct {
	deadline   float64
	nextID     int
	messages   chan map[string]any
	process    *exec.Cmd
	stdin      io.WriteCloser
	transcript *os.File
	serverLog  *os.File
}

func newLspClient(command []string, deadline float64, logPath string, stderr io.Writer) (*lspClient, error) {
	client := &lspClient{deadline: deadline, messages: make(chan map[string]any, 64)}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stderr = io.Discard
	if logPath != "" {
		transcript, err := os.Create(logPath)
		if err != nil {
			return nil, err
		}
		client.transcript = transcript
		serverLogPath := strings.TrimSuffix(logPath, ".log") + ".server.log"
		if !strings.HasSuffix(logPath, ".log") {
			serverLogPath = logPath + ".server.log"
		}
		serverLog, err := os.Create(serverLogPath)
		if err != nil {
			_ = transcript.Close()
			return nil, err
		}
		client.serverLog = serverLog
		cmd.Stderr = serverLog
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		client.cleanup()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		client.cleanup()
		return nil, err
	}
	client.stdin = stdin
	if err := cmd.Start(); err != nil {
		client.cleanup()
		return nil, err
	}
	client.process = cmd
	_ = stderr
	go client.readLoop(stdout)
	return client, nil
}

func (c *lspClient) cleanup() {
	if c.transcript != nil {
		_ = c.transcript.Close()
	}
	if c.serverLog != nil {
		_ = c.serverLog.Close()
	}
}

func (c *lspClient) record(direction string, payload any) {
	if c.transcript == nil {
		return
	}
	encoded, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(c.transcript, "%s %s\n", direction, encoded)
	_ = c.transcript.Sync()
}

func (c *lspClient) readLoop(stdout io.Reader) {
	reader := bufio.NewReader(stdout)
	for {
		message, err := readMessage(reader)
		if err != nil || message == nil {
			c.messages <- nil
			return
		}
		c.record("<-", message)
		c.messages <- message
	}
}

func (c *lspClient) send(payload map[string]any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	c.record("->", payload)
	if _, err := fmt.Fprintf(c.stdin, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return err
	}
	_, err = c.stdin.Write(body)
	return err
}

func (c *lspClient) notify(method string, params map[string]any) error {
	payload := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		payload["params"] = params
	}
	return c.send(payload)
}

func (c *lspClient) await(predicate func(map[string]any) bool, what string) (map[string]any, error) {
	deadline := time.Now().Add(time.Duration(c.deadline * float64(time.Second)))
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, failf("%s: no answer within %gs", what, c.deadline)
		}
		select {
		case message := <-c.messages:
			if message == nil {
				status := "running"
				if c.process != nil && c.process.ProcessState != nil {
					status = fmt.Sprint(c.process.ProcessState.ExitCode())
				}
				return nil, failf("%s: %s (server exit %s)", what, closeReason, status)
			}
			if method, hasMethod := message["method"]; hasMethod && method != nil {
				if _, hasID := message["id"]; hasID {
					c.answer(message)
					continue
				}
			}
			if predicate(message) {
				return message, nil
			}
		case <-time.After(remaining):
			return nil, failf("%s: no answer within %gs", what, c.deadline)
		}
	}
}

func (c *lspClient) answer(message map[string]any) {
	method, _ := message["method"].(string)
	var result any
	switch method {
	case "workspace/configuration":
		params, _ := message["params"].(map[string]any)
		items, _ := params["items"].([]any)
		values := make([]any, len(items))
		result = values
	case "workspace/workspaceFolders":
		result = []any{map[string]any{"uri": workspaceURI, "name": "work"}}
	}
	_ = c.send(map[string]any{"jsonrpc": "2.0", "id": message["id"], "result": result})
}

func (c *lspClient) request(method string, params map[string]any, what string) (any, error) {
	c.nextID++
	identifier := c.nextID
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": identifier,
		"method": method, "params": params}); err != nil {
		return nil, err
	}
	reply, err := c.await(func(message map[string]any) bool {
		_, ok := numberEqual(message["id"], identifier)
		_, hasMethod := message["method"]
		return ok && !hasMethod
	}, what)
	if err != nil {
		return nil, err
	}
	if errorValue, hasError := reply["error"]; hasError && errorValue != nil {
		return nil, failf("%s: the server returned %v", what, errorValue)
	}
	return reply["result"], nil
}

func (c *lspClient) close() int {
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	done := make(chan error, 1)
	process := c.process
	go func() { done <- process.Wait() }()
	select {
	case <-done:
		status := process.ProcessState.ExitCode()
		c.cleanup()
		return status
	case <-time.After(time.Duration(c.deadline * float64(time.Second))):
		_ = process.Process.Kill()
		<-done
		c.cleanup()
		return process.ProcessState.ExitCode()
	}
}

func numberEqual(value any, expected int) (bool, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		return err == nil && int(parsed) == expected, true
	case float64:
		return int(typed) == expected, true
	}
	return false, false
}

func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		return int(parsed), err == nil
	case float64:
		return int(typed), typed == float64(int(typed))
	case int:
		return typed, true
	}
	return 0, false
}

func flattened(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		parts := []string{}
		for _, child := range typed {
			parts = append(parts, flattened(child))
		}
		return strings.Join(parts, " ")
	case []any:
		parts := []string{}
		for _, child := range typed {
			parts = append(parts, flattened(child))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func offsetOf(text, needle string) (int, int, error) {
	index := strings.Index(text, needle)
	if index < 0 {
		return 0, 0, failf("the fixture has no %q", needle)
	}
	line := strings.Count(text[:index], "\n")
	lastNewline := strings.LastIndex(text[:index], "\n")
	return line, index - (lastNewline + 1), nil
}

func lineOf(text, needle string) (int, error) {
	for number, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), needle) {
			return number, nil
		}
	}
	return 0, failf("the fixture has no line starting with '%s'", needle)
}

func definitionTargets(result any) []map[string]any {
	switch typed := result.(type) {
	case map[string]any:
		return []map[string]any{typed}
	case []any:
		found := []map[string]any{}
		for _, item := range typed {
			if object, ok := item.(map[string]any); ok {
				found = append(found, object)
			}
		}
		return found
	}
	return nil
}

func splitKeepEnds(text string) []string {
	lines := []string{}
	start := 0
	for index, char := range text {
		if char == '\n' {
			lines = append(lines, text[start:index+1])
			start = index + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

func applyEdits(text string, edits []any) (string, error) {
	lines := splitKeepEnds(text)
	offset := func(rangeObject any) (int, error) {
		object, ok := rangeObject.(map[string]any)
		if !ok {
			return 0, failf("formatting returned a malformed range: %v", rangeObject)
		}
		line, lineOK := intValue(object["line"])
		character, characterOK := intValue(object["character"])
		if !lineOK || !characterOK {
			return 0, failf("formatting returned a malformed position: %v", rangeObject)
		}
		if line < 0 || line > len(lines) || character < 0 {
			return 0, failf("formatting edit names line %d, character %d, which is outside the document", line, character)
		}
		if line == len(lines) {
			if character != 0 {
				return 0, failf("formatting edit names character %d past the last line", character)
			}
			return len(text), nil
		}
		if character > len(lines[line]) {
			return 0, failf("formatting edit names character %d past the end of line %d", character, line)
		}
		total := 0
		for _, item := range lines[:line] {
			total += len(item)
		}
		return total + character, nil
	}
	type placedEdit struct {
		start, end int
		newText    string
	}
	placed := []placedEdit{}
	for _, edit := range edits {
		object, ok := edit.(map[string]any)
		if !ok {
			return "", failf("formatting returned a malformed edit: %v", edit)
		}
		newText, ok := object["newText"].(string)
		if !ok {
			return "", failf("formatting returned an edit without text: %v", edit)
		}
		rangeObject, ok := object["range"].(map[string]any)
		if !ok {
			return "", failf("formatting returned an edit without a range: %v", edit)
		}
		start, err := offset(rangeObject["start"])
		if err != nil {
			return "", err
		}
		end, err := offset(rangeObject["end"])
		if err != nil {
			return "", err
		}
		if end < start {
			return "", failf("formatting returned a backwards range: %v", edit)
		}
		placed = append(placed, placedEdit{start, end, newText})
	}
	for i := 1; i < len(placed); i++ {
		for back := i; back > 0 && placed[back].start > placed[back-1].start; back-- {
			placed[back], placed[back-1] = placed[back-1], placed[back]
		}
	}
	result := text
	for _, edit := range placed {
		result = result[:edit.start] + edit.newText + result[edit.end:]
	}
	return result, nil
}

func runSession(client *lspClient, project string, stdout io.Writer) error {
	mainBody, err := os.ReadFile(joinPath(project, "main.go"))
	if err != nil {
		return failf("cannot run the session: %v", err)
	}
	greetBody, err := os.ReadFile(joinPath(project, "greet.go"))
	if err != nil {
		return failf("cannot run the session: %v", err)
	}
	mainText := string(mainBody)
	greetText := string(greetBody)
	callLine, callCharacter, err := offsetOf(mainText, "greeting()")
	if err != nil {
		return err
	}
	definitionLine, err := lineOf(greetText, "func greeting(")
	if err != nil {
		return err
	}
	brokenText := mainText + "\nvar _ int = \"x\"\n"
	misindented := "package main\n\nimport \"fmt\"\n\nfunc main() {\nfmt.Println(greeting())\n}\n"

	_, err = client.request("initialize", map[string]any{
		"processId":        nil,
		"clientInfo":       map[string]any{"name": "agent-vm-go-example"},
		"rootUri":          workspaceURI,
		"workspaceFolders": []any{map[string]any{"uri": workspaceURI, "name": "work"}},
		"capabilities": map[string]any{
			"workspace": map[string]any{"configuration": true, "workspaceFolders": true},
			"textDocument": map[string]any{
				"definition":         map[string]any{"linkSupport": true},
				"hover":              map[string]any{"contentFormat": []any{"markdown", "plaintext"}},
				"formatting":         map[string]any{},
				"publishDiagnostics": map[string]any{"relatedInformation": true},
				"synchronization":    map[string]any{"didSave": false},
			},
			"window": map[string]any{"workDoneProgress": true},
		},
	}, "initialize")
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, "lsp-smoke: ok   initialize")
	if err := client.notify("initialized", map[string]any{}); err != nil {
		return err
	}
	uri := workspaceURI + "/main.go"
	if err := client.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": uri, "languageId": "go",
			"version": 1, "text": mainText}}); err != nil {
		return err
	}
	position := map[string]any{"line": callLine, "character": callCharacter}
	definitionResult, err := client.request("textDocument/definition", map[string]any{
		"textDocument": map[string]any{"uri": uri}, "position": position}, "definition")
	if err != nil {
		return err
	}
	targets := definitionTargets(definitionResult)
	if len(targets) == 0 {
		return failf("definition: the server returned no location")
	}
	targetURI, _ := targets[0]["uri"].(string)
	if !strings.HasSuffix(targetURI, "/greet.go") {
		return failf("definition does not name greet.go: '%s'", targetURI)
	}
	rangeMap, _ := targets[0]["range"].(map[string]any)
	startMap, _ := rangeMap["start"].(map[string]any)
	startLine, _ := intValue(startMap["line"])
	if startLine != definitionLine {
		return failf("definition points at greet.go line %d, not %d", startLine, definitionLine)
	}
	_, _ = fmt.Fprintf(stdout, "lsp-smoke: ok   definition resolves to greet.go:%d\n", definitionLine+1)

	hoverResult, err := client.request("textDocument/hover", map[string]any{
		"textDocument": map[string]any{"uri": uri}, "position": position}, "hover")
	if err != nil {
		return err
	}
	hover := flattened(hoverResult)
	if !strings.Contains(strings.Join(strings.Fields(hover), " "), "func greeting() string") {
		preview := hover
		if len(preview) > 120 {
			preview = preview[:120]
		}
		return failf("hover does not describe the function: '%s'", preview)
	}
	_, _ = fmt.Fprintln(stdout, "lsp-smoke: ok   hover describes func greeting() string")

	if err := client.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": 2},
		"contentChanges": []any{map[string]any{"text": brokenText}},
	}); err != nil {
		return err
	}
	reportsCannotUse := func(message map[string]any) bool {
		if method, _ := message["method"].(string); method != "textDocument/publishDiagnostics" {
			return false
		}
		params, _ := message["params"].(map[string]any)
		if uriValue, _ := params["uri"].(string); uriValue != uri {
			return false
		}
		diagnostics, _ := params["diagnostics"].([]any)
		for _, diagnostic := range diagnostics {
			object, _ := diagnostic.(map[string]any)
			text, _ := object["message"].(string)
			if strings.Contains(text, "cannot use") {
				return true
			}
		}
		return false
	}
	if _, err := client.await(reportsCannotUse, "diagnostics for a type error"); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, "lsp-smoke: ok   a type error is published as a diagnostic")

	if err := client.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": 3},
		"contentChanges": []any{map[string]any{"text": misindented}},
	}); err != nil {
		return err
	}
	formattingResult, err := client.request("textDocument/formatting", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"options":      map[string]any{"tabSize": 4, "insertSpaces": false},
	}, "formatting")
	if err != nil {
		return err
	}
	edits, ok := formattingResult.([]any)
	if !ok || len(edits) == 0 {
		return failf("formatting produced no edits: %v", formattingResult)
	}
	formatted, err := applyEdits(misindented, edits)
	if err != nil {
		return err
	}
	if formatted != expectedFormatted {
		return failf("formatting does not produce the gofmt output; it produced '%s', not '%s'",
			formatted, expectedFormatted)
	}
	_, _ = fmt.Fprintf(stdout, "lsp-smoke: ok   formatting returns %d edit(s) that produce the gofmt output\n", len(edits))

	if _, err := client.request("shutdown", map[string]any{}, "shutdown"); err != nil {
		return err
	}
	if err := client.notify("exit", nil); err != nil {
		return err
	}
	status := client.close()
	if status != 0 {
		return failf("the session exited %d, not 0", status)
	}
	_, _ = fmt.Fprintln(stdout, "lsp-smoke: ok   shutdown and exit")
	return nil
}

// RunLspSmoke drives a real editor-facing LSP session against a command.
func RunLspSmoke(project, logPath string, deadline float64, command []string, stdout, stderr io.Writer) int {
	if len(command) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: lsp-smoke [--project DIR] [--log FILE] [--deadline SECONDS] -- CMD...")
		return 2
	}
	if deadline <= 0 {
		_, _ = fmt.Fprintln(stderr, "lsp-smoke: --deadline must be positive")
		return 2
	}
	client, err := newLspClient(command, deadline, logPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "lsp-smoke: FAIL cannot run the session: %v\n", err)
		return 1
	}
	if err := runSession(client, project, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "lsp-smoke: FAIL %s\n", err)
		client.close()
		return 1
	}
	return 0
}

// DefaultProject is the fixture project path beside this repository's checkout.
func DefaultProject(repoRoot string) string {
	return joinPath(joinPath(joinPath(joinPath(joinPath(repoRoot, "script"), "test"), "fixtures"), "go-example"), "project")
}
