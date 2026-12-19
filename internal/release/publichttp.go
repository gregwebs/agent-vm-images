package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// PublicEnv is the deliberate allowlist for anonymous transfers: no proxies,
// netrc, curlrc, TLS overrides or tokens.
func PublicEnv() map[string]string {
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/bin:/bin"
	}
	return map[string]string{
		"PATH":            path,
		"HOME":            "/nonexistent",
		"CURL_HOME":       "/nonexistent",
		"XDG_CONFIG_HOME": "/nonexistent",
	}
}

// Transfer bounds bytes even with chunked/no-length bodies and discards partial
// outputs. It keeps the curl child interface the release contract and fixtures
// observe instead of replacing the transport with a second HTTP client.
func Transfer(ctx context.Context, argv []string, destination string, limit int64) error {
	if limit <= 0 {
		return errors.New("positive HTTP byte limit required")
	}
	commandArgv := append([]string{"curl", "-q", "--netrc-file", "/dev/null", "--max-filesize",
		strconv.FormatInt(limit, 10)}, argv...)
	command := exec.CommandContext(ctx, commandArgv[0], commandArgv[1:]...)
	command.Env = envSlice(PublicEnv())
	stdout, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		return err
	}
	output, openErr := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if openErr != nil {
		_ = killWait(command)
		return openErr
	}
	created := true
	cleanup := func() {
		if command.Process != nil && command.ProcessState == nil {
			_ = command.Process.Kill()
		}
		_ = command.Wait()
		if created {
			_ = os.Remove(destination)
		}
	}
	digest := sha256.New()
	var size int64
	buffer := make([]byte, 65536)
	for {
		read, readErr := stdout.Read(buffer)
		if read > 0 {
			size += int64(read)
			if size > limit {
				_ = output.Close()
				cleanup()
				return errors.New("HTTP response exceeds byte limit") //nolint:staticcheck // frozen release diagnostic
			}
			if _, writeErr := output.Write(buffer[:read]); writeErr != nil {
				_ = output.Close()
				cleanup()
				return writeErr
			}
			_, _ = digest.Write(buffer[:read])
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			_ = output.Close()
			cleanup()
			return readErr
		}
	}
	if err := output.Close(); err != nil {
		cleanup()
		return err
	}
	status := 0
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-time.After(10 * time.Second):
		cleanup()
		return errors.New("HTTP transport wait timed out") //nolint:staticcheck // frozen release diagnostic
	}
	if waitErr != nil {
		if exitError, ok := waitErr.(*exec.ExitError); ok {
			status = exitError.ExitCode()
		} else {
			status = 1
		}
	}
	if !containsString(argv, "--config") {
		payload := encodeJSONCompact(map[string]any{
			"received_bytes": size,
			"sha256":         "sha256:" + hex.EncodeToString(digest.Sum(nil)),
		})
		emitTrace(ctx, commandArgv, status, payload, nil)
	}
	if status != 0 {
		cleanup()
		return fmt.Errorf("HTTP transport failed (curl exit %d)", status) //nolint:staticcheck // frozen release diagnostic
	}
	return nil
}

func killWait(command *exec.Cmd) error {
	if command.Process != nil && command.ProcessState == nil {
		_ = command.Process.Kill()
	}
	return command.Wait()
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
