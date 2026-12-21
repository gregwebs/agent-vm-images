package upgradescripts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func seqRestore(index int) string {
	var builder strings.Builder
	for current := index; current >= 0; current-- {
		fmt.Fprintf(&builder, "%d ", current)
	}
	return builder.String()
}

func addPublicationRow() {
	testCensus.Add("publication_rows", 1)
}

func runPublicationRows(t *testing.T, which, script, pkg, version, staged string) {
	t.Helper()
	t.Run("publishes-four-inputs", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, which+"-upgrade-publishes-four-inputs")
			c.fixturePrepare()
			c.registryAddVersion(pkg, version, "", "")
			base := c.projectDir(which)
			destinations := []string{
				c.abs(filepath.Join(base, "package.json")),
				c.abs(filepath.Join(base, "pnpm-lock.yaml")),
				c.abs(filepath.Join(base, "pnpm-workspace.yaml")),
				c.abs(filepath.Join(base, "pnpm-inputs.sha256")),
				c.abs("images/standard/Dockerfile"),
			}
			c.writeModes(c.abs("modes.before"), destinations...)
			if status := c.runUpgrade(script, version); status != 0 {
				t.Fatalf("status %d: %s", status, c.output)
			}
			c.assertPublished(which, version)
			c.assertStagedPublished(which, base)
			c.writeModes(c.abs("modes.after"), destinations...)
			if !bytes.Equal(harness.ReadFile(t, c.abs("modes.before")), harness.ReadFile(t, c.abs("modes.after"))) {
				t.Fatal(which + ": a published destination changed mode")
			}
			c.assertContains("==> pinned " + pkg + "@" + version)
			addPublicationRow()
		})
	})
	t.Run("restored-failure", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, which+"-upgrade-restored-failure")
			c.fixturePrepare()
			c.registryAddVersion(pkg, version, "", "")
			c.env["AVM_PIN_FIXTURE_SEAMS"] = "fail-write=2"
			if status := c.runUpgrade(script, version); status != 1 {
				t.Fatalf("%s: a refused write must exit 1 (got %d): %s", which, status, c.output)
			}
			c.assertContains("publication failed (")
			c.assertNotContains("recovery material retained at")
			c.assertNotContains("==> pinned")
			c.assertFilesUnchanged(which)
			c.assertCopies(which, "publish", "0 1 2 ")
			c.assertCopies(which, "restore", "2 1 0 ")
			addPublicationRow()
		})
	})
	t.Run("rollback-incomplete", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, which+"-upgrade-rollback-incomplete")
			c.fixturePrepare()
			c.registryAddVersion(pkg, version, "", "")
			c.env["AVM_PIN_FIXTURE_SEAMS"] = "fail-write=2,fail-restore=1"
			if status := c.runUpgrade(script, version); status != 3 {
				t.Fatalf("%s: an incomplete rollback must exit 3 (got %d): %s", which, status, c.output)
			}
			c.assertContains("restore incomplete (")
			c.assertNotContains("==> pinned")
			c.assertRetainedPublication(which, staged)
			c.assertRecoveryRecord(which)
			c.assertCopies(which, "restore", "2 1 0 ")
			base := c.projectDir(which)
			lock := c.abs(filepath.Join(base, "pnpm-lock.yaml"))
			if info, err := os.Stat(lock); err != nil || info.IsDir() {
				t.Fatalf("%s: the refused restore left no file at all", which)
			}
			if bytes.Equal(harness.ReadFile(t, c.abs(filepath.Join("expected", which, "pnpm-lock.yaml"))), harness.ReadFile(t, lock)) {
				t.Fatalf("%s: the refused restore was ignored", which)
			}
			for _, index := range []int{0, 2, 3} {
				name := destinationNames[index]
				if !bytes.Equal(
					harness.ReadFile(t, c.abs(filepath.Join("expected", which, name))),
					harness.ReadFile(t, c.abs(filepath.Join(base, name)))) {
					t.Fatalf("%s: destination %d was not restored", which, index)
				}
			}
			addPublicationRow()
		})
	})
	t.Run("signal-during-publish", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, which+"-upgrade-signal-during-publish")
			c.fixturePrepare()
			c.registryAddVersion(pkg, version, "", "")
			c.env["AVM_PIN_FIXTURE_SEAMS"] = "pause-at=publish:2"
			if status := c.runUpgradeSignalled(script, version); status != 143 {
				t.Fatalf("%s: a TERM during publication must exit 143 (got %d): %s", which, status, c.output)
			}
			c.assertContains("publication interrupted; sources restored")
			c.assertNotContains("==> pinned")
			c.assertFilesUnchanged(which)
			c.assertRetainedPublication(which, staged)
			c.assertCopies(which, "restore", "2 1 0 ")
			addPublicationRow()
		})
	})
	t.Run("signal-during-backup", func(t *testing.T) {
		runLeaf(t, func(t *testing.T) {
			c := newCase(t, which+"-upgrade-signal-during-backup")
			c.fixturePrepare()
			c.registryAddVersion(pkg, version, "", "")
			c.env["AVM_PIN_FIXTURE_SEAMS"] = "pause-at=backup:0"
			if status := c.runUpgradeSignalled(script, version); status != 143 {
				t.Fatalf("%s: a TERM during the backup phase must exit 143 (got %d): %s", which, status, c.output)
			}
			c.assertContains("interrupted before publication; sources unchanged")
			c.assertNotContains("==> pinned")
			c.assertFilesUnchanged(which)
			c.assertNothingRetained(which)
			addPublicationRow()
		})
	})
}

