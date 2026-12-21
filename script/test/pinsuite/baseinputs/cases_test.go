package baseinputs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func TestB1GeneratesOrderedManifestAndDefault(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 0, "runs", 4), func() {
		c := newRepo(t, suiteRoot, "b1")
		status, output := c.generator([]string{"inputs"}, nil)
		if status != 0 {
			t.Fatalf("inputs status %d:\n%s", status, output)
		}
		if got := strings.Fields(output); strings.Join(got, " ") != strings.Join(roots, " ") {
			t.Fatalf("inputs %v, want %v", got, roots)
		}
		output = c.write()
		if !strings.Contains(output, "published") {
			t.Fatalf("write output:\n%s", output)
		}
		text := c.manifest()
		if !strings.HasSuffix(text, "\n") || strings.Contains(text, "\r") {
			t.Fatalf("manifest bytes:\n%s", text)
		}
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		var paths []string
		for _, line := range lines {
			parts := strings.SplitN(line, "  ", 2)
			if len(parts) != 2 {
				t.Fatalf("manifest line malformed: %q", line)
			}
			paths = append(paths, parts[1])
		}
		if strings.Join(paths, "\n") != strings.Join(sortedCopy(paths), "\n") {
			t.Fatal("the manifest is not byte-ordered by path")
		}
		seen := map[string]bool{}
		for _, path := range paths {
			if seen[path] {
				t.Fatalf("a path is listed twice: %s", path)
			}
			seen[path] = true
		}
		for _, line := range lines {
			parts := strings.SplitN(line, "  ", 2)
			entry, path := parts[0], parts[1]
			if !isHex(entry) {
				t.Fatalf("manifest hash malformed: %s", line)
			}
			if path == "base-inputs.sha256" {
				t.Fatal("the manifest lists itself")
			}
			if sha256Bytes(harness.ReadFile(t, filepath.Join(c.repo, "images", path))) != entry {
				t.Fatalf("manifest entry does not match bytes: %s", line)
			}
		}
		for _, name := range roots {
			found := false
			for _, path := range paths {
				if path == name || strings.HasPrefix(path, name+"/") {
					found = true
				}
			}
			if !found {
				t.Fatalf("root %s not represented in manifest", name)
			}
		}
		if c.identity() != c.extensionDefault() {
			t.Fatal("the extension default is not the identity")
		}
		if !strings.Contains(output, c.identity()) {
			t.Fatal("the published identity is not reported")
		}
		if status, checkOutput := c.check(); status != 0 {
			t.Fatalf("check status %d:\n%s", status, checkOutput)
		}
		before := c.snapshot()
		output = c.write()
		if !strings.Contains(output, "unchanged") {
			t.Fatalf("second write output:\n%s", output)
		}
		if !mapsEqual(c.snapshot(), before) {
			t.Fatal("an unchanged write touched the tree")
		}
	})
}

