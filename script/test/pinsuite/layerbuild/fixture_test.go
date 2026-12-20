package layerbuild

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

const selftestDockerHost = "unix:///nonexistent-layer-build-selftest.sock"

type workspace struct {
	root   string
	bin    string
	labels string
	state  string
}

type runSpec struct {
	Mode           string
	Name           string
	DockerHost     string
	PathPrefix     string
	Layer          string
	ScratchRoot    string
	EgressBounds   string
	EgressWatchdog string
	FakeEgressMode string
	ExtraEnv       map[string]string
	ExtraArgs      []string
	UseWrapper     bool
	Dir            string
	Binary         string // argv override (e.g. scratch checkout)
	Args           []string
}

type preparedRun struct {
	ws         *workspace
	argv       []string
	dir        string
	env        map[string]string
	logPath    string
	evid       string
	stateDir   string
	labelsPath string
	root       string
	parent     string
}

type caseResult struct {
	status int
	output string
	*preparedRun
}

func newWorkspace(t *testing.T) *workspace {
	t.Helper()
	root := filepath.Join(suite.root, "work", sanitizeName(t.Name()))
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("cannot reset the workspace %s: %v", root, err)
	}
	ws := &workspace{
		root:   root,
		bin:    filepath.Join(root, "bin"),
		labels: filepath.Join(root, "labels"),
		state:  filepath.Join(root, "state"),
	}
	for _, directory := range []string{ws.root, ws.bin, ws.labels, ws.state} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatalf("cannot create %s: %v", directory, err)
		}
	}
	if err := os.Symlink(suite.testtools, filepath.Join(ws.bin, "docker")); err != nil {
		t.Fatalf("cannot link the fake docker: %v", err)
	}
	copyExecutable(t, suite.testtools, filepath.Join(ws.bin, "testtools-egress"))
	egressRunner := "#!/usr/bin/env bash\nset -uo pipefail\nexec \"${0%/*}/testtools-egress\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(ws.bin, "egress-runner"), []byte(egressRunner), 0o755); err != nil {
		t.Fatalf("cannot write the egress stub: %v", err)
	}
	return ws
}

func copyExecutable(t *testing.T, source, destination string) {
	t.Helper()
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("cannot read %s: %v", source, err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", filepath.Dir(destination), err)
	}
	if err := os.WriteFile(destination, body, 0o755); err != nil {
		t.Fatalf("cannot write %s: %v", destination, err)
	}
}

func writeTestFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read %s: %v", path, err)
	}
	return string(body)
}

func catFile(t *testing.T, path string) string {
	t.Helper()
	return strings.TrimRight(readTestFile(t, path), "\n")
}

func fakeParentFor(t *testing.T, layer string) string {
	t.Helper()
	path := filepath.Join(suite.repoRoot, "examples", "layers", layer, "Dockerfile")
	body, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "ARG BASE_IMAGE=") {
			return strings.TrimPrefix(line, "ARG BASE_IMAGE=")
		}
	}
	return ""
}

