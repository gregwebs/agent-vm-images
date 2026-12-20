package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var skipSelectors = map[string]bool{
	"Skip": true, "Skipf": true, "SkipNow": true, "RequireTools": true,
}

func scanSuiteSource(path string, source []byte) ([]string, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, imported := range parsed.Imports {
		decoded, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			problems = append(problems, files.Position(imported.Pos()).String()+" has an unreadable import path")
			continue
		}
		if decoded == "reflect" {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports reflect")
		}
		if decoded == "internal" || strings.HasPrefix(decoded, "internal/") ||
			strings.HasPrefix(decoded, "github.com/gregwebs/agent-vm-images/internal/") {
			problems = append(problems, files.Position(imported.Pos()).String()+" imports internal package "+decoded)
		}
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		selector, isSelector := node.(*ast.SelectorExpr)
		if !isSelector || !skipSelectors[selector.Sel.Name] {
			return true
		}
		var printed bytes.Buffer
		if err := printer.Fprint(&printed, token.NewFileSet(), selector.X); err != nil {
			printed.WriteString("expression")
		}
		problems = append(problems, files.Position(selector.Sel.Pos()).String()+": "+selector.Sel.Name+" on "+printed.String())
		return true
	})
	return problems, nil
}

func TestNoSkipCalls(t *testing.T) {
	paths := []string{"helpers.go"}
	scanned := 0
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("cannot read %s: %v", path, err)
		}
		problems, err := scanSuiteSource(path, body)
		if err != nil {
			t.Fatalf("cannot parse %s: %v", path, err)
		}
		scanned++
		for _, problem := range problems {
			t.Errorf("%s", problem)
		}
	}
	if scanned == 0 {
		t.Fatal("the scan read no source, so it is green over nothing")
	}
}

func TestSkipScan(t *testing.T) {
	rows := []struct {
		name    string
		source  string
		problem string
	}{
		{"skip", "package p\nfunc f(t *testing.T) { t.Skip(\"why\") }\n", "Skip on t"},
		{"skipf", "package p\nfunc f(t *testing.T) { t.Skipf(\"why\") }\n", "Skipf on t"},
		{"skipnow", "package p\nfunc f(t *testing.T) { t.SkipNow() }\n", "SkipNow on t"},
		{"method-value", "package p\nfunc f(t *testing.T) { skip := t.Skip; skip(\"why\") }\n", "Skip on t"},
		{"require-tools", "package p\nfunc f(t *testing.T) { harness.RequireTools(t, \"bash\") }\n", "RequireTools on harness"},
		{"internal-import", "package p\nimport \"github.com/gregwebs/agent-vm-images/internal/publication\"\n", "imports internal package"},
		{"reflect-import", "package p\nimport `reflect`\nvar _ = reflect.ValueOf\n", "imports reflect"},
		{"clean", "package p\nimport \"testing\"\nfunc f(t *testing.T) { t.Log(\"fine\") }\n", ""},
	}
	for _, row := range rows {
		problems, err := scanSuiteSource(row.name+".go", []byte(row.source))
		if err != nil {
			t.Fatalf("%s: cannot parse: %v", row.name, err)
		}
		if row.problem == "" {
			if len(problems) != 0 {
				t.Fatalf("%s: clean source reported %v", row.name, problems)
			}
			continue
		}
		found := false
		for _, problem := range problems {
			if strings.Contains(problem, row.problem) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: problems %v do not contain %q", row.name, problems, row.problem)
		}
	}
}