func TestB2ReportsAndRepairsDrift(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 5, "runs", 14), func() {
		c := newRepo(t, suiteRoot, "b2")
		c.write()
		original := c.manifest()
		write := func(relative, text string) {
			if err := os.WriteFile(filepath.Join(c.repo, relative), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("images/install-pnpm.sh", "#!/bin/sh\nset -eu\n# edited\n")
		status, output := c.check()
		c.refusal(status, output, driftMessage)
		if !strings.Contains(output, "changed: install-pnpm.sh") {
			t.Fatalf("output:\n%s", output)
		}
		if c.manifest() != original {
			t.Fatal("a check must not rewrite the manifest")
		}
		c.write()
		if c.manifest() == original {
			t.Fatal("write did not repair the manifest")
		}
		if status, checkOutput := c.check(); status != 0 {
			t.Fatalf("check after repair status %d:\n%s", status, checkOutput)
		}
		repaired := c.manifest()
		c.add("images/pnpm/extra.json", "{\"extra\": true}\n")
		status, output = c.check()
		c.refusal(status, output, driftMessage)
		if !strings.Contains(output, "new: pnpm/extra.json") {
			t.Fatalf("output:\n%s", output)
		}
		c.write()
		if c.manifest() == repaired || !strings.Contains(c.manifest(), "  pnpm/extra.json") {
			t.Fatalf("new entry not published:\n%s", c.manifest())
		}
		c.git("rm", "-q", "-f", "images/pnpm/extra.json")
		status, output = c.check()
		c.refusal(status, output, driftMessage)
		if !strings.Contains(output, "missing: pnpm/extra.json") {
			t.Fatalf("output:\n%s", output)
		}
		c.write()
		if strings.Contains(c.manifest(), "  pnpm/extra.json") {
			t.Fatalf("removed entry survived:\n%s", c.manifest())
		}
		c.git("mv", "images/pnpm/pin.json", "images/pnpm/pinned.json")
		status, output = c.check()
		c.refusal(status, output, driftMessage)
		if !strings.Contains(output, "new: pnpm/pinned.json") || !strings.Contains(output, "missing: pnpm/pin.json") {
			t.Fatalf("output:\n%s", output)
		}
		c.write()
		if !strings.Contains(c.manifest(), "  pnpm/pinned.json") || strings.Contains(c.manifest(), "  pnpm/pin.json") {
			t.Fatalf("rename not published:\n%s", c.manifest())
		}
		if status, checkOutput := c.check(); status != 0 {
			t.Fatalf("check after rename status %d:\n%s", status, checkOutput)
		}
		entries := c.entries()
		var reversed strings.Builder
		for index := len(entries) - 1; index >= 0; index-- {
			reversed.WriteString(entries[index][0] + "  " + entries[index][1] + "\n")
		}
		write(manifestPath, reversed.String())
		status, output = c.check()
		c.refusal(status, output, driftMessage)
		c.write()
		var expected strings.Builder
		for _, entry := range entries {
			expected.WriteString(entry[0] + "  " + entry[1] + "\n")
		}
		if c.manifest() != expected.String() {
			t.Fatalf("manifest order not restored:\n%s", c.manifest())
		}
		if status, checkOutput := c.check(); status != 0 {
			t.Fatalf("final check status %d:\n%s", status, checkOutput)
		}
	})
}

func TestB3ModeFlipsAreNotIdentity(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 0, "runs", 4), func() {
		c := newRepo(t, suiteRoot, "b3")
		c.write()
		identity := c.identity()
		if err := os.Chmod(filepath.Join(c.repo, "images/install-pnpm.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		if status, output := c.check(); status != 0 {
			t.Fatalf("a physical mode flip changed the identity: %s", output)
		}
		c.git("add", "images/install-pnpm.sh")
		c.git("update-index", "--chmod=+x", "images/install-pnpm.sh")
		if status, output := c.check(); status != 0 {
			t.Fatalf("an index mode flip changed the identity: %s", output)
		}
		c.git("config", "core.fileMode", "false")
		if err := os.Chmod(filepath.Join(c.repo, "images/install-zellij.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		if status, output := c.check(); status != 0 {
			t.Fatalf("core.fileMode=false changed the identity: %s", output)
		}
		if c.identity() != identity {
			t.Fatal("identity changed under a mode flip")
		}
		modes := c.git("ls-files", "-s", "images/install-pnpm.sh").Stdout
		if !strings.HasPrefix(modes, "100755") {
			t.Fatalf("index mode %q", modes)
		}
	})
}

