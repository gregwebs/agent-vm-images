package upgradescripts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/orderedjson"
)

const (
	migratedInputsError = "the committed %s project is missing %s"
	oldPublish          = "2020-01-01T00:00:00.000Z"
	pnpmBump            = "12.0.0"
)

var (
	migratedInputs   = []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"}
	destinationNames = append(append([]string{}, migratedInputs...), "Dockerfile")
	repoRoot         string
	suiteRoot        string
	stubsDir         string
	stubsBinary      string
	avmPinFixture    string
	composedContract string
	jqDir            string
	nodeDir          string
	piPin            string
	bridgePin        string
	pnpmPin          string
)

func readPin(r harness.Reporter, relative string, keys ...string) string {
	r.Helper()
	raw := harness.ReadFile(r, filepath.Join(repoRoot, filepath.FromSlash(relative)))
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		r.Fatalf("%v", err)
	}
	var current any = value
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			r.Fatalf("%s: %s is not an object", relative, key)
		}
		current, ok = object[key]
		if !ok {
			r.Fatalf("%s: missing %s", relative, key)
		}
	}
	text, ok := current.(string)
	if !ok {
		r.Fatalf("%s: %s is not a string", relative, keys[len(keys)-1])
	}
	return text
}

func toolDir(reporter harness.Reporter, name string) string {
	reporter.Helper()
	found, err := exec.LookPath(name)
	if err != nil {
		reporter.Fatalf("missing prerequisite: %s", name)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(found))
	if err != nil {
		reporter.Fatalf("cannot resolve %s: %v", found, err)
	}
	return resolved
}

type Case struct {
	t            *testing.T
	root         string
	capture      string
	env          map[string]string
	status       int
	output       string
	retainedWork string
}

