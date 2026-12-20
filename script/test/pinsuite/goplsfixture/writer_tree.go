package goplsfixture

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// The writer's own path, relative to a tree root.
const (
	Writer          = "script/dev/upgrade-gopls.sh"
	Dockerfile      = "examples/layers/go-dev/Dockerfile"
	Data            = "examples/layers/go-dev/data/gopls-closure"
	AvmPinSh        = "script/build/avm-pin.sh"
	SignalRequest   = "signal-request"
	SignalResult    = "signal-result"
	ProbeRequest    = "probe-request"
	ProbeResult     = "probe-result"
	ChannelBound    = 30 * time.Second
	ChannelPoll     = 5 * time.Millisecond
	MalformedReq    = "refused: malformed request"
	UnreachablePid  = 4194305
	WriterToolsFile = "writer-tools.txt"
	UnlistedFile    = "unlisted-binary.txt"
	PausedPrefix    = "avm-pin-fixture: paused at"
)

var (
	writerTools    = []string{"bash"}
	systemShells   = []string{"/bin/bash", "/usr/bin/bash", "/bin/sh", "/usr/bin/sh", "/usr/bin/env"}
	baseWriterPath = []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	unlistedList   = []string{"/usr/bin/false", "/bin/false", "/usr/bin/true", "/bin/true"}
	proposalRE     = regexp.MustCompile(`proposal retained at (\S+)`)
)

// Repository builds one checkout a writer can run against.
func Repository(root string, goVersion, goplsVersion string, sources map[string]string) (string, error) {
	if goplsVersion == "" {
		goplsVersion = "v0.0.1"
	}
	repoRoot, err := RepositoryRoot()
	if err != nil {
		return "", err
	}
	for _, relative := range []string{AvmPinSh} {
		if err := copyFile(filepath.Join(repoRoot, relative), filepath.Join(root, relative)); err != nil {
			return "", err
		}
	}
	if sources == nil {
		sources = map[string]string{Writer: filepath.Join(repoRoot, Writer)}
	}
	for relative, origin := range sources {
		if err := copyFile(origin, filepath.Join(root, relative)); err != nil {
			return "", err
		}
	}
	if err := WriteFile(filepath.Join(root, Dockerfile),
		[]byte(DockerfileText(goVersion, goplsVersion))); err != nil {
		return "", err
	}
	return root, nil
}

func copyFile(source, destination string) error {
	body, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", source, err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	return os.WriteFile(destination, body, 0o644)
}

// DockerfileText is the fixture Dockerfile: the two slots the writer asserts.
func DockerfileText(goVersion, goplsVersion string) string {
	if goplsVersion == "" {
		goplsVersion = "v0.0.1"
	}
	return fmt.Sprintf("ARG GO_VERSION=%s\nFROM fixture\nARG GOPLS_VERSION=%s\n",
		goVersion, goplsVersion)
}

// BuildFixtureWriter builds the example_fixture avm-pin through the one builder
// and returns an immutable per-call copy.
func BuildFixtureWriter(goRoot string) (string, error) {
	repoRoot, err := RepositoryRoot()
	if err != nil {
		return "", err
	}
	return harness.BuildLocked(repoRoot, "gopls-fixture-writer", func() (string, error) {
		env := CleanEnv(map[string]string{
			"PATH": filepath.Join(goRoot, "bin") + ":/usr/bin:/bin",
			"HOME": envOr("HOME", "/tmp"), "LANG": "C", "TMPDIR": envOr("TMPDIR", "/tmp"),
			"GOFLAGS": "-mod=vendor", "GOTOOLCHAIN": "local", "GOPROXY": "off",
		})
		result, runErr := Run([]string{"/bin/bash", filepath.Join(repoRoot, "script", "build", "avm-pin.sh"), "--fixture"},
			Options{Dir: repoRoot, Env: env, Timeout: 30 * time.Minute})
		if runErr != nil {
			return "", runErr
		}
		if result.Status != 0 {
			message := strings.TrimSpace(result.Stderr)
			if message == "" {
				message = strings.TrimSpace(result.Stdout)
			}
			return "", fmt.Errorf("the fixture writer did not build: %s", message)
		}
		return strings.TrimSpace(result.Stdout), nil
	})
}

// WritePinDirectory links the fixture binary into the directory PATH resolves avm-pin from.
func WritePinDirectory(directory, binary string) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	link := filepath.Join(directory, "avm-pin")
	_ = os.Remove(link)
	return os.Symlink(binary, link)
}

