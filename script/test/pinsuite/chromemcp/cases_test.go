package chromemcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func settings(pairs ...string) map[string]string {
	result := map[string]string{}
	for index := 0; index+1 < len(pairs); index += 2 {
		result[pairs[index]] = pairs[index+1]
	}
	return result
}

func TestT1PublishesResolvedProposalAndStagedPins(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t1", "existing")
		if status := c.run([]string{nextVersion}, nil, nil); status != 0 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		c.assertPublished(nextVersion)
		checked := c.check("")
		if checked.Status != 0 || strings.TrimSpace(checked.Stdout) != nextVersion {
			t.Fatalf("check failed: %s", checked.Report())
		}
		staged := filepath.Join(c.root, "capture", "staged")
		entries, err := os.ReadDir(staged)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		sort.Strings(names)
		if strings.Join(names, ",") != "0,1,2,3,4" {
			t.Fatalf("staged files %v", names)
		}
		if !bytes.Equal(harness.ReadFile(t, filepath.Join(staged, "3")), harness.ReadFile(t, c.targets[3])) {
			t.Fatal("staged pins differ from the published pins")
		}
		c.noWork()
		c.clean()
	})
}

func TestT2FirstAdoptionCreatesLockPinsBundle(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t2", "first")
		if status := c.run([]string{"1.0.1"}, nil, settings("version", "1.0.1", "lock", "same")); status != 0 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		c.assertPublished("1.0.1")
		if checked := c.check(""); strings.TrimSpace(checked.Stdout) != "1.0.1" {
			t.Fatalf("check output: %s", checked.Report())
		}
		c.noWork()
		c.clean()
	})
}

func TestT3NoArgumentFollowsDistTagsLatest(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t3", "existing")
		if status := c.run(nil, nil, nil); status != 0 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		discovery := c.curlURLs()
		found := false
		for _, url := range discovery {
			if url == registryBase+"/chrome-devtools-mcp" {
				found = true
			}
		}
		if !found {
			t.Fatalf("discovery urls %v", discovery)
		}
		c.assertPublished(nextVersion)
		c.noWork()
		c.clean()
	})
}

func TestT4UnchangedSelectionPublishesNothing(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t4", "existing")
		if status := c.run([]string{"1.0.1"}, nil, settings("version", "1.0.1", "lock", "same")); status != 0 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "unchanged (re-resolved and re-verified; nothing published)") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		if _, err := os.Stat(filepath.Join(c.root, "capture", "copies.log")); err == nil {
			t.Fatal("a publication ran for an unchanged selection")
		}
		c.noWork()
		c.clean()
	})
}

func TestT5PartialPinnedStateRefused(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t5", "existing")
		c.remove(inputsDir + "/pnpm-lock.yaml")
		if status := c.run([]string{nextVersion}, nil, nil); status != 1 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "partial pinned state; restore the committed files first") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		if len(c.dockerCalls("create")) != 0 {
			t.Fatal("a partial pinned state reached the container step")
		}
		c.noWork()
		c.clean()
	})
}

func TestT6VersionRangeRefusedBeforeContainerWork(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t6", "existing")
		if status := c.run([]string{"^1.0.1"}, nil, nil); status != 1 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "VERSION must be one canonical exact version") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		for _, call := range c.dockerCalls() {
			if len(call) == 0 || call[0] != "version" {
				t.Fatalf("non-version docker call before validation: %v", call)
			}
		}
		c.noWork()
		c.clean()
	})
}

func resolveFailure(t *testing.T, name, mode, detail string) {
	t.Helper()
	c := newCase(t, suiteRoot, name, "existing")
	if status := c.run([]string{nextVersion}, nil, settings("start", mode)); status != 1 {
		t.Fatalf("status %d:\n%s", status, c.output)
	}
	if !strings.Contains(c.output, "resolve failed") || !strings.Contains(c.output, detail) {
		t.Fatalf("output:\n%s", c.output)
	}
	c.unchanged()
	if len(c.dockerCalls("rm", "-f")) == 0 {
		t.Fatal("the resolve container was not removed")
	}
	c.noWork()
	c.clean()
}

func TestT7ResolveExitOneLeavesSourcesUnchangedAndRemovesContainer(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		resolveFailure(t, "t7", "exit1", "(status 1, container 1)")
	})
}

func TestT8ResolveKilledLeavesSourcesUnchangedAndRemovesContainer(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		resolveFailure(t, "t8", "exit124", "(status 124, container 124)")
	})
}

func TestT9TwoPackageClosureRefused(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t9", "existing")
		if status := c.run([]string{nextVersion}, nil, settings("lock", "two-packages")); status != 1 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "closure shape changed; review required") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		c.noWork()
		c.clean()
	})
}

func TestT10TarballNotLockedRefused(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t10", "existing")
		if status := c.run([]string{nextVersion}, nil, settings("tarball", "bad")); status != 1 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "does not match the lock") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		c.noWork()
		c.clean()
	})
}

