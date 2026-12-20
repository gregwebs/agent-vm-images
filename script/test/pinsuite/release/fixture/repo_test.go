package fixture

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func copySnippet(t *testing.T, root, snippet, target string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", snippet))
	if err != nil {
		t.Fatalf("cannot read snippet %s: %v", snippet, err)
	}
	path := filepath.Join(root, "script", "test", filepath.FromSlash(target))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("cannot create snippet directory: %v", err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("cannot write snippet: %v", err)
	}
}

func TestScannerDetectsPythonAndShellSites(t *testing.T) {
	root := harness.TempDir(t, "scanner-python-shell.")
	copySnippet(t, root, "python-detect.py.txt", "python/detect.py")
	copySnippet(t, root, "python-fstring.py.txt", "python/fstring.py")
	copySnippet(t, root, "shell-detect.sh.txt", "shell/detect.sh")
	sites := HandRolledRepositorySites(t, root)
	want := map[string][]int{
		"script/test/python/detect.py":  {3},
		"script/test/python/fstring.py": {3},
		"script/test/shell/detect.sh":   {2},
	}
	if !reflect.DeepEqual(sites, want) {
		t.Fatalf("sites = %v, want %v", sites, want)
	}
}

func TestScannerIgnoresProseAndRevParse(t *testing.T) {
	root := harness.TempDir(t, "scanner-prose.")
	copySnippet(t, root, "python-prose.py.txt", "python/prose.py")
	copySnippet(t, root, "python-revparse.py.txt", "python/revparse.py")
	copySnippet(t, root, "shell-prose.sh.txt", "shell/prose.sh")
	copySnippet(t, root, "go-prose.go.txt", "go/prose.go")
	sites := HandRolledRepositorySites(t, root)
	if len(sites) != 0 {
		t.Fatalf("unexpected sites: %v", sites)
	}
}

func TestScannerDetectsGoSites(t *testing.T) {
	root := harness.TempDir(t, "scanner-go.")
	copySnippet(t, root, "go-detect.go.txt", "go/detect.go")
	copySnippet(t, root, "go-identifiers.go.txt", "go/identifiers.go")
	copySnippet(t, root, "go-selector.go.txt", "go/selector.go")
	copySnippet(t, root, "go-valuespec.go.txt", "go/valuespec.go")
	copySnippet(t, root, "go-const-valuespec.go.txt", "go/const.go")
	copySnippet(t, root, "go-wholecommand.go.txt", "go/wholecommand.go")
	sites := HandRolledRepositorySites(t, root)
	want := map[string][]int{
		"script/test/go/detect.go":       {4},
		"script/test/go/identifiers.go":  {4},
		"script/test/go/selector.go":     {4},
		"script/test/go/valuespec.go":    {3},
		"script/test/go/const.go":        {3},
		"script/test/go/wholecommand.go": {4},
	}
	if !reflect.DeepEqual(sites, want) {
		t.Fatalf("sites = %v, want %v", sites, want)
	}
}

func TestScannerExemptionCountMismatch(t *testing.T) {
	root := harness.TempDir(t, "scanner-exempt.")
	copySnippet(t, root, "shell-detect.sh.txt", "ci-boot-bind.sh")
	problems := CensusProblems(t, root, HandRolledExempt)
	if len(problems) != 1 {
		t.Fatalf("problems = %v, want one", problems)
	}
	if !strings.Contains(problems[0], "script/test/ci-boot-bind.sh:") ||
		!strings.Contains(problems[0], "reviewed 3:") {
		t.Fatalf("problem does not name the file and reviewed count: %s", problems[0])
	}
	custom := map[string]Exemption{"script/test/ci-boot-bind.sh": {Count: 2, Reason: "synthetic"}}
	problems = CensusProblems(t, root, custom)
	if len(problems) != 1 || !strings.Contains(problems[0], "reviewed 2: synthetic") {
		t.Fatalf("custom exemption problem = %v", problems)
	}
}

func TestScannerDetectsGoCompoundHeadersAndFuncLits(t *testing.T) {
	root := harness.TempDir(t, "scanner-go-compound.")
	copySnippet(t, root, "go-compound-headers.go.txt", "go/compound.go")
	copySnippet(t, root, "go-funclit-calls.go.txt", "go/funclit.go")
	sites := HandRolledRepositorySites(t, root)
	want := map[string][]int{
		"script/test/go/compound.go": {4, 6, 8, 10, 12},
		"script/test/go/funclit.go":  {4, 6, 8, 10, 12},
	}
	if !reflect.DeepEqual(sites, want) {
		t.Fatalf("sites = %v, want %v", sites, want)
	}
}
