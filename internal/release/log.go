package release

import (
	"io"
	"log/slog"
	"os"
	"strings"
)

// Logger is the structured logger the CLI configures from
// AVM_RELEASE_LOG_LEVEL. Commands keep their human stderr contract and emit
// diagnostic phases through slog.
var Logger = slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))

func ConfigureLogging(stderr io.Writer) {
	level := slog.LevelWarn
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AVM_RELEASE_LOG_LEVEL"))) {
	case "debug":
		level = slog.LevelDebug
	case "info":
		level = slog.LevelInfo
	case "warn", "warning", "":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	Logger = slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(Logger)
}

func slogDebug(message string, args ...any) {
	Logger.Debug(message, args...)
}
