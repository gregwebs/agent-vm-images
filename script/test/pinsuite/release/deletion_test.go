package release

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func TestDeletedPythonHarnessAbsent(t *testing.T) {
	startCase(t)
	type component struct {
		dir    string
		stem   string
		suffix string
	}
	parts := []component{
		{"script/test", "release-operations", ".py"},
		{"script/test", "release-operations", ".sh"},
		{"script/test", "release-content", ".py"},
		{"script/test", "release-content", ".sh"},
		{"script/test", "release-http", ".py"},
		{"script/test", "release-http", ".sh"},
		{"script/test", "release-transports", ".py"},
		{"script/test", "release-transports", ".sh"},
		{"script/test", "ci-boot-evidence", ".py"},
		{"script/test", "ci-boot-evidence", ".sh"},
		{"script/test/fixtures", "release_fake_cli", ".py"},
	}
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		paths = append(paths, filepath.Join(part.dir, part.stem+part.suffix))
	}
	root := harness.Repository(t)
	argv := append([]string{"git", "ls-files", "--"}, paths...)
	result := runHarness(t, harness.Spec{Argv: argv, Dir: root})
	requireStatus(t, result, 0)
	if strings.TrimSpace(result.Stdout) != "" {
		t.Fatalf("deleted Python harness paths are still tracked:\n%s", result.Stdout)
	}
	for _, path := range paths {
		info, err := os.Lstat(filepath.Join(root, path))
		if err == nil {
			t.Fatalf("deleted path still present (%s): %s", info.Mode(), path)
		}
		if !os.IsNotExist(err) {
			t.Fatalf("cannot inspect %s: %v", path, err)
		}
	}
}