func newCase(t *testing.T, name string) *Case {
	t.Helper()
	root := harness.TempDir(t, name+".")
	c := &Case{
		t:       t,
		root:    root,
		capture: filepath.Join(root, "capture"),
		env: map[string]string{
			"STUB_VIEW_FAIL":        "",
			"STUB_SEED_LOCK":        "",
			"STUB_INSTALL_JQ":       ".",
			"AVM_PIN_FIXTURE_SEAMS": "",
		},
	}
	for _, dir := range []string{
		"home", "script/build", "images/tools/pi/bridge", "expected/pi", "expected/bridge",
		"images/standard", "images/pnpm", "images/recipe-contract",
	} {
		if err := os.MkdirAll(c.abs(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, relative := range []string{
		"script/build/npm-pin.sh", "script/build/dockerfile-label.sh",
		"script/build/avm-pin.sh", "script/build/publication-handover.sh",
		"images/tools/pnpm-project.py", "images/tools/pnpm-host-manager.py",
		"images/tools/pi/upgrade-pi.sh", "images/tools/pi/prepare-lock.sh",
		"images/tools/pi/bridge/upgrade-bridge.sh", "images/tools/pi/bridge/prepare-lock.sh",
		"images/pnpm/pin.json", "images/standard/Dockerfile",
	} {
		harness.CopyFile(t, filepath.Join(repoRoot, filepath.FromSlash(relative)), c.abs(relative))
	}
	for _, project := range []string{"images/tools/pi", "images/tools/pi/bridge"} {
		for _, name := range migratedInputs {
			source := filepath.Join(repoRoot, filepath.FromSlash(project), name)
			if _, err := os.Stat(source); err != nil {
				t.Fatalf("the committed %s project is missing %s", project, name)
			}
			harness.CopyFile(t, source, c.abs(filepath.Join(project, name)))
		}
	}
	for _, name := range migratedInputs {
		harness.CopyFile(t, c.abs(filepath.Join("images/tools/pi", name)), c.abs(filepath.Join("expected/pi", name)))
		harness.CopyFile(t, c.abs(filepath.Join("images/tools/pi/bridge", name)), c.abs(filepath.Join("expected/bridge", name)))
	}
	for _, which := range []string{"pi", "bridge"} {
		harness.CopyFile(t, c.abs("images/standard/Dockerfile"), c.abs(filepath.Join("expected", which, "Dockerfile")))
	}
	harness.CopyFile(t, composedContract, c.abs("images/recipe-contract/recipe-contract"))
	if err := os.Chmod(c.abs("images/recipe-contract/recipe-contract"), 0o755); err != nil {
		t.Fatal(err)
	}
	harness.WriteFile(t, c.abs("npm.log"), nil)
	harness.WriteFile(t, c.abs("violations"), nil)
	c.writeRegistry()
	return c
}

func (c *Case) abs(relative string) string {
	return filepath.Join(c.root, filepath.FromSlash(relative))
}

func (c *Case) projectDir(which string) string {
	switch which {
	case "pi":
		return "images/tools/pi"
	case "bridge":
		return "images/tools/pi/bridge"
	default:
		c.t.Fatalf("unknown project %q", which)
		return ""
	}
}

func (c *Case) script(relative string) string {
	return c.abs(relative)
}

func (c *Case) writeRegistry() {
	root := orderedjson.New()
	packages := orderedjson.New()
	add := func(name, latest, next string, versions []string, times map[string]string) {
		entry := orderedjson.New()
		tags := orderedjson.New()
		tags.Set("latest", orderedjson.Value(latest))
		tags.Set("next", orderedjson.Value(next))
		versionValues := make([]orderedjson.Value, 0, len(versions))
		timeValues := orderedjson.New()
		for _, version := range versions {
			versionValues = append(versionValues, orderedjson.Value(version))
			timeValues.Set(version, orderedjson.Value(times[version]))
		}
		entry.Set("dist-tags", tags)
		entry.Set("versions", versionValues)
		entry.Set("time", timeValues)
		packages.Set(name, entry)
	}
	add("@earendil-works/pi-coding-agent", piPin, piPin, []string{piPin}, map[string]string{piPin: oldPublish})
	add("pnpm", pnpmPin, pnpmPin, []string{pnpmPin, pnpmBump}, map[string]string{pnpmPin: oldPublish, pnpmBump: oldPublish})
	add("pi-claude-bridge", bridgePin, bridgePin, []string{bridgePin}, map[string]string{bridgePin: oldPublish})
	root.Set("packages", packages)
	harness.WriteFile(c.t, c.abs("registry.json"), append(orderedjson.Indent2(root), '\n'))
}

func (c *Case) registryAddVersion(pkg, version, tag, when string) {
	c.t.Helper()
	if when == "" {
		when = oldPublish
	}
	raw := harness.ReadFile(c.t, c.abs("registry.json"))
	value, err := orderedjson.Decode(raw)
	if err != nil {
		c.t.Fatal(err)
	}
	root, err := orderedjson.ObjectValue(value, "registry")
	if err != nil {
		c.t.Fatal(err)
	}
	packagesValue, _ := root.Get("packages")
	packages, err := orderedjson.ObjectValue(packagesValue, "packages")
	if err != nil {
		c.t.Fatal(err)
	}
	pkgValue, ok := packages.Get(pkg)
	if !ok {
		c.t.Fatalf("registry has no package %s", pkg)
	}
	pkgObj, err := orderedjson.ObjectValue(pkgValue, "package")
	if err != nil {
		c.t.Fatal(err)
	}
	versionsValue, _ := pkgObj.Get("versions")
	versions, err := orderedjson.ArrayValue(versionsValue, "versions")
	if err != nil {
		c.t.Fatal(err)
	}
	versions = append(versions, orderedjson.Value(version))
	pkgObj.Set("versions", versions)
	timeValue, _ := pkgObj.Get("time")
	times, err := orderedjson.ObjectValue(timeValue, "time")
	if err != nil {
		c.t.Fatal(err)
	}
	times.Set(version, orderedjson.Value(when))
	if tag != "" {
		tagsValue, _ := pkgObj.Get("dist-tags")
		tags, err := orderedjson.ObjectValue(tagsValue, "dist-tags")
		if err != nil {
			c.t.Fatal(err)
		}
		tags.Set(tag, orderedjson.Value(version))
	}
	harness.WriteFile(c.t, c.abs("registry.json"), append(orderedjson.Indent2(root), '\n'))
}

const prepareLockScript = `#!/bin/sh
# Fixture-only preparation: stage the reviewed inputs at the requested exact
# version. No manager, no network, no resolution.
set -eu
prefix=$1 version=$2
shift 2
[ "${1:-}" = --refresh-lock ] || exit 2
[ -f "$prefix/package.json" ] || exit 1
name=$(jq -r '.dependencies | keys[0]' "$prefix/package.json")
old=$(jq -r --arg n "$name" '.dependencies[$n]' "$prefix/package.json")
[ "$old" != "$version" ] || exit 1
sed -e "s|^        specifier: $old\$|        specifier: $version|" \
    -e "s|^        version: $old|        version: $version|" \
    -e "s|^  '$name@$old|  '$name@$version|" \
    -e "s|^  $name@$old|  $name@$version|" \
    "$prefix/pnpm-lock.yaml" >"$prefix/pnpm-lock.yaml.tmp" || exit 1
mv "$prefix/pnpm-lock.yaml.tmp" "$prefix/pnpm-lock.yaml"
jq --arg n "$name" --arg v "$version" '.dependencies[$n] = $v' "$prefix/package.json" \
    >"$prefix/package.json.tmp" || exit 1
mv "$prefix/package.json.tmp" "$prefix/package.json"
(cd "$prefix" && sha256sum package.json pnpm-lock.yaml pnpm-workspace.yaml >pnpm-inputs.sha256)
`

func (c *Case) fixturePrepare() {
	c.t.Helper()
	harness.WriteFileMode(c.t, c.abs("images/tools/pi/prepare-lock.sh"), []byte(prepareLockScript), 0o755)
	harness.WriteFileMode(c.t, c.abs("images/tools/pi/bridge/prepare-lock.sh"), []byte(prepareLockScript), 0o755)
}

func (c *Case) normalEnv() map[string]string {
	env := map[string]string{
		"PATH":                    stubsDir + ":" + jqDir + ":" + nodeDir + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME":                    c.abs("home"),
		"TMPDIR":                  c.root,
		"AGENT_VM_CONTRACT_DIR":   c.abs("images/recipe-contract"),
		"AGENT_VM_FIXTURE_PNPM":   "1",
		"STUB_REGISTRY":           c.abs("registry.json"),
		"STUB_LOG":                c.abs("npm.log"),
		"STUB_VIOLATIONS":         c.abs("violations"),
		"STUB_VIEW_FAIL":          c.env["STUB_VIEW_FAIL"],
		"STUB_SEED_LOCK":          c.env["STUB_SEED_LOCK"],
		"STUB_INSTALL_JQ":         c.env["STUB_INSTALL_JQ"],
		"AVM_PIN_FIXTURE_SEAMS":   c.env["AVM_PIN_FIXTURE_SEAMS"],
		"AVM_PIN_FIXTURE_CAPTURE": c.capture,
	}
	return env
}

func stubViolationError(path string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		return fmt.Errorf("%s", strings.TrimSpace(string(raw)))
	}
	return nil
}

func (c *Case) checkViolations() {
	c.t.Helper()
	if err := stubViolationError(c.abs("violations")); err != nil {
		c.t.Fatalf("stub violation: %v\n%s", err, c.output)
	}
}

func (c *Case) runUpgrade(script string, args ...string) int {
	c.t.Helper()
	harness.WriteFile(c.t, c.abs("violations"), nil)
	argv := append([]string{"/bin/bash", c.script(script)}, args...)
	result := harness.Run(c.t, harness.Spec{
		Clean:    true,
		Combined: true,
		Dir:      repoRoot,
		Env:      c.normalEnv(),
		Argv:     argv,
	})
	c.status, c.output = result.Status, result.Output
	c.checkViolations()
	return c.status
}

func (c *Case) runRawEnv(script string, env map[string]string, args ...string) int {
	c.t.Helper()
	argv := append([]string{"/bin/bash", c.script(script)}, args...)
	result := harness.Run(c.t, harness.Spec{
		Clean:    true,
		Combined: true,
		Dir:      repoRoot,
		Env:      env,
		Argv:     argv,
	})
	c.status, c.output = result.Status, result.Output
	return c.status
}

func (c *Case) runUpgradeSignalled(script string, args ...string) int {
	c.t.Helper()
	harness.WriteFile(c.t, c.abs("violations"), nil)
	argv := append([]string{"/bin/bash", c.script(script)}, args...)
	process := harness.Start(c.t, harness.Spec{
		Clean:    true,
		Combined: true,
		Dir:      repoRoot,
		Env:      c.normalEnv(),
		Argv:     argv,
	})
	deadline := time.Now().Add(90 * time.Second)
	for {
		output := process.Output()
		if strings.Contains(output, "avm-pin-fixture: paused at ") {
			break
		}
		if !process.Running() {
			c.t.Fatalf("the seam never paused: %s", output)
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("the seam never paused: %s", output)
		}
		time.Sleep(10 * time.Millisecond)
	}
	process.Signal(syscall.SIGTERM)
	result := process.Wait(c.t)
	c.status, c.output = result.Status, result.Output
	if !strings.Contains(c.output, "avm-pin-fixture: paused at ") {
		c.t.Fatalf("the seam never paused: %s", c.output)
	}
	c.checkViolations()
	return c.status
}

func (c *Case) assertContains(needle string) {
	c.t.Helper()
	if !strings.Contains(c.output, needle) {
		c.t.Fatalf("expected output to contain: %s (got: %s)", needle, c.output)
	}
}

func (c *Case) assertNotContains(needle string) {
	c.t.Helper()
	if strings.Contains(c.output, needle) {
		c.t.Fatalf("expected output NOT to contain: %s (got: %s)", needle, c.output)
	}
}

func (c *Case) assertStatusFail() {
	c.t.Helper()
	if c.status == 0 {
		c.t.Fatalf("expected failure, got success: %s", c.output)
	}
}

func modeOf(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%o", info.Mode().Perm())
}

func (c *Case) writeModes(output string, paths ...string) {
	c.t.Helper()
	var builder strings.Builder
	for _, path := range paths {
		builder.WriteString(modeOf(c.t, path) + " " + path + "\n")
	}
	harness.WriteFile(c.t, output, []byte(builder.String()))
}

func (c *Case) assertFilesUnchanged(which string) {
	c.t.Helper()
	base := c.projectDir(which)
	for _, name := range migratedInputs {
		if !bytes.Equal(
			harness.ReadFile(c.t, c.abs(filepath.Join("expected", which, name))),
			harness.ReadFile(c.t, c.abs(filepath.Join(base, name)))) {
			c.t.Fatalf("%s/%s changed (expected byte-identical)", which, name)
		}
	}
	if !bytes.Equal(
		harness.ReadFile(c.t, c.abs(filepath.Join("expected", which, "Dockerfile"))),
		harness.ReadFile(c.t, c.abs("images/standard/Dockerfile"))) {
		c.t.Fatalf("%s Dockerfile changed (expected byte-identical)", which)
	}
}

func (c *Case) assertPublished(which, version string) {
	c.t.Helper()
	base := c.projectDir(which)
	var target, labelArg, pinned string
	switch which {
	case "pi":
		target, labelArg, pinned = "pi", "AGENT_VERSION_PI", "@earendil-works/pi-coding-agent"
	case "bridge":
		target, labelArg, pinned = "pi-claude-bridge", "AGENT_VERSION_PI_CLAUDE_BRIDGE", "pi-claude-bridge"
	default:
		c.t.Fatalf("unknown project %s", which)
	}
	raw := harness.ReadFile(c.t, c.abs(filepath.Join(base, "package.json")))
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		c.t.Fatal(err)
	}
	dependencies, _ := manifest["dependencies"].(map[string]any)
	if dependencies[pinned] != version {
		c.t.Fatalf("%s package.json was not published at %s: %v", which, version, dependencies[pinned])
	}
	result := harness.Run(c.t, harness.Spec{
		Argv: []string{"sha256sum", "-c", "pnpm-inputs.sha256"},
		Dir:  c.abs(base),
	})
	if result.Status != 0 {
		c.t.Fatalf("%s pnpm-inputs.sha256 does not describe the published inputs:\n%s", which, result.Report())
	}
	dockerfile := string(harness.ReadFile(c.t, c.abs("images/standard/Dockerfile")))
	label := "org.agent-vm.version." + target + `="${` + labelArg + ":-" + version + `}"`
	if !strings.Contains(dockerfile, label) {
		c.t.Fatalf("%s label was not published at %s", which, version)
	}
	other := "bridge"
	if which == "bridge" {
		other = "pi"
	}
	for _, name := range migratedInputs {
		if !bytes.Equal(
			harness.ReadFile(c.t, c.abs(filepath.Join("expected", other, name))),
			harness.ReadFile(c.t, c.abs(filepath.Join(c.projectDir(other), name)))) {
			c.t.Fatalf("the %s project changed while %s was published", other, which)
		}
	}
}

func (c *Case) captureFloor(which string) {
	c.t.Helper()
	count := 0
	for {
		if info, err := os.Stat(filepath.Join(c.capture, "staged", fmt.Sprint(count))); err == nil && info.Mode().IsRegular() {
			count++
			continue
		}
		break
	}
	if count != 5 {
		c.t.Fatalf("%s: the publisher was handed %d destinations, want 5 (capture %s)", which, count, c.capture)
	}
	for index := 0; index < 5; index++ {
		info, err := os.Stat(filepath.Join(c.capture, "staged", fmt.Sprint(index)))
		if err != nil || info.Size() == 0 {
			c.t.Fatalf("%s: the captured destination %d is empty", which, index)
		}
	}
}

func (c *Case) assertStagedPublished(which, base string) {
	c.t.Helper()
	c.captureFloor(which)
	for index, name := range migratedInputs {
		if !bytes.Equal(
			harness.ReadFile(c.t, filepath.Join(c.capture, "staged", fmt.Sprint(index))),
			harness.ReadFile(c.t, c.abs(filepath.Join(base, name)))) {
			c.t.Fatalf("%s: %s is not the bytes the publisher was handed", which, name)
		}
	}
	if !bytes.Equal(
		harness.ReadFile(c.t, filepath.Join(c.capture, "staged", "4")),
		harness.ReadFile(c.t, c.abs("images/standard/Dockerfile"))) {
		c.t.Fatalf("%s: the Dockerfile is not the bytes the publisher was handed", which)
	}
}

func (c *Case) assertCopies(which, kind, expected string) {
	c.t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.capture, "copies.log"))
	if os.IsNotExist(err) {
		c.t.Fatalf("%s: no copy log; the capture is empty (capture %s)", which, c.capture)
	}
	if err != nil {
		c.t.Fatal(err)
	}
	var builder strings.Builder
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if strings.HasPrefix(line, kind+" ") {
			builder.WriteString(strings.TrimPrefix(line, kind+" ") + " ")
		}
	}
	actual := builder.String()
	if actual != expected {
		c.t.Fatalf("%s: %s was [%s], want [%s]", which, kind, actual, expected)
	}
}