func TestPiUpgradePublicationRows(t *testing.T) {
	runPublicationRows(t, "pi", "images/tools/pi/upgrade-pi.sh", "@earendil-works/pi-coding-agent", "1.4.1", "pi")
}

func TestBridgeUpgradePublicationRows(t *testing.T) {
	runPublicationRows(t, "bridge", "images/tools/pi/bridge/upgrade-bridge.sh", "pi-claude-bridge", "0.8.1", "bridge")
}

func TestAbsentInputRefused(t *testing.T) {
	rows := []struct {
		name        string
		which       string
		script      string
		packageName string
		version     string
	}{
		{"pi", "pi", "images/tools/pi/upgrade-pi.sh", "@earendil-works/pi-coding-agent", "1.4.1"},
		{"bridge", "bridge", "images/tools/pi/bridge/upgrade-bridge.sh", "pi-claude-bridge", "0.8.1"},
	}
	for _, row := range rows {
		row := row
		t.Run(row.name, func(t *testing.T) {
			runLeaf(t, func(t *testing.T) {
				c := newCase(t, row.which+"-upgrade-absent-input")
				c.fixturePrepare()
				c.registryAddVersion(row.packageName, row.version, "", "")
				if err := os.Remove(c.abs(filepath.Join(c.projectDir(row.which), "pnpm-workspace.yaml"))); err != nil {
					t.Fatal(err)
				}
				if status := c.runUpgrade(row.script, row.version); status != 1 {
					t.Fatalf("%s: a missing committed input must exit 1 (got %d): %s", row.which, status, c.output)
				}
				c.assertContains("No such file or directory")
				if _, err := os.Stat(filepath.Join(c.capture, "copies.log")); err == nil {
					t.Fatalf("%s: the missing input still reached the publication", row.which)
				}
				base := c.projectDir(row.which)
				for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-inputs.sha256"} {
					if !bytes.Equal(
						harness.ReadFile(t, c.abs(filepath.Join("expected", row.which, name))),
						harness.ReadFile(t, c.abs(filepath.Join(base, name)))) {
						t.Fatalf("%s: %s changed although nothing was published", row.which, name)
					}
				}
				if !bytes.Equal(
					harness.ReadFile(t, c.abs(filepath.Join("expected", row.which, "Dockerfile"))),
					harness.ReadFile(t, c.abs("images/standard/Dockerfile"))) {
					t.Fatalf("%s: the Dockerfile changed although nothing was published", row.which)
				}
				c.assertNoScratch(row.which)
				addPublicationRow()
			})
		})
	}
}

