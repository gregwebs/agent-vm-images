// Command stubs is the agent-versions fixture's multi-call fake for curl, npm
// and cosign. A call it does not recognise appends one line to STUB_VIOLATIONS
// and exits non-zero; the suite's run funnel fails on any violation regardless
// of the product's status.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/orderedjson"
)

func appendFile(envName, line string) {
	path := os.Getenv(envName)
	if path == "" {
		return
	}
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	defer func() { _ = handle.Close() }()
	_, _ = handle.WriteString(line + "\n")
}

func logArgs() {
	appendFile("STUB_LOG", strings.Join(os.Args[1:], " "))
}

func violate(code int, message string) {
	appendFile("STUB_VIOLATIONS", message)
	fmt.Fprintln(os.Stderr, message)
	os.Exit(code)
}

func curl() int {
	args := os.Args[1:]
	logArgs()
	if os.Getenv("STUB_CURL_FAIL") == "1" {
		return 1
	}
	url := args[len(args)-1]
	switch {
	case strings.Contains(url, "openai/codex"):
		fmt.Print(os.Getenv("STUB_CODEX"))
	case strings.Contains(url, "claude-code-releases/latest"):
		fmt.Print(os.Getenv("STUB_CLAUDE"))
	case strings.HasSuffix(url, "/manifests/linux_amd64.json"):
		fmt.Println(os.Getenv("STUB_AGY_AMD64"))
	case strings.HasSuffix(url, "/manifests/linux_arm64.json"):
		fmt.Println(os.Getenv("STUB_AGY_ARM64"))
	default:
		violate(22, "stub curl: unexpected url: "+url)
	}
	return 0
}

func cooldownDocument(tool, ceiling string) string {
	override := os.Getenv("STUB_" + strings.ToUpper(tool) + "_TIME")
	if override != "" {
		value, err := orderedjson.Decode([]byte(override))
		if err != nil {
			violate(1, "stub npm: cannot decode the cooldown map: "+err.Error())
		}
		object, err := orderedjson.ObjectValue(value, "time map")
		if err != nil {
			violate(1, "stub npm: the cooldown map is not an object: "+err.Error())
		}
		keys := object.Keys()
		versions := make([]orderedjson.Value, 0, len(keys))
		for _, key := range keys {
			versions = append(versions, orderedjson.Value(key))
		}
		document := orderedjson.New()
		document.Set("versions", versions)
		document.Set("time", object)
		return string(orderedjson.Compact(document))
	}
	versions := []orderedjson.Value{orderedjson.Value(ceiling)}
	timeMap := orderedjson.New()
	timeMap.Set(ceiling, orderedjson.Value("2020-01-01T00:00:00.000Z"))
	document := orderedjson.New()
	document.Set("versions", versions)
	document.Set("time", timeMap)
	return string(orderedjson.Compact(document))
}

func codexCeiling() string {
	raw := os.Getenv("STUB_CODEX")
	var document map[string]any
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		return ""
	}
	tag, _ := document["tag_name"].(string)
	tag = strings.TrimPrefix(tag, "rust-v")
	tag = strings.TrimPrefix(tag, "v")
	return tag
}

func npm() int {
	logArgs()
	if os.Getenv("STUB_NPM_FAIL") == "1" {
		return 1
	}
	joined := strings.Join(os.Args[1:], " ")
	switch joined {
	case "view @opencode/cli dist-tags.latest":
		fmt.Println(os.Getenv("STUB_OPENCODE"))
	case "view @github/copilot dist-tags.latest":
		fmt.Println(os.Getenv("STUB_COPILOT"))
	case "view @openai/codex versions time --json":
		fmt.Println(cooldownDocument("codex", codexCeiling()))
	case "view @opencode/cli versions time --json":
		fmt.Println(cooldownDocument("opencode", os.Getenv("STUB_OPENCODE")))
	case "view @anthropic-ai/claude-code versions time --json":
		fmt.Println(cooldownDocument("claude", os.Getenv("STUB_CLAUDE")))
	case "view @github/copilot versions time --json":
		fmt.Println(cooldownDocument("copilot", os.Getenv("STUB_COPILOT")))
	default:
		violate(1, "stub npm: unexpected arguments: "+joined)
	}
	return 0
}

func cosign() int {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(`{"gitVersion":"v2.4.1"}`)
		return 0
	}
	return 0
}

func main() {
	name := filepath.Base(os.Args[0])
	switch name {
	case "curl":
		os.Exit(curl())
	case "npm":
		os.Exit(npm())
	case "cosign":
		os.Exit(cosign())
	default:
		violate(1, "stub: unexpected tool: "+name)
	}
}
