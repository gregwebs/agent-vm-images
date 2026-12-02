package differential

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Manifest names exactly what a baseline was recorded over. Nothing in it is
// hand-written: every digest is recomputed from the tree, so a baseline taken
// over one subject refuses to verify against another.
type Manifest struct {
	// BaselineSHA256 is the digest of the baseline file itself.
	BaselineSHA256 string `json:"baseline_sha256"`
	// The Python suite's totals, so a manifest that recorded a smaller suite is
	// visible without reading the baseline.
	Invocations int `json:"invocations"`
	CaseDirs    int `json:"case_dirs"`
	PassLines   int `json:"pass_lines"`
	// The platform the baseline was recorded on. Normalisation is stated per
	// platform, not per host: the pin suite is serial, path-shaped and timing
	// sensitive, and a baseline from another platform is a different subject.
	GOOS   string `json:"goos"`
	GOARCH string `json:"goarch"`
	Python string `json:"python3"`
	// Sources are the two composed programs the subject is built from, digested
	// over their package sets rather than their binaries: the fixture writer
	// embeds vcs.revision, so a binary changes on every commit of this PR.
	Sources map[string]string `json:"sources"`
	// Files and Trees are the fixture inputs and the harness that records them.
	Files map[string]string `json:"files"`
	Trees map[string]string `json:"trees"`
}

// subjectFiles are the single files the manifest digests, by path from the
// repository root. A missing one is a refusal: a manifest that silently dropped
// an input would verify against a subject it no longer describes.
var subjectFiles = []string{
	"go.mod",
	"go.sum",
	"vendor/modules.txt",
	"script/test/dsh-upgrade.py",
	"script/test/fixtures/dsh/upgrade-tools.py",
	"script/test/dsh-upgrade-differential.py",
	"script/test/standard-node-consumers-self-test.py",
	"script/test/standard-node-consumers.sh",
	"script/test/standard-node-consumers.py",
	"script/test/standard-node-dsh.py",
	"script/test/host-watchdog.py",
	"images/tools/pnpm-project.py",
	"images/tools/pnpm-host-manager.py",
	"images/standard/Dockerfile",
}

// subjectTrees are the directories the manifest digests whole.
var subjectTrees = []string{
	"images/tools/dsh",
	"images/pnpm",
	"script/build",
	"script/test/fixtures/pnpm-lock/derivation",
}

// sourcePackages are the two Go programs the subject is composed of, with the
// build tags each is recorded under.
var sourcePackages = []struct {
	name string
	tags string
	pkg  string
}{
	{"avm-pin", "example_fixture", "./cmd/avm-pin"},
	{"recipe-contract", "", "./images/recipe-contract/cmd/recipe-contract"},
}

// Compute records the manifest for this tree and this baseline.
func Compute(root, baselinePath string) (*Manifest, error) {
	baseline, err := os.ReadFile(baselinePath)
	if err != nil {
		return nil, fmt.Errorf("cannot read the baseline: %v", err)
	}
	manifest := &Manifest{
		BaselineSHA256: DigestBytes(baseline),
		Invocations:    Invocations,
		CaseDirs:       CaseDirs,
		PassLines:      PassLines,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		Sources:        map[string]string{},
		Files:          map[string]string{},
		Trees:          map[string]string{},
	}
	manifest.Python, err = pythonVersion()
	if err != nil {
		return nil, err
	}
	for _, name := range sourcePackages {
		digest, err := SourceDigest(root, name.pkg, name.tags)
		if err != nil {
			return nil, fmt.Errorf("cannot digest %s: %v", name.pkg, err)
		}
		manifest.Sources[name.name] = digest
	}
	for _, path := range subjectFiles {
		body, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %v", path, err)
		}
		manifest.Files[path] = DigestBytes(body)
	}
	for _, path := range subjectTrees {
		digest, err := TreeDigest(filepath.Join(root, path))
		if err != nil {
			return nil, fmt.Errorf("cannot digest %s: %v", path, err)
		}
		manifest.Trees[path] = digest
	}
	return manifest, nil
}

// Write records the manifest as JSON next to the baseline.
func (m *Manifest) Write(path string) error {
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(body, '\n'), 0o644)
}

// LoadManifest reads a recorded manifest.
func LoadManifest(path string) (*Manifest, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var manifest Manifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return nil, fmt.Errorf("cannot decode %s: %v", path, err)
	}
	return &manifest, nil
}

// Verify recomputes the manifest from this tree and this build and compares it
// with the recorded one. It is the refusal that holds the declared limit "no
// product change" mechanically while the differential exists, and it runs before
// any comparison: a baseline taken over another subject cannot decide anything
// about this one.
func Verify(root, baselinePath, manifestPath string) ([]string, error) {
	recorded, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	current, err := Compute(root, baselinePath)
	if err != nil {
		return nil, err
	}
	return compareManifests(recorded, current), nil
}