func prepareRun(t *testing.T, ws *workspace, spec runSpec) *preparedRun {
	t.Helper()
	mode := spec.Mode
	if mode == "" {
		mode = "healthy"
	}
	name := spec.Name
	if name == "" {
		name = "healthy"
	}
	layer := spec.Layer
	if layer == "" {
		layer = "rust-dev"
	}
	root := spec.ScratchRoot
	if root == "" {
		root = ws.root
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", root, err)
	}
	labelsDirectory := filepath.Join(root, "labels")
	stateDir := filepath.Join(root, "state", name)
	if err := os.MkdirAll(labelsDirectory, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", labelsDirectory, err)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", stateDir, err)
	}
	evid := filepath.Join(root, "evidence", name)
	labelsPath := filepath.Join(labelsDirectory, name+".json")
	parent := fakeParentFor(t, layer)
	if layer == "rust-dev" {
		switch mode {
		case "labels-missing":
			writeTestFile(t, labelsPath, "{}\n", 0o644)
		case "parent-label-overwritten":
			parentKey := strings.ReplaceAll(parent, "/", "_")
			writeTestFile(t, filepath.Join(stateDir, "labels."+parentKey),
				"{\"org.agent-vm.network-requests.image.base\":\"a.example\"}\n", 0o644)
			writeTestFile(t, labelsPath,
				"{\"org.agent-vm.network-requests.image.base\":\"b.example\",\"org.agent-vm.network-requests.image.rust-dev\":\"crates.io,index.crates.io,static.crates.io\"}\n",
				0o644)
		default:
			writeTestFile(t, labelsPath, suite.rustDevLabels, 0o644)
		}
	} else if parent != "" {
		labels := sourceLabelsFor(layer)
		writeTestFile(t, labelsPath, labels, 0o644)
	} else {
		writeTestFile(t, labelsPath, "{}\n", 0o644)
	}
	dockerHost := spec.DockerHost
	if dockerHost == "" {
		if inherited := os.Getenv("DOCKER_HOST"); inherited != "" {
			dockerHost = inherited
		} else {
			dockerHost = selftestDockerHost
		}
	}
	egressMode := spec.FakeEgressMode
	if egressMode == "" {
		egressMode = mode
	}
	pathValue := spec.PathPrefix + ws.bin + ":" + os.Getenv("PATH")
	env := map[string]string{
		"PATH":                          pathValue,
		"DOCKER_HOST":                   dockerHost,
		"FAKE_DOCKER_MODE":              mode,
		"FAKE_DOCKER_STATE":             stateDir,
		"FAKE_DOCKER_EVID":              evid,
		"FAKE_DAEMON_PLATFORM":          suite.hostPlatform,
		"FAKE_IMAGE_LABELS":             labelsPath,
		"FAKE_PARENT":                   parent,
		"FAKE_EGRESS_MODE":              egressMode,
		"LAYER_BUILD_EGRESS_RUNNER":     filepath.Join(ws.bin, "egress-runner"),
		"DOCKER":                        filepath.Join(ws.bin, "docker"),
		"LAYERBUILD_REAL_GIT":           suite.realGit,
		"LAYERBUILD_REAL_EGRESS_RUNNER": suite.realEgressRunner,
	}
	args := []string{"--layer", layer, "--platform", suite.hostPlatform, "--evidence-dir", evid}
	var argv []string
	if spec.Binary != "" {
		argv = []string{spec.Binary, "layer-build"}
	} else if spec.UseWrapper && spec.EgressBounds == "" && spec.EgressWatchdog == "" {
		argv = []string{"bash", filepath.Join(suite.repoRoot, "script/ci/layer-build.sh")}
	} else {
		binary := suite.avmCI
		if spec.EgressBounds != "" || spec.EgressWatchdog != "" {
			binary = suite.fixtureAVMCI
			if spec.EgressBounds != "" {
				args = append(args, "--fixture-egress-bounds", spec.EgressBounds)
			}
			if spec.EgressWatchdog != "" {
				args = append(args, "--fixture-egress-watchdog", spec.EgressWatchdog)
			}
		}
		argv = []string{binary, "layer-build"}
	}
	args = append(args, spec.ExtraArgs...)
	if spec.Args != nil {
		args = spec.Args
	}
	argv = append(argv, args...)
	for key, value := range spec.ExtraEnv {
		env[key] = value
	}
	dir := spec.Dir
	if dir == "" {
		dir = suite.repoRoot
	}
	logPath := filepath.Join(root, name+".log")
	return &preparedRun{
		ws: ws, argv: argv, dir: dir, env: env,
		logPath: logPath, evid: evid, stateDir: stateDir, labelsPath: labelsPath,
		root: root, parent: parent,
	}
}

func runCase(t *testing.T, ws *workspace, spec runSpec) *caseResult {
	t.Helper()
	prepared := prepareRun(t, ws, spec)
	status, output := runChild(t, prepared.argv, prepared.dir, prepared.env, prepared.logPath)
	return &caseResult{status: status, output: output, preparedRun: prepared}
}

var environmentFixedSkips = map[string]bool{
	"LAYER_BUILD_EGRESS_RUNNER":     true,
	"DOCKER":                        true,
	"DOCKER_HOST":                   true,
	"INSTALLER_TRACE":               true,
	"SELFTEST_CLEANUP_GATE_RELEASE": true,
	"INNER_WATCHDOG_FAULT_RELEASE":  true,
	"LAYERBUILD_REAL_GIT":           true,
	"LAYERBUILD_REAL_EGRESS_RUNNER": true,
	"TAR_OPTIONS":                   true,
	"GZIP":                          true,
	"BASHOPTS":                      true,
}

