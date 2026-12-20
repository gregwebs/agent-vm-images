package rustupgrade

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type failingTransport struct{}

func (failingTransport) Fetch(context.Context, string, string, int64) error {
	return errors.New("fixture transport refused the request")
}

// TestRunHelperProcess is the child process the regression test spawns. Run
// concludes the process guard with os.Exit on a decided outcome, so each error
// path is exercised in its own process instead of terminating the test binary.
func TestRunHelperProcess(t *testing.T) {
	if os.Getenv("RUSTUPGRADE_HELPER") != "1" {
		return
	}
	root := os.Getenv("RUSTUPGRADE_ROOT")
	scenario := os.Getenv("RUSTUPGRADE_SCENARIO")
	options := Options{
		Root:      root,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		Transport: failingTransport{},
	}
	switch scenario {
	case "first-adoption-missing-rustup":
		options.Arguments = []string{"9.9.9"}
	case "malformed-rustup":
		options.Arguments = []string{"9.9.9", "--rustup", "not-a-version"}
	case "stage-error":
		key := filepath.Join(root, "key.asc")
		if err := os.WriteFile(key, []byte("not a key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		options.Arguments = []string{"9.9.9", "--rustup", "1.28.2", "--key", key}
	case "load-pin-error":
		data := filepath.Join(root, Data)
		if err := os.MkdirAll(data, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "pin.json"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		options.Arguments = []string{"9.9.9", "--rustup", "1.28.2", "--key", filepath.Join(root, "key.asc")}
	case "calendar-date-error":
		options.Arguments = []string{
			"9.9.9", "--rustup", "1.28.2",
			"--review-bootstrap-exception", "2026-02-31", "--reviewer", "fixture-reviewer",
		}
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}
	status := Run(options)
	os.Exit(status)
}

func TestRunRemovesScratchOnPostGuardErrorPaths(t *testing.T) {
	rows := []struct {
		name     string
		scenario string
		status   int
		needles  []string
	}{
		{"first adoption missing rustup", "first-adoption-missing-rustup", 1,
			[]string{StagePrefix + "first adoption needs --rustup VERSION"}},
		{"malformed rustup", "malformed-rustup", 2,
			[]string{StagePrefix + "--rustup: expected an exact X.Y.Z version"}},
		{"stage transport error", "stage-error", 1,
			[]string{StagePrefix, "fixture transport refused the request"}},
		{"unrecognized pin data", "load-pin-error", 1,
			[]string{"partial or unrecognized Rust toolchain data"}},
		{"invalid calendar date", "calendar-date-error", 2,
			[]string{StagePrefix + "--verify-bootstrap-exception: not a calendar date: 2026-02-31"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "examples", "layers", "rust-dev"), 0o755); err != nil {
				t.Fatal(err)
			}
			tmp := t.TempDir()
			command := exec.Command(os.Args[0], "-test.run=^TestRunHelperProcess$")
			command.Env = append(os.Environ(),
				"RUSTUPGRADE_HELPER=1",
				"RUSTUPGRADE_SCENARIO="+row.scenario,
				"RUSTUPGRADE_ROOT="+root,
				"TMPDIR="+tmp,
				"GITHUB_ACTIONS=",
			)
			var output bytes.Buffer
			command.Stdout = &output
			command.Stderr = &output
			err := command.Run()
			status := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatalf("cannot run helper: %v", err)
				}
				status = exit.ExitCode()
			}
			if status != row.status {
				t.Fatalf("status %d, want %d: %s", status, row.status, output.String())
			}
			for _, needle := range row.needles {
				if !strings.Contains(output.String(), needle) {
					t.Fatalf("output %q does not contain %q", output.String(), needle)
				}
			}
			entries, err := os.ReadDir(tmp)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "upgrade-rust-toolchain.") {
					t.Fatalf("the invocation scratch was retained: %s", filepath.Join(tmp, entry.Name()))
				}
			}
		})
	}
}
