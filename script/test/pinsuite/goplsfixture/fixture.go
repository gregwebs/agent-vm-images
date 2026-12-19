package goplsfixture

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Fixture pins and module identities shared by the five gopls suites.
const (
	PinnedGo       = "1.27.3"
	RootGoLanguage = "1.26.0"
	Root           = "golang.org/x/tools/gopls"
	Dep            = "example.test/dep"
	Leaf           = "example.test/leaf"
	TestOnly       = "example.test/testonly"
	Upper          = "example.test/UPPER"
	Evil           = "example.test/evil"
	ReviewedOn     = "2026-01-02"
	Reviewer       = "fixture-reviewer"
	ReleasedLine   = "v0.0.1\n"
)

// EscapedModulePath is Go's module-cache escaping: an uppercase letter becomes !
// plus the lower-case letter.
func EscapedModulePath(path string) string {
	var out strings.Builder
	for _, letter := range path {
		if letter >= 'A' && letter <= 'Z' {
			out.WriteByte('!')
			out.WriteRune(letter + ('a' - 'A'))
			continue
		}
		out.WriteRune(letter)
	}
	return out.String()
}

// ModuleFiles is one synthetic module version's files, keyed by relative name.
type ModuleFiles map[string][]byte

// ModuleKey is one synthetic module version.
type ModuleKey struct {
	Path    string
	Version string
}

// ModuleZip renders a stored zip archive with the module path prefix Python's
// fixture used.
func ModuleZip(path, version string, files ModuleFiles) []byte {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		header := &zip.FileHeader{
			Name:   path + "@" + version + "/" + name,
			Method: zip.Store,
		}
		header.SetMode(0o600)
		part, err := writer.CreateHeader(header)
		if err != nil {
			panic(err)
		}
		if _, err := part.Write(files[name]); err != nil {
			panic(err)
		}
	}
	if err := writer.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func goMod(path string, requires map[string]string, extra string) []byte {
	lines := []string{"module " + path, "", "go " + RootGoLanguage}
	if len(requires) > 0 {
		lines = append(lines, "", "require (")
		required := make([]string, 0, len(requires))
		for name := range requires {
			required = append(required, name)
		}
		sort.Strings(required)
		for _, name := range required {
			lines = append(lines, "\t"+name+" "+requires[name])
		}
		lines = append(lines, ")")
	}
	return []byte(strings.Join(lines, "\n") + "\n" + extra)
}

func depSource() []byte {
	return []byte(fmt.Sprintf("package dep\n\nimport %q\n\nfunc Name() string { return leaf.Name() }\n", Leaf))
}

func rootSource() []byte {
	return []byte(fmt.Sprintf("package main\n\nimport (\n\t\"fmt\"\n\n\t%q\n\t%q\n)\n\n"+
		"func main() { fmt.Println(dep.Name(), uppercase.Name()) }\n", Dep, Upper))
}

// Modules is the synthetic module graph every fixture stages.
func Modules() map[ModuleKey]ModuleFiles {
	return map[ModuleKey]ModuleFiles{
		{Leaf, "v1.0.0"}: {
			"go.mod":  goMod(Leaf, nil, ""),
			"leaf.go": []byte("package leaf\n\nfunc Name() string { return \"leaf\" }\n"),
			"LICENSE": []byte("leaf license text\n"),
		},
		{Dep, "v1.0.0"}: {
			"go.mod":  goMod(Dep, map[string]string{Leaf: "v1.0.0"}, ""),
			"dep.go":  depSource(),
			"LICENSE": []byte("dep license text\n"),
		},
		{Dep, "v1.1.0"}: {
			"go.mod":  goMod(Dep, map[string]string{Leaf: "v1.0.0"}, ""),
			"dep.go":  depSource(),
			"LICENSE": []byte("dep license text\n"),
		},
		{Dep, "v1.2.0"}: {
			"go.mod":  goMod(Dep, map[string]string{Leaf: "v1.0.0"}, fmt.Sprintf("\ntoolchain go1.99.0\n\nreplace %s => %s v1.0.0\n", Leaf, Evil)),
			"dep.go":  depSource(),
			"LICENSE": []byte("dep license text\n"),
		},
		{Upper, "v1.0.0"}: {
			"go.mod":   goMod(Upper, nil, ""),
			"upper.go": []byte("package uppercase\n\nfunc Name() string { return \"upper\" }\n"),
			"LICENSE":  []byte("uppercase license text\n"),
		},
		{TestOnly, "v1.0.0"}: {
			"go.mod":  goMod(TestOnly, nil, ""),
			"doc.go":  []byte("package testonly\n"),
			"LICENSE": []byte("testonly license text\n"),
		},
		{Root, "v0.0.1"}: {
			"go.mod": goMod(Root, map[string]string{
				Dep: "v1.0.0", Leaf: "v1.0.0", Upper: "v1.0.0", TestOnly: "v1.0.0",
			}, ""),
			"main.go": rootSource(),
			"LICENSE": []byte("root license text\n"),
		},
		{Root, "v0.0.2"}: {
			"go.mod":  goMod(Root, map[string]string{Dep: "v1.0.0", Upper: "v1.0.0"}, ""),
			"main.go": rootSource(),
			"LICENSE": []byte("root license text\n"),
		},
		{Root, "v0.0.4"}: {
			"go.mod":  goMod(Root, map[string]string{Dep: "v1.1.0", Leaf: "v1.0.0", Upper: "v1.0.0"}, ""),
			"main.go": rootSource(),
			"LICENSE": []byte("root license text\n"),
		},
		{Dep, "v1.3.0"}: {
			"go.mod": goMod(Dep, map[string]string{Leaf: "v1.0.0"}, ""),
			"dep.go": depSource(),
		},
		{Root, "v0.0.5"}: {
			"go.mod":  goMod(Root, map[string]string{Dep: "v1.3.0", Leaf: "v1.0.0", Upper: "v1.0.0"}, ""),
			"main.go": rootSource(),
			"LICENSE": []byte("root license text\n"),
		},
		{Dep, "v1.4.0"}: {
			"go.mod":      goMod(Dep, map[string]string{Leaf: "v1.0.0"}, ""),
			"dep.go":      depSource(),
			"sub/LICENSE": []byte("nested dep license text\n"),
		},
		{Root, "v0.0.6"}: {
			"go.mod":  goMod(Root, map[string]string{Dep: "v1.4.0", Leaf: "v1.0.0", Upper: "v1.0.0"}, ""),
			"main.go": rootSource(),
			"LICENSE": []byte("root license text\n"),
		},
		{"github.com/fsnotify/fsnotify", "v1.8.0"}: {
			"go.mod":      goMod("github.com/fsnotify/fsnotify", nil, ""),
			"fsnotify.go": []byte("package fsnotify\n\nfunc Name() string { return \"fsnotify\" }\n"),
			"LICENSE":     []byte("fsnotify license text\n"),
		},
		{Root, "v0.0.7"}: {
			"go.mod": goMod(Root, map[string]string{
				"github.com/fsnotify/fsnotify": "v1.8.0", Leaf: "v1.0.0", Upper: "v1.0.0",
			}, ""),
			"main.go": []byte("package main\n\nimport (\n\t\"fmt\"\n\n\t\"github.com/fsnotify/fsnotify\"\n)\n\nfunc main() { fmt.Println(fsnotify.Name()) }\n"),
			"LICENSE": []byte("root license text\n"),
		},
		{Root, "v0.0.3"}: {
			"go.mod":  goMod(Root, map[string]string{Dep: "v1.2.0", Leaf: "v1.0.0", Upper: "v1.0.0"}, ""),
			"main.go": rootSource(),
			"LICENSE": []byte("root license text\n"),
		},
	}
}

