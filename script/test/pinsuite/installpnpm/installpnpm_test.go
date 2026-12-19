package installpnpm

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

var suite struct {
	contract string
}

func TestMain(m *testing.M) {
	if err := harness.Command(func(r harness.Reporter) {
		suite.contract = contractDirectory(r)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "installpnpm: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestBootstrapCases(t *testing.T) {
	cases := []string{
		"valid", "corrupt-archive", "bad-bundle", "version", "missing-entry",
		"missing-license", "unsafe-path", "unsafe-link", "bad-url", "bad-sri",
		"bad-version", "unreadable-fixture-archive", "conflict", "escape-opt",
		"escape-bin",
	}
	for _, caseName := range cases {
		t.Run(caseName, func(t *testing.T) {
			runBootstrapCase(t, caseName)
		})
	}
	fmt.Println("pnpm bootstrap controls passed")
}

func runBootstrapCase(t *testing.T, caseName string) {
	t.Helper()
	root := harness.Repository(t)
	work := harness.TempDir(t, "install-pnpm-test-")
	source := filepath.Join(work, "source")
	harness.CopyTree(t, filepath.Join(root, "images", "pnpm"), source)
	archive := filepath.Join(work, "package.tgz")
	absentArchive := filepath.Join(work, "absent-package.tgz")
	baseline := readPin(t, filepath.Join(source, "pin.json"))
	files := map[string][]byte{
		"package/package.json":  []byte(`{"name":"pnpm","version":"11.11.0"}`),
		"package/bin/pnpm.mjs":  []byte("upstream pnpm entry"),
		"package/bin/pnpx.mjs":  []byte("upstream alias entry"),
		"package/dist/pnpm.mjs": []byte("pristine fixture bundle"),
		"package/LICENSE":       []byte("MIT License"),
	}
	members := make(map[string][]byte, len(files)+1)
	for name, body := range files {
		members[name] = body
	}
	switch caseName {
	case "version":
		members["package/package.json"] = []byte(`{"name":"pnpm","version":"1.0.0"}`)
	case "missing-entry":
		delete(members, "package/bin/pnpx.mjs")
	case "missing-license":
		delete(members, "package/LICENSE")
	case "unsafe-path":
		members["package/../../outside"] = []byte("bad")
	}
	archiveBytes := archiveMembers(t, members, caseName)
	pin := baseline
	digest := sha512.Sum512(archiveBytes)
	pin.SHA512 = hex.EncodeToString(digest[:])
	pin.Integrity = "sha512-" + base64.StdEncoding.EncodeToString(digest[:])
	pin.BundleSHA256 = harness.SHA256Hex(files["package/dist/pnpm.mjs"])
	switch caseName {
	case "corrupt-archive":
		corrupt := append([]byte(nil), archiveBytes...)
		corrupt[len(corrupt)-1] ^= 1
		archiveBytes = corrupt
	case "bad-bundle":
		pin.BundleSHA256 = strings.Repeat("0", 64)
	case "bad-url":
		pin.URL = "https://example.com/pnpm.tgz"
	case "bad-sri":
		pin.Integrity = "sha512-bad"
	case "bad-version":
		pin.Version = "latest"
	}
	harness.WriteFile(t, archive, archiveBytes)
	writePin(t, filepath.Join(source, "pin.json"), pin)

	destination := harness.Scratch(t, work, caseName)
	outside := harness.Scratch(t, work, caseName+"-outside")
	commands := filepath.Join(destination, "usr", "local", "bin")
	if caseName == "escape-opt" {
		if err := os.Symlink(outside, filepath.Join(destination, "opt")); err != nil {
			t.Fatalf("cannot plant the opt symlink: %v", err)
		}
	}
	if caseName == "escape-bin" {
		if err := os.MkdirAll(filepath.Join(destination, "usr", "local"), 0o755); err != nil {
			t.Fatalf("cannot create usr/local: %v", err)
		}
		if err := os.Symlink(outside, commands); err != nil {
			t.Fatalf("cannot plant the commands symlink: %v", err)
		}
	}
	if caseName == "conflict" {
		if err := os.MkdirAll(commands, 0o755); err != nil {
			t.Fatalf("cannot create the commands directory: %v", err)
		}
		harness.WriteFile(t, filepath.Join(commands, "pnpm"), []byte("existing"))
	}

	fixtureArchive := archive
	if caseName == "unreadable-fixture-archive" {
		fixtureArchive = absentArchive
	}
	result := harness.Run(t, harness.Spec{
		Argv: []string{
			"bash", filepath.Join(root, "images", "install-pnpm.sh"),
			"--fixture-archive", fixtureArchive,
		},
		Env: map[string]string{
			"PNPM_SOURCE_DIR":          source,
			"AGENT_VM_FIXTURE_ROOT":    work,
			"PNPM_FIXTURE_DESTINATION": destination,
			"AGENT_INSTALL_SOFT_FAIL":  "1",
			"RECIPE_CONTRACT_HELPER":   filepath.Join(suite.contract, "out", "recipe-contract"),
		},
	})

	prefix := filepath.Join(destination, "opt", "agent-vm", "pnpm")
	if caseName == "valid" {
		if result.Status != 0 {
			t.Fatalf("valid: status %d, want 0\n%s", result.Status, result.Report())
		}
		launcher := harness.ReadFile(t, filepath.Join(source, "launcher.sh"))
		if got := harness.ReadFile(t, filepath.Join(commands, "pnpm")); !bytes.Equal(got, launcher) {
			t.Fatalf("valid: installed launcher bytes differ from source/launcher.sh")
		}
		info, err := os.Lstat(filepath.Join(commands, "pnpm"))
		if err != nil {
			t.Fatalf("valid: cannot stat installed pnpm: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o755 {
			t.Fatalf("valid: installed launcher mode %o, want 755", mode)
		}
		for _, alias := range []string{"pnx", "pnpx"} {
			target, err := os.Readlink(filepath.Join(commands, alias))
			if err != nil {
				t.Fatalf("valid: cannot read link %s: %v", alias, err)
			}
			if target != "pnpm" {
				t.Fatalf("valid: %s points at %q, want pnpm", alias, target)
			}
		}
		published := map[string][]byte{}
		err = filepath.WalkDir(prefix, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == prefix || entry.IsDir() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			relative, err := filepath.Rel(prefix, path)
			if err != nil {
				return err
			}
			published[filepath.ToSlash(relative)] = harness.ReadFile(t, path)
			return nil
		})
		if err != nil {
			t.Fatalf("valid: cannot walk the published prefix: %v", err)
		}
		expected := map[string][]byte{}
		for name, body := range files {
			expected[strings.TrimPrefix(name, "package/")] = body
		}
		expected["pin.json"] = harness.ReadFile(t, filepath.Join(source, "pin.json"))
		if !sameTree(published, expected) {
			t.Fatalf("valid: published %v, want %v", sortedNames(published), sortedNames(expected))
		}
		dist, err := os.Lstat(filepath.Join(prefix, "dist", "pnpm.mjs"))
		if err != nil {
			t.Fatalf("valid: cannot stat dist/pnpm.mjs: %v", err)
		}
		if mode := dist.Mode().Perm(); mode != 0o644 {
			t.Fatalf("valid: dist/pnpm.mjs mode %o, want 644", mode)
		}
	} else {
		if result.Status == 0 {
			t.Fatalf("%s: status 0, expected a refusal\n%s", caseName, result.Report())
		}
		if caseName != "conflict" {
			if exists(t, filepath.Join(commands, "pnpm")) {
				t.Fatalf("%s: a refused run left %s behind", caseName, filepath.Join(commands, "pnpm"))
			}
		}
		if exists(t, prefix) {
			t.Fatalf("%s: a refused run left the distribution prefix %s behind", caseName, prefix)
		}
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("%s: cannot read outside directory: %v", caseName, err)
	}
	if len(entries) != 0 {
		t.Fatalf("%s: a refused run wrote outside the destination: %v", caseName, entries)
	}
	fmt.Printf("%s: passed\n", caseName)
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatalf("cannot inspect %s: %v", path, err)
	return false
}

func sameTree(left, right map[string][]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for name, body := range left {
		other, ok := right[name]
		if !ok || !bytes.Equal(body, other) {
			return false
		}
	}
	return true
}

func sortedNames(tree map[string][]byte) []string {
	names := make([]string, 0, len(tree))
	for name := range tree {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
