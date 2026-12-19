package goplsmaintenance

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const (
	pinName                = "avm-pin"
	signalWindowFile       = "signal-window.txt"
	tmpdirGuardFile        = "tmpdir-guard.txt"
	secondPassFile         = "second-pass-controls.txt"
	secondGoFile           = "second-go.txt"
	seamsVariable          = "AVM_PIN_FIXTURE_SEAMS"
	childrenVariable       = "AVM_PIN_FIXTURE_CHILDREN"
	pausedPrefix           = "avm-pin-fixture: paused at"
	observationPause       = 500 * time.Millisecond
	insideVariable         = "GOPLS_MAINTENANCE_INSIDE"
	insideRootVariable     = "GOPLS_MAINTENANCE_ROOT"
	insideBinaryVariable   = "GOPLS_MAINTENANCE_BINARY"
	insideGoRootVariable   = "GOPLS_MAINTENANCE_GO_ROOT"
	partialAcknowledgement = "AGENT_VM_GOPLS_MAINTENANCE_ALLOW_PARTIAL_RUN"
)

var forgedMarkerFiles = []string{"forged-marker.txt", "supervisor-controls.txt"}

type maintFamily struct {
	name  string
	floor int
}

var maintFamilies = []maintFamily{
	{"the boundary proof", 17},
	{"first adoption", 5},
	{"--check", 4},
	{"mutated pin", 3},
	{"repeat", 4},
	{"usage", 8},
	{"partial", 2},
	{"scope w/o review", 6},
	{"with review", 4},
	{"staging failure", 4},
	{"adoption", 3},
	{"licence layouts", 4},
	{"signature", 2},
	{"compiler mismatch", 3},
	{"destination changed", 2},
	{"publication failure", 6},
	{"undecided", 4},
	{"signal staging", 5},
	{"mid-copy", 6},
	{"after copies", 6},
	{"retained proposal", 9},
	{"renewal bound", 2},
	{"real proposal", 3},
	{"proposal changed", 3},
	{"Dockerfile changed", 3},
	{"notice identity", 6},
	{"inventory", 5},
	{"policy", 2},
	{"settings classifier", 4},
	{"second compiler", 3},
}

var maintBlockFamily = map[string]string{
	"first adoption":                                     "first adoption",
	"--check touches nothing (G6)":                       "--check",
	"--check against a mutated pin (G6 control)":         "mutated pin",
	"idempotent repeat":                                  "repeat",
	"usage, CI and review refusals":                      "usage",
	"partial state":                                      "partial",
	"scope change without review":                        "scope w/o review",
	"scope change with review":                           "with review",
	"staging failure":                                    "staging failure",
	"adoption restriction":                               "adoption",
	"licence layouts":                                    "licence layouts",
	"signature inventory":                                "signature",
	"compiler mismatch":                                  "compiler mismatch",
	"destination changed during staging":                 "destination changed",
	"publication failure":                                "publication failure",
	"undecided recovery":                                 "undecided",
	"signal during staging":                              "signal staging",
	"signal mid-copy (R13c)":                             "mid-copy",
	"signal after the copies, before the outcome (R13d)": "after copies",
	"retained proposal":                                  "retained proposal",
	"renewal bound to the retained proposal":             "renewal bound",
	"a proposal must be a real retained proposal":        "real proposal",
	"renewal refused when the proposal changed":          "proposal changed",
	"a changed Dockerfile in the proposal":               "Dockerfile changed",
	"same sums: notice identity change":                  "notice identity",
	"same sums: signature inventory change":              "inventory",
	"same sums: policy change":                           "policy",
	"settings classifier":                                "settings classifier",
	"second compiler":                                    "second compiler",
}

type maintSuite struct {
	current        string
	counts         map[string]int
	passed         int
	failures       []string
	notRunFamilies map[string]bool
}

func newMaintSuite() *maintSuite {
	counts := map[string]int{}
	for _, family := range maintFamilies {
		counts[family.name] = 0
	}
	return &maintSuite{current: "the boundary proof", counts: counts, notRunFamilies: map[string]bool{}}
}

func (s *maintSuite) block(name string) {
	family, ok := maintBlockFamily[name]
	if !ok {
		panic("unmapped block " + name)
	}
	s.current = family
	fmt.Println(name)
}