// Fixture is one synthetic closure workspace with its proxy and writer.
type Fixture struct {
	Workspace  string
	GoRoot     string
	Proxy      *Proxy
	Dockerfile string
	Writer     string
}

// Build stages the synthetic module set on a fresh loopback proxy and writes the
// fixture Dockerfile.
func Build(workspace, goRoot, writer string) (*Fixture, error) {
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return nil, err
	}
	proxy, err := NewProxy()
	if err != nil {
		return nil, err
	}
	for key, files := range Modules() {
		proxy.AddModule(EscapedModulePath(key.Path), key.Version,
			ModuleZip(key.Path, key.Version, files), files["go.mod"])
	}
	proxy.AddList(EscapedModulePath(Root),
		[]string{"v0.0.1", "v0.0.2", "v0.0.3", "v0.0.4", "v0.0.5", "v0.0.6", "v0.0.7"})
	dockerfile := filepath.Join(workspace, "Dockerfile")
	body := fmt.Sprintf("ARG GO_VERSION=%s\nARG GOPLS_VERSION=v0.0.1\nFROM fixture\n", PinnedGo)
	if err := os.WriteFile(dockerfile, []byte(body), 0o644); err != nil {
		proxy.Close()
		return nil, err
	}
	if writer == "" {
		proxy.Close()
		return nil, fmt.Errorf("the fixture needs the writer it stages with")
	}
	return &Fixture{Workspace: workspace, GoRoot: goRoot, Proxy: proxy,
		Dockerfile: dockerfile, Writer: writer}, nil
}

// StageOptions selects one fixture stage invocation.
type StageOptions struct {
	Gopls      string
	Name       string
	Current    string
	ReviewedOn string
	Reviewer   string
	Bare       bool
}

// Stage runs the shipped stager once over the fixture and returns its data dir.
func (f *Fixture) Stage(options StageOptions) (string, error) {
	gopls := options.Gopls
	if gopls == "" {
		gopls = "v0.0.1"
	}
	name := options.Name
	if name == "" {
		name = "stage-" + gopls
	}
	out := filepath.Join(f.Workspace, name)
	current := options.Current
	if current == "" {
		current = filepath.Join(f.Workspace, "no-current")
	}
	argv := []string{f.Writer, "gopls", "stage", "--gopls", gopls,
		"--go", PinnedGo, "--current", current, "--out", out,
		"--dockerfile", f.Dockerfile, "--fixture-proxy", f.Proxy.URL(),
		"--fixture-sumdb", "off"}
	if !options.Bare {
		reviewedOn := options.ReviewedOn
		reviewer := options.Reviewer
		if reviewedOn == "" {
			reviewedOn = ReviewedOn
		}
		if reviewer == "" {
			reviewer = Reviewer
		}
		argv = append(argv, "--review-determination", reviewedOn, "--reviewer", reviewer)
	}
	repoRoot, err := RepositoryRoot()
	if err != nil {
		return "", err
	}
	env := CleanEnv(map[string]string{
		"PATH": filepath.Join(f.GoRoot, "bin") + ":/usr/bin:/bin",
		"HOME": envOr("HOME", "/tmp"), "LANG": "C", "TMPDIR": envOr("TMPDIR", "/tmp"),
	})
	result, runErr := Run(argv, Options{Dir: repoRoot, Env: env, Timeout: 30 * time.Minute})
	if runErr != nil {
		return "", runErr
	}
	if result.Status != 0 {
		message := strings.TrimSpace(result.Stderr)
		if message == "" {
			message = strings.TrimSpace(result.Stdout)
		}
		return "", fmt.Errorf("the fixture stager refused %s: %s", gopls, message)
	}
	return filepath.Join(out, "gopls-closure"), nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
