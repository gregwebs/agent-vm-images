// Command avm-ci is the CI host binary (ADR 0017).
//
// The example-layer selector and the example-layer cold-build runner live
// here; wrappers at stable paths invoke this command so CI never carries a
// second copy of the selection policy or runner.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/gregwebs/agent-vm-images/internal/layerbuild"
	"github.com/gregwebs/agent-vm-images/internal/layerchanges"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	if len(argv) > 0 && argv[0] == "layer-build" {
		root, err := repositoryRoot()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "layer-build: %v\n", err)
			return 1
		}
		return layerbuild.Run(ctx, root, argv[1:], stdout, stderr)
	}
	if len(argv) > 0 && argv[0] == "layer-changes" {
		argv = argv[1:]
	}
	root, err := repositoryRoot()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "layer-changes: %v\n", err)
		return 1
	}
	return layerchanges.Run(ctx, root, argv, stdout, stderr)
}

// repositoryRoot is the checkout that owns this binary, matching the retired
// script's location resolution. The wrapper builds under
// <root>/target/avm-ci-bin, three directories below the checkout; a binary
// built elsewhere falls back to the caller's working directory.
func repositoryRoot() (string, error) {
	if executable, err := os.Executable(); err == nil {
		resolved, err := filepath.EvalSymlinks(executable)
		if err != nil {
			resolved = executable
		}
		candidate := filepath.Dir(filepath.Dir(filepath.Dir(resolved)))
		if info, err := os.Stat(filepath.Join(candidate, "go.mod")); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}
	return os.Getwd()
}