func TestPiUpgradeRemovalIsVerified(t *testing.T) {
	runRow(t, t.Name(), deltaMap("publication_rows", 1), func() {
		c := newCase(t, "pi-upgrade-removal-is-verified")
		c.fixturePrepare()
		c.registryAddVersion("@earendil-works/pi-coding-agent", "1.4.1", "", "")
		c.env["AVM_PIN_FIXTURE_SEAMS"] = "keep-owner"
		if status := c.runUpgrade("images/tools/pi/upgrade-pi.sh", "1.4.1"); status != 0 {
			t.Fatalf("status %d: %s", status, c.output)
		}
		c.assertContains("==> pinned @earendil-works/pi-coding-agent@1.4.1")
		c.assertContains("owner scratch cleanup reported success, but ")
		c.assertContains(" still exists")
		leftover := c.retainedPath("owner scratch cleanup reported success, but ")
		leftover = strings.TrimSpace(strings.TrimSuffix(leftover, " still exists"))
		if leftover == "" {
			t.Fatalf("pi: the verification named no surviving directory: %s", c.output)
		}
		if info, err := os.Stat(leftover); err != nil || !info.IsDir() {
			t.Fatalf("pi: the verification named no surviving directory: %s", c.output)
		}
		if err := os.RemoveAll(leftover); err != nil {
			t.Fatal(err)
		}
		addPublicationRow()
	})
}

func TestPiUpgradePartialPublishRestores(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, "pi-upgrade-partial-publish-restores")
		c.fixturePrepare()
		c.registryAddVersion("@earendil-works/pi-coding-agent", "1.4.1", "", "")
		for index := 0; index < 5; index++ {
			c.env["AVM_PIN_FIXTURE_SEAMS"] = fmt.Sprintf("fail-write=%d", index)
			c.runUpgrade("images/tools/pi/upgrade-pi.sh", "1.4.1")
			c.assertStatusFail()
			c.assertContains("publication failed (")
			c.assertFilesUnchanged("pi")
			c.assertCopies("pi", "restore", seqRestore(index))
		}
	})
}

func removePackageManager(t *testing.T, path string) {
	t.Helper()
	raw := harness.ReadFile(t, path)
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	delete(manifest, "packageManager")
	updated, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(updated, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPiUpgradeRefusesNpmModel(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, "pi-upgrade-refuses-npm-model")
		c.fixturePrepare()
		removePackageManager(t, c.abs("images/tools/pi/package.json"))
		c.runUpgrade("images/tools/pi/upgrade-pi.sh")
		c.assertStatusFail()
		c.assertContains("packageManager disagrees with the reviewed base pin")
	})
}

func TestBridgeUpgradeRefusesNpmModel(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, "bridge-upgrade-refuses-npm-model")
		c.fixturePrepare()
		removePackageManager(t, c.abs("images/tools/pi/bridge/package.json"))
		c.runUpgrade("images/tools/pi/bridge/upgrade-bridge.sh")
		c.assertStatusFail()
		c.assertContains("packageManager disagrees with the reviewed base pin")
	})
}

func TestPiUpgradeCIRefusal(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, "pi-upgrade-ci-refusal")
		env := map[string]string{
			"PATH":           stubsDir + ":/usr/bin:/bin",
			"HOME":           c.abs("home"),
			"TMPDIR":         c.root,
			"GITHUB_ACTIONS": "true",
		}
		c.runRawEnv("images/tools/pi/upgrade-pi.sh", env)
		c.assertStatusFail()
		c.assertContains("cannot run in GitHub Actions")
		c.assertFilesUnchanged("pi")
	})
}

func TestPiUpgradeRuntimeInjection(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, "pi-upgrade-runtime-injection")
		env := map[string]string{
			"PATH":         stubsDir + ":/usr/bin:/bin",
			"HOME":         c.abs("home"),
			"TMPDIR":       c.root,
			"NODE_OPTIONS": "--require=/tmp/evil.js",
		}
		c.runRawEnv("images/tools/pi/upgrade-pi.sh", env)
		c.assertStatusFail()
		c.assertContains("runtime injection is unsupported")
		c.assertFilesUnchanged("pi")
	})
}

func TestBridgeUpgradeRuntimeInjection(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, "bridge-upgrade-runtime-injection")
		env := map[string]string{
			"PATH":         stubsDir + ":/usr/bin:/bin",
			"HOME":         c.abs("home"),
			"TMPDIR":       c.root,
			"NODE_OPTIONS": "--require=/tmp/evil.js",
			"NODE_PATH":    "/tmp",
			"BUN_OPTIONS":  "--preload=/tmp/evil.js",
		}
		c.runRawEnv("images/tools/pi/bridge/upgrade-bridge.sh", env)
		c.assertStatusFail()
		c.assertContains("runtime injection is unsupported")
		c.assertFilesUnchanged("bridge")
	})
}