// WriterPath is the PATH a writer child runs with.
func WriterPath(goRoot, programDir string) string {
	parts := append([]string{programDir, filepath.Join(goRoot, "bin")}, baseWriterPath...)
	return strings.Join(parts, ":")
}

func lookupInPath(name, path string) string {
	for _, directory := range filepath.SplitList(path) {
		if directory == "" {
			continue
		}
		candidate := filepath.Join(directory, name)
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// ResolvedWriterTools resolves each writer tool against the writer child's own PATH.
func ResolvedWriterTools(path string, names ...string) []string {
	if len(names) == 0 {
		names = writerTools
	}
	tools := map[string]bool{}
	for _, name := range names {
		found := lookupInPath(name, path)
		if found == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(found); err == nil {
			tools[resolved] = true
		} else {
			tools[found] = true
		}
	}
	keys := make([]string, 0, len(tools))
	for key := range tools {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// WriterInventory is the explicit executable inventory for the writer-inclusive boundary.
func WriterInventory(goRoot, programDir string, writerTools []string) []string {
	allowed := map[string]bool{}
	add := func(path string) {
		if path == "" {
			return
		}
		allowed[path] = true
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			allowed[resolved] = true
		}
	}
	for _, path := range GoExecutables(goRoot) {
		allowed[path] = true
	}
	for _, path := range writerTools {
		add(path)
	}
	for _, path := range systemShells {
		if info, err := os.Stat(path); err == nil && info.Mode()&0o111 != 0 {
			add(path)
		}
	}
	entries, _ := os.ReadDir(programDir)
	for _, entry := range entries {
		path := filepath.Join(programDir, entry.Name())
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			allowed[resolved] = true
		}
	}
	keys := make([]string, 0, len(allowed))
	for key := range allowed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Environment is the environment a writer child runs with.
func Environment(treeRoot, goRoot, proxyURL, goVersion, programDir string, extra map[string]string) []string {
	_ = treeRoot
	_ = goVersion
	values := map[string]string{
		"PATH":                        WriterPath(goRoot, programDir),
		"HOME":                        envOr("HOME", "/tmp"),
		"LANG":                        "C",
		"PYTHONDONTWRITEBYTECODE":     "1",
		"AVM_PIN_FIXTURE_GOPLS_PROXY": proxyURL,
	}
	for _, key := range []string{"FIXTURE_SANDBOXED", "FIXTURE_SANDBOX_ROOT"} {
		if value := os.Getenv(key); value != "" {
			values[key] = value
		}
	}
	for key, value := range extra {
		values[key] = value
	}
	return CleanEnv(values)
}

// Entry is one filesystem observation in the writer tree.
type Entry struct {
	Kind   string
	Mode   int
	Digest string
}

// Entries is everything under root: relative path -> (kind, mode, digest).
func Entries(root string, prefixes ...string) map[string]Entry {
	found := map[string]Entry{}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return found
	}
	walk := func(directory string) {}
	walk = func(directory string) {
		children, err := os.ReadDir(directory)
		if err != nil {
			return
		}
		sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
		for _, child := range children {
			path := filepath.Join(directory, child.Name())
			relative, relErr := filepath.Rel(root, path)
			if relErr != nil {
				continue
			}
			relative = filepath.ToSlash(relative)
			info, infoErr := os.Lstat(path)
			if infoErr != nil {
				continue
			}
			mode := int(info.Mode().Perm())
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				target, _ := os.Readlink(path)
				found[relative] = Entry{"symlink", mode, target}
			case info.IsDir():
				found[relative+"/"] = Entry{"directory", mode, ""}
				walk(path)
			case info.Mode().IsRegular():
				body, readErr := os.ReadFile(path)
				digest := ""
				if readErr == nil {
					digest = SHA256Hex(body)
				}
				found[relative] = Entry{"file", mode, digest}
			default:
				found[relative] = Entry{"other", mode, ""}
			}
		}
	}
	walk(root)
	if len(prefixes) > 0 {
		filtered := map[string]Entry{}
		for name, entry := range found {
			for _, prefix := range prefixes {
				if name == prefix || strings.HasPrefix(name, prefix) {
					filtered[name] = entry
					break
				}
			}
		}
		return filtered
	}
	return found
}

// Mtimes returns nanosecond mtimes, absent paths as -1.
func Mtimes(root string, names []string) map[string]int64 {
	found := map[string]int64{}
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			found[name] = -1
			continue
		}
		found[name] = info.ModTime().UnixNano()
	}
	return found
}

