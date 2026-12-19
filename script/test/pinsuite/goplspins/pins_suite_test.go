package goplspins

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

const partialRunAcknowledgement = "AGENT_VM_GOPLS_PINS_ALLOW_PARTIAL_RUN"

type pinsContext struct {
	repoRoot      string
	goRoot        string
	helper        string
	fixtureHelper string
	fixtureWriter string
	root          string
	witnesses     Witnesses
}

var pinsCtx pinsContext

type pinsSuite struct {
	t             *testing.T
	current       string
	counts        map[string]int
	passed        int
	failures      []string
	notRunList    []string
	verdictAccept int
	verdictRefuse int
}

var pinsFamilies = []struct {
	name  string
	floor int
}{
	{"reader on synthetic records", 44},
	{"exact-tree predicate", 8},
	{"stager", 11},
	{"go install", 34},
	{"installer environment and dependencies", 11},
	{"installed state", 33},
	{"scratch", 2},
}

var blockFamily = map[string]string{
	"check: independently authored records through the shipped reader":              "reader on synthetic records",
	"publication: the exact published tree":                                         "exact-tree predicate",
	"stager: the shipped stager produces a verifiable synthetic candidate":          "stager",
	"go install: one real build per Linux target":                                   "go install",
	"go install: the checksum layer, not the checker, stops replaced content":       "go install",
	"go install: a missing sum is refused before any request":                       "go install",
	"go install: a wrong compiler is refused before the first request":              "go install",
	"go install: the cache notices must equal the committed evidence":               "go install",
	"go install: a late failure withdraws every owned path, and the retry succeeds": "go install",
	"go install: the shipped build carries none of the fixture grammar":             "go install",
	"environment: a hostile ambient environment cannot reach the build":             "installer environment and dependencies",
	"dependency directives: a dependency cannot replace or retoolchain the build":   "installer environment and dependencies",
	"negative: a dependency go directive newer than the compiler is refused by Go":  "installer environment and dependencies",
	"verify-installed: the reader on both Linux targets":                            "installed state",
	"verify-installed: the installed bytes are proved, not assumed":                 "installed state",
	"verify-installed: the build info is read, not authenticated":                   "installed state",
	"verify-installed: the candidate is never executed":                             "installed state",
	"verify-installed: a valid Go binary with the wrong selection is refused":       "installed state",
	"scratch: a read-only tree is removed, not leaked":                              "scratch",
}

func newPinsSuite(t *testing.T) *pinsSuite {
	counts := map[string]int{}
	for _, family := range pinsFamilies {
		counts[family.name] = 0
	}
	return &pinsSuite{t: t, counts: counts}
}

func (s *pinsSuite) block(name string) {
	family, ok := blockFamily[name]
	if !ok {
		s.t.Fatalf("unmapped block %q", name)
	}
	s.current = family
	fmt.Println(name)
}

func (s *pinsSuite) check(name string, condition bool, detail string) bool {
	s.counts[s.current]++
	if condition {
		s.passed++
		fmt.Printf("  ok   %s\n", name)
		return true
	}
	s.failures = append(s.failures, name)
	line := fmt.Sprintf("  FAIL %s", name)
	if detail != "" {
		line += " " + detail
	}
	fmt.Println(line)
	return false
}

func (s *pinsSuite) helperRun(helper string, argv ...string) goplsfixture.Result {
	command := append([]string{helper}, argv...)
	result, err := goplsfixture.Run(command, goplsfixture.Options{Dir: pinsCtx.repoRoot, Timeout: 30 * time.Minute})
	if err != nil {
		s.t.Fatalf("cannot run %v: %v", command, err)
	}
	if len(argv) > 0 && (argv[0] == "check" || argv[0] == "verify-installed" || argv[0] == "install") {
		if result.Status == 0 {
			s.verdictAccept++
		} else {
			s.verdictRefuse++
		}
	}
	return result
}

func (s *pinsSuite) helperRunEnv(helper string, updates map[string]string, argv ...string) goplsfixture.Result {
	command := append([]string{helper}, argv...)
	result, err := goplsfixture.Run(command, goplsfixture.Options{
		Dir: pinsCtx.repoRoot, Env: goplsfixture.MergeEnv(updates), Timeout: 30 * time.Minute})
	if err != nil {
		s.t.Fatalf("cannot run %v: %v", command, err)
	}
	if len(argv) > 0 && (argv[0] == "check" || argv[0] == "verify-installed" || argv[0] == "install") {
		if result.Status == 0 {
			s.verdictAccept++
		} else {
			s.verdictRefuse++
		}
	}
	return result
}