func TestB4OnlyTrackedRegularFilesSelectable(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 4, "runs", 8), func() {
		c := newRepo(t, suiteRoot, "b4")
		c.write()
		original := c.manifest()
		if err := os.WriteFile(filepath.Join(c.repo, "images/pnpm/untracked.json"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.repo, "images/pnpm/ignored.tmp"), []byte("scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if status, output := c.check(); status != 0 {
			t.Fatalf("an untracked file reached the identity: %s", output)
		}
		c.write()
		if c.manifest() != original {
			t.Fatal("untracked file changed the manifest")
		}
		_ = os.Remove(filepath.Join(c.repo, "images/pnpm/untracked.json"))
		_ = os.Remove(filepath.Join(c.repo, "images/pnpm/ignored.tmp"))

		link := filepath.Join(c.repo, "images/pnpm/link.json")
		if err := os.Symlink("pin.json", link); err != nil {
			t.Fatal(err)
		}
		c.git("add", "images/pnpm/link.json")
		status, output := c.generator([]string{"--write"}, nil)
		c.refusal(status, output, "tracked base input is not a regular file")
		c.git("rm", "-q", "--cached", "images/pnpm/link.json")
		_ = os.Remove(link)

		c.git("update-index", "--add", "--cacheinfo", "160000,"+emptyBlob+",images/pnpm/submodule")
		status, output = c.generator([]string{"--write"}, nil)
		c.refusal(status, output, "tracked base input is not a regular file")
		c.git("rm", "-q", "--cached", "images/pnpm/submodule")

		c.add("images/pnpm/bad name.json", "{}\n")
		status, output = c.generator([]string{"--write"}, nil)
		c.refusal(status, output, "unsupported character in base input path")
		c.git("rm", "-q", "-f", "--cached", "images/pnpm/bad name.json")
		_ = os.Remove(filepath.Join(c.repo, "images/pnpm/bad name.json"))

		elsewhere := filepath.Join(c.root, "elsewhere")
		if err := os.MkdirAll(elsewhere, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(elsewhere, "pin.json"), []byte("{\"outside\": true}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(c.repo, "images/pnpm"), filepath.Join(c.root, "moved-pnpm")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(c.repo, "images/pnpm")); err != nil {
			t.Fatal(err)
		}
		status, output = c.generator([]string{"--write"}, nil)
		c.refusal(status, output, "symlinked base input component: pnpm")
		_ = os.Remove(filepath.Join(c.repo, "images/pnpm"))
		if err := os.Rename(filepath.Join(c.root, "moved-pnpm"), filepath.Join(c.repo, "images/pnpm")); err != nil {
			t.Fatal(err)
		}
		if status, output := c.check(); status != 0 {
			t.Fatalf("check after restore status %d:\n%s", status, output)
		}
		if c.manifest() != original {
			t.Fatal("manifest changed")
		}
	})
}

