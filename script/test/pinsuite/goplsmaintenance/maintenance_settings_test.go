package goplsmaintenance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const settingsProbeModule = "agent-vm.invalid/gopls-settings-probe"

type AlternateCompiler struct {
	Root    string
	Version string
	Reason  string
}

type SettingsVerdict string

const (
	SettingsReviewed  SettingsVerdict = "reviewed"
	SettingsDifferent SettingsVerdict = "different"
	SettingsUnprobed  SettingsVerdict = "unprobed"
)

var reviewedSettings = map[string]map[string]string{
	"amd64": {
		"-buildmode": "exe", "-compiler": "gc", "-trimpath": "true",
		"DefaultGODEBUG": "tracebacklabels=0,x509sslcertoverrideplatform=0",
		"CGO_ENABLED":    "0", "GOOS": "linux", "GOARCH": "amd64", "GOAMD64": "v1",
	},
	"arm64": {
		"-buildmode": "exe", "-compiler": "gc", "-trimpath": "true",
		"DefaultGODEBUG": "tracebacklabels=0,x509sslcertoverrideplatform=0",
		"CGO_ENABLED":    "0", "GOOS": "linux", "GOARCH": "arm64", "GOARM64": "v8.0",
	},
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func toolchainProbeEnvironment(goPath string) map[string]string {
	return map[string]string{
		"PATH": filepath.Dir(goPath) + ":/usr/bin:/bin", "HOME": envOr("HOME", "/tmp"),
		"TMPDIR": os.TempDir(), "LANG": "C", "GOENV": "off", "GOWORK": "off",
		"GOTOOLCHAIN": "local", "GOPROXY": "off",
	}
}

func goStdout(goPath string, arguments []string, cwd string, environment map[string]string) (string, bool) {
	if environment == nil {
		environment = toolchainProbeEnvironment(goPath)
	}
	result, err := goplsfixture.Run(append([]string{goPath}, arguments...),
		goplsfixture.Options{Dir: cwd, Env: goplsfixture.CleanEnv(environment), Timeout: 300 * time.Second})
	if err != nil || result.Status != 0 {
		return "", false
	}
	return result.Stdout, true
}

func stdlibSources(root string) bool {
	directory := filepath.Join(root, "src", "fmt")
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return false
	}
	matches, _ := filepath.Glob(filepath.Join(directory, "*.go"))
	return len(matches) > 0
}

func buildsStdlibProgram(root string) bool {
	directory, err := goplsfixture.TempDir("second-go-")
	if err != nil {
		return false
	}
	defer goplsfixture.RemoveTree(directory)
	goPath := filepath.Join(root, "bin", "go")
	if err := os.WriteFile(filepath.Join(directory, "main.go"),
		[]byte("package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"ok\") }\n"), 0o644); err != nil {
		return false
	}
	for _, name := range []string{"home", "cache", "gopath"} {
		if err := os.Mkdir(filepath.Join(directory, name), 0o755); err != nil {
			return false
		}
	}
	environment := toolchainProbeEnvironment(goPath)
	environment["HOME"] = filepath.Join(directory, "home")
	environment["GOCACHE"] = filepath.Join(directory, "cache")
	environment["GOPATH"] = filepath.Join(directory, "gopath")
	environment["GOMODCACHE"] = filepath.Join(directory, "gopath", "pkg", "mod")
	environment["GOTMPDIR"] = directory
	_, ok := goStdout(goPath, []string{"build", "-o", os.DevNull, "main.go"}, directory, environment)
	return ok
}

// secondGoCandidate looks for the host's go without the selected toolchain bin
// directory that `go test` prepends to the test process PATH.
func secondGoCandidate() string {
	goroot := os.Getenv("GOROOT")
	for _, directory := range filepath.SplitList(os.Getenv("PATH")) {
		if directory == "" {
			continue
		}
		candidate := filepath.Join(directory, "go")
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			resolved = candidate
		}
		if goroot != "" && strings.HasPrefix(resolved, filepath.Clean(goroot)+string(os.PathSeparator)) {
			continue
		}
		return candidate
	}
	return ""
}

func secondGoRoot(pinned string) AlternateCompiler {
	candidate := secondGoCandidate()
	if candidate == "" {
		return AlternateCompiler{Reason: "go is not on PATH"}
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		resolved = candidate
	}
	if err != nil {
		resolved = candidate
	}
	identity, ok := goStdout(resolved, []string{"env", "GOROOT", "GOVERSION"}, "", nil)
	if !ok {
		return AlternateCompiler{Reason: fmt.Sprintf("%s cannot report its own GOROOT and version", resolved)}
	}
	lines := strings.Fields(identity)
	if len(lines) < 2 {
		return AlternateCompiler{Reason: fmt.Sprintf("%s reported neither its GOROOT nor its version", resolved)}
	}
	root := lines[0]
	version := strings.TrimPrefix(lines[1], "go")
	if version == pinned {
		return AlternateCompiler{Reason: "go on PATH is the pinned go" + pinned}
	}
	if info, statErr := os.Stat(filepath.Join(root, "bin", "go")); statErr != nil || info.IsDir() {
		return AlternateCompiler{Reason: fmt.Sprintf("%s has no bin/go", root)}
	}
	if !stdlibSources(root) {
		return AlternateCompiler{Reason: fmt.Sprintf("no stdlib source at %s", filepath.Join(root, "src", "fmt"))}
	}
	if !buildsStdlibProgram(root) {
		return AlternateCompiler{Reason: fmt.Sprintf("go%s at %s cannot build a program that imports fmt with a private cache", version, root)}
	}
	return AlternateCompiler{Root: root, Version: version}
}