func attestationsCase(t *testing.T, name, mode, message string) {
	t.Helper()
	c := newCase(t, suiteRoot, name, "existing")
	if status := c.run([]string{nextVersion}, nil, settings("attestations", mode)); status != 1 {
		t.Fatalf("status %d:\n%s", status, c.output)
	}
	if !strings.Contains(c.output, message) {
		t.Fatalf("expected %q in:\n%s", message, c.output)
	}
	c.unchanged()
	c.noWork()
	c.clean()
}

func TestT11Attestations(t *testing.T) {
	t.Run("zero", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			attestationsCase(t, "t11-zero", "zero", "expected exactly one SLSA provenance attestation for chrome-devtools-mcp@"+nextVersion+", found 0")
		})
	})
	t.Run("two", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			attestationsCase(t, "t11-two", "two", "expected exactly one SLSA provenance attestation for chrome-devtools-mcp@"+nextVersion+", found 2")
		})
	})
	t.Run("none", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			attestationsCase(t, "t11-none", "none", "no SLSA provenance for chrome-devtools-mcp@"+nextVersion)
		})
	})
}

func ghCase(t *testing.T, name, mode, message string) {
	t.Helper()
	c := newCase(t, suiteRoot, name, "existing")
	if status := c.run([]string{nextVersion}, nil, settings("gh", mode)); status != 1 {
		t.Fatalf("status %d:\n%s", status, c.output)
	}
	if !strings.Contains(c.output, message) {
		t.Fatalf("expected %q in:\n%s", message, c.output)
	}
	if strings.Contains(c.output, "hash-only exception") {
		t.Fatalf("a hash-only fallback was offered: %s", c.output)
	}
	verified := false
	for _, entry := range c.events() {
		if entry.Kind == "gh-verified" {
			verified = true
		}
	}
	if !verified {
		t.Fatal("the fake gh never checked the argv it was given")
	}
	c.unchanged()
	c.noWork()
	c.clean()
}

func TestT12GHVerification(t *testing.T) {
	t.Run("fail", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			ghCase(t, "t12-fail", "fail", "provenance does not verify under the trusted identity")
		})
	})
	t.Run("wrong-subject", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			ghCase(t, "t12-subject", "wrong-subject", "verified statement does not name the locked tarball")
		})
	})
}

func TestT13GitHubActionsRefusedWithoutDockerCall(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t13", "existing")
		if status := c.run([]string{nextVersion}, map[string]string{"GITHUB_ACTIONS": "true"}, nil); status != 1 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "refusing GitHub Actions") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		if len(c.dockerCalls()) != 0 {
			t.Fatal("CI was refused only after a docker call")
		}
		c.noWork()
		c.clean()
	})
}

func restoresRange(index int) []int {
	var result []int
	for current := index; current >= 0; current-- {
		result = append(result, current)
	}
	return result
}

func TestT14PublicationFailureRestores(t *testing.T) {
	for _, index := range []int{0, 2, 4} {
		index := index
		t.Run(strconv.Itoa(index), func(t *testing.T) {
			runLeaf(t, func(t *testing.T) {
				c := newCase(t, suiteRoot, "t14-"+strconv.Itoa(index), "existing")
				if status := c.run([]string{nextVersion}, nil, settings("publish", strconv.Itoa(index))); status != 1 {
					t.Fatalf("status %d:\n%s", status, c.output)
				}
				if !strings.Contains(c.output, "restoring") {
					t.Fatalf("output:\n%s", c.output)
				}
				c.unchanged()
				got := c.restores()
				want := restoresRange(index)
				if len(got) != len(want) {
					t.Fatalf("restores %v, want %v", got, want)
				}
				for position := range want {
					if got[position] != want[position] {
						t.Fatalf("restores %v, want %v", got, want)
					}
				}
				c.noWork()
				c.clean()
			})
		})
	}
	t.Run("first-adoption-3", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, suiteRoot, "t14-first", "first")
			if status := c.run([]string{"1.0.1"}, nil, settings("version", "1.0.1", "lock", "same", "publish", "3")); status != 1 {
				t.Fatalf("status %d:\n%s", status, c.output)
			}
			c.unchanged()
			for _, index := range []int{1, 3, 4} {
				if _, err := os.Lstat(c.targets[index]); err == nil {
					t.Fatalf("a first-adoption destination survived the rollback: %s", c.targets[index])
				}
			}
			c.noWork()
			c.clean()
		})
	})
}

func TestT15IncompleteRecoveryRetainsBackups(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t15", "existing")
		if status := c.run([]string{nextVersion}, nil, settings("publish", "2", "rollback", "1")); status != 3 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		retained := c.retained()
		retainedBackups(c, retained)
		if bytes.Equal(harness.ReadFile(t, c.targets[1]), c.before[1].body) {
			t.Fatal("the injected restore failure was ignored")
		}
		for _, index := range []int{0, 2, 3, 4} {
			if !bytes.Equal(harness.ReadFile(t, c.targets[index]), c.before[index].body) {
				t.Fatalf("target %d was not restored", index)
			}
		}
		c.publishedOnly()
		c.clean()
	})
}