// DeclaredTmpdir is the scratch entries under base whose names a declared prefix covers.
func DeclaredTmpdir(base string, prefixes []string) map[string]Entry {
	found := map[string]Entry{}
	entries, err := os.ReadDir(base)
	if err != nil {
		return found
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		matched := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		path := filepath.Join(base, name)
		info, infoErr := os.Lstat(path)
		if infoErr != nil {
			continue
		}
		found[name] = Entry{"directory", int(info.Mode().Perm()), ""}
		for sub, entry := range Entries(path) {
			found[name+"/"+sub] = entry
		}
	}
	return found
}

// AwaitLine returns the complete document at path, or false if it never completed.
func AwaitLine(path string, bound time.Duration) (string, bool) {
	if bound <= 0 {
		bound = ChannelBound
	}
	giveUp := time.Now().Add(bound)
	for {
		body, err := os.ReadFile(path)
		document := ""
		if err == nil {
			document = string(body)
		}
		trimmed := strings.TrimSpace(document)
		if strings.HasSuffix(document, "\n") && trimmed != "" {
			return trimmed, true
		}
		if time.Now().After(giveUp) {
			return "", false
		}
		time.Sleep(ChannelPoll)
	}
}

// ConsumeRequest answers the request the supervisor observed and takes the path back.
func ConsumeRequest(root string, childPid int) string {
	request := filepath.Join(root, SignalRequest)
	document, ok := AwaitLine(request, ChannelBound)
	_ = os.Remove(request)
	if !ok {
		return "refused: incomplete request"
	}
	return SignalInSession(childPid, document)
}

// SignalInSession signals one of this supervisor's children (SIGTERM, or SIGKILL with
// a kill prefix).
func SignalInSession(childPid int, request string) string {
	document := strings.TrimSpace(request)
	sig := syscall.SIGTERM
	if strings.HasPrefix(document, "kill ") {
		sig = syscall.SIGKILL
		document = strings.TrimSpace(document[len("kill "):])
	}
	requested, err := strconv.Atoi(document)
	if err != nil {
		return MalformedReq
	}
	if requested == childPid {
		return "refused: the suite itself is not a writer"
	}
	pid, ok := SupervisedPid(requested, childPid)
	if !ok {
		return "refused: pid is not in a session the supervisor created"
	}
	if err := syscall.Kill(pid, sig); err != nil {
		return "refused: " + err.Error()
	}
	return "sent"
}

// KillChild asks the supervisor to SIGKILL a run whose deadline expired.
func KillChild(root string, pid int) string {
	resultPath := filepath.Join(root, SignalResult)
	_ = os.Remove(resultPath)
	_ = os.WriteFile(filepath.Join(root, SignalRequest), []byte(fmt.Sprintf("kill %d\n", pid)), 0o644)
	verdict, ok := AwaitLine(resultPath, 120*time.Second)
	if !ok {
		return "no answer from the supervisor"
	}
	return verdict
}

// SupervisedPid resolves the host pid for one a child reported, if a session this
// supervisor made owns it.
func SupervisedPid(requested, childPid int) (int, bool) {
	pid, ok := TranslatedPid(requested)
	if !ok || pid == childPid {
		return 0, false
	}
	owner, err := sessionOwner(pid)
	if err != nil {
		return 0, false
	}
	if owner == pid {
		return 0, false
	}
	if owner != childPid && !DescendsFrom(owner, childPid) {
		return 0, false
	}
	return pid, true
}

// TranslatedPid maps a pid reported inside a namespace to the supervisor's namespace.
func TranslatedPid(requested int) (int, bool) {
	if _, err := syscall.Getpgid(requested); err == nil {
		return requested, true
	}
	if info, err := os.Stat("/proc"); err != nil || !info.IsDir() {
		return 0, false
	}
	matches, _ := filepath.Glob("/proc/[0-9]*/status")
	sort.Strings(matches)
	for _, status := range matches {
		chain, ok := NestedPids(status)
		if ok && len(chain) > 0 && chain[len(chain)-1] == requested {
			pid, err := strconv.Atoi(filepath.Base(filepath.Dir(status)))
			if err == nil {
				return pid, true
			}
		}
	}
	return 0, false
}