func (s *maintSuite) check(name string, condition bool, detail string) bool {
	s.counts[s.current]++
	if condition {
		s.passed++
		fmt.Printf("  ok   %s\n", name)
		return true
	}
	s.failures = append(s.failures, name)
	line := "  FAIL " + name
	if detail != "" {
		line += " " + detail
	}
	fmt.Println(line)
	return false
}

type alternateFile struct {
	Root    string `json:"root"`
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

func exitStatus(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 1
}

func insideEnvironment(root, binary, goRoot string, forged bool, updates map[string]string, remove ...string) []string {
	values := map[string]string{
		insideVariable:       "1",
		insideRootVariable:   root,
		insideBinaryVariable: binary,
		insideGoRootVariable: goRoot,
	}
	for key, value := range updates {
		values[key] = value
	}
	if forged {
		values[goplsfixture.SandboxedEnv] = "1"
	}
	return goplsfixture.MergeEnv(values, remove...)
}

func supervise(goRoot string) int {
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	root, err := goplsfixture.TempDir("gopls-closure-maintenance-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	pinDir := filepath.Join(root, "pin")
	binary, err := goplsfixture.BuildFixtureWriter(goRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	if err := goplsfixture.WritePinDirectory(pinDir, binary); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	if err := goplsfixture.RecordSupervisor(root); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: %v\n", err)
		return 1
	}
	alternate := secondGoRoot(goplsfixture.PinnedGo)
	alternateJSON, _ := json.Marshal(alternateFile(alternate))
	_ = os.WriteFile(filepath.Join(root, secondGoFile), append(alternateJSON, '\n'), 0o644)
	tools := goplsfixture.ResolvedWriterTools(goplsfixture.WriterPath(goRoot, pinDir))
	toolsJSON, _ := json.Marshal(tools)
	_ = os.WriteFile(filepath.Join(root, goplsfixture.WriterToolsFile), append(toolsJSON, '\n'), 0o644)
	unlisted := goplsfixture.ResolveUnlistedBinary(tools)
	unlistedJSON, _ := json.Marshal(map[string]any{"path": unlisted})
	_ = os.WriteFile(filepath.Join(root, goplsfixture.UnlistedFile), append(unlistedJSON, '\n'), 0o644)

	// A forged marker must not buy confinement: the --inside path must refuse.
	forgedEnv := insideEnvironment(root, filepath.Join(pinDir, pinName), goRoot, true, nil,
		"FIXTURE_EXEC_RESTRICTED")
	probe, probeErr := goplsfixture.Run([]string{os.Args[0]},
		goplsfixture.Options{Env: forgedEnv, Timeout: 300 * time.Second})
	if probeErr != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: forged probe: %v\n", probeErr)
		return 1
	}
	forgedText := fmt.Sprintf("%d\n%s\n%s\n", probe.Status,
		strings.TrimSpace(probe.Stdout), strings.TrimSpace(probe.Stderr))
	_ = os.WriteFile(filepath.Join(root, forgedMarkerFiles[0]), []byte(forgedText), 0o644)

	// Containment controls where an unrelated process can be reached.
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		sleepPath = "/bin/sh"
	}
	bystander, err := goplsfixture.Start([]string{sleepPath, "30"},
		goplsfixture.Options{Setsid: true, Timeout: 60 * time.Second})
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: cannot start the bystander: %v\n", err)
		return 1
	}
	outside := goplsfixture.SignalInSession(os.Getpid(), strconv.Itoa(bystander.Pid()))
	aliveAfter := bystander.Running()
	malformed := goplsfixture.SignalInSession(os.Getpid(), "not-a-pid")
	_ = bystander.Signal(syscall.SIGTERM)
	_, _ = bystander.Wait(30 * time.Second)
	aliveText := "dead"
	if aliveAfter {
		aliveText = "alive"
	}
	_ = os.WriteFile(filepath.Join(root, forgedMarkerFiles[1]),
		[]byte(strings.Join([]string{outside, aliveText, malformed}, "\n")+"\n"), 0o644)

	windowJSON, _ := json.Marshal(signalWindowCheck(root))
	_ = os.WriteFile(filepath.Join(root, signalWindowFile), append(windowJSON, '\n'), 0o644)
	tmpdirJSON, _ := json.Marshal(tmpdirGuardCheck(root, goRoot, pinDir))
	_ = os.WriteFile(filepath.Join(root, tmpdirGuardFile), append(tmpdirJSON, '\n'), 0o644)
	secondPassJSON, _ := json.Marshal(secondPassCheck(root))
	_ = os.WriteFile(filepath.Join(root, secondPassFile), append(secondPassJSON, '\n'), 0o644)

	// The genuine run: the suite child is a session leader so the supervisor can
	// signal only processes in a session it created.
	childEnv := insideEnvironment(root, filepath.Join(pinDir, pinName), goRoot, false, nil,
		goplsfixture.SandboxedEnv, "FIXTURE_EXEC_RESTRICTED")
	cmd := exec.Command(os.Args[0])
	cmd.Env = childEnv
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-maintenance: cannot start the inside run: %v\n", err)
		return 1
	}
	_ = repoRoot
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return exitStatus(err)
		default:
			if _, statErr := os.Stat(filepath.Join(root, goplsfixture.SignalRequest)); statErr == nil {
				verdict := goplsfixture.ConsumeRequest(root, cmd.Process.Pid)
				_ = os.WriteFile(filepath.Join(root, goplsfixture.SignalResult),
					[]byte(verdict+"\n"), 0o644)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func signalWindowCheck(root string) map[string]any {
	scratch := filepath.Join(root, "signal-window")
	_ = os.MkdirAll(scratch, 0o755)
	document := fmt.Sprintf("%d\n", goplsfixture.UnreachablePid)
	half := len(document) / 2
	observed := map[string]any{}
	for _, label := range []string{"document", "request"} {
		leg := filepath.Join(scratch, label)
		_ = os.MkdirAll(leg, 0o755)
		path := filepath.Join(leg, goplsfixture.SignalRequest)
		created := make(chan struct{})
		writerDone := make(chan struct{})
		go func(path, document string, half int) {
			defer close(writerDone)
			file, err := os.Create(path)
			if err != nil {
				close(created)
				return
			}
			_ = file.Sync()
			close(created)
			for _, piece := range []string{document[:half], document[half:]} {
				time.Sleep(observationPause)
				_, _ = file.WriteString(piece)
				_ = file.Sync()
			}
			_ = file.Close()
		}(path, document, half)
		<-created
		if label == "document" {
			value, ok := goplsfixture.AwaitLine(path, goplsfixture.ChannelBound)
			if ok || value == "" {
				observed[label] = value
			}
		} else {
			observed[label] = goplsfixture.ConsumeRequest(leg, os.Getpid())
		}
		<-writerDone
	}
	expected := goplsfixture.SignalInSession(os.Getpid(), strings.TrimSpace(document))
	if strings.HasPrefix(expected, goplsfixture.MalformedReq) {
		panic(fmt.Sprintf("the complete document %q is refused as malformed", strings.TrimSpace(document)))
	}
	return map[string]any{
		"document": observed["document"], "document_expected": strings.TrimSpace(document),
		"request": observed["request"], "request_expected": expected,
		"pause": observationPause.Seconds(),
	}
}

func tmpdirGuardCheck(root, goRoot, pinDir string) map[string]any {
	guardTree, err := goplsfixture.Repository(filepath.Join(root, "repo-tmpdir-guard"),
		goplsfixture.PinnedGo, "v0.0.1", nil)
	if err != nil {
		panic(err)
	}
	inside := filepath.Join(guardTree, "tmp")
	_ = os.MkdirAll(inside, 0o755)
	children := filepath.Join(guardTree, "children.log")
	env := goplsfixture.MergeEnv(map[string]string{
		"PATH": goplsfixture.WriterPath(goRoot, pinDir), "TMPDIR": inside,
		childrenVariable: children,
	}, "GITHUB_ACTIONS")
	result, runErr := goplsfixture.Run([]string{"/bin/bash", filepath.Join(guardTree, goplsfixture.Writer), "v0.0.1"},
		goplsfixture.Options{Dir: guardTree, Env: env, Timeout: 300 * time.Second})
	if runErr != nil {
		return map[string]any{"exit": nil, "refused": false, "reached_guard": false,
			"no_child": false, "no_work": false, "no_publish": false, "detail": "timeout"}
	}
	logged := ""
	if body, err := os.ReadFile(children); err == nil {
		logged = string(body)
	}
	entries, _ := os.ReadDir(inside)
	_, dataErr := os.Stat(filepath.Join(guardTree, goplsfixture.Data))
	detail := result.Stderr
	if len(detail) > 300 {
		detail = detail[len(detail)-300:]
	}
	refused := result.Status == 1 && strings.Contains(result.Stderr, "refusing to work inside the repository")
	return map[string]any{
		"exit":          result.Status,
		"refused":       refused,
		"reached_guard": !strings.Contains(result.Stderr, "GitHub Actions"),
		"no_child":      strings.TrimSpace(logged) == "",
		"no_work":       len(entries) == 0,
		"no_publish":    os.IsNotExist(dataErr),
		"detail":        detail,
	}
}

func retainedProposals() map[string]bool {
	found := map[string]bool{}
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "gopls-closure-proposal.*"))
	for _, match := range matches {
		found[match] = true
	}
	return found
}