func TestB5VerifierRefusesMalformedManifest(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 4, "runs", 1), func() {
		c := newRepo(t, suiteRoot, "b5")
		c.write()
		stamp := filepath.Join(c.root, "stamp")
		never := filepath.Join(c.root, "never")
		if status, output := c.verify([]string{"images", "stamp", stamp}, nil); status != 0 {
			t.Fatalf("stamp status %d:\n%s", status, output)
		}
		if string(harness.ReadFile(t, stamp)) != c.identity()+"\n" {
			t.Fatalf("stamp bytes %q", harness.ReadFile(t, stamp))
		}
		if status, output := c.verify([]string{"images", "verify", stamp}, nil); status != 0 {
			t.Fatalf("verify status %d:\n%s", status, output)
		} else if !strings.Contains(output, c.identity()) {
			t.Fatalf("verify output:\n%s", output)
		}
		good := c.manifest()
		entries := c.entries()
		first, second := entries[0], entries[1]
		replace := func(old, replacement string) string {
			if !strings.Contains(good, old) {
				t.Fatalf("mutation source %q not found", old)
			}
			return strings.Replace(good, old, replacement, 1)
		}
		mutations := map[string]string{
			"missing separator": replace("  "+first[1], " "+first[1]),
			"uppercase hash":    replace(first[0], strings.ToUpper(first[0])),
			"short hash":        replace(first[0], first[0][:60]),
			"out-of-order": replace(
				first[0]+"  "+first[1]+"\n"+second[0]+"  "+second[1]+"\n",
				second[0]+"  "+second[1]+"\n"+first[0]+"  "+first[1]+"\n"),
			"duplicate":  strings.TrimRight(good, "\n") + "\n" + first[0] + "  " + first[1] + "\n",
			"traversal":  replace("  "+first[1], "  ../"+first[1]),
			"absolute":   replace("  "+first[1], "  /"+first[1]),
			"self entry": replace("  "+first[1], "  base-inputs.sha256"),
			"empty":      "",
		}
		for label, text := range mutations {
			if text == good {
				t.Fatalf("%s mutation did not apply", label)
			}
			if err := os.WriteFile(filepath.Join(c.repo, manifestPath), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			status, output := c.verify([]string{"images", "verify", stamp}, nil)
			if status != 1 || !strings.Contains(output, "base-inputs:") {
				t.Fatalf("accepted malformed manifest %s: status %d\n%s", label, status, output)
			}
		}
		if err := os.WriteFile(filepath.Join(c.repo, manifestPath), []byte(good), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.repo, "images/pnpm/pin.json"), []byte("{\"version\": \"12.0.0\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		status, output := c.verify([]string{"images", "stamp", never}, nil)
		c.refusal(status, output, driftMessage)
		if _, err := os.Stat(never); err == nil {
			t.Fatal("a failed check stamped the image")
		}
		_ = os.Remove(filepath.Join(c.repo, "images/pnpm/pin.json"))
		status, output = c.verify([]string{"images", "stamp", never}, nil)
		c.refusal(status, output, "missing or non-regular manifest entry: pnpm/pin.json")
		real := filepath.Join(c.repo, "images/pnpm/pin.json")
		if err := os.Symlink(filepath.Join(c.repo, "images/pnpm/verify-pnpm.sh"), real); err != nil {
			t.Fatal(err)
		}
		status, output = c.verify([]string{"images", "stamp", never}, nil)
		c.refusal(status, output, "symlinked manifest entry: pnpm/pin.json")
		_ = os.Remove(real)
		if err := os.WriteFile(real, []byte("{\"version\": \"11.11.0\"}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if status, output := c.verify([]string{"images", "verify", stamp}, nil); status != 0 {
			t.Fatalf("verify after restore status %d:\n%s", status, output)
		}
		if _, err := os.Stat(never); err == nil {
			t.Fatal("stamp written on failed checks")
		}
		verifier := filepath.Join(c.repo, "images/verify-base-inputs.sh")
		lookalike := filepath.Join(c.repo, "images/verify-base-inputs.sh.copy")
		harness.CopyFile(t, verifier, lookalike)
		_ = os.Remove(verifier)
		if err := os.Symlink("verify-base-inputs.sh.copy", verifier); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.repo, manifestPath), []byte(strings.TrimRight(good, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
		status, output = c.verify([]string{"images", "stamp", never}, nil)
		c.refusal(status, output, "symlinked manifest entry: verify-base-inputs.sh")
		if _, err := os.Stat(never); err == nil {
			t.Fatal("an unchecked final entry was stamped")
		}
		_ = os.Remove(verifier)
		if err := os.Rename(lookalike, verifier); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.repo, manifestPath), []byte(good), 0o644); err != nil {
			t.Fatal(err)
		}
		if status, output := c.verify([]string{"images", "verify", stamp}, nil); status != 0 {
			t.Fatalf("final verify status %d:\n%s", status, output)
		}
	})
}

