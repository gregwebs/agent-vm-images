package goplsfixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Must panics with one fixture failure: a mutation that cannot be applied is a
// test defect, never a pass.
func Must(err error) {
	if err != nil {
		panic(err)
	}
}

// DecodeJSON decodes one JSON value keeping numbers as json.Number.
func DecodeJSON(raw []byte) any {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		panic(err)
	}
	return value
}

// AsObject asserts a decoded JSON object.
func AsObject(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	object, ok := value.(map[string]any)
	if !ok {
		panic(fmt.Sprintf("not an object: %T", value))
	}
	return object
}

// AsArray asserts a decoded JSON array.
func AsArray(value any) []any {
	if value == nil {
		return []any{}
	}
	array, ok := value.([]any)
	if !ok {
		panic(fmt.Sprintf("not an array: %T", value))
	}
	return array
}

// CloneJSON deep-copies one decoded JSON value.
func CloneJSON(value any) any {
	raw, err := json.Marshal(value)
	Must(err)
	return DecodeJSON(raw)
}

// ReadPinDocument reads one closure directory's pin.json.
func ReadPinDocument(directory string) map[string]any {
	body, err := os.ReadFile(filepath.Join(directory, "pin.json"))
	Must(err)
	return AsObject(DecodeJSON(body))
}

// EncodePinJSON renders a pin document the way the suites write it.
func EncodePinJSON(pin map[string]any) []byte {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	Must(encoder.Encode(pin))
	return buffer.Bytes()
}

// WritePinDocument writes a pin document.
func WritePinDocument(directory string, pin map[string]any) {
	Must(os.WriteFile(filepath.Join(directory, "pin.json"), EncodePinJSON(pin), 0o644))
}