func recoveryMaterial() map[string]bool {
	found := map[string]bool{}
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "upgrade-gopls.*"))
	for _, match := range matches {
		found[match] = true
	}
	return found
}

var retainedRE = regexp.MustCompile(`proposal retained at (\S+)`)

func retainedProposal(result goplsfixture.Result) string {
	match := retainedRE.FindStringSubmatch(result.Stdout + result.Stderr)
	if len(match) != 2 {
		return ""
	}
	info, err := os.Stat(match[1])
	if err != nil || !info.IsDir() {
		return ""
	}
	return match[1]
}

type snapEntry struct {
	mtime  int64
	digest string
}

func snapshot(directory string) map[string]snapEntry {
	found := map[string]snapEntry{}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return found
	}
	var paths []string
	_ = filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if entry.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)
	for _, path := range paths {
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		found[filepath.ToSlash(relative)] = snapEntry{info.ModTime().UnixNano(), goplsfixture.SHA256Hex(body)}
	}
	return found
}

func digests(directory string) map[string]string {
	found := map[string]string{}
	for name, entry := range snapshot(directory) {
		found[name] = entry.digest
	}
	return found
}

func reNotice(directory string) {
	path := filepath.Join(directory, "THIRD_PARTY_LICENSES")
	raw, err := os.ReadFile(path)
	goplsfixture.Must(err)
	header, notices, err := goplsfixture.ReadNotices(raw)
	goplsfixture.Must(err)
	replacedBody := []byte{}
	found := false
	for index := range notices {
		if notices[index].Path == "example.test/dep" && notices[index].Name == "LICENSE" {
			notices[index].Body = append(append([]byte{}, notices[index].Body...),
				[]byte("An additional notice reviewed by the fixture.\n")...)
			replacedBody = notices[index].Body
			found = true
		}
	}
	if !found {
		panic("the fixture notice to change was not found")
	}
	rendered := goplsfixture.FrameNotices(header, notices)
	goplsfixture.Must(os.WriteFile(path, rendered, 0o644))
	pin := goplsfixture.ReadPinDocument(directory)
	files := goplsfixture.AsObject(pin["files"])
	files["THIRD_PARTY_LICENSES"] = goplsfixture.SHA256Hex(rendered)
	for _, item := range goplsfixture.AsArray(pin["modules"]) {
		module := goplsfixture.AsObject(item)
		if module["path"] != "example.test/dep" {
			continue
		}
		for _, license := range goplsfixture.AsArray(module["licenses"]) {
			entry := goplsfixture.AsObject(license)
			if entry["name"] == "LICENSE" {
				entry["sha256"] = goplsfixture.SHA256Hex(replacedBody)
			}
		}
	}
	goplsfixture.WritePinDocument(directory, pin)
}