func TestS1SignalDuringBackup(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "s1", "existing")
		if status := c.signalled([]string{nextVersion}, "backup:0", syscall.SIGTERM, nil, nil); status != 143 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "interrupted before publication; sources unchanged") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		if len(c.restores()) != 0 {
			t.Fatal("an incomplete backup was restored over a source")
		}
		c.noWork()
		c.clean()
	})
}

func TestS2SignalDuringPublication(t *testing.T) {
	for _, index := range []int{1, 4} {
		index := index
		t.Run(strconv.Itoa(index), func(t *testing.T) {
			runLeaf(t, func(t *testing.T) {
				c := newCase(t, suiteRoot, "s2-"+strconv.Itoa(index), "existing")
				if status := c.signalled([]string{nextVersion}, "publish:"+strconv.Itoa(index), syscall.SIGTERM, nil, nil); status != 143 {
					t.Fatalf("status %d:\n%s", status, c.output)
				}
				if !strings.Contains(c.output, "publication interrupted; sources restored") {
					t.Fatalf("output:\n%s", c.output)
				}
				c.unchanged()
				retainedBackups(c, c.retained())
				c.clean()
			})
		})
	}
	t.Run("first-adoption-4", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, suiteRoot, "s2-first", "first")
			if status := c.signalled([]string{"1.0.1"}, "publish:4", syscall.SIGTERM, nil, settings("version", "1.0.1", "lock", "same")); status != 143 {
				t.Fatalf("status %d:\n%s", status, c.output)
			}
			c.unchanged()
			for _, index := range []int{1, 3, 4} {
				if _, err := os.Lstat(c.targets[index]); err == nil {
					t.Fatalf("an originally absent file survived the restore: %s", c.targets[index])
				}
			}
			retainedBackups(c, c.retained())
			c.clean()
		})
	})
}

func s2Signal(t *testing.T, name string, number os.Signal, expected int) {
	t.Helper()
	c := newCase(t, suiteRoot, name, "existing")
	if status := c.signalled([]string{nextVersion}, "publish:2", number, nil, nil); status != expected {
		t.Fatalf("status %d, want %d:\n%s", status, expected, c.output)
	}
	c.unchanged()
	retainedBackups(c, c.retained())
	c.clean()
}

func TestS2SignalNumber(t *testing.T) {
	t.Run("INT", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			s2Signal(t, "s2-int", syscall.SIGINT, 130)
		})
	})
	t.Run("HUP", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			s2Signal(t, "s2-hup", syscall.SIGHUP, 129)
		})
	})
}

func TestS3SignalAfterEveryCopyReturned(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "s3", "existing")
		if status := c.goSeam([]string{nextVersion}, "pause-at=returned", syscall.SIGTERM, nil, nil); status != 3 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "publication result undecided when the signal arrived") {
			t.Fatalf("output:\n%s", c.output)
		}
		var manifest map[string]any
		if err := json.Unmarshal(harness.ReadFile(t, c.targets[0]), &manifest); err != nil {
			t.Fatal(err)
		}
		dependencies, _ := manifest["dependencies"].(map[string]any)
		if dependencies["chrome-devtools-mcp"] != nextVersion {
			t.Fatalf("published selection %v", dependencies["chrome-devtools-mcp"])
		}
		c.publishedOnly()
		retainedBackups(c, c.retained())
		c.clean()
	})
}

func TestS4SignalOverIncompleteRollback(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "s4", "existing")
		if status := c.goSeam([]string{nextVersion}, "pause-at=publish:2,fail-restore=1", syscall.SIGTERM, nil, nil); status != 3 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "restore incomplete") && !strings.Contains(c.output, "interrupted and restore incomplete") {
			t.Fatalf("output:\n%s", c.output)
		}
		retainedBackups(c, c.retained())
		if got := c.restores(); len(got) != 3 || got[0] != 2 || got[1] != 1 || got[2] != 0 {
			t.Fatalf("restores %v", got)
		}
		if bytes.Equal(harness.ReadFile(t, c.targets[1]), c.before[1].body) {
			t.Fatal("the injected restore failure was ignored")
		}
		if !bytes.Equal(harness.ReadFile(t, c.targets[0]), c.before[0].body) {
			t.Fatal("target 0 was not restored")
		}
		if !bytes.Equal(harness.ReadFile(t, c.targets[2]), c.before[2].body) {
			t.Fatal("target 2 was not restored")
		}
		c.publishedOnly()
		c.clean()
	})
}

func TestS5SignalAfterDecision(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "s5", "existing")
		if status := c.goSeam([]string{nextVersion}, "pause-at=decided", syscall.SIGTERM, nil, nil); status != 3 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "publication result undecided when the signal arrived") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.publishedOnly()
		retainedBackups(c, c.retained())
		c.clean()
	})
}

func TestS6SignalDuringResolve(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "s6", "existing")
		if status := c.signalled([]string{nextVersion}, "resolve", syscall.SIGTERM, nil, settings("start", "sleep")); status != 143 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		c.unchanged()
		if len(c.dockerCalls("rm", "-f")) == 0 {
			t.Fatal("the resolve container was not removed")
		}
		c.noWork()
		c.clean()
	})
}
