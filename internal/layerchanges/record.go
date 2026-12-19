package layerchanges

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Record is one selection's evidence. Optional fields distinguish an absent key
// (a failure before the event parsed) from a present empty one.
type Record struct {
	Event        string
	CheckoutSHA  string
	DiffBase     *string
	DiffHead     *string
	AllLayers    *bool
	Failure      string
	HasFailure   bool
	ChangedPaths []string
	Matrix       *Matrix
	Reasons      []string
	Removed      []string
	Selected     []string
	HasResult    bool
}

func (r *Record) setDiff(event ChangeEvent) {
	base := ""
	if event.Base != nil {
		base = event.Base.String()
	}
	head := ""
	if event.Head != nil {
		head = event.Head.String()
	}
	allLayers := event.AllLayers
	r.DiffBase = &base
	r.DiffHead = &head
	r.AllLayers = &allLayers
}

func (r *Record) setResult(paths []string, matrix Matrix, reasons []string, selection Selection) {
	r.HasResult = true
	r.ChangedPaths = paths
	r.Matrix = &matrix
	r.Reasons = reasons
	r.Removed = layerNames(selection.Removed)
	r.Selected = layerNames(selection.Layers)
}

func layerNames(layers []LayerName) []string {
	names := make([]string, 0, len(layers))
	for _, layer := range layers {
		names = append(names, string(layer))
	}
	return names
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// value is the evidence object with keys the encoder sorts alphabetically,
// matching the predecessor's sort_keys serialization.
func (r Record) value() map[string]any {
	value := map[string]any{
		"event":        r.Event,
		"checkout_sha": r.CheckoutSHA,
		"reasons":      nonNilStrings(r.Reasons),
	}
	if r.DiffBase != nil {
		value["diff_base"] = *r.DiffBase
	}
	if r.DiffHead != nil {
		value["diff_head"] = *r.DiffHead
	}
	if r.AllLayers != nil {
		value["all_layers"] = *r.AllLayers
	}
	if r.HasFailure {
		value["failure"] = r.Failure
	}
	if r.HasResult {
		value["changed_paths"] = nonNilStrings(r.ChangedPaths)
		value["matrix"] = r.matrixValue()
		value["removed"] = nonNilStrings(r.Removed)
		value["selected"] = nonNilStrings(r.Selected)
	}
	return value
}

func (r Record) matrixValue() map[string]any {
	include := []any{}
	if r.Matrix != nil {
		include = make([]any, 0, len(r.Matrix.Include))
		for _, row := range r.Matrix.Include {
			include = append(include, map[string]any{
				"layer":         row.Layer,
				"arch":          row.Arch,
				"platform":      row.Platform,
				"runner":        row.Runner,
				"timeout":       row.Timeout,
				"build_timeout": row.BuildTimeout,
			})
		}
	}
	return map[string]any{"include": include}
}

// Summarize renders the human-readable evidence summary, including on failure.
func Summarize(record Record) string {
	checkout := record.CheckoutSHA
	if checkout == "" {
		checkout = "unknown"
	}
	diffBase := "-"
	if record.DiffBase != nil && *record.DiffBase != "" {
		diffBase = *record.DiffBase
	}
	diffHead := "-"
	if record.DiffHead != nil && *record.DiffHead != "" {
		diffHead = *record.DiffHead
	}
	lines := []string{
		fmt.Sprintf("event: %s", record.Event),
		fmt.Sprintf("checkout: %s", checkout),
		fmt.Sprintf("diff: %s...%s", diffBase, diffHead),
	}
	if record.HasFailure && record.Failure != "" {
		lines = append(lines, fmt.Sprintf("FAILED: %s", record.Failure))
		return strings.Join(lines, "\n") + "\n"
	}
	for _, path := range record.ChangedPaths {
		lines = append(lines, fmt.Sprintf("changed: %s", path))
	}
	for _, reason := range record.Reasons {
		lines = append(lines, fmt.Sprintf("reason: %s", reason))
	}
	for _, name := range record.Removed {
		lines = append(lines, fmt.Sprintf("removed: %s", name))
	}
	rows := []Row{}
	if record.Matrix != nil {
		rows = record.Matrix.Include
	}
	lines = append(lines, fmt.Sprintf("rows: %d", len(rows)))
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("row: %s %s %s %dm build %dm",
			row.Layer, row.Platform, row.Runner, row.Timeout, row.BuildTimeout))
	}
	return strings.Join(lines, "\n") + "\n"
}

// WriteOutputs appends the two GitHub output lines. An empty selection must be
// exactly {"include":[]} rather than a placeholder row.
func WriteOutputs(output string, matrix Matrix, hasLayers bool) error {
	matrixJSON, err := json.Marshal(matrix)
	if err != nil {
		return err
	}
	var payload bytes.Buffer
	fmt.Fprintf(&payload, "matrix=%s\n", matrixJSON)
	if hasLayers {
		payload.WriteString("has_layers=true\n")
	} else {
		payload.WriteString("has_layers=false\n")
	}
	handle, err := os.OpenFile(output, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	if _, err := handle.Write(payload.Bytes()); err != nil {
		_ = handle.Close()
		return err
	}
	return handle.Close()
}

// WriteEvidence writes selection.json and summary.txt into directory.
func WriteEvidence(directory string, record Record) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	selection, err := os.Create(filepath.Join(directory, "selection.json"))
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(selection)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(record.value()); err != nil {
		_ = selection.Close()
		return err
	}
	if err := selection.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "summary.txt"),
		[]byte(Summarize(record)), 0o644)
}

// pythonSplitLines matches str.splitlines for the diagnostics git produces: a
// trailing newline does not create an empty final line, while an interior one
// does.
func pythonSplitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := make([]string, 0)
	start := 0
	for index := 0; index < len(text); {
		if text[index] == '\n' || text[index] == '\r' {
			lines = append(lines, text[start:index])
			if text[index] == '\r' && index+1 < len(text) && text[index+1] == '\n' {
				index++
			}
			index++
			start = index
			continue
		}
		index++
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}