func (c *Case) retainedPath(label string) string {
	for _, line := range strings.Split(c.output, "\n") {
		if index := strings.Index(line, label); index >= 0 {
			return strings.TrimSpace(line[index+len(label):])
		}
	}
	return ""
}

func (c *Case) assertRetainedPublication(which, staged string) {
	c.t.Helper()
	work := c.retainedPath("recovery material retained at ")
	owner := c.retainedPath("owner scratch retained at ")
	if work == "" {
		c.t.Fatalf("%s: no retained publication directory: %s", which, c.output)
	}
	if info, err := os.Stat(work); err != nil || !info.IsDir() {
		c.t.Fatalf("%s: no retained publication directory: %s", which, c.output)
	}
	if owner == "" {
		c.t.Fatalf("%s: no retained owner scratch: %s", which, c.output)
	}
	if info, err := os.Stat(owner); err != nil || !info.IsDir() {
		c.t.Fatalf("%s: no retained owner scratch: %s", which, c.output)
	}
	complete := filepath.Join(work, "backup", ".complete")
	if info, err := os.Lstat(complete); err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		c.t.Fatalf("%s: the retained backups are not complete", which)
	}
	c.retainedWork = work
	for index := 0; index < 5; index++ {
		backup := filepath.Join(work, "backup", fmt.Sprint(index))
		info, err := os.Lstat(backup)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			c.t.Fatalf("%s: retained backup %d is missing or not a regular file", which, index)
		}
		expected := c.abs(filepath.Join("expected", which, destinationNames[index]))
		if !bytes.Equal(harness.ReadFile(c.t, backup), harness.ReadFile(c.t, expected)) {
			c.t.Fatalf("%s: retained backup %d is not the pre-publication bytes", which, index)
		}
	}
	if info, err := os.Stat(filepath.Join(owner, staged, "pnpm-workspace.yaml")); err != nil || !info.Mode().IsRegular() {
		c.t.Fatalf("%s: the owner scratch does not hold the staged inputs", which)
	}
}