func isoAgo(days, hours int) string {
	seconds := days*86400 + hours*3600
	return time.Now().UTC().Add(-time.Duration(seconds) * time.Second).Format("2006-01-02T15:04:05Z")
}

func TestResolveNpmVersion(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		root := harness.TempDir(t, "resolve-npm.")
		single := filepath.Join(root, "single-registry.json")
		harness.WriteFile(t, single, []byte(`{"packages":{"single-pkg":{"versions":"1.2.3","dist-tags":{"latest":"1.2.3"},"time":{"1.2.3":"2020-01-01T00:00:00.000Z"}}}}`))
		cooled := filepath.Join(root, "cooldown-registry.json")
		fresh := isoAgo(0, 1)
		old := isoAgo(20, 0)
		harness.WriteFile(t, cooled, []byte(fmt.Sprintf(
			`{"packages":{"cooled-pkg":{"dist-tags":{"latest":"1.2.3"},"versions":["1.2.2","1.2.3"],"time":{"1.2.2":%q,"1.2.3":%q}},"fresh-pkg":{"dist-tags":{"latest":"1.2.3"},"versions":["1.2.3"],"time":{"1.2.3":%q}}}}`,
			old, fresh, fresh)))
		runResolver := func(registry, pkg, wanted string) (int, string) {
			logPath := filepath.Join(root, "resolver.log")
			violations := filepath.Join(root, "resolver-violations")
			harness.WriteFile(t, violations, nil)
			env := map[string]string{
				"PATH":            stubsDir + ":" + jqDir + ":/usr/bin:/bin",
				"STUB_REGISTRY":   registry,
				"STUB_VIEW_FAIL":  "",
				"STUB_LOG":        logPath,
				"STUB_VIOLATIONS": violations,
			}
			result := harness.Run(t, harness.Spec{
				Clean:    true,
				Combined: true,
				Dir:      repoRoot,
				Env:      env,
				Argv: []string{"/bin/bash", "-c", `. "$1"; resolve_npm_version "$2" "$3"`, "_",
					filepath.Join(repoRoot, "script", "build", "npm-pin.sh"), pkg, wanted},
			})
			if err := stubViolationError(violations); err != nil {
				t.Fatalf("stub violation: %v", err)
			}
			return result.Status, result.Output
		}
		if status, output := runResolver(single, "single-pkg", "1.2.3"); status != 0 || strings.TrimSpace(output) != "1.2.3" {
			t.Fatalf("resolver exact status %d output %q", status, output)
		}
		if status, output := runResolver(single, "single-pkg", "latest"); status != 0 || strings.TrimSpace(output) != "1.2.3" {
			t.Fatalf("resolver latest status %d output %q", status, output)
		}
		if status, output := runResolver(single, "single-pkg", "9.9.9"); status == 0 || !strings.Contains(output, "single-pkg@9.9.9 is not a published version") {
			t.Fatalf("resolver missing status %d output %q", status, output)
		}
		if status, output := runResolver(cooled, "cooled-pkg", "latest"); status != 0 || strings.TrimSpace(output) != "1.2.2" {
			t.Fatalf("cooldown latest status %d output %q", status, output)
		}
		if status, output := runResolver(cooled, "cooled-pkg", "1.2.3"); status != 0 || strings.TrimSpace(output) != "1.2.3" {
			t.Fatalf("cooldown exact status %d output %q", status, output)
		}
		if status, output := runResolver(cooled, "fresh-pkg", "latest"); status == 0 || !strings.Contains(output, "is at least 7 days old") {
			t.Fatalf("cooldown fresh status %d output %q", status, output)
		}
	})
}