func addInventoryRecord(directory string) []any {
	pin := goplsfixture.ReadPinDocument(directory)
	auth := goplsfixture.AsObject(pin["authentication"])
	inventory := goplsfixture.AsArray(auth["known_vcs_signatures"])
	original := append([]any{}, inventory...)
	extra := map[string]any{
		"path": "example.test/dep", "version": "v1.0.0",
		"repository": "https://example.test/dep", "ref": "refs/tags/v1.0.0",
		"tag_object": strings.Repeat("0", 40), "commit": strings.Repeat("1", 40),
		"signed_object": "tag", "format": "ssh", "verified": false,
	}
	auth["known_vcs_signatures"] = append(inventory, extra)
	goplsfixture.WritePinDocument(directory, pin)
	return original
}

func revisePolicy(directory string) {
	pin := goplsfixture.ReadPinDocument(directory)
	goplsfixture.AsObject(pin["authentication"])["vcs_signature_policy"] =
		"inventoried-not-used-for-module-content-v2"
	goplsfixture.WritePinDocument(directory, pin)
}

func makeTree(root string) string {
	tree, err := goplsfixture.Repository(root, goplsfixture.PinnedGo, "v0.0.1", nil)
	if err != nil {
		panic(err)
	}
	return tree
}

func fixtureEnvironment(fixtureRoot *goplsfixture.Fixture, treeRoot, pinDir string, extra map[string]string) []string {
	return goplsfixture.Environment(treeRoot, fixtureRoot.GoRoot, fixtureRoot.Proxy.URL(),
		goplsfixture.PinnedGo, pinDir, extra)
}

