package layerchanges

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

// ChangedPaths diffs the event's own endpoints: a PR compares from the merge
// base, so a base branch that advanced after the branch was cut does not appear
// as a change; a push compares its endpoints.
func ChangedPaths(ctx context.Context, root string, event ChangeEvent) ([]string, error) {
	if event.AllLayers {
		return []string{}, nil
	}
	if event.Base == nil || event.Head == nil {
		return nil, refuse("%s event without both diff endpoints", event.Kind)
	}
	if err := requireCommit(ctx, root, *event.Base, "base"); err != nil {
		return nil, err
	}
	if err := requireCommit(ctx, root, *event.Head, "head"); err != nil {
		return nil, err
	}
	separator := ".."
	if event.Kind == EventPullRequest {
		separator = "..."
	}
	raw, err := gitOutput(ctx, root, gitTimeout, "diff", "--no-renames", "--name-only", "-z",
		fmt.Sprintf("%s%s%s", *event.Base, separator, *event.Head), "--")
	if err != nil {
		return nil, err
	}
	// A rename is reported as its delete and its add, so both sides are matched;
	// NUL-delimited names keep a newline inside a path as one entry.
	paths := make([]string, 0)
	for _, chunk := range bytes.Split(raw, []byte{0}) {
		if len(chunk) != 0 {
			paths = append(paths, string(chunk))
		}
	}
	return paths, nil
}

// requireCommit checks that a comparison endpoint is present, falling back to
// exactly one bounded fetch of that object. No API and no guessing.
func requireCommit(ctx context.Context, root string, sha Sha, role string) error {
	if _, err := gitOutput(ctx, root, gitTimeout, "cat-file", "-e", fmt.Sprintf("%s^{commit}", sha)); err == nil {
		return nil
	}
	if _, err := gitOutput(ctx, root, fetchTimeout, "fetch", "--no-tags", "origin", string(sha)); err != nil {
		return refuse("%s commit %s is absent and the %s failed: %v",
			role, sha, describeFetch(fetchTimeout), err)
	}
	if !commitPresent(ctx, root, sha) {
		return refuse("%s commit %s is still absent after a bounded fetch", role, sha)
	}
	return nil
}

func commitPresent(ctx context.Context, root string, sha Sha) bool {
	_, err := gitOutput(ctx, root, gitTimeout, "cat-file", "-e", fmt.Sprintf("%s^{commit}", sha))
	return err == nil
}

// describeFetch names the one fetch the guard makes from the bound it actually
// passed, so the refusal and the call cannot disagree about whether there was a
// bound at all.
func describeFetch(timeoutSeconds int) string {
	if timeoutSeconds <= 0 {
		return "git fetch from origin with no bound"
	}
	return fmt.Sprintf("bounded git fetch from origin (%gs)", float64(timeoutSeconds))
}

// gitOutput runs one git child with stderr captured. Every argument, a validated
// Sha included, is one argv entry; no shell ever sees it.
func gitOutput(ctx context.Context, root string, timeoutSeconds int, args ...string) ([]byte, error) {
	argv := append([]string{"-C", root}, args...)
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()
	slog.Debug("git", "root", root, "args", strings.Join(args, " "))
	command := exec.CommandContext(runCtx, "git", argv...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, refuse("git %s timed out after %gs", args[0], float64(timeoutSeconds))
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		detail := strings.TrimSpace(stderr.String())
		return nil, refuse("git %s failed: %s", args[0], detail)
	}
	return nil, refuse("cannot run git: %v", err)
}

// headSha records the checked-out commit for evidence. A repository without a
// HEAD (or an unreadable one) records the empty value rather than failing the
// event before its own refusal can be written.
func headSha(ctx context.Context, root string) string {
	out, err := gitOutput(ctx, root, gitTimeout, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