// compareManifests reports every difference, naming the field and the reason a
// reader needs to act on it.
func compareManifests(recorded, current *Manifest) []string {
	var problems []string
	refusal := func(name string) string {
		return fmt.Sprintf("the baseline was recorded over a different subject: %s; re-freeze", name)
	}
	if recorded.GOOS != current.GOOS || recorded.GOARCH != current.GOARCH {
		problems = append(problems, fmt.Sprintf(
			"the baseline was recorded on %s/%s, and this is %s/%s; the differential is pinned to one platform",
			recorded.GOOS, recorded.GOARCH, current.GOOS, current.GOARCH))
	}
	if recorded.BaselineSHA256 != current.BaselineSHA256 {
		problems = append(problems, fmt.Sprintf("%s (the baseline itself is %s, want %s)",
			refusal("baseline.jsonl"), short(current.BaselineSHA256), short(recorded.BaselineSHA256)))
	}
	if recorded.Invocations != Invocations || recorded.CaseDirs != CaseDirs || recorded.PassLines != PassLines {
		problems = append(problems, fmt.Sprintf(
			"the manifest records %d invocations in %d case directories (%d PASS lines), want %d in %d (%d)",
			recorded.Invocations, recorded.CaseDirs, recorded.PassLines, Invocations, CaseDirs, PassLines))
	}
	if recorded.Python != current.Python {
		problems = append(problems, refusal(fmt.Sprintf("python3 (%q, want %q)", current.Python, recorded.Python)))
	}
	for _, name := range sortedDigests(recorded.Sources) {
		if recorded.Sources[name] != current.Sources[name] {
			problems = append(problems, refusal(fmt.Sprintf("the %s source digest", name)))
		}
	}
	for _, name := range sortedDigests(recorded.Files) {
		if recorded.Files[name] != current.Files[name] {
			problems = append(problems, refusal(name))
		}
	}
	for _, name := range sortedDigests(recorded.Trees) {
		if recorded.Trees[name] != current.Trees[name] {
			problems = append(problems, refusal(name))
		}
	}
	for name := range current.Sources {
		if _, kept := recorded.Sources[name]; !kept {
			problems = append(problems, refusal("the "+name+" source digest"))
		}
	}
	for name := range current.Files {
		if _, kept := recorded.Files[name]; !kept {
			problems = append(problems, refusal(name))
		}
	}
	for name := range current.Trees {
		if _, kept := recorded.Trees[name]; !kept {
			problems = append(problems, refusal(name))
		}
	}
	return problems
}

// SourceDigest is the digest of one Go program's source: every file in its
// dependency closure, including the module and vendored packages, sorted by
// (package, file). It moves when the subject's source moves and not when the
// clock does, which a binary digest cannot say.
func SourceDigest(root, packagePath, tags string) (string, error) {
	arguments := []string{"list", "-deps", "-json"}
	if tags != "" {
		arguments = append(arguments, "-tags", tags)
	}
	arguments = append(arguments, packagePath)
	command := exec.Command("go", arguments...)
	command.Dir = root
	// The digest is a fact about the source, so the command that computes it must not
	// depend on the runner's own GOFLAGS or toolchain resolution: `go list` without
	// -mod=vendor consults the module cache and can reach the network on a runner whose
	// environment differs from the developer's. The last assignment wins, so a caller
	// that already set these is honoured by being overridden with the same value.
	command.Env = append(os.Environ(), "GOFLAGS=-mod=vendor", "GOTOOLCHAIN="+toolchain())
	output, err := command.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("go list: %v: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", err
	}
	type listed struct {
		ImportPath string
		Standard   bool
		Dir        string
		GoFiles    []string
		CgoFiles   []string
		EmbedFiles []string
	}
	type pair struct {
		name   string
		digest string
	}
	var pairs []pair
	decoder := json.NewDecoder(strings.NewReader(string(output)))
	for decoder.More() {
		var entry listed
		if err := decoder.Decode(&entry); err != nil {
			return "", fmt.Errorf("cannot decode go list output: %v", err)
		}
		if entry.Standard || entry.Dir == "" {
			continue
		}
		for _, file := range append(append(append([]string{}, entry.GoFiles...), entry.CgoFiles...), entry.EmbedFiles...) {
			body, err := os.ReadFile(filepath.Join(entry.Dir, file))
			if err != nil {
				return "", fmt.Errorf("cannot read %s/%s: %v", entry.ImportPath, file, err)
			}
			pairs = append(pairs, pair{name: entry.ImportPath + "\x00" + file, digest: DigestBytes(body)})
		}
	}
	if len(pairs) == 0 {
		return "", fmt.Errorf("go list named no Go file for %s: an empty digest would equal any subject", packagePath)
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].name < pairs[j].name })
	builder := &strings.Builder{}
	for _, recorded := range pairs {
		fmt.Fprintf(builder, "%s\x00%s\n", recorded.name, recorded.digest)
	}
	return DigestString(builder.String()), nil
}

// TreeDigest is the digest of every file under root: (relative path, digest)
// pairs, sorted. A `__pycache__` component is skipped for the reason Census
// skips it.
func TreeDigest(root string) (string, error) {
	var pairs []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if entry.Name() == "__pycache__" {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			pairs = append(pairs, relative+"\x00link\x00"+target)
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		pairs = append(pairs, relative+"\x00"+DigestBytes(body))
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(pairs) == 0 {
		return "", fmt.Errorf("%s holds no file: an empty tree digest would equal any tree", root)
	}
	sort.Strings(pairs)
	return DigestString(strings.Join(pairs, "\n")), nil
}

// pythonVersion is the interpreter's own version line, which is part of the
// subject: the recorders and the delivered fakes are Python, and a baseline
// recorded on another interpreter is another measurement.
func pythonVersion() (string, error) {
	output, err := exec.Command("python3", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("cannot read the python3 version: %v", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func sortedDigests(digests map[string]string) []string {
	names := make([]string, 0, len(digests))
	for name := range digests {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// toolchain is the Go toolchain this module is developed against, or the runner's
// own when it names one.
func toolchain() string {
	for _, entry := range os.Environ() {
		if name, value, found := strings.Cut(entry, "="); found && name == "GOTOOLCHAIN" && value != "" {
			return value
		}
	}
	return "go1.27.3"
}
