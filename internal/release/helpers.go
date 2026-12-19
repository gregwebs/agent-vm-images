package release

import (
	"encoding/json"
	"path/filepath"
)

func jsonMarshalIndentNewline(value any) ([]byte, error) {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func filepathEvalSymlinks(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

func resolvePathLenient(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		if absolute, err := filepath.Abs(resolved); err == nil {
			return absolute
		}
		return resolved
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

// Exported wrappers keep the CLI wiring on the same validators the release
// programs use internally.
func ReadJSON(path string) (map[string]any, error) { return readJSON(path) }

func AtomicJSON(path string, value any) error { return atomicJSON(path, value) }

func jsonNumber(text string) any { return json.Number(text) }
