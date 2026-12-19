package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// TraceSink is the context-scoped evidence callback from release_trace.
type TraceSink func(argv []string, status int, stdout, stderr []byte)

type traceContextKey struct{}

// WithTraceSink attaches the verify evidence sink that command runners and
// attestation checks emit into.
func WithTraceSink(ctx context.Context, sink TraceSink) context.Context {
	return context.WithValue(ctx, traceContextKey{}, sink)
}

func emitTrace(ctx context.Context, argv []string, status int, stdout, stderr []byte) {
	if ctx == nil {
		return
	}
	sink, _ := ctx.Value(traceContextKey{}).(TraceSink)
	if sink != nil {
		sink(argv, status, stdout, stderr)
	}
}

// CommandError mirrors subprocess.CalledProcessError. It keeps stderr so callers
// that surface an external verifier's refusal (parent-pin maintenance) show the
// reason rather than only the exit status.
type CommandError struct {
	Argv   []string
	Code   int
	Stderr []byte
}

func (e *CommandError) Error() string {
	text := fmt.Sprintf("Command %q returned non-zero exit status %d.", e.Argv, e.Code)
	if len(e.Stderr) > 0 {
		text += ": " + string(e.Stderr)
	}
	return text
}

// CaptureCommand is the one captured-command status/evidence policy used by
// verify checks and transport controls.
func CaptureCommand(ctx context.Context, argv []string, path string, env []string, timeout time.Duration,
	rejection bool, rejectionStderr bool) ([]byte, error) {
	started := time.Now()
	childCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		childCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	command := exec.CommandContext(childCtx, argv[0], argv[1:]...)
	command.Env = env
	stdout := &limitedWriter{}
	stderr := &limitedWriter{}
	command.Stdout = stdout
	command.Stderr = stderr
	err := command.Run()
	status := 0
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			status = exitError.ExitCode()
		} else if childCtx.Err() != nil {
			status = 124
		} else {
			return nil, err
		}
	}
	line, _ := json.Marshal(map[string]any{
		"argv":             argv,
		"status":           status,
		"duration_seconds": time.Since(started).Seconds(),
	})
	evidence := append(append(append([]byte(nil), line...), '\n'), stdout.Bytes()...)
	evidence = append(evidence, stderr.Bytes()...)
	if writeErr := os.WriteFile(path, evidence, 0o600); writeErr != nil {
		return nil, writeErr
	}
	if (status == 0) == rejection {
		return nil, fmt.Errorf("unexpected status %d: %v; evidence %s", status, argv, path)
	}
	if rejection && rejectionStderr {
		return append(append([]byte(nil), stdout.Bytes()...), stderr.Bytes()...), nil
	}
	return stdout.Bytes(), nil
}

type limitedWriter struct {
	buffer []byte
}

func (w *limitedWriter) Write(data []byte) (int, error) {
	w.buffer = append(w.buffer, data...)
	return len(data), nil
}

func (w *limitedWriter) Bytes() []byte { return w.buffer }

func envSlice(values map[string]string) []string {
	if values == nil {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	// exec does not care about order; sorting keeps fixture logs stable.
	sortStrings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func environMap() map[string]string {
	result := make(map[string]string)
	for _, entry := range os.Environ() {
		if index := indexByte(entry, '='); index >= 0 {
			result[entry[:index]] = entry[index+1:]
		}
	}
	return result
}

func indexByte(text string, target byte) int {
	for index := 0; index < len(text); index++ {
		if text[index] == target {
			return index
		}
	}
	return -1
}

func copyEnv(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func withEnv(source map[string]string, overrides map[string]string, remove ...string) map[string]string {
	result := copyEnv(source)
	for _, key := range remove {
		delete(result, key)
	}
	for key, value := range overrides {
		result[key] = value
	}
	return result
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