func TestUpgradeHelperTable(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		rows := []struct {
			script  string
			helpers []string
		}{
			{"images/tools/pi/upgrade-pi.sh", []string{"script/build/npm-pin.sh", "script/build/dockerfile-label.sh", "script/build/publication-handover.sh"}},
			{"images/tools/pi/bridge/upgrade-bridge.sh", []string{"script/build/npm-pin.sh", "script/build/dockerfile-label.sh", "script/build/publication-handover.sh"}},
			{"images/tools/opencode/plugins/upgrade-plugins.sh", []string{"script/build/npm-pin.sh", "script/build/dockerfile-label.sh", "script/build/publication-handover.sh"}},
		}
		expectedHelpers := []string{"script/build/npm-pin.sh", "script/build/dockerfile-label.sh", "script/build/publication-handover.sh"}
		expectedScripts := []string{"images/tools/pi/upgrade-pi.sh", "images/tools/pi/bridge/upgrade-bridge.sh", "images/tools/opencode/plugins/upgrade-plugins.sh"}
		if len(rows) != 3 {
			t.Fatalf("the helper table has %d rows, want 3", len(rows))
		}
		if len(expectedScripts) != 3 {
			t.Fatalf("the reviewed script set has %d entries, want 3", len(expectedScripts))
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if row.script == "" || len(row.helpers) == 0 {
				t.Fatalf("malformed helper table row: %v", row)
			}
			if seen[row.script] {
				t.Fatalf("the helper table names %s twice", row.script)
			}
			seen[row.script] = true
			sortedHelpers := append([]string(nil), row.helpers...)
			sort.Strings(sortedHelpers)
			expectedSorted := append([]string(nil), expectedHelpers...)
			sort.Strings(expectedSorted)
			if strings.Join(sortedHelpers, "\n") != strings.Join(expectedSorted, "\n") {
				t.Fatalf("%s's helper list is not the reviewed set: %v", row.script, row.helpers)
			}
			body := string(harness.ReadFile(t, filepath.Join(repoRoot, filepath.FromSlash(row.script))))
			lines := strings.Split(body, "\n")
			for _, helper := range expectedHelpers {
				wanted := `. "$REPO_ROOT/` + helper + `"`
				found := false
				for _, line := range lines {
					if line == wanted {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s no longer sources the shared %s", row.script, helper)
				}
			}
		}
		var scripts []string
		for script := range seen {
			scripts = append(scripts, script)
		}
		sort.Strings(scripts)
		sortedExpected := append([]string(nil), expectedScripts...)
		sort.Strings(sortedExpected)
		if strings.Join(scripts, ",") != strings.Join(sortedExpected, ",") {
			t.Fatalf("the helper table scripts are not the reviewed set: %v", scripts)
		}
	})
}

func TestDockerfileLabelHelper(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		root := harness.TempDir(t, "dockerfile-label.")
		helper := filepath.Join(repoRoot, "script", "build", "dockerfile-label.sh")
		probe := filepath.Join(root, "label-probe.Dockerfile")
		setLabel := func() harness.Result {
			return harness.Run(t, harness.Spec{
				Argv: []string{"/bin/bash", "-c", `. "$1"; shift; set_version_label "$@"`, "_",
					helper, probe, "dsh", "AGENT_VERSION_DSH", "1.5.0"},
				Dir: repoRoot,
			})
		}
		harness.WriteFile(t, probe, []byte("ARG X=\nLABEL org.agent-vm.version.dsh=\"${AGENT_VERSION_DSH:-1.0.0}\" \\\n      org.agent-vm.version.pnpm=\"${AGENT_VERSION_PNPM:-2.0.0}\"\n"))
		if result := setLabel(); result.Status != 0 {
			t.Fatalf("set_version_label failed: %s", result.Report())
		}
		text := string(harness.ReadFile(t, probe))
		if !strings.Contains(text, `org.agent-vm.version.dsh="${AGENT_VERSION_DSH:-1.5.0}"`) {
			t.Fatalf("dsh label not updated:\n%s", text)
		}
		if !strings.Contains(text, `org.agent-vm.version.pnpm="${AGENT_VERSION_PNPM:-2.0.0}"`) {
			t.Fatalf("pnpm label changed:\n%s", text)
		}
		harness.WriteFile(t, probe, []byte("LABEL nothing-here\n"))
		if result := setLabel(); result.Status == 0 {
			t.Fatal("a missing label must fail")
		}
		harness.WriteFile(t, probe, []byte(
			"LABEL org.agent-vm.version.dsh=\"${AGENT_VERSION_DSH:-1.0.0}\"\n"+
				"LABEL org.agent-vm.version.dsh=\"${AGENT_VERSION_DSH:-1.0.0}\"\n"))
		if result := setLabel(); result.Status == 0 {
			t.Fatal("a duplicated label must fail")
		}
	})
}