func TestB6MissingMalformedMismatchedStamps(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 3, "runs", 1), func() {
		c := newRepo(t, suiteRoot, "b6")
		c.write()
		identity := c.identity()
		status, output := c.verify([]string{"images", "verify", filepath.Join(c.root, "absent")}, nil)
		c.refusal(status, output, "base-inputs: BASE_IMAGE has no repository base identity; rebuild the base from this checkout")
		wrong := filepath.Join(c.root, "wrong")
		harness.WriteFile(t, wrong, []byte("sha256:"+strings.Repeat("1", 64)+"\n"))
		status, output = c.verify([]string{"images", "verify", wrong}, nil)
		c.refusal(status, output, "base-inputs: BASE_IMAGE declares sha256:"+strings.Repeat("1", 64))
		if !strings.Contains(output, "this checkout expects "+identity) || !strings.Contains(output, "rebuild the base") {
			t.Fatalf("wrong stamp output:\n%s", output)
		}
		for label, text := range map[string]string{
			"garbage":    "not-an-identity\n",
			"two lines":  identity + "\n" + identity + "\n",
			"no newline": identity,
			"short":      "sha256:" + strings.Repeat("a", 63) + "\n",
			"uppercase":  "sha256:" + strings.Repeat("A", 64) + "\n",
		} {
			path := filepath.Join(c.root, "bad-"+strings.ReplaceAll(label, " ", "-"))
			harness.WriteFile(t, path, []byte(text))
			status, output := c.verify([]string{"images", "verify", path}, nil)
			if status != 1 || !strings.Contains(output, "declares a malformed repository base identity") {
				t.Fatalf("malformed stamp %s: status %d\n%s", label, status, output)
			}
		}
		status, output = c.extensionCheck([]string{identity}, map[string]string{"AGENT_VM_BASE_STAMP": wrong})
		if status != 1 || !strings.Contains(output, "use --build-arg "+identityArg+"=sha256:"+strings.Repeat("1", 64)) {
			t.Fatalf("extension wrong stamp status %d:\n%s", status, output)
		}
		status, output = c.extensionCheck([]string{identity}, map[string]string{"AGENT_VM_BASE_STAMP": filepath.Join(c.root, "absent")})
		c.refusal(status, output, "BASE_IMAGE has no repository base identity")
		status, output = c.extensionCheck([]string{"agent-vm-base:local"}, nil)
		if status != 1 || !strings.Contains(output, identityArg+" must be sha256:") {
			t.Fatalf("extension bad identity status %d:\n%s", status, output)
		}
		stamp := filepath.Join(c.root, "extension-stamp")
		c.verify([]string{"images", "stamp", stamp}, nil)
		if status, output := c.extensionCheck([]string{identity}, map[string]string{"AGENT_VM_BASE_STAMP": stamp}); status != 0 {
			t.Fatalf("extension valid stamp status %d:\n%s", status, output)
		}
	})
}