func (c *Case) assertRecoveryRecord(which string) {
	c.t.Helper()
	path := filepath.Join(c.retainedWork, "recovery.json")
	info, err := os.Lstat(path)
	if c.retainedWork == "" || err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		c.t.Fatalf("%s: the retained directory holds no recovery record: %s", which, c.retainedWork)
	}
	if !json.Valid(harness.ReadFile(c.t, path)) {
		c.t.Fatalf("%s: the recovery record is not JSON", which)
	}
}

func (c *Case) assertNothingRetained(which string) {
	c.t.Helper()
	if c.retainedPath("recovery material retained at ") != "" {
		c.t.Fatalf("%s: the backup phase retained recovery material", which)
	}
	if c.retainedPath("owner scratch retained at ") != "" {
		c.t.Fatalf("%s: the backup phase retained the owner scratch", which)
	}
	entries, err := os.ReadDir(c.root)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), which+"-upgrade.") {
			c.t.Fatalf("%s: the backup phase left its scratch behind", which)
		}
		if strings.HasPrefix(entry.Name(), "pin-publish.") {
			c.t.Fatalf("%s: the backup phase left the publisher's work directory behind", which)
		}
	}
}

func (c *Case) assertNoScratch(which string) {
	c.t.Helper()
	entries, err := os.ReadDir(c.root)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), which+"-upgrade.") || strings.HasPrefix(entry.Name(), "pin-publish.") {
			c.t.Fatalf("%s: a refused run left scratch behind", which)
		}
	}
}