func runWriter(fixtureRoot *goplsfixture.Fixture, treeRoot, pinDir string, arguments []string,
	extra map[string]string, timeout time.Duration) goplsfixture.Result {
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	argv := append([]string{"/bin/bash", filepath.Join(treeRoot, goplsfixture.Writer)}, arguments...)
	result, err := goplsfixture.Run(argv, goplsfixture.Options{
		Dir: treeRoot, Env: fixtureEnvironment(fixtureRoot, treeRoot, pinDir, extra), Timeout: timeout})
	if err != nil {
		panic(err)
	}
	return result
}

func writerCheck(fixtureRoot *goplsfixture.Fixture, treeRoot, pinDir string, extra map[string]string) goplsfixture.Result {
	return runWriter(fixtureRoot, treeRoot, pinDir, []string{"--check"}, extra, 0)
}

func startWriter(fixtureRoot *goplsfixture.Fixture, treeRoot, pinDir string, arguments []string,
	label string, extra map[string]string) *goplsfixture.Process {
	_ = label
	argv := append([]string{"/bin/bash", filepath.Join(treeRoot, goplsfixture.Writer)}, arguments...)
	process, err := goplsfixture.Start(argv, goplsfixture.Options{
		Dir: treeRoot, Env: fixtureEnvironment(fixtureRoot, treeRoot, pinDir, extra), Timeout: 600 * time.Second})
	if err != nil {
		panic(err)
	}
	return process
}