// TestBuildLockedRacesDirectWrapper races BuildLocked against the real
// script/build/avm-pin.sh --fixture path (not only other BuildLocked callers).
// The wrapper itself must serialize and atomically publish its shared output so
// a direct tracked caller cannot truncate the bytes BuildLocked copies.
func TestBuildLockedRacesDirectWrapper(t *testing.T) {
	root := Repository(t)
	wrapper := filepath.Join(root, "script", "build", "avm-pin.sh")
	canonical := filepath.Join(root, "target", "avm-pin-bin", "avm-pin-fixture")
	runWrapper := func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, "bash", wrapper, "--fixture")
		command.Dir = root
		output, err := command.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return "", fmt.Errorf("the direct wrapper failed: %v: %s", err, strings.TrimSpace(string(exit.Stderr)))
			}
			return "", err
		}
		return strings.TrimSpace(string(output)), nil
	}
	referencePath, err := runWrapper()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(referencePath) != canonical {
		t.Fatalf("the wrapper printed %s, want %s", referencePath, canonical)
	}
	reference, err := os.ReadFile(referencePath)
	if err != nil {
		t.Fatalf("cannot read the reference binary: %v", err)
	}
	if len(reference) < 1<<20 {
		t.Fatalf("the reference binary is only %d bytes", len(reference))
	}
	referenceHash := sha256.Sum256(reference)

	name := fmt.Sprintf("direct-wrapper-race-%d", os.Getpid())
	copyParent := filepath.Join(root, "target", "pin-suite", name)
	t.Cleanup(func() { _ = os.RemoveAll(copyParent) })

	type published struct {
		path string
		info os.FileInfo
		hash [32]byte
		size int
	}
	const directWorkers = 2
	const directRounds = 3
	const lockedWorkers = 2
	const lockedRounds = 3
	start := make(chan struct{})
	failures := make(chan error, directWorkers*directRounds+lockedWorkers*lockedRounds)
	results := make(chan published, lockedWorkers*lockedRounds)
	var wait sync.WaitGroup
	for index := 0; index < directWorkers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			for round := 0; round < directRounds; round++ {
				path, err := runWrapper()
				if err != nil {
					failures <- err
					return
				}
				if filepath.Clean(path) != canonical {
					failures <- fmt.Errorf("the direct wrapper printed %s, want %s", path, canonical)
					return
				}
			}
		}()
	}
	for index := 0; index < lockedWorkers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			for round := 0; round < lockedRounds; round++ {
				path, err := BuildLocked(root, name, func() (string, error) { return runWrapper() })
				if err != nil {
					failures <- fmt.Errorf("BuildLocked failed: %w", err)
					return
				}
				info, err := os.Stat(path)
				if err != nil {
					failures <- fmt.Errorf("cannot stat published copy %s: %w", path, err)
					return
				}
				body, err := os.ReadFile(path)
				if err != nil {
					failures <- fmt.Errorf("cannot read published copy %s: %w", path, err)
					return
				}
				results <- published{path: path, info: info, hash: sha256.Sum256(body), size: len(body)}
			}
		}()
	}
	close(start)
	wait.Wait()
	close(failures)
	close(results)
	for err := range failures {
		t.Fatal(err)
	}
	// Force one more direct publication after every copy was returned.
	if _, err := runWrapper(); err != nil {
		t.Fatal(err)
	}
	shared, err := os.ReadFile(canonical)
	if err != nil {
		t.Fatalf("cannot read the direct wrapper output: %v", err)
	}
	if sha256.Sum256(shared) != referenceHash {
		t.Fatal("the direct wrapper did not publish the same complete binary")
	}
	seen := map[string]bool{}
	checked := 0
	for result := range results {
		if seen[result.path] {
			t.Fatalf("two callers received the same path %s", result.path)
		}
		seen[result.path] = true
		checked++
		if result.size != len(reference) || result.hash != referenceHash {
			t.Fatalf("published copy %s is %d bytes (%x), want the %d-byte complete binary (%x)",
				result.path, result.size, result.hash, len(reference), referenceHash)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		command := exec.CommandContext(ctx, result.path, "--help")
		output, runErr := command.CombinedOutput()
		cancel()
		if runErr != nil {
			t.Fatalf("published copy %s cannot run: %v\n%s", result.path, runErr, output)
		}
		if !strings.Contains(string(output), "Maintainer pin writers") {
			t.Fatalf("published copy %s printed unexpected help output:\n%s", result.path, output)
		}
		after, err := os.Stat(result.path)
		if err != nil {
			t.Fatalf("cannot restat published copy %s: %v", result.path, err)
		}
		if !os.SameFile(result.info, after) {
			t.Fatalf("published copy %s was replaced after it was returned", result.path)
		}
		final, err := os.ReadFile(result.path)
		if err != nil {
			t.Fatalf("cannot reread published copy %s: %v", result.path, err)
		}
		if len(final) != result.size || sha256.Sum256(final) != result.hash {
			t.Fatalf("published copy %s was rewritten after it was returned", result.path)
		}
	}
	if checked != lockedWorkers*lockedRounds {
		t.Fatalf("checked %d published copies, want %d", checked, lockedWorkers*lockedRounds)
	}
}

