package layerbuild

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// inspectDocument is the decoded shape of one `docker image inspect` log. The
// shell used jq -er queries; Go decodes the same JSON and reproduces the query
// rules that apply to the accepted and rejected shapes. The named formatting
// divergences are recorded in ADR 0017.
func decodeInspect(path string) (any, bool) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, true
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, true
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, true
	}
	return value, false
}

func renderInspectScalar(value any) (string, bool) {
	switch typed := value.(type) {
	case nil:
		return "", false
	case bool:
		if !typed {
			return "", false
		}
		return "true", true
	case string:
		return typed, true
	case json.Number:
		return typed.String(), true
	case []any, map[string]any:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	}
}

// inspectID reproduces jq -er '.[0].Id' for the query's accepted shapes.
func inspectID(path string) (string, bool) {
	document, malformed := decodeInspect(path)
	if malformed || document == nil {
		return "", false
	}
	array, isArray := document.([]any)
	if !isArray || len(array) == 0 {
		return "", false
	}
	element, isObject := array[0].(map[string]any)
	if !isObject {
		return "", false
	}
	raw, present := element["Id"]
	if !present {
		return "", false
	}
	return renderInspectScalar(raw)
}

// inspectPlatform reproduces jq -er '.[0] | .Os + "/" + .Architecture'. A
// top-level null or absent first element behaves as null and yields "/".
func inspectPlatform(path string) (string, bool) {
	document, malformed := decodeInspect(path)
	if malformed {
		return "", false
	}
	var element any
	switch typed := document.(type) {
	case nil:
		element = nil
	case []any:
		if len(typed) > 0 {
			element = typed[0]
		}
	default:
		return "", false
	}
	var object map[string]any
	switch typed := element.(type) {
	case nil:
		return "/", true
	case map[string]any:
		object = typed
	default:
		return "", false
	}
	osValue, osOK := platformPart(object["Os"])
	architecture, architectureOK := platformPart(object["Architecture"])
	if !osOK || !architectureOK {
		return "", false
	}
	return osValue + "/" + architecture, true
}

func platformPart(value any) (string, bool) {
	switch typed := value.(type) {
	case nil:
		return "", true
	case string:
		return typed, true
	default:
		return "", false
	}
}

// inspectSize reproduces jq -er '.[0].Size' for the built image.
func inspectSize(path string) (string, bool) {
	document, malformed := decodeInspect(path)
	if malformed || document == nil {
		return "", false
	}
	array, isArray := document.([]any)
	if !isArray || len(array) == 0 {
		return "", false
	}
	element, isObject := array[0].(map[string]any)
	if !isObject {
		return "", false
	}
	raw, present := element["Size"]
	if !present {
		return "", false
	}
	return renderInspectScalar(raw)
}

func validImageID(value string) bool {
	if !strings.HasPrefix(value, "sha256:") {
		return false
	}
	digest := strings.TrimPrefix(value, "sha256:")
	if digest == "" {
		return false
	}
	return allLowerHex(digest)
}

func allLowerHex(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func digitsOnly(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

// readParent extracts and validates the single literal BASE_IMAGE argument.
func readParent(root, context string) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(context), "Dockerfile")
	body, err := os.ReadFile(path)
	parent := ""
	count := 0
	if err == nil {
		for _, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(line, "ARG BASE_IMAGE=") {
				parent = strings.TrimPrefix(line, "ARG BASE_IMAGE=")
				count++
			}
		}
	}
	if count != 1 {
		return "", fmt.Errorf("%s/Dockerfile must have exactly one literal ARG BASE_IMAGE, found %d", context, count)
	}
	if !strings.HasPrefix(parent, ParentRepository+"@sha256:") {
		got := parent
		if got == "" {
			got = "nothing"
		}
		return "", fmt.Errorf("parent must be a released %s digest, got %s", ParentRepository, got)
	}
	digest := strings.TrimPrefix(parent, ParentRepository+"@sha256:")
	if len(digest) != 64 || !allLowerHex(digest) {
		return "", fmt.Errorf("parent digest is not 64 lowercase hex: %s", parent)
	}
	return parent, nil
}

// buildkitVersions returns every BuildKit version line's last field, matching
// awk '/BuildKit version:/ { print $NF }' joined across lines.
func buildkitVersions(logPath string) string {
	body, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	versions := []string{}
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.Contains(line, "BuildKit version:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		versions = append(versions, fields[len(fields)-1])
	}
	return strings.Join(versions, "\n")
}

// firstLine returns the first line of a phase log with its trailing newline
// removed, matching shell command substitution around `head -n 1`.
func firstLine(logPath string) string {
	body, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	text := string(body)
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		return text[:index]
	}
	return text
}

func unameMachine() string {
	output, err := exec.Command("uname", "-m").Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(output), "\r\n")
}

func nativePlatformFor(machine string) string {
	switch machine {
	case "x86_64", "amd64":
		return "linux/amd64"
	case "arm64", "aarch64":
		return "linux/arm64"
	default:
		return "unknown"
	}
}
