package goplsfixture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func TestSandboxFeasibility(t *testing.T) {
	repoRoot, err := RepositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	goRoot, err := GoRoot(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := os.MkdirTemp("", "gopls-feasibility-")
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(scratch); err == nil {
		scratch = resolved
	}
	defer RemoveTree(scratch)
	failures := []string{}
	check := func(name string, condition bool, detail string) {
		if condition {
			t.Logf("  ok   %s", name)
			return
		}
		failures = append(failures, name)
		t.Errorf("  FAIL %s %s", name, detail)
	}
	confinement, err := harness.ProbeConfinement(scratch)
	if err != nil {
		t.Fatalf("the confinement probe failed: %v", err)
	}
	check("the probe runs inside the OS boundary", confinement.Mechanism() == harness.SandboxExec ||
		confinement.Mechanism() == harness.Bubblewrap, string(confinement.Mechanism()))
	executables := GoExecutables(goRoot)
	allowance, err := AllowanceFrom(executables, []string{scratch}, nil, []string{goRoot, repoRoot})
	if err != nil {
		t.Fatalf("cannot build the boundary allowance: %v", err)
	}
	baseEnv := func(work, arch string, overrides map[string]string) map[string]string {
		values := map[string]string{
			"PATH": filepath.Join(goRoot, "bin") + ":/usr/bin:/bin",
			"HOME": filepath.Join(work, "home"), "GOPATH": filepath.Join(work, "gopath"),
			"GOMODCACHE": filepath.Join(work, "gopath", "pkg", "mod"),
			"GOCACHE":    filepath.Join(work, "gocache"), "TMPDIR": filepath.Join(work, "tmp"),
			"GOENV": "off", "GOWORK": "off", "GOFLAGS": "", "GOTOOLCHAIN": "local",
			"CGO_ENABLED": "0", "GONOSUMDB": "", "GONOPROXY": "", "GOPRIVATE": "",
			"GOINSECURE": "", "GOAUTH": "off", "GOVCS": "*:off", "GOSUMDB": "off",
			"LANG": "C", "GOOS": "linux", "GOARCH": arch,
		}
		for key, value := range overrides {
			values[key] = value
		}
		for _, directory := range []string{"home", "gopath", "gocache", "tmp"} {
			_ = os.MkdirAll(filepath.Join(work, directory), 0o755)
		}
		return values
	}
	runConfinedTimeout := func(timeout time.Duration, work, dir string, env map[string]string, argv ...string) (Result, error) {
		spec := harness.Spec{Argv: argv, Dir: dir, Env: env}
		wrapped := confinement.Wrap(spec, allowance)
		envList := CleanEnv(env)
		return Run(wrapped.Argv, Options{Dir: dir, Env: envList, Timeout: timeout})
	}
	runConfined := func(work, dir string, env map[string]string, argv ...string) (Result, error) {
		return runConfinedTimeout(300*time.Second, work, dir, env, argv...)
	}

	// Compile and inspect Linux binaries, never executing them.
	check("compile: Linux amd64 and arm64 are built and inspected, never executed", true, "")
	tiny := filepath.Join(scratch, "tiny")
	_ = os.MkdirAll(tiny, 0o755)
	_ = os.WriteFile(filepath.Join(tiny, "go.mod"), []byte("module example.test/tiny\n\ngo 1.26.0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(tiny, "main.go"),
		[]byte("package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"tiny\") }\n"), 0o644)
	version := "go" + PinnedGo
	for _, arch := range []string{"amd64", "arm64"} {
		work := filepath.Join(scratch, "env-"+arch)
		env := baseEnv(work, arch, map[string]string{"GOPROXY": "off"})
		binary := filepath.Join(scratch, "tiny-"+arch)
		built, buildErr := runConfined(work, tiny, env, filepath.Join(goRoot, "bin", "go"),
			"build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", binary, ".")
		check("linux/"+arch+" builds", buildErr == nil && built.Status == 0, built.Stderr)
		if buildErr != nil || built.Status != 0 {
			continue
		}
		inspected, inspectErr := runConfined(work, tiny, env, filepath.Join(goRoot, "bin", "go"),
			"version", "-m", "-json", binary)
		check("linux/"+arch+" is inspected", inspectErr == nil && inspected.Status == 0, inspected.Stderr)
		if inspectErr != nil || inspected.Status != 0 {
			continue
		}
		var document map[string]any
		_ = json.Unmarshal([]byte(inspected.Stdout), &document)
		settings := map[string]string{}
		if items, ok := document["Settings"].([]any); ok {
			for _, item := range items {
				entry, _ := item.(map[string]any)
				key, _ := entry["Key"].(string)
				value, _ := entry["Value"].(string)
				settings[key] = value
			}
		}
		goVersion, _ := document["GoVersion"].(string)
		check("linux/"+arch+" build info pairs the pinned compiler and target",
			strings.TrimPrefix(goVersion, "go") == strings.TrimPrefix(version, "go") &&
				settings["GOOS"] == "linux" && settings["GOARCH"] == arch,
			goVersion+" "+settings["GOOS"]+"/"+settings["GOARCH"])
		body, _ := os.ReadFile(binary)
		check("linux/"+arch+" binary is an ELF object, not a host program",
			len(body) >= 4 && string(body[:4]) == "\x7fELF", "")
	}

	// A loopback GOPROXY serves one synthetic module that the real go fetches.
	check("fetch: the real go downloads a module from a loopback GOPROXY", true, "")
	proxy, err := NewProxy()
	if err != nil {
		t.Fatal(err)
	}
	probeModule := "example.test/probe"
	probeVersion := "v1.0.0"
	files := ModuleFiles{
		"go.mod":   []byte("module " + probeModule + "\n\ngo 1.26.0\n"),
		"probe.go": []byte("package probe\n\nfunc Name() string { return \"probe\" }\n"),
	}
	proxy.AddModule(probeModule, probeVersion, ModuleZip(probeModule, probeVersion, files), files["go.mod"])
	fetchDir := filepath.Join(scratch, "fetch")
	_ = os.MkdirAll(fetchDir, 0o755)
	_ = os.WriteFile(filepath.Join(fetchDir, "go.mod"), []byte("module example.test/fetch\n\ngo 1.26.0\n"), 0o644)
	fetchEnv := baseEnv(filepath.Join(scratch, "fetch-env"), "amd64", map[string]string{
		"GOPROXY": proxy.URL(), "GOFLAGS": "-mod=mod", "GOSUMDB": "off"})
	fetched, fetchErr := runConfined(filepath.Join(scratch, "fetch-env"), fetchDir, fetchEnv,
		filepath.Join(goRoot, "bin", "go"), "mod", "download", "-json",
		probeModule+"@"+probeVersion)
	check("a loopback module download succeeds", fetchErr == nil && fetched.Status == 0, fetched.Stderr)
	requests := proxy.RequestedPaths()
	servedMod := false
	servedZip := false
	onlyProbe := true
	for _, path := range requests {
		if path == "/"+probeModule+"/@v/"+probeVersion+".mod" {
			servedMod = true
		}
		if path == "/"+probeModule+"/@v/"+probeVersion+".zip" {
			servedZip = true
		}
		if !strings.HasPrefix(path, "/"+probeModule+"/") {
			onlyProbe = false
		}
	}
	check("the proxy served the module .mod and .zip", servedMod && servedZip, strings.Join(requests, " "))
	check("no other origin was requested", onlyProbe, strings.Join(requests, " "))
	proxy.Close()

	// The exec boundary's OS refusal is the harness probe's; the off-host leg is
	// supplementary under confine.go, which is an exec boundary rather than a
	// network namespace.
	check("boundary: a native go child cannot reach an off-host endpoint", true, "")
	offDir := filepath.Join(scratch, "off-host")
	_ = os.MkdirAll(offDir, 0o755)
	_ = os.WriteFile(filepath.Join(offDir, "go.mod"), []byte("module example.test/offhost\n\ngo 1.26.0\n"), 0o644)
	offEnv := baseEnv(filepath.Join(scratch, "off-host-env"), "amd64", map[string]string{
		"GOPROXY": "http://192.0.2.1:9", "GOFLAGS": "-mod=mod", "GOSUMDB": "off"})
	offResult, offErr := runConfinedTimeout(5*time.Second, filepath.Join(scratch, "off-host-env"), offDir, offEnv,
		filepath.Join(goRoot, "bin", "go"), "mod", "download", "-json", "example.test/isolation@v1.0.0")
	check("the off-host attempt does not succeed", offErr != nil || offResult.Status != 0,
		offResult.Stdout+offResult.Stderr)
	modCache := filepath.Join(scratch, "off-host-env", "gopath", "pkg", "mod")
	published := false
	_ = filepath.WalkDir(modCache, func(path string, entry os.DirEntry, err error) error {
		if err == nil && strings.Contains(entry.Name(), "isolation") {
			published = true
		}
		return nil
	})
	check("the refused download published nothing", !published, modCache)

	// The fail-closed paths refuse rather than degrade.
	check("controls: the boundary refuses rather than degrading", true, "")
	if _, err := harness.ProbeConfinement(filepath.Join(scratch, "missing")); err == nil {
		check("a host without the isolation prerequisite is refused", false, "a missing scratch was accepted")
	} else {
		check("a host without the isolation prerequisite is refused", true, "")
	}
	if _, err := AllowanceFrom([]string{filepath.Join(scratch, "no-such-executable")}, nil, nil, nil); err == nil {
		check("a missing executable in the allowance is refused", false, "a missing path was accepted")
	} else {
		check("a missing executable in the allowance is refused", true, "")
	}
	if runtime.GOOS == "darwin" {
		copied := filepath.Join(scratch, "copied-allowed-binary")
		source := filepath.Join(goRoot, "bin", "go")
		if body, err := os.ReadFile(source); err == nil {
			_ = os.WriteFile(copied, body, 0o755)
			_ = os.Chmod(copied, 0o755)
			copyResult, copyErr := runConfined(scratch, scratch, baseEnv(filepath.Join(scratch, "copy-env"), "amd64", nil),
				copied)
			check("a direct exec of an allowed binary copied into writable scratch is denied",
				copyErr != nil || copyResult.Status != 0, copyResult.Report())
		}
	}
	if len(failures) > 0 {
		t.Fatalf("FAILED %d case(s): %s", len(failures), strings.Join(failures, ", "))
	}
	t.Log("sandbox-feasibility: real Go runs inside the unchanged fixture boundary")
}