// TestBuildLockedPinsThroughPausedDirectWrapperRewrite pauses the real direct
// wrapper after an in-place compiler output write leaves the shared path partial.
// BuildLocked must still publish the previous complete binary, and the direct
// wrapper must publish its complete output by rename rather than rewriting the
// shared path in place.
func TestBuildLockedPinsThroughPausedDirectWrapperRewrite(t *testing.T) {
	root := Repository(t)
	wrapper := filepath.Join(root, "script", "build", "avm-pin.sh")
	canonical := filepath.Join(root, "target", "avm-pin-bin", "avm-pin-fixture")
	runDirect := func(environment []string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, "bash", wrapper, "--fixture")
		command.Dir = root
		if environment != nil {
			command.Env = environment
		}
		output, err := command.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return "", fmt.Errorf("the direct wrapper failed: %v: %s", err, strings.TrimSpace(string(exit.Stderr)))
			}
			return "", err
		}
		return strings.TrimSpace(string(output)), nil
	}
	baseline, err := runDirect(nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(baseline) != canonical {
		t.Fatalf("the direct wrapper printed %s, want %s", baseline, canonical)
	}
	reference, err := os.ReadFile(canonical)
	if err != nil {
		t.Fatalf("cannot read the reference binary: %v", err)
	}
	if len(reference) < 1<<20 {
		t.Fatalf("the reference binary is only %d bytes", len(reference))
	}
	referenceHash := sha256.Sum256(reference)

	shimDir := t.TempDir()
	marker := filepath.Join(shimDir, "partial")
	release := filepath.Join(shimDir, "release")
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("cannot locate go: %v", err)
	}
	WriteFileMode(t, filepath.Join(shimDir, "go"), []byte(`#!/usr/bin/env bash
set -euo pipefail
staged="$SHIM_DIR/build.$$"
args=()
target=
previous=
for argument in "$@"; do
    if [ "$previous" = "-o" ]; then
        target=$argument
        args+=("$staged")
    else
        args+=("$argument")
    fi
    previous=$argument
done
[ -n "$target" ] || exit 91
trap 'rm -f "$staged"' EXIT
"$REAL_GO" "${args[@]}" >&2
dd if="$staged" of="$target" bs=1024 count=1 2>/dev/null
printf '%s\n' "$target" >"$SHIM_MARKER"
while [ ! -e "$SHIM_RELEASE" ]; do sleep 0.02; done
cat "$staged" >"$target"
`), 0o755)
	environment := []string{}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "PATH", "REAL_GO", "SHIM_DIR", "SHIM_MARKER", "SHIM_RELEASE":
			continue
		}
		environment = append(environment, entry)
	}
	environment = append(environment,
		"PATH="+shimDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"REAL_GO="+realGo,
		"SHIM_DIR="+shimDir,
		"SHIM_MARKER="+marker,
		"SHIM_RELEASE="+release,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "bash", wrapper, "--fixture")
	command.Dir = root
	command.Env = environment
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		t.Fatalf("cannot start the paused direct wrapper: %v", err)
	}
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- command.Wait()
		close(finished)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(release, []byte("release\n"), 0o644)
		select {
		case <-finished:
			return
		default:
		}
		cancel()
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	})
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the direct wrapper exited before its pause: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the direct wrapper never paused after its partial write\nstdout: %s\nstderr: %s", stdout.String(), stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	name := fmt.Sprintf("paused-wrapper-race-%d", os.Getpid())
	copyParent := filepath.Join(root, "target", "pin-suite", name)
	t.Cleanup(func() { _ = os.RemoveAll(copyParent) })
	published, err := BuildLocked(root, name, func() (string, error) { return canonical, nil })
	if err != nil {
		t.Fatalf("BuildLocked failed while the direct wrapper was paused: %v", err)
	}
	info, err := os.Stat(published)
	if err != nil {
		t.Fatalf("cannot stat the published copy: %v", err)
	}
	body, err := os.ReadFile(published)
	if err != nil {
		t.Fatalf("cannot read the published copy: %v", err)
	}
	if len(body) != len(reference) || sha256.Sum256(body) != referenceHash {
		t.Fatalf("the published copy is %d bytes (%x), want the %d-byte complete binary (%x)",
			len(body), sha256.Sum256(body), len(reference), referenceHash)
	}
	helpCtx, helpCancel := context.WithTimeout(context.Background(), time.Minute)
	help := exec.CommandContext(helpCtx, published, "--help")
	helpOutput, helpErr := help.CombinedOutput()
	helpCancel()
	if helpErr != nil || !strings.Contains(string(helpOutput), "Maintainer pin writers") {
		t.Fatalf("the published copy cannot run: %v\n%s", helpErr, helpOutput)
	}

	if err := os.WriteFile(release, []byte("release\n"), 0o644); err != nil {
		t.Fatalf("cannot release the direct wrapper: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the paused direct wrapper failed: %v\nstderr: %s", err, stderr.String())
		}
	case <-time.After(2 * time.Minute):
		t.Fatalf("the paused direct wrapper did not finish\nstderr: %s", stderr.String())
	}
	if filepath.Clean(strings.TrimSpace(stdout.String())) != canonical {
		t.Fatalf("the direct wrapper printed %q, want %s", stdout.String(), canonical)
	}
	finalShared, err := os.ReadFile(canonical)
	if err != nil {
		t.Fatalf("cannot read the finished direct wrapper output: %v", err)
	}
	if len(finalShared) != len(reference) || sha256.Sum256(finalShared) != referenceHash {
		t.Fatalf("the direct wrapper published %d bytes (%x), want the %d-byte complete binary (%x)",
			len(finalShared), sha256.Sum256(finalShared), len(reference), referenceHash)
	}
	after, err := os.Stat(published)
	if err != nil {
		t.Fatalf("cannot restat the published copy: %v", err)
	}
	if !os.SameFile(info, after) {
		t.Fatal("the published copy was replaced after it was returned")
	}
	reread, err := os.ReadFile(published)
	if err != nil {
		t.Fatalf("cannot reread the published copy: %v", err)
	}
	if len(reread) != len(reference) || sha256.Sum256(reread) != referenceHash {
		t.Fatal("the published copy was rewritten after it was returned")
	}
}