// NestedPids reads the NSpid chain of one /proc status document.
func NestedPids(status string) ([]int, bool) {
	body, err := os.ReadFile(status)
	if err != nil {
		return nil, false
	}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "NSpid:") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return nil, false
			}
			chain := make([]int, 0, len(fields)-1)
			for _, field := range fields[1:] {
				value, convErr := strconv.Atoi(field)
				if convErr != nil {
					return nil, false
				}
				chain = append(chain, value)
			}
			return chain, true
		}
	}
	return nil, false
}

// DescendsFrom reports whether pid is a descendant of ancestor.
func DescendsFrom(pid, ancestor int) bool {
	for depth := 0; depth < 64; depth++ {
		body, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			return false
		}
		parent := 0
		for _, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(line, "PPid:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					parent, _ = strconv.Atoi(fields[1])
				}
				break
			}
		}
		if parent == ancestor {
			return true
		}
		if parent == 0 || parent == 1 || parent == pid {
			return false
		}
		pid = parent
	}
	return false
}

// SendSignal asks the supervisor to signal a writer and waits for its verdict.
func SendSignal(root string, pid int) string {
	resultPath := filepath.Join(root, SignalResult)
	_ = os.Remove(resultPath)
	_ = os.WriteFile(filepath.Join(root, SignalRequest), []byte(fmt.Sprintf("%d\n", pid)), 0o644)
	verdict, ok := AwaitLine(resultPath, 120*time.Second)
	if !ok {
		return "no answer from the supervisor"
	}
	return verdict
}

// RequestProbe asks the supervisor which live processes name fragment.
func RequestProbe(root, fragment string, bound time.Duration) ([]string, bool) {
	resultPath := filepath.Join(root, ProbeResult)
	_ = os.Remove(resultPath)
	body, _ := json.Marshal(map[string]string{"fragment": fragment})
	_ = os.WriteFile(filepath.Join(root, ProbeRequest), append(body, '\n'), 0o644)
	document, ok := AwaitLine(resultPath, bound)
	if !ok {
		return nil, false
	}
	var answer []string
	if err := json.Unmarshal([]byte(document), &answer); err != nil {
		return nil, false
	}
	return answer, true
}

// AnswerProbe is the supervisor's half of RequestProbe.
func AnswerProbe(root string) {
	request := filepath.Join(root, ProbeRequest)
	body, err := os.ReadFile(request)
	fragment := ""
	if err == nil {
		var parsed map[string]any
		if json.Unmarshal(body, &parsed) == nil {
			if value, ok := parsed["fragment"].(string); ok {
				fragment = value
			}
		}
	}
	lines := []string{}
	if fragment != "" {
		var probeErr error
		lines, probeErr = ProcessNaming(fragment)
		if probeErr != nil {
			lines = []string{"probe failed: " + probeErr.Error()}
		}
	}
	encoded, _ := json.Marshal(lines)
	_ = os.WriteFile(filepath.Join(root, ProbeResult), append(encoded, '\n'), 0o644)
	_ = os.Remove(request)
}

// ProcessNaming lists host processes whose command line names fragment.
func ProcessNaming(fragment string) ([]string, error) {
	result, err := Run([]string{"ps", "-A", "-o", "pid=,command="}, Options{Timeout: 120 * time.Second})
	if err != nil {
		return nil, err
	}
	lines := []string{}
	for _, line := range strings.Split(result.Stdout, "\n") {
		if strings.Contains(line, fragment) && !strings.Contains(line, "ps -A") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines, nil
}

// Proof is the boundary's claim read from inside it.
type Proof struct {
	Proven       bool
	Detail       string
	AllowedCopy  string
	UnlistedCopy string
	OffHost      string
}

// ExecProbe returns denied when the boundary refuses the exec, else allowed.
func ExecProbe(path string, arguments ...string) string {
	cmd := exec.Command(path, arguments...)
	err := cmd.Run()
	if err == nil {
		return "allowed"
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return "allowed"
	}
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) ||
		errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOENT) {
		return "denied"
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return "denied"
	}
	return "allowed"
}