type Witnesses struct {
	Directory    string
	RecordRoot   string
	DocumentRoot string
	SetuidBinary string
	SetuidTree   string
	Candidate    string
}

func (w Witnesses) Executables() []string {
	return []string{
		filepath.Join(w.RecordRoot, "bin", "go"),
		filepath.Join(w.DocumentRoot, "bin", "go"),
		w.Candidate,
	}
}

func (w Witnesses) Record() string { return filepath.Join(w.RecordRoot, "record") }

func (w Witnesses) Argv() []string {
	body, err := os.ReadFile(w.Record())
	if err != nil {
		return []string{}
	}
	lines := []string{}
	for _, line := range strings.Split(string(body), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (w Witnesses) Clear() {
	_ = os.WriteFile(w.Record(), []byte{}, 0o644)
}

func (w Witnesses) Answer(document any) {
	value := ""
	switch typed := document.(type) {
	case string:
		value = typed
	case []byte:
		value = string(typed)
	default:
		encoded, err := json.Marshal(typed)
		must(err)
		value = string(encoded)
	}
	_ = os.WriteFile(filepath.Join(w.DocumentRoot, "document"), []byte(value), 0o644)
}

const shimSource = `package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(9)
	}
	root := filepath.Dir(filepath.Dir(exe))
	if record, err := os.OpenFile(filepath.Join(root, "record"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(record, strings.Join(os.Args[1:], " "))
		record.Close()
	}
	argv := os.Args[1:]
	switch {
	case len(argv) == 2 && argv[0] == "env" && argv[1] == "GOVERSION":
		fmt.Println("go1.27.3")
	case len(argv) == 2 && argv[0] == "env" && argv[1] == "GOROOT":
		fmt.Println(root)
	case len(argv) == 4 && argv[0] == "version" && argv[1] == "-m" && argv[2] == "-json":
		if forward, err := os.ReadFile(filepath.Join(root, "forward")); err == nil &&
			len(forward) > 0 {
			invocation := append([]string{strings.TrimSpace(string(forward))}, argv...)
			if err := syscall.Exec(invocation[0], invocation, os.Environ()); err != nil {
				os.Exit(9)
			}
		}
		document, err := os.ReadFile(filepath.Join(root, "document"))
		if err != nil {
			os.Exit(9)
		}
		os.Stdout.Write(document)
	default:
		fmt.Fprintf(os.Stderr, "the review forbids this command: %q\n", argv)
		os.Exit(9)
	}
}
`

const markerSource = `package main

import (
	"os"
	"path/filepath"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	_ = os.WriteFile(filepath.Join(filepath.Dir(exe), "executed"), []byte("executed\n"),
		0o644)
}
`

func compileGo(directory, name, source, realGo string) string {
	path := filepath.Join(directory, name+".go")
	must(os.WriteFile(path, []byte(source), 0o644))
	binary := filepath.Join(directory, name)
	env := goplsfixture.MergeEnv(map[string]string{
		"GOTOOLCHAIN": "local", "GOFLAGS": "", "GOPROXY": "off"})
	result, err := goplsfixture.Run([]string{realGo, "build", "-trimpath", "-buildvcs=false",
		"-o", binary, path}, goplsfixture.Options{Dir: directory, Env: env, Timeout: 10 * time.Minute})
	if err != nil || result.Status != 0 {
		panic(fmt.Sprintf("cannot compile %s: %v\n%s%s", name, err, result.Stdout, result.Stderr))
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		panic(fmt.Sprintf("cannot compile %s: no binary", name))
	}
	return binary
}

func prepareWitnesses(directory, realGo string) Witnesses {
	resolved, err := filepath.EvalSymlinks(directory)
	if err == nil {
		directory = resolved
	}
	must(os.MkdirAll(directory, 0o755))
	shim := compileGo(directory, "go-shim", shimSource, realGo)
	recordRoot := filepath.Join(directory, "record")
	documentRoot := filepath.Join(directory, "document")
	for _, root := range []string{recordRoot, documentRoot} {
		must(os.MkdirAll(filepath.Join(root, "bin"), 0o755))
		body, err := os.ReadFile(shim)
		must(err)
		must(os.WriteFile(filepath.Join(root, "bin", "go"), body, 0o755))
		must(os.Chmod(filepath.Join(root, "bin", "go"), 0o755))
		must(os.WriteFile(filepath.Join(root, "record"), []byte{}, 0o644))
		must(os.WriteFile(filepath.Join(root, "document"), []byte{}, 0o644))
	}
	must(os.WriteFile(filepath.Join(recordRoot, "forward"), []byte(realGo), 0o644))
	must(os.MkdirAll(filepath.Join(directory, "candidate"), 0o755))
	markerBinary := compileGo(directory, "marker-candidate", markerSource, realGo)
	candidate := filepath.Join(directory, "candidate", "gopls")
	markerBody, err := os.ReadFile(markerBinary)
	must(err)
	must(os.WriteFile(candidate, markerBody, 0o755))
	must(os.Chmod(candidate, 0o755))
	must(os.MkdirAll(filepath.Join(directory, "setuid"), 0o755))
	setuidBinary := filepath.Join(directory, "setuid", "gopls")
	must(os.WriteFile(setuidBinary, []byte("\x7fELF placeholder\n"), 0o755))
	must(os.Chmod(setuidBinary, 0o755|os.ModeSetuid))
	info, err := os.Lstat(setuidBinary)
	must(err)
	if info.Mode()&os.ModeSetuid == 0 {
		panic("gopls-closure-pins: the host will not keep a setuid bit, so the special-bit witness cannot be produced")
	}
	setuidTree := filepath.Join(directory, "setuid-tree")
	for _, sub := range []string{"bin", "share/gopls"} {
		must(os.MkdirAll(filepath.Join(setuidTree, sub), 0o755))
	}
	must(os.WriteFile(filepath.Join(setuidTree, "bin", "gopls"), []byte("\x7fELF control\n"), 0o755))
	must(os.WriteFile(filepath.Join(setuidTree, "share", "gopls", licenseFile), []byte("notice\n"), 0o644))
	for _, created := range []string{setuidTree, filepath.Join(setuidTree, "bin"),
		filepath.Join(setuidTree, "share"), filepath.Join(setuidTree, "share", "gopls")} {
		must(os.Chmod(created, os.FileMode(goplsfixture.DirectoryMode())))
	}
	must(os.Chmod(filepath.Join(setuidTree, "bin", "gopls"), 0o755|os.ModeSetuid))
	must(os.Chmod(filepath.Join(setuidTree, "share", "gopls", licenseFile), 0o644))
	return Witnesses{
		Directory: directory, RecordRoot: recordRoot, DocumentRoot: documentRoot,
		SetuidBinary: setuidBinary, SetuidTree: setuidTree, Candidate: candidate,
	}
}

func buildGoDevHelper(repoRoot string, fixture bool) string {
	argv := []string{"bash", filepath.Join(repoRoot, "script", "build", "example-helper.sh"),
		"go-dev", "--root", repoRoot, "--os", goplsfixture.HostOS()}
	if fixture {
		argv = append(argv, "--fixture")
	}
	result, err := goplsfixture.Run(argv, goplsfixture.Options{Dir: repoRoot, Timeout: 30 * time.Minute})
	if err != nil || result.Status != 0 {
		panic(fmt.Sprintf("gopls-closure-pins: cannot build the go-dev helper:\n%s%s", result.Stdout, result.Stderr))
	}
	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	binary := lines[len(lines)-1]
	if !filepath.IsAbs(binary) {
		panic(fmt.Sprintf("gopls-closure-pins: the helper build printed %s, which is not absolute", binary))
	}
	info, err := os.Stat(binary)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		panic(fmt.Sprintf("gopls-closure-pins: the helper build printed %s, which is not an absolute executable", binary))
	}
	return binary
}

func preparePins() error {
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		return err
	}
	goRoot, err := goplsfixture.GoRoot(repoRoot)
	if err != nil {
		return err
	}
	helper := buildGoDevHelper(repoRoot, false)
	fixtureHelper := buildGoDevHelper(repoRoot, true)
	fixtureWriter, err := goplsfixture.BuildFixtureWriter(goRoot)
	if err != nil {
		return err
	}
	root, err := goplsfixture.TempDir("gopls-closure-pins-")
	if err != nil {
		return err
	}
	witnesses := prepareWitnesses(filepath.Join(root, "witnesses"), filepath.Join(goRoot, "bin", "go"))
	_ = os.Setenv("GO_DEV_HELPER", helper)
	_ = os.Setenv("GO_DEV_HELPER_FIXTURE", fixtureHelper)
	_ = os.Setenv("GO_DEV_FIXTURE_WRITER", fixtureWriter)
	_ = os.Setenv("GO_DEV_PINS_ROOT", root)
	_ = os.Setenv("GO_DEV_WITNESSES", strings.Join([]string{
		witnesses.Directory, witnesses.RecordRoot, witnesses.DocumentRoot,
		witnesses.SetuidBinary, witnesses.SetuidTree, witnesses.Candidate,
	}, string(os.PathListSeparator)))

	self, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	executables := append([]string{}, goplsfixture.GoExecutables(goRoot)...)
	executables = append(executables, helper, fixtureHelper, fixtureWriter, self)
	executables = append(executables, witnesses.Executables()...)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	writable := []string{os.TempDir(), "/tmp", "/private/tmp"}
	readable := []string{repoRoot, goRoot, cwd}
	allow, err := goplsfixture.AllowanceFrom(executables, writable, nil, readable)
	if err != nil {
		return &goplsfixture.Refusal{Reason: err.Error()}
	}
	return goplsfixture.Reexec(root, allow, goplsfixture.SandboxedEnv, "", nil)
}

