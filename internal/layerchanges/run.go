package layerchanges

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/alexflint/go-arg"
)

// Options are the validated command-line inputs to the selector.
type Options struct {
	EventName   string
	EventPath   string
	Output      string
	EvidenceDir string
}

type arguments struct {
	EventName   string `arg:"--event-name,required" placeholder:"EVENT" help:"pull_request, push or workflow_dispatch"`
	EventPath   string `arg:"--event-path,required" placeholder:"FILE" help:"the workflow event payload"`
	Output      string `arg:"--output,required" placeholder:"FILE" help:"the GitHub output file to append matrix and has_layers to"`
	EvidenceDir string `arg:"--evidence-dir" placeholder:"DIR" help:"write selection.json and summary.txt here"`
	LogLevel    string `arg:"--log-level" placeholder:"LEVEL" help:"debug, info, warn or error (default warn)"`
}

func (arguments) Description() string {
	return "Select the example-layer build rows a workflow event needs."
}

// Run parses the layer-changes grammar and executes it.
func Run(ctx context.Context, root string, argv []string, stdout, stderr io.Writer) int {
	var parsed arguments
	parser, err := arg.NewParser(arg.Config{
		Program: "avm-ci layer-changes",
		Out:     stderr,
		Exit:    func(int) {},
	}, &parsed)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "layer-changes: %v\n", err)
		return 2
	}
	if err := parser.Parse(argv); err != nil {
		if errors.Is(err, arg.ErrHelp) {
			parser.WriteHelp(stdout)
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "layer-changes: %v\n", err)
		parser.WriteHelp(stderr)
		return 2
	}
	if parsed.EventName == "" || parsed.EventPath == "" || parsed.Output == "" {
		_, _ = fmt.Fprintln(stderr, "layer-changes: --event-name, --event-path and --output are required")
		return 2
	}
	if _, err := ParseEventKind(parsed.EventName); err != nil {
		_, _ = fmt.Fprintf(stderr, "layer-changes: %v\n", err)
		return 2
	}
	configureLogging(stderr, parsed.LogLevel)
	return Execute(ctx, root, Options{
		EventName:   parsed.EventName,
		EventPath:   parsed.EventPath,
		Output:      parsed.Output,
		EvidenceDir: parsed.EvidenceDir,
	}, stdout, stderr)
}

func configureLogging(stderr io.Writer, level string) {
	parsed := slog.LevelWarn
	switch strings.ToLower(level) {
	case "debug":
		parsed = slog.LevelDebug
	case "info":
		parsed = slog.LevelInfo
	case "warn", "":
		parsed = slog.LevelWarn
	case "error":
		parsed = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: parsed})))
}

// Execute turns one event into the workflow matrix and evidence.
func Execute(ctx context.Context, root string, options Options, stdout, stderr io.Writer) int {
	record := Record{
		Event:       options.EventName,
		CheckoutSHA: headSha(ctx, root),
	}
	evidence := options.EvidenceDir
	fail := func(err error) int {
		message := err.Error()
		if message == "" {
			message = "error"
		}
		record.Failure = message
		record.HasFailure = true
		if record.Reasons == nil {
			record.Reasons = []string{}
		}
		if evidence != "" {
			_ = WriteEvidence(evidence, record)
		}
		// One prefix per line: git's refusal is several lines and every line must
		// name its writer (#286, PR #331).
		for _, line := range pythonSplitLines(message) {
			_, _ = fmt.Fprintf(stderr, "layer-changes: %s\n", line)
		}
		return 1
	}
	raw, err := os.ReadFile(options.EventPath)
	if err != nil {
		return fail(err)
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fail(err)
	}
	event, err := ParseEvent(options.EventName, payload)
	if err != nil {
		return fail(err)
	}
	record.setDiff(event)
	paths, err := ChangedPaths(ctx, root, event)
	if err != nil {
		return fail(err)
	}
	layers, err := DiscoverLayers(root)
	if err != nil {
		return fail(err)
	}
	selection, err := SelectLayers(layers, paths, event.AllLayers, DiscoverEgressLayers(root, layers))
	if err != nil {
		return fail(err)
	}
	matrix := MatrixFor(selection)
	reasons := append([]string{}, selection.Reasons...)
	if event.Reason != "" {
		reasons = append([]string{event.Reason}, reasons...)
	}
	record.setResult(paths, matrix, reasons, selection)
	if evidence != "" {
		if err := WriteEvidence(evidence, record); err != nil {
			return fail(err)
		}
	}
	if err := WriteOutputs(options.Output, matrix, len(selection.Jobs()) > 0); err != nil {
		return fail(err)
	}
	if _, err := io.WriteString(stdout, Summarize(record)); err != nil {
		return fail(err)
	}
	return 0
}
