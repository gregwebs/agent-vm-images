package publication

// #262 moved the five tool-layer upgrades — dsh, Pi, the bridge, the Antigravity
// CLI and the OpenCode plugin — off `script/build/transactional-publish.sh` and
// onto this package. The shell engine still has consumers, so it is not deleted; what
// this test holds is that the set of them is exactly the reviewed one. A sixth upgrade
// that quietly re-sourced the engine would be a consumer exempt from the contract this
// owner implements, and a consumer that slipped back would be a second rollback
// implementation in a script that has been reviewed for the first.
//
// The derivation is `git ls-files`, so only committed sources count: an untracked
// scratch copy of the engine is not a consumer, and a file this test happened to find
// by walking the filesystem could not be reviewed in a diff.
//
// Two exclusions, both stated here rather than discovered by a pattern:
//   - the engine itself, which is where the function is defined;
//   - `script/test/`, the engine's own harness and the suites that drive the upgrade
//     scripts. `script/test/transactional-publish.sh` sources the engine because it is
//     the engine's test, and it must not be mistaken for a consumer.
//
// The floor is the reviewed set: a derivation that finds nothing (a shallow clone
// without the files, a `git` that answered nothing) is red by its own message, so a
// broken derivation cannot pass as "no consumer changed".

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// reviewedPublishEngineConsumers is the exact set. #191 shrinks it; when it does, this
// list changes in the same commit as the source line it drops. #253 dropped the gopls
// writer: `script/dev/upgrade-gopls.sh` is now a launcher whose only child is
// `avm-pin gopls-upgrade`, so it sources nothing.
var reviewedPublishEngineConsumers = []string{
	"script/build/base-inputs.sh",
	"script/dev/refresh-parent-pins.sh",
	"script/dev/upgrade-chrome-devtools-mcp.sh",
	"script/dev/upgrade-rust-toolchain.sh",
}

// TestTheShellPublishEngineHasOnlyTheReviewedConsumers derives the set of tracked
// files that source the shell engine and requires it to be exactly the reviewed one.
func TestTheShellPublishEngineHasOnlyTheReviewedConsumers(t *testing.T) {
	root := repositoryRoot(t)
	if len(reviewedPublishEngineConsumers) == 0 {
		t.Fatal("the reviewed consumer set is empty; the rule has no subject")
	}
	derived := publishEngineConsumers(t, root)
	if len(derived) == 0 {
		t.Fatalf("the derivation found no consumer of script/build/transactional-publish.sh, "+
			"so this guard would accept anything (the reviewed set is %v)",
			reviewedPublishEngineConsumers)
	}
	reviewed := map[string]bool{}
	for _, name := range reviewedPublishEngineConsumers {
		reviewed[name] = true
	}
	sort.Strings(derived)
	for _, name := range derived {
		if !reviewed[name] {
			t.Errorf("%s sources script/build/transactional-publish.sh but is not a reviewed "+
				"consumer; the five upgrades publish through publication.Publish, so a "+
				"source line here is a fifth upgrade back on the shell engine", name)
		}
	}
	found := map[string]bool{}
	for _, name := range derived {
		found[name] = true
	}
	for _, name := range reviewedPublishEngineConsumers {
		if !found[name] {
			t.Errorf("the reviewed consumer %s no longer sources "+
				"script/build/transactional-publish.sh; delete it from the reviewed set", name)
		}
	}
}

// repositoryRoot is the checkout `git ls-files` must answer for. It is absolute, and
// it survives a symlinked checkout because git reports the toplevel it uses.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("git rev-parse --show-toplevel: %v", err)
	}
	return strings.TrimSpace(string(output))
}

// publishEngineConsumers is every tracked file whose own shell source line names the
// engine. The pattern is anchored at a line start and requires the `.`/`source` builtin,
// so the suites and documents that merely mention the path are not counted.
func publishEngineConsumers(t *testing.T, root string) []string {
	t.Helper()
	listed, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	consumers := []string{}
	for _, name := range strings.Split(string(listed), "\x00") {
		if name == "" || strings.HasPrefix(name, "script/test/") ||
			name == "script/build/transactional-publish.sh" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		if sourcesEngine(raw) {
			consumers = append(consumers, name)
		}
	}
	return consumers
}

func sourcesEngine(raw []byte) bool {
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "source ")
		if !ok {
			rest, ok = strings.CutPrefix(line, ". ")
		}
		if ok && strings.Contains(rest, "script/build/transactional-publish.sh") {
			return true
		}
	}
	return false
}