func loadPreparedPins() error {
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		return err
	}
	goRoot, err := goplsfixture.GoRoot(repoRoot)
	if err != nil {
		return err
	}
	helper := os.Getenv("GO_DEV_HELPER")
	fixtureHelper := os.Getenv("GO_DEV_HELPER_FIXTURE")
	fixtureWriter := os.Getenv("GO_DEV_FIXTURE_WRITER")
	root := os.Getenv("GO_DEV_PINS_ROOT")
	witnessParts := strings.Split(os.Getenv("GO_DEV_WITNESSES"), string(os.PathListSeparator))
	if len(witnessParts) != 6 {
		return fmt.Errorf("the sandboxed pass is missing its witnesses")
	}
	witnesses := Witnesses{
		Directory: witnessParts[0], RecordRoot: witnessParts[1], DocumentRoot: witnessParts[2],
		SetuidBinary: witnessParts[3], SetuidTree: witnessParts[4], Candidate: witnessParts[5],
	}
	checkFile := func(path string) error {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("the sandboxed pass is missing %s", path)
		}
		return nil
	}
	for _, path := range []string{helper, fixtureHelper, fixtureWriter, witnesses.SetuidBinary} {
		if err := checkFile(path); err != nil {
			return err
		}
	}
	if info, err := os.Stat(witnesses.SetuidTree); err != nil || !info.IsDir() {
		return fmt.Errorf("the sandboxed pass is missing its setuid tree")
	}
	pinsCtx = pinsContext{
		repoRoot: repoRoot, goRoot: goRoot, helper: helper, fixtureHelper: fixtureHelper,
		fixtureWriter: fixtureWriter, root: root, witnesses: witnesses,
	}
	return nil
}

func TestMain(m *testing.M) {
	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		filtered = selected.Value.String() != "" && selected.Value.String() != ".*"
	}
	if filtered && os.Getenv(partialRunAcknowledgement) != "1" {
		fmt.Fprintf(os.Stderr,
			"goplspins: -run selected a subset, so the case floor was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			partialRunAcknowledgement)
		os.Exit(1)
	}
	if os.Getenv(goplsfixture.SandboxedEnv) != "1" {
		fmt.Println(goplsfixture.FrozenLine)
		if err := preparePins(); err != nil {
			if refusal, ok := err.(*goplsfixture.Refusal); ok {
				fmt.Fprintf(os.Stderr, "ISOLATION-UNAVAILABLE: %s\n", refusal.Reason)
				os.Exit(3)
			}
			fmt.Fprintf(os.Stderr, "gopls-closure-pins: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if err := loadPreparedPins(); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-closure-pins: %v\n", err)
		os.Exit(1)
	}
	if filtered {
		fmt.Printf("goplspins: -run selected a subset, so the case floor was not measured\n")
	}
	os.Exit(m.Run())
}

var _ = syscall.Geteuid
