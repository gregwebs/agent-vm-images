package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const JSONCapBase = 16 * 1024 * 1024

var JSONCap int64 = JSONCapBase

// decodeJSON is the strict JSON reader the Python release programs expressed
// with object_pairs_hook=json.loads: duplicate object keys are refused, numbers
// keep their lexical form so callers can distinguish an integer from a float,
// and trailing data is an error.
func decodeJSON(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8 in JSON document")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := parseJSONValue(decoder)
	if err != nil {
		return nil, normalizeJSONError(err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("extra data")
		}
		return nil, normalizeJSONError(err)
	}
	return value, nil
}

func normalizeJSONError(err error) error {
	text := err.Error()
	if strings.Contains(text, "looking for beginning of object key string") ||
		strings.Contains(text, "invalid character") && strings.Contains(text, "object key") {
		return fmt.Errorf("Expecting property name enclosed in double quotes: %s", text) //nolint:staticcheck // preserves Python json diagnostic
	}
	return err
}

func parseJSONValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		result := make(map[string]any)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, errors.New("Expecting property name enclosed in double quotes") //nolint:staticcheck // preserves Python json diagnostic
			}
			if _, duplicate := result[key]; duplicate {
				return nil, errors.New("duplicate JSON key")
			}
			value, err := parseJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			result[key] = value
		}
		end, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		if end != json.Delim('}') {
			return nil, errors.New("Expecting ',' delimiter") //nolint:staticcheck // preserves Python json diagnostic
		}
		return result, nil
	case '[':
		result := make([]any, 0)
		for decoder.More() {
			value, err := parseJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			result = append(result, value)
		}
		end, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		if end != json.Delim(']') {
			return nil, errors.New("Expecting ',' delimiter") //nolint:staticcheck // preserves Python json diagnostic
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
}

func readJSON(path string) (map[string]any, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > JSONCap {
		return nil, fmt.Errorf("invalid/oversized JSON file: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("invalid/oversized JSON file: %s", path)
	}
	value, err := decodeJSON(data)
	if err != nil {
		return nil, err
	}
	result, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("JSON object required") //nolint:staticcheck // frozen release diagnostic
	}
	return result, nil
}

func atomicJSON(path string, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".validated-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := temporary.Write(encoded); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func encodeJSONCompact(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		return []byte("null")
	}
	return encoded
}

func jsonCanonical(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func jsonEqual(left, right any) bool {
	return bytes.Equal([]byte(jsonCanonical(left)), []byte(jsonCanonical(right)))
}

func mapping(value any, context string) (map[string]any, error) {
	result, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: JSON object required", context)
	}
	return result, nil
}

func sequence(value any, context string) ([]any, error) {
	result, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: JSON array required", context)
	}
	return result, nil
}

func objectKeys(value any, keys ...string) (map[string]any, error) {
	result, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected exact fields %v", sortedStrings(keys))
	}
	if len(result) != len(keys) {
		return nil, fmt.Errorf("expected exact fields %v", sortedStrings(keys))
	}
	for _, key := range keys {
		if _, present := result[key]; !present {
			return nil, fmt.Errorf("expected exact fields %v", sortedStrings(keys))
		}
	}
	return result, nil
}

func sortedStrings(values []string) []string {
	result := append([]string(nil), values...)
	sort.Strings(result)
	return result
}

func stringValue(value any, context string) (string, error) {
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s: string required", context)
	}
	return text, nil
}

// integerValue accepts only a JSON integer token, matching Python's
// `type(value) is int` checks that reject booleans and floats.
func integerValue(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		switch typed := value.(type) {
		case int:
			return int64(typed), true
		case int64:
			return typed, true
		default:
			return 0, false
		}
	}
	text := number.String()
	if text == "" || strings.ContainsAny(text, ".eE+") {
		return 0, false
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

func positive(value any) (int64, error) {
	number, ok := integerValue(value)
	if !ok || number <= 0 {
		return 0, errors.New("expected positive integer")
	}
	return number, nil
}

func positiveInt64(value int64) (int64, error) {
	if value <= 0 {
		return 0, errors.New("expected positive integer")
	}
	return value, nil
}

func jsonNumberFloat(value any) (float64, bool, error) {
	number, ok := value.(json.Number)
	if !ok {
		switch typed := value.(type) {
		case int:
			return float64(typed), true, nil
		case int64:
			return float64(typed), true, nil
		case float64:
			return typed, true, nil
		default:
			return 0, false, nil
		}
	}
	parsed, err := strconv.ParseFloat(number.String(), 64)
	if err != nil {
		return 0, false, err
	}
	return parsed, true, nil
}

func pythonSortedJSON(value any) string {
	// Python's json.dumps(value, sort_keys=True) uses ", " and ": " separators.
	// One evidence digest is written that way, so reproduce its byte layout.
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			parts = append(parts, encodeJSONString(key)+": "+pythonSortedJSON(typed[key]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case string:
		return encodeJSONString(typed)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case nil:
		return "null"
	default:
		return jsonCanonical(typed)
	}
}

func encodeJSONString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