func awaitOutput(process *goplsfixture.Process, needle string, bound time.Duration) bool {
	if bound <= 0 {
		bound = 300 * time.Second
	}
	giveUp := time.Now().Add(bound)
	for time.Now().Before(giveUp) {
		if strings.Contains(process.Stderr(), needle) {
			return true
		}
		if !process.Running() {
			return strings.Contains(process.Stderr(), needle)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func finished(process *goplsfixture.Process, timeout time.Duration) (goplsfixture.Result, bool) {
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	return process.Wait(timeout)
}

func copyTree(source, destination string) {
	entries, err := os.ReadDir(source)
	if err != nil {
		panic(err)
	}
	goplsfixture.Must(os.MkdirAll(destination, 0o755))
	for _, entry := range entries {
		src := filepath.Join(source, entry.Name())
		dst := filepath.Join(destination, entry.Name())
		if entry.IsDir() {
			copyTree(src, dst)
			continue
		}
		body, err := os.ReadFile(src)
		goplsfixture.Must(err)
		goplsfixture.Must(os.WriteFile(dst, body, 0o644))
	}
}

func TestMain(m *testing.M) {
	if os.Getenv(insideVariable) == "1" {
		os.Exit(runInside())
	}
	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		filtered = selected.Value.String() != "" && selected.Value.String() != ".*"
	}
	if filtered && os.Getenv(partialAcknowledgement) != "1" {
		fmt.Fprintf(os.Stderr,
			"goplsmaintenance: -run selected a subset, so the case floor was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			partialAcknowledgement)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func (s *maintSuite) testBoundaryProof(root, pinDir string, inventory []string, proof goplsfixture.Proof,
	alternate *string) {
	s.check("the boundary is demonstrated from inside it, not assumed from a marker",
		proof.Proven, proof.Detail)
	s.check("a copied allowed binary cannot be executed from writable scratch",
		proof.AllowedCopy == "denied", proof.AllowedCopy)
	s.check("a copied unlisted executable cannot be executed either",
		proof.UnlistedCopy == "denied", proof.UnlistedCopy)
	s.check("the off-host network leg is supplementary to the executable-denial proof",
		proof.OffHost == "os-denied" || proof.OffHost == "timed-out", proof.OffHost)
	controlsBody, _ := os.ReadFile(filepath.Join(root, forgedMarkerFiles[1]))
	controls := strings.Split(strings.TrimRight(string(controlsBody), "\n"), "\n")
	controlOK := len(controls) >= 3
	s.check("the supervisor refuses a pid outside the session it owns",
		controlOK && strings.HasPrefix(controls[0], "refused"), strings.Join(controls, " / "))
	s.check("the refused pid was not signalled", controlOK && controls[1] == "alive",
		strings.Join(controls, " / "))
	s.check("the supervisor refuses a malformed signal request",
		controlOK && strings.HasPrefix(controls[2], "refused"), strings.Join(controls, " / "))
	windowBody, _ := os.ReadFile(filepath.Join(root, signalWindowFile))
	window := goplsfixture.AsObject(goplsfixture.DecodeJSON(windowBody))
	s.check("the signal reader returns the whole document, not the prefix it observed",
		window["document"] == window["document_expected"],
		fmt.Sprintf("(%q for %q across a %vs pause mid-write)", window["document"],
			window["document_expected"], window["pause"]))
	s.check("a request observed mid-document is answered, not refused as malformed",
		window["request"] == window["request_expected"],
		fmt.Sprintf("(%q for %q)", window["request"], window["request_expected"]))
	forgedBody, _ := os.ReadFile(filepath.Join(root, forgedMarkerFiles[0]))
	forged := strings.Split(strings.TrimRight(string(forgedBody), "\n"), "\n")
	joined := strings.Join(forged[minInt(1, len(forged)):], "\n")
	s.check("a forged sandbox marker does not buy confinement (the --inside path refuses)",
		len(forged) >= 3 && strings.TrimSpace(forged[0]) != "0" &&
			strings.Contains(joined, "ISOLATION-UNAVAILABLE") &&
			strings.Contains(joined, "forged marker"), strings.Join(forged, " / "))
	secondBody, _ := os.ReadFile(filepath.Join(root, secondPassFile))
	secondPass := goplsfixture.AsObject(goplsfixture.DecodeJSON(secondBody))
	forgedPass := goplsfixture.AsObject(secondPass["forged"])
	genuinePass := goplsfixture.AsObject(secondPass["genuine"])
	forgedRefusal := fmt.Sprint(forgedPass["refusal"])
	s.check("a marker holding the supervisor network namespace is refused before a second pass",
		forgedPass["entered"] == false && strings.Contains(forgedRefusal, "forged marker") &&
			fmt.Sprint(forgedPass["second_passes"]) == "0", string(jsonMust(forgedPass)))
	s.check("a marker holding a different network namespace reaches the second pass",
		genuinePass["entered"] == true && fmt.Sprint(genuinePass["second_passes"]) == "1",
		string(jsonMust(genuinePass)))
	tmpdirBody, _ := os.ReadFile(filepath.Join(root, tmpdirGuardFile))
	tmpdir := goplsfixture.AsObject(goplsfixture.DecodeJSON(tmpdirBody))
	detail := fmt.Sprint(tmpdir["detail"])
	s.check("a TMPDIR inside the repository is refused", tmpdir["refused"] == true, detail)
	s.check("the TMPDIR probe observed the guard, not the CI refusal", tmpdir["reached_guard"] == true, detail)
	s.check("the refused TMPDIR started no child", tmpdir["no_child"] == true, detail)
	s.check("the refused TMPDIR created no work directory and published nothing",
		tmpdir["no_work"] == true && tmpdir["no_publish"] == true, detail)
	basenames := map[string]bool{}
	for _, path := range inventory {
		basenames[filepath.Base(path)] = true
	}
	pinBinary := filepath.Join(pinDir, pinName)
	if resolved, err := filepath.EvalSymlinks(pinBinary); err == nil {
		pinBinary = resolved
	}
	foundPin := false
	for _, path := range inventory {
		if path == pinBinary {
			foundPin = true
		}
	}
	s.check("the writer-child inventory is explicit and non-empty",
		basenames["bash"] && foundPin && len(inventory) > 20,
		fmt.Sprintf("(%d entries)", len(inventory)))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestGoplsClosureMaintenance(t *testing.T) {
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	goRoot, err := goplsfixture.GoRoot(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	status := supervise(goRoot)
	if status != 0 {
		t.Fatalf("gopls-closure-maintenance: suite exited %d", status)
	}
}

var _ = reflect.DeepEqual
var _ = runtime.GOOS
