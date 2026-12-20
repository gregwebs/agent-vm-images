package parentpins

import (
	"fmt"
	"os"
	"sort"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

type mainReporter struct{}

func (mainReporter) Helper()                           {}
func (mainReporter) Cleanup(func())                    {}
func (mainReporter) Skipf(string, ...any)              {}
func (mainReporter) Errorf(format string, args ...any) { mainReporter{}.Fatalf(format, args...) }
func (mainReporter) Fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "parentpins: "+format+"\n", args...)
	os.Exit(1)
}

func TestMain(m *testing.M) {
	if status := runMain(m); status != 0 {
		os.Exit(status)
	}
	os.Exit(0)
}

func runMain(m *testing.M) int {
	reporter := mainReporter{}
	harness.MustHaveTools(reporter, "go", "git", "bash", "jq", "sha256sum", "cmp", "diff", "mktemp")
	suiteRepoRoot = harness.Repository(reporter)
	avmPinFixturePath = harness.BuildAVMPinFixture(reporter)
	avmReleasePath = harness.BuildAVMRelease(reporter)
	toolsBinaryPath = harness.Compile(reporter, "parentpins-tools", "./script/test/pinsuite/parentpins/tools")
	root, err := os.MkdirTemp("", "parentpins-suite.")
	if err != nil {
		reporter.Fatalf("cannot create the suite root: %v", err)
	}
	resolved, err := filepathEvalSymlinks(root)
	if err != nil {
		reporter.Fatalf("cannot resolve the suite root: %v", err)
	}
	suiteRoot = resolved
	defer func() { _ = os.RemoveAll(suiteRoot) }()
	return testCensus.RunMain(m)
}

func filepathEvalSymlinks(path string) (string, error) {
	return evalSymlinks(path)
}

func deltaMap(pairs ...any) map[string]int {
	result := map[string]int{}
	for index := 0; index+1 < len(pairs); index += 2 {
		name, _ := pairs[index].(string)
		value, _ := pairs[index+1].(int)
		result[name] = value
	}
	return result
}

func runRow(t *testing.T, name string, expected map[string]int, body func()) {
	t.Helper()
	testCensus.Register(name)
	before := testCensus.Counters()
	body()
	after := testCensus.Counters()
	if err := matchDelta(before, after, expected); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	testCensus.Complete(name)
}

func matchDelta(before, after, expected map[string]int) error {
	actual := map[string]int{}
	for key, value := range after {
		if value != before[key] {
			actual[key] = value - before[key]
		}
	}
	for key, wanted := range expected {
		if wanted != 0 {
			if got := actual[key]; got != wanted {
				return fmt.Errorf("counter %s delta %d, want %d", key, got, wanted)
			}
		}
		delete(actual, key)
	}
	if len(actual) != 0 {
		keys := make([]string, 0, len(actual))
		for key := range actual {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		return fmt.Errorf("unexpected counter increments: %v", actual)
	}
	return nil
}

func report(t *testing.T, identifier, description, note string) {
	t.Helper()
	if note != "" {
		t.Logf("parent-pins: %s %s PASS (%s)", identifier, description, note)
		return
	}
	t.Logf("parent-pins: %s %s PASS", identifier, description)
}