func TestBuildLockedPublishesImmutableConcurrentCopies(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared-bin")
	const workers = 8
	type built struct {
		path    string
		payload []byte
		info    os.FileInfo
		err     error
	}
	results := make(chan built, workers)
	var wait sync.WaitGroup
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			payload := []byte(fmt.Sprintf("payload-%d", index))
			path, err := BuildLocked(root, "probe", func() (string, error) {
				file, err := os.OpenFile(shared, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
				if err != nil {
					return "", err
				}
				if _, err := file.Write(payload); err != nil {
					_ = file.Close()
					return "", err
				}
				if err := file.Chmod(0o755); err != nil {
					_ = file.Close()
					return "", err
				}
				if err := file.Close(); err != nil {
					return "", err
				}
				return shared, nil
			})
			var info os.FileInfo
			if err == nil {
				info, err = os.Stat(path)
			}
			results <- built{path: path, payload: payload, info: info, err: err}
		}(index)
	}
	wait.Wait()
	close(results)
	seen := map[string]bool{}
	var all []built
	for result := range results {
		if result.err != nil {
			t.Fatalf("BuildLocked failed: %v", result.err)
		}
		if seen[result.path] {
			t.Fatalf("two callers received the same path %s", result.path)
		}
		seen[result.path] = true
		all = append(all, result)
	}
	payloads := map[string][]byte{}
	for _, result := range all {
		payloads[result.path] = result.payload
	}
	for path, payload := range payloads {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("cannot read published copy %s: %v", path, err)
		}
		if !bytes.Equal(body, payload) {
			t.Fatalf("published copy %s was rewritten: got %q, want %q", path, body, payload)
		}
	}
	for _, result := range all {
		after, err := os.Stat(result.path)
		if err != nil {
			t.Fatalf("cannot restat published copy %s: %v", result.path, err)
		}
		if !os.SameFile(result.info, after) {
			t.Fatalf("published copy %s was replaced after it was returned", result.path)
		}
	}
}