func TestB7PublicationTransaction(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 0, "runs", 6), func() {
		c := newRepo(t, suiteRoot, "b7")
		c.write()
		if err := os.WriteFile(filepath.Join(c.repo, "images/install-pnpm.sh"), []byte("#!/bin/sh\nset -eu\n# edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := c.snapshot()
		status, output := c.generator([]string{"--write"}, map[string]string{"AVM_PIN_FIXTURE_SEAMS": "fail-write=0"})
		if status != 1 || !strings.Contains(output, "restoring") {
			t.Fatalf("failed publication status %d:\n%s", status, output)
		}
		if !mapsEqual(c.snapshot(), before) {
			t.Fatal("a failed publication was not restored")
		}
		status, output = c.generator([]string{"--write"}, map[string]string{"AVM_PIN_FIXTURE_SEAMS": "fail-write=0,fail-restore=0"})
		if status != 3 || !strings.Contains(output, "restore incomplete") {
			t.Fatalf("incomplete restore status %d:\n%s", status, output)
		}
		work := retainedWork(t, output)
		info, err := os.Stat(work)
		if err != nil || !info.IsDir() {
			t.Fatalf("retained work %s", work)
		}
		if !strings.Contains(output, "STOP: recover "+work) {
			t.Fatalf("output lacks STOP:\n%s", output)
		}
		backup := filepath.Join(work, "backup")
		for _, index := range []string{"0", "1"} {
			info, err := os.Stat(filepath.Join(backup, index))
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("backup/%s missing", index)
			}
		}
		harness.CopyFile(t, filepath.Join(backup, "0"), filepath.Join(c.repo, manifestPath))
		harness.CopyFile(t, filepath.Join(backup, "1"), filepath.Join(c.repo, extensionPath))
		if !mapsEqual(c.snapshot(), before) {
			t.Fatal("manual recovery did not restore the destination")
		}
		status, output = c.generator([]string{"--write"}, map[string]string{"AVM_PIN_FIXTURE_SEAMS": "pause-at=publish:1"})
		if status != 143 || !strings.Contains(output, "publication interrupted; sources restored") {
			t.Fatalf("pause status %d:\n%s", status, output)
		}
		if !mapsEqual(c.snapshot(), before) {
			t.Fatal("the interrupted publication was not restored")
		}
		status, output = c.generator([]string{"--write"}, nil)
		if status != 0 || !strings.Contains(output, "published") {
			t.Fatalf("retry status %d:\n%s", status, output)
		}
		if mapsEqual(c.snapshot(), before) {
			t.Fatal("the retry did not publish")
		}
		if status, checkOutput := c.check(); status != 0 {
			t.Fatalf("check after retry status %d:\n%s", status, checkOutput)
		}
	})
}

func TestB8StageFromOverlay(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 2, "runs", 4), func() {
		c := newRepo(t, suiteRoot, "b8")
		c.write()
		before := c.snapshot()
		tree := filepath.Join(c.root, "overlay")
		harness.CopyTree(t, filepath.Join(c.repo, "images"), tree)
		if err := os.WriteFile(filepath.Join(tree, "install-pnpm.sh"), []byte("#!/bin/sh\nset -eu\n# overlay edition\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, "pnpm/overlay.json"), []byte("{\"overlay\": true}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(c.root, "rendered")
		status, output := c.generator([]string{"--stage", tree, out}, nil)
		if status != 0 {
			t.Fatalf("stage status %d:\n%s", status, output)
		}
		if _, err := os.Stat(filepath.Join(out, "base-inputs.sha256")); err != nil {
			t.Fatal("staged manifest missing")
		}
		if _, err := os.Stat(filepath.Join(out, "extension.Dockerfile")); err != nil {
			t.Fatal("staged extension missing")
		}
		staged := string(harness.ReadFile(t, filepath.Join(out, "base-inputs.sha256")))
		if !strings.Contains(staged, sha256Bytes(harness.ReadFile(t, filepath.Join(tree, "install-pnpm.sh")))) {
			t.Fatal("staged manifest did not hash the overlay file")
		}
		if strings.Contains(staged, "  pnpm/overlay.json") {
			t.Fatal("an untracked overlay file entered the manifest")
		}
		stagedIdentity := "sha256:" + sha256Bytes(harness.ReadFile(t, filepath.Join(out, "base-inputs.sha256")))
		if !strings.Contains(string(harness.ReadFile(t, filepath.Join(out, "extension.Dockerfile"))), "ARG "+identityArg+"="+stagedIdentity) {
			t.Fatal("staged extension default is not the staged manifest identity")
		}
		if !mapsEqual(c.snapshot(), before) {
			t.Fatal("--stage published something")
		}
		status, output = c.generator([]string{"--stage", tree, out}, nil)
		c.refusal(status, output, "refusing an existing output directory")
		_ = os.Remove(filepath.Join(tree, "pnpm/pin.json"))
		status, output = c.generator([]string{"--stage", tree, filepath.Join(c.root, "rendered2")}, nil)
		c.refusal(status, output, "missing or non-regular base input: pnpm/pin.json")
	})
}