func childEnvironment(extra map[string]string, unset []string) []string {
	skip := map[string]bool{}
	for name := range extra {
		skip[name] = true
	}
	for _, name := range unset {
		skip[name] = true
	}
	for name := range environmentFixedSkips {
		skip[name] = true
	}
	environment := make([]string, 0, len(os.Environ())+len(extra))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if skip[name] || strings.HasPrefix(name, "LAYER_BUILD_") || strings.HasPrefix(name, "FAKE_") {
			continue
		}
		environment = append(environment, entry)
	}
	keys := make([]string, 0, len(extra))
	for name := range extra {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		environment = append(environment, name+"="+extra[name])
	}
	return environment
}

func normalizedExit(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exit.ExitCode()
	}
	return 1
}

func runChild(t *testing.T, argv []string, dir string, env map[string]string, logPath string) (int, string) {
	t.Helper()
	if len(argv) == 0 {
		t.Fatal("cannot run an empty command")
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", filepath.Dir(logPath), err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("cannot open %s: %v", logPath, err)
	}
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir = dir
	command.Env = childEnvironment(env, nil)
	command.Stdout = logFile
	command.Stderr = logFile
	runErr := command.Run()
	_ = logFile.Close()
	if runErr != nil {
		var exit *exec.ExitError
		if !errors.As(runErr, &exit) {
			t.Fatalf("cannot run %v: %v", argv, runErr)
		}
	}
	output, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("cannot read %s: %v", logPath, readErr)
	}
	return normalizedExit(runErr), string(output)
}

type runningChild struct {
	command *exec.Cmd
	logFile *os.File
	logPath string
	done    chan error
	ended   bool
}

func startChild(t *testing.T, argv []string, dir string, env map[string]string, logPath string) *runningChild {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatalf("cannot create %s: %v", filepath.Dir(logPath), err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("cannot open %s: %v", logPath, err)
	}
	command := exec.Command(argv[0], argv[1:]...)
	command.Dir = dir
	command.Env = childEnvironment(env, nil)
	command.Stdout = logFile
	command.Stderr = logFile
	if err := command.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("cannot start %v: %v", argv, err)
	}
	child := &runningChild{command: command, logFile: logFile, logPath: logPath, done: make(chan error, 1)}
	go func() { child.done <- command.Wait() }()
	t.Cleanup(func() {
		if child.ended {
			return
		}
		_ = command.Process.Kill()
		<-child.done
		child.ended = true
		_ = child.logFile.Close()
	})
	return child
}

func (c *runningChild) signal(signal os.Signal) {
	_ = c.command.Process.Signal(signal)
}

func (c *runningChild) wait(t *testing.T, timeout time.Duration) (int, string) {
	t.Helper()
	var runErr error
	select {
	case runErr = <-c.done:
	case <-time.After(timeout):
		_ = c.command.Process.Kill()
		<-c.done
		c.ended = true
		_ = c.logFile.Close()
		t.Fatalf("%v did not finish in %s", c.command.Args, timeout)
	}
	c.ended = true
	_ = c.logFile.Close()
	output, err := os.ReadFile(c.logPath)
	if err != nil {
		t.Fatalf("cannot read %s: %v", c.logPath, err)
	}
	return normalizedExit(runErr), string(output)
}

func (r *caseResult) describe(detail string) string {
	if r.preparedRun == nil {
		return fmt.Sprintf("%s\nstatus: %d\noutput:\n%s", detail, r.status, r.output)
	}
	return fmt.Sprintf("%s\nstatus: %d\nlog (%s):\n%s", detail, r.status, r.logPath, r.output)
}

func countLinesContaining(text, needle string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			count++
		}
	}
	return count
}

func countLinesWithPrefix(text, prefix string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

func lineNumberWithPrefix(text, prefix string) int {
	for index, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return index + 1
		}
	}
	return 0
}

func countRegexLines(text, pattern string) int {
	matcher := regexp.MustCompile(pattern)
	count := 0
	for _, line := range strings.Split(text, "\n") {
		if matcher.MatchString(line) {
			count++
		}
	}
	return count
}