// ResolveUnlistedBinary chooses a runnable file the writer tool list does not name.
func ResolveUnlistedBinary(writerTools []string) *string {
	known := map[string]bool{}
	for _, path := range writerTools {
		known[path] = true
	}
	for _, candidate := range unlistedList {
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		if known[resolved] {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		return &resolved
	}
	return nil
}

// ExecOfCopyDenied tries to exec a copy of an allowed binary from writable scratch.
func ExecOfCopyDenied(executables []string) string {
	source := ""
	for _, path := range executables {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			source = path
			break
		}
	}
	if source == "" {
		return "skipped"
	}
	directory, err := os.MkdirTemp("", "gopls-copy-probe.")
	if err != nil {
		return "skipped"
	}
	defer RemoveTree(directory)
	copyPath := filepath.Join(directory, "copied-allowed-binary")
	if err := copyFile(source, copyPath); err != nil {
		return "skipped"
	}
	_ = os.Chmod(copyPath, 0o755)
	return ExecProbe(copyPath, "--version")
}

// ConfinementProof proves the boundary from inside it, instead of believing a marker.
func ConfinementProof(writerTools []string, unlisted *string) Proof {
	allowedCopy := ExecOfCopyDenied(writerTools)
	if allowedCopy != "denied" {
		return Proof{Proven: false, Detail: fmt.Sprintf("a copied allowed binary executed (%s)", allowedCopy),
			AllowedCopy: allowedCopy, UnlistedCopy: "not reached"}
	}
	if unlisted == nil {
		return Proof{Proven: false, Detail: "no unlisted binary was available to copy",
			AllowedCopy: allowedCopy, UnlistedCopy: "skipped"}
	}
	directory, err := os.MkdirTemp("", "unlisted-")
	if err != nil {
		return Proof{Proven: false, Detail: fmt.Sprintf("no unlisted binary to copy: %v", err),
			AllowedCopy: allowedCopy, UnlistedCopy: "skipped"}
	}
	copyPath := filepath.Join(directory, "copied-unlisted-binary")
	copyErr := copyFile(*unlisted, copyPath)
	var unlistedCopy string
	if copyErr != nil {
		unlistedCopy = "error"
	} else {
		_ = os.Chmod(copyPath, 0o755)
		unlistedCopy = ExecProbe(copyPath)
	}
	RemoveTree(directory)
	if copyErr != nil {
		return Proof{Proven: false, Detail: fmt.Sprintf("no unlisted binary to copy: %v", copyErr),
			AllowedCopy: allowedCopy, UnlistedCopy: "skipped"}
	}
	if unlistedCopy != "denied" {
		return Proof{Proven: false, Detail: fmt.Sprintf("a copied unlisted binary executed (%s)", unlistedCopy),
			AllowedCopy: allowedCopy, UnlistedCopy: unlistedCopy}
	}
	var offHost string
	connection, dialErr := net.DialTimeout("tcp", "192.0.2.1:9", 3*time.Second)
	if dialErr != nil {
		var netErr net.Error
		if errors.As(dialErr, &netErr) && netErr.Timeout() {
			offHost = "timed-out"
		} else {
			offHost = "os-denied"
		}
	} else {
		_ = connection.Close()
		return Proof{Proven: false, Detail: "an off-host connection succeeded",
			AllowedCopy: allowedCopy, UnlistedCopy: unlistedCopy, OffHost: "connected"}
	}
	return Proof{Proven: true, AllowedCopy: allowedCopy, UnlistedCopy: unlistedCopy, OffHost: offHost}
}

// FullInventory is the boundary's executable inventory.
func FullInventory(goRoot, programDir string, writerTools []string, alternate *string) []string {
	allowed := map[string]bool{}
	for _, path := range WriterInventory(goRoot, programDir, writerTools) {
		allowed[path] = true
	}
	if alternate != nil {
		for _, path := range GoExecutables(*alternate) {
			allowed[path] = true
		}
	}
	keys := make([]string, 0, len(allowed))
	for key := range allowed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ProposalOf finds the retained proposal a refusal printed or left under tmpdir.
func ProposalOf(stream, tmpdir string) string {
	if match := proposalRE.FindStringSubmatch(stream); len(match) == 2 {
		if info, err := os.Stat(match[1]); err == nil && info.IsDir() {
			return match[1]
		}
	}
	if tmpdir != "" {
		matches, _ := filepath.Glob(filepath.Join(tmpdir, "gopls-closure-proposal.*"))
		sort.Strings(matches)
		if len(matches) > 0 {
			return matches[0]
		}
	}
	return ""
}

// ReadLines returns non-empty lines of a file, or an empty slice.
func ReadLines(path string) []string {
	if path == "" {
		return []string{}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return []string{}
	}
	lines := []string{}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}