func probeEnvironment(goRoot, arch, directory string) map[string]string {
	for _, name := range []string{"home", "gopath", "gomodcache", "gocache", "tmp"} {
		_ = os.MkdirAll(filepath.Join(directory, name), 0o755)
	}
	return map[string]string{
		"PATH": filepath.Join(goRoot, "bin") + ":/usr/bin:/bin",
		"HOME": filepath.Join(directory, "home"), "GOPATH": filepath.Join(directory, "gopath"),
		"GOMODCACHE": filepath.Join(directory, "gomodcache"), "GOCACHE": filepath.Join(directory, "gocache"),
		"TMPDIR": filepath.Join(directory, "tmp"), "LANG": "C",
		"GOENV": "off", "GOWORK": "off", "GOFLAGS": "", "GOTOOLCHAIN": "local",
		"GOPROXY": "off", "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": arch,
	}
}

func settingsOf(raw []byte) (map[string]string, error) {
	document, ok := goplsfixture.DecodeJSON(raw).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("not an object")
	}
	found := map[string]string{}
	for _, item := range goplsfixture.AsArray(document["Settings"]) {
		setting := goplsfixture.AsObject(item)
		found[setting["Key"].(string)] = setting["Value"].(string)
	}
	return found, nil
}

func measuredSettings(goRoot string) map[string]map[string]string {
	directory, err := goplsfixture.TempDir("settings-probe-")
	if err != nil {
		return nil
	}
	defer goplsfixture.RemoveTree(directory)
	module := filepath.Join(directory, "module")
	if err := os.MkdirAll(module, 0o755); err != nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(module, "go.mod"),
		[]byte(fmt.Sprintf("module %s\n\ngo %s\n", settingsProbeModule, goplsfixture.RootGoLanguage)), 0o644); err != nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(module, "main.go"),
		[]byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		return nil
	}
	goPath := filepath.Join(goRoot, "bin", "go")
	measured := map[string]map[string]string{}
	for _, arch := range []string{"amd64", "arm64"} {
		env := probeEnvironment(goRoot, arch, filepath.Join(directory, arch))
		binary := filepath.Join(directory, "probe-"+arch)
		built, buildErr := goplsfixture.Run([]string{goPath, "build", "-mod=readonly", "-trimpath",
			"-buildvcs=false", "-o", binary, "."}, goplsfixture.Options{
			Dir: module, Env: goplsfixture.CleanEnv(env), Timeout: 600 * time.Second})
		if buildErr != nil || built.Status != 0 {
			return nil
		}
		reported, reportErr := goplsfixture.Run([]string{goPath, "version", "-m", "-json", binary},
			goplsfixture.Options{Dir: module, Env: goplsfixture.CleanEnv(env), Timeout: 600 * time.Second})
		if reportErr != nil || reported.Status != 0 {
			return nil
		}
		settings, settingsErr := settingsOf([]byte(reported.Stdout))
		if settingsErr != nil {
			return nil
		}
		measured[arch] = settings
	}
	return measured
}

func settingsVerdict(measured map[string]map[string]string) SettingsVerdict {
	if measured == nil {
		return SettingsUnprobed
	}
	if len(measured) != len(reviewedSettings) {
		return SettingsDifferent
	}
	for arch, expected := range reviewedSettings {
		actual, ok := measured[arch]
		if !ok || len(actual) != len(expected) {
			return SettingsDifferent
		}
		for key, value := range expected {
			if actual[key] != value {
				return SettingsDifferent
			}
		}
	}
	return SettingsReviewed
}

func secondPassCheck(root string) map[string]any {
	scratch := filepath.Join(root, "second-pass")
	_ = os.MkdirAll(scratch, 0o755)
	reported := filepath.Join(scratch, "reported-namespace")
	_ = os.WriteFile(reported, []byte{}, 0o644)
	identity, _ := goplsfixture.Identity(reported)
	cases := []struct {
		label    string
		recorded string
	}{
		{"forged", identity},
		{"genuine", "other-namespace"},
	}
	results := map[string]any{}
	for _, entry := range cases {
		caseDir := filepath.Join(scratch, entry.label)
		_ = os.MkdirAll(caseDir, 0o755)
		_ = os.WriteFile(filepath.Join(caseDir, goplsfixture.RecordedNetns),
			[]byte(entry.recorded+"\n"), 0o644)
		secondPasses := 0
		prove := func() string {
			if secondPasses == 0 {
				return "the stand-in boundary is not applied"
			}
			return ""
		}
		marker := os.Getenv(goplsfixture.SandboxedEnv)
		_ = os.Setenv(goplsfixture.SandboxedEnv, "1")
		refusal := prove()
		entered := false
		refusalMessage := ""
		if refusal != "" {
			witness := goplsfixture.SecondPassWitnessed(caseDir, "linux", reported)
			if !witness {
				refusalMessage = goplsfixture.ForgedMarker + ": " + refusal
			} else {
				secondPasses++
				if again := prove(); again != "" {
					refusalMessage = "the boundary could not be demonstrated: " + again
				} else {
					entered = true
				}
			}
		} else {
			entered = true
		}
		if marker == "" {
			_ = os.Unsetenv(goplsfixture.SandboxedEnv)
		} else {
			_ = os.Setenv(goplsfixture.SandboxedEnv, marker)
		}
		results[entry.label] = map[string]any{
			"entered": entered, "refusal": refusalMessage, "second_passes": secondPasses,
		}
	}
	return results
}

func jsonMust(value any) []byte {
	raw, err := json.Marshal(value)
	goplsfixture.Must(err)
	return raw
}
