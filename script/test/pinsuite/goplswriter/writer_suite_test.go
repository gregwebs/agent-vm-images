package goplswriter

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	insideVariable         = "GOPLS_WRITER_INSIDE"
	insideRootVariable     = "GOPLS_WRITER_ROOT"
	insideWorkVariable     = "GOPLS_WRITER_WORK"
	insideBinVariable      = "GOPLS_WRITER_BINARY"
	insideGoRootVariable   = "GOPLS_WRITER_GO_ROOT"
	partialAcknowledgement = "AGENT_VM_GOPLS_WRITER_ALLOW_PARTIAL_RUN"
	signalRequest          = goplsfixture.SignalRequest
	signalResult           = goplsfixture.SignalResult
	probeRequest           = goplsfixture.ProbeRequest
	probeResult            = goplsfixture.ProbeResult
	expectedChecks         = 212
)

type Context struct {
	goRoot         string
	workspace      string
	proxy          *goplsfixture.Proxy
	binary         string
	supervisorRoot string
	launcher       string
	runs           map[string][]*RowRun
	runsOrder      []*RowRun
	scratch        map[string]map[string]any
	comparisons    int
	rowsRun        int
	comparedFiles  int
	childrenLogged int
	copyEntries    int
	suite          *writerSuite
}

func (c *Context) seed(row *Row) *Run {
	root := filepath.Join(c.workspace, "rows", row.name, "go")
	tmpdir := filepath.Join(c.workspace, "rows", row.name, "tmp-go")
	if row.copyFrom != "" {
		source := c.runs[row.copyFrom]
		if len(source) == 0 {
			panic("gopls-writer-parity: " + row.copyFrom + " did not run, so R" + row.name + " cannot start from its result")
		}
		copyTreePreserve(source[len(source)-1].goRun.root, root)
	} else {
		if _, err := goplsfixture.Repository(root, goplsfixture.PinnedGo, "", nil); err != nil {
			panic(err)
		}
	}
	goplsfixture.Must(os.MkdirAll(tmpdir, 0o755))
	return &Run{root: root, tmpdir: tmpdir, extra: map[string]any{}}
}

func copyTreePreserve(source, destination string) {
	entries, err := os.ReadDir(source)
	if err != nil {
		panic(err)
	}
	goplsfixture.Must(os.MkdirAll(destination, 0o755))
	for _, entry := range entries {
		src := filepath.Join(source, entry.Name())
		dst := filepath.Join(destination, entry.Name())
		if entry.IsDir() {
			copyTreePreserve(src, dst)
			continue
		}
		body, err := os.ReadFile(src)
		goplsfixture.Must(err)
		info, _ := entry.Info()
		mode := os.FileMode(0o644)
		if info != nil {
			mode = info.Mode().Perm()
		}
		goplsfixture.Must(os.WriteFile(dst, body, mode))
	}
}

func (c *Context) execute(row *Row, index, total int) {
	progress("row %d/%d R%s %s", index, total, row.name, row.family)
	c.rowsRun++
	c.runRow(row)
}

func (c *Context) runRow(row *Row) {
	seed := c.seed(row)
	failuresBefore := len(c.suite.failures)
	cases := row.cases
	if len(cases) == 0 {
		cases = []*rowCase{{}}
	}
	for _, entry := range cases {
		saved := row.goStatuses
		if entry.goStatus != nil {
			row.goStatuses = []int{*entry.goStatus}
		}
		label := entry.label
		line := "  case R" + row.name
		if label != "" {
			line += "/" + label
		}
		progress("%s", line)
		if entry.prepare != nil {
			entry.prepare(c, row, seed)
		}
		var arguments []string
		if row.argumentsFn != nil {
			arguments = row.argumentsFn(c, entry)
		} else if entry.hasGoArguments {
			arguments = entry.goArguments
		} else {
			arguments = row.arguments
		}
		goRun := c.runGo(row, seed, arguments, label, entry)
		c.comparisons++
		key := "R" + row.name + "/" + label
		reminder := map[string]any{}
		if stored, ok := c.scratch[key]; ok {
			reminder = stored
			delete(c.scratch, key)
		}
		c.record(&RowRun{row: row, label: label, goRun: goRun, reminder: reminder, ctx: c})
		row.goStatuses = saved
	}
	verdict := "ok  "
	if len(c.suite.failures) != failuresBefore {
		verdict = "FAIL"
	}
	progress("  %s R%s  (%d comparisons so far, %d paths compared)", verdict, row.name,
		c.comparisons, c.comparedFiles)
}

func (c *Context) record(run *RowRun) {
	failures := compare(run)
	for _, failure := range failures {
		fmt.Println("    FAIL " + failure)
		head, detail, _ := strings.Cut(failure, " (")
		if detail != "" {
			detail = strings.TrimSuffix(detail, ")")
		}
		c.suite.Check(head, false, detail)
	}
	if len(failures) == 0 {
		c.suite.Check(run.Describe(), true, "")
	}
	run.row.comparedFiles += run.comparedFiles
	c.comparedFiles += run.comparedFiles
	c.runs["R"+run.row.name] = append(c.runs["R"+run.row.name], run)
	c.runsOrder = append(c.runsOrder, run)
}

func (c *Context) tmpdir(row *Row, label string, entry *rowCase) string {
	name := "go-run"
	if label != "" {
		name = "go-" + label
	}
	if entry.goTmpdirInTree != "" {
		path := filepath.Join(c.workspace, "rows", row.name, "go", entry.goTmpdirInTree)
		goplsfixture.Must(os.MkdirAll(path, 0o755))
		return path
	}
	if entry.goTmpdirLiteral != "" {
		return entry.goTmpdirLiteral
	}
	path := filepath.Join(c.workspace, "rows", row.name, "tmp-"+name)
	if row.tmpdirQuote {
		path = filepath.Join(c.workspace, "rows", row.name, "tmp-"+name+`-"quoted"`)
	}
	goplsfixture.RemoveTree(path)
	goplsfixture.Must(os.MkdirAll(path, 0o755))
	return path
}

func (c *Context) tmpdirEntries(path string) map[string]goplsfixture.Entry {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return map[string]goplsfixture.Entry{}
	}
	return goplsfixture.DeclaredTmpdir(path, scratchPrefixes)
}

func (c *Context) saveStream(row *Row, side, stem, stdout, stderr string) string {
	directory := filepath.Join(c.workspace, "streams", row.name)
	goplsfixture.Must(os.MkdirAll(directory, 0o755))
	stdoutPath := filepath.Join(directory, side+"-"+stem+".stdout")
	goplsfixture.Must(os.WriteFile(stdoutPath, []byte(stdout), 0o644))
	goplsfixture.Must(os.WriteFile(filepath.Join(directory, side+"-"+stem+".stderr"), []byte(stderr), 0o644))
	return stdoutPath
}

func (c *Context) runGo(row *Row, seed *Run, arguments []string, label string, entry *rowCase) *Run {
	root := seed.root
	tmpdir := c.tmpdir(row, label, entry)
	treeBefore := goplsfixture.Entries(root)
	tmpBefore := c.tmpdirEntries(tmpdir)
	stem := label
	if stem == "" {
		stem = "run"
	}
	children := filepath.Join(filepath.Dir(root), "children-"+stem+".log")
	capture := filepath.Join(filepath.Dir(root), "capture-"+stem)
	if resolved, err := filepath.EvalSymlinks(capture); err == nil {
		capture = resolved
	}
	marker := filepath.Join(filepath.Dir(root), "pause-"+stem+".marker")
	pinDir := filepath.Join(c.workspace, "pin")
	seams := []string{}
	if entry.hasSeams {
		if entry.seams != "" {
			seams = append(seams, entry.seams)
		}
	} else if row.goSeams != "" {
		seams = append(seams, row.goSeams)
	}
	seams = append(seams, "capture="+capture)
	extra := map[string]string{
		"PATH":                         pinDir + ":" + goplsfixture.WriterPath(c.goRoot, c.launcher),
		"TMPDIR":                       tmpdir,
		"AVM_PIN_FIXTURE_SEAMS":        strings.Join(seams, ","),
		"AVM_PIN_FIXTURE_CHILDREN":     children,
		"AVM_PIN_FIXTURE_PAUSE_MARKER": marker,
	}
	for key, value := range row.goEnv {
		extra[key] = value
	}
	for key, value := range entry.goEnv {
		extra[key] = value
	}
	env := goplsfixture.Environment(root, c.goRoot, c.proxy.URL(), goplsfixture.PinnedGo, c.launcher, extra)
	resolved, err := goplsfixture.Run([]string{"/bin/bash", filepath.Join(root, goplsfixture.AvmPinSh)},
		goplsfixture.Options{Dir: root, Env: env, Timeout: 10 * time.Minute})
	if err != nil {
		panic(err)
	}
	resolvedPath := strings.TrimSpace(resolved.Stdout)
	c.suite.Check("R"+row.name+" "+stem+" the tree resolves the fixture writer through its PATH",
		resolved.Status == 0 && realPath(resolvedPath) == realPath(c.binary),
		fmt.Sprintf("%s vs %s", resolvedPath, c.binary))
	c.proxy.ClearRequests()
	var hold *goplsfixture.Hold
	if row.hold != nil {
		hold = c.proxy.Hold(row.hold.path, row.hold.version, row.hold.kind)
	}
	var mutate func()
	if row.mutate != nil {
		mutate = row.mutate(root)
	}
	status, stdout, stderr := c.spawn(
		append([]string{"/bin/bash", filepath.Join(root, goplsfixture.Writer)}, arguments...),
		root, env, marker, hold, row, label, row.umask, mutate)
	logged := goplsfixture.ReadLines(children)
	copies := goplsfixture.ReadLines(filepath.Join(capture, "copies.log"))
	stream := c.saveStream(row, "go", stem, stdout, stderr)
	c.childrenLogged += len(logged)
	c.copyEntries += len(copies)
	goRun := &Run{
		root: root, tmpdir: tmpdir, status: status, stdout: stdout, stderr: stderr,
		treeBefore: treeBefore, treeAfter: goplsfixture.Entries(root),
		tmpBefore: tmpBefore, tmpAfter: c.tmpdirEntries(tmpdir),
		requests: c.proxy.RequestedPaths(),
		extra: map[string]any{
			"children": logged, "label": label, "copies": copies, "capture": capture,
			"stream": stream, "proposal": goplsfixture.ProposalOf(stdout+stderr, tmpdir),
		},
		proxyURL: c.proxy.URL(), supervisorRoot: c.supervisorRoot,
	}
	return goRun
}

func caseDeadline() time.Duration {
	if value := os.Getenv("GOPLS_WRITER_PARITY_CASE_DEADLINE"); value != "" {
		if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds > 0 {
			return time.Duration(seconds * float64(time.Second))
		}
	}
	return 300 * time.Second
}

func (c *Context) spawn(argv []string, cwd string, env []string, marker string, hold *goplsfixture.Hold,
	row *Row, label string, umask *int, mutate func()) (int, string, string) {
	if marker != "" {
		_ = os.Remove(marker)
	}
	process, err := goplsfixture.Start(argv, goplsfixture.Options{
		Dir: cwd, Env: env, UMask: umask, Timeout: caseDeadline()})
	if err != nil {
		panic(err)
	}
	where := "R" + row.name
	if label != "" {
		where += "/" + label
	}
	signalled := false
	for _, name := range row.signalled {
		if name == "go" {
			signalled = true
		}
	}
	if hold != nil && !hold.Wait(syncBound) {
		c.suite.Check(where+" the held proxy request arrived", false, hold.Path)
	}
	if signalled && row.signalAt == "hold" {
		verdict := goplsfixture.SendSignal(c.supervisorRoot, process.Pid())
		c.suite.Check(where+" the supervisor delivered the signal", verdict == "sent", "")
	}
	if signalled && row.signalAt == "pause" {
		reached := waitForOutput(process, "avm-pin-fixture: paused at", syncBound)
		c.suite.Check(where+" the run reached its pause window", reached, "no pause observation appeared")
		verdict := goplsfixture.SendSignal(c.supervisorRoot, process.Pid())
		c.suite.Check(where+" the supervisor delivered the signal", verdict == "sent", "")
	}
	if signalled && row.signalAt == "cleanup" {
		cleaned := waitForOutput(process, "avm-pin-fixture: paused at", syncBound)
		c.suite.Check(where+" the run reached its cleanup window", cleaned, "no cleanup observation appeared")
		verdict := goplsfixture.SendSignal(c.supervisorRoot, process.Pid())
		c.suite.Check(where+" the supervisor delivered the signal", verdict == "sent", "")
	}
	if mutate != nil {
		mutate()
	}
	if hold != nil {
		hold.Release()
	}
	result, finished := process.Wait(caseDeadline())
	if !finished {
		c.suite.Check(fmt.Sprintf("%s produced its observation within %ds", where, int(caseDeadline()/time.Second)),
			false, fmt.Sprintf("the writer was still running; stdout=%q stderr=%q",
				lastN(result.Stdout, 400), lastN(result.Stderr, 400)))
		return -1, result.Stdout, result.Stderr
	}
	return result.Status, result.Stdout, result.Stderr
}

func waitForOutput(process *goplsfixture.Process, needle string, bound time.Duration) bool {
	giveUp := time.Now().Add(bound)
	for time.Now().Before(giveUp) {
		if strings.Contains(process.Stderr(), needle) {
			return true
		}
		if !process.Running() {
			return strings.Contains(process.Stderr(), needle)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// --- self-controls ----------------------------------------------------------

func stubControl(ctx *Context, suite *writerSuite, runs []*RowRun) {
	for _, run := range runs {
		stub := stubRun(run.goRun)
		clone := &RowRun{row: run.row, label: run.label, goRun: stub, reminder: run.reminder, ctx: ctx}
		var failures []string
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					failures = []string{fmt.Sprintf("%s the declared checks raised: %v", run.Describe(), recovered)}
				}
			}()
			failures = compare(clone)
		}()
		suite.Check("SC-1 "+run.Describe()+" is red under a do-nothing writer", len(failures) > 0,
			"the row passed a writer that printed and wrote nothing")
		if len(failures) > 0 {
			head, _, _ := strings.Cut(failures[0], " (")
			fmt.Printf("    SC-1 %s: red on %s\n", run.Describe(), head)
		}
	}
}

func comparatorControls(ctx *Context, suite *writerSuite, run *RowRun) {
	green := compare(run)
	suite.Check("SC-2 the control row is green before it is mutated", len(green) == 0,
		fmt.Sprintf("%v", green[:minInt(2, len(green))]))
	relative := dataPath + "/go.sum"
	published := filepath.Join(run.goRun.root, relative)
	info, err := os.Stat(published)
	suite.Check("SC-2 the control row published the file it mutates", err == nil && info.Mode().IsRegular(), "")
	if err != nil {
		return
	}
	observed := func() *RowRun {
		clone := *run.goRun
		clone.treeAfter = goplsfixture.Entries(run.goRun.root)
		clone.tokenCache = nil
		clone.tokenReady = false
		return &RowRun{row: run.row, label: run.label, goRun: &clone, reminder: run.reminder, ctx: ctx}
	}
	original, err := os.ReadFile(published)
	goplsfixture.Must(err)
	originalMode := info.Mode().Perm()
	extra := filepath.Join(run.goRun.root, dataPath, "extra.txt")
	restore := func() {
		goplsfixture.Must(os.WriteFile(published, original, originalMode))
		goplsfixture.Must(os.Chmod(published, originalMode))
		_ = os.Remove(extra)
	}
	defer restore()
	report := func(label string, failures []string) {
		suite.Check(label, len(failures) > 0, "a flipped value passed")
		if len(failures) > 0 {
			head, _, _ := strings.Cut(failures[0], " (")
			fmt.Printf("    %s: red on %s\n", strings.TrimPrefix(label, "SC-2 the comparator reddens on "), head)
		}
	}
	mutated := append([]byte{}, original...)
	if len(mutated) > 0 {
		mutated[len(mutated)-1] ^= 1
	}
	goplsfixture.Must(os.WriteFile(published, mutated, originalMode))
	report("SC-2 the comparator reddens on one published byte", compare(observed()))
	goplsfixture.Must(os.WriteFile(published, original, originalMode))
	goplsfixture.Must(os.Chmod(published, originalMode^0o020))
	report("SC-2 the comparator reddens on one published mode", compare(observed()))
	goplsfixture.Must(os.Chmod(published, originalMode))
	goplsfixture.Must(os.WriteFile(extra, []byte("an extra published file\n"), 0o644))
	report("SC-2 the comparator reddens on one added file", compare(observed()))
	_ = os.Remove(extra)
	goplsfixture.Must(os.WriteFile(published, original, originalMode))
	goplsfixture.Must(os.Chmod(published, originalMode))
	suite.Check("SC-2 the control row is green again after the mutations are undone",
		len(compare(observed())) == 0, "the control row did not come back")
}

func normalizerControls(ctx *Context, suite *writerSuite, run *RowRun) {
	root, tmpdir := run.goRun.root, run.goRun.tmpdir
	proxy := "<the origin>"
	declared := []struct{ label, text, token string }{
		{"the checkout root", root, "<ROOT>"},
		{"TMPDIR", tmpdir, "<TMP>"},
		{"the publication scratch", tmpdir + "/upgrade-gopls.publish.abcdef", "<PUBWORK>"},
		{"the invocation scratch", tmpdir + "/upgrade-gopls.abcdef", "<WORK>"},
		{"the retained proposal", tmpdir + "/gopls-closure-proposal.abcdef", "<PROPOSAL>"},
	}
	for _, entry := range declared {
		suite.Check("SC-3 the normalizer replaces "+entry.label,
			strings.Contains(normalize(entry.text, root, tmpdir, proxy), entry.token), entry.text)
	}
	undeclared := "/var/tmp/undeclared/upgrade-gopls.publish-not-a-scratch"
	suite.Check("SC-3 an undeclared path fragment stays unnormalized",
		normalize(undeclared, root, tmpdir, proxy) == undeclared, undeclared)
	stream := run.goRun.extraString("stream")
	_, streamErr := os.Stat(stream)
	suite.Check("SC-3 the control row saved its own output", stream != "" && streamErr == nil, stream)
	if stream == "" || streamErr != nil {
		return
	}
	original, err := os.ReadFile(stream)
	goplsfixture.Must(err)
	goplsfixture.Must(os.WriteFile(stream, append(append([]byte{}, original...), []byte(undeclared+"\n")...), 0o644))
	mutant, err := os.ReadFile(stream)
	goplsfixture.Must(err)
	goplsfixture.Must(os.WriteFile(stream, original, 0o644))
	clone := *run.goRun
	clone.stdout = string(mutant)
	clone.tokenCache = nil
	clone.tokenReady = false
	failures := compare(&RowRun{row: run.row, label: run.label, goRun: &clone, reminder: run.reminder, ctx: ctx})
	suite.Check("SC-3 an undeclared path fragment reddens the row", len(failures) > 0,
		"the mutant stream passed")
	if len(failures) > 0 {
		head, _, _ := strings.Cut(failures[0], " (")
		fmt.Printf("    SC-3 the undeclared fragment: red on %s\n", head)
	}
}

func mappingControl(suite *writerSuite) {
	for index, entry := range mapping {
		suite.Check(fmt.Sprintf("the mapping entry go '%s' is witnessed by a row", entry.pattern.String()),
			mappingUses[index] > 0, "no row produced this text")
	}
}

// --- inside the boundary ----------------------------------------------------

func runInsideWriter(suite *writerSuite, goRoot, root, workspace, binary string) int {
	if info, err := os.Stat(filepath.Join(root, "bin")); err != nil || !info.IsDir() {
		fmt.Fprintln(os.Stderr, "gopls-writer-parity: --inside needs the supervisor scratch root")
		return 2
	}
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	toolsBody, err := os.ReadFile(filepath.Join(root, goplsfixture.WriterToolsFile))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	var tools []string
	_ = json.Unmarshal(toolsBody, &tools)
	unlistedBody, err := os.ReadFile(filepath.Join(root, goplsfixture.UnlistedFile))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	var unlistedMap map[string]any
	_ = json.Unmarshal(unlistedBody, &unlistedMap)
	var unlisted *string
	if value, ok := unlistedMap["path"].(string); ok {
		unlisted = &value
	}
	inventorySet := map[string]bool{}
	for _, path := range goplsfixture.FullInventory(goRoot, filepath.Join(root, "bin"), tools, nil) {
		inventorySet[path] = true
	}
	inventorySet[binary] = true
	if resolved, err := filepath.EvalSymlinks(binary); err == nil {
		inventorySet[resolved] = true
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	inventorySet[self] = true
	inventory := make([]string, 0, len(inventorySet))
	for path := range inventorySet {
		inventory = append(inventory, path)
	}
	sort.Strings(inventory)
	proofs := []goplsfixture.Proof{}
	prove := func() string {
		proof := goplsfixture.ConfinementProof(tools, unlisted)
		proofs = append(proofs, proof)
		if !proof.Proven {
			return proof.Detail
		}
		return ""
	}
	readable := []string{filepath.Join(repoRoot, "script", "test", "fixtures", "gopls-closure"), repoRoot, goRoot}
	if unlisted != nil {
		readable = append(readable, *unlisted)
	}
	boundary := goplsfixture.Boundary{
		Scratch: root, Executables: inventory,
		Writable: []string{root, workspace, os.TempDir(), "/tmp", "/private/tmp"},
		Readable: readable, Root: root,
		Witness: func(path string) bool {
			return goplsfixture.SecondPassWitnessed(path, runtime.GOOS, goplsfixture.NetnsPath)
		},
	}
	if err := boundary.Enter(prove); err != nil {
		if refusal, ok := err.(*goplsfixture.Refusal); ok {
			fmt.Fprintf(os.Stderr, "ISOLATION-UNAVAILABLE: %s\n", refusal.Reason)
			return 3
		}
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	if len(proofs) == 0 {
		proofs = append(proofs, goplsfixture.Proof{})
	}
	proof := proofs[len(proofs)-1]
	suite.Check("the boundary is demonstrated from inside it, not assumed from a marker",
		proof.Proven, proof.Detail)
	suite.Check("a copied allowed binary cannot be executed from writable scratch",
		proof.AllowedCopy == "denied", proof.AllowedCopy)
	suite.Check("a copied unlisted executable cannot be executed either",
		proof.UnlistedCopy == "denied", proof.UnlistedCopy)
	return runWriterSuite(suite, goRoot, root, workspace, binary)
}

func runWriterSuite(suite *writerSuite, goRoot, root, workspace, binary string) int {
	pinDir := filepath.Join(workspace, "pin")
	if err := goplsfixture.WritePinDirectory(pinDir, binary); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	fixture, err := goplsfixture.Build(filepath.Join(workspace, "fixture"), goRoot, binary)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	ctx := &Context{
		goRoot: goRoot, workspace: workspace, proxy: fixture.Proxy, binary: binary,
		supervisorRoot: root, launcher: filepath.Join(root, "bin"),
		runs: map[string][]*RowRun{}, scratch: map[string]map[string]any{}, suite: suite,
	}
	progress("gopls-writer-parity: workspace %s", workspace)
	defer func() {
		fixture.Proxy.Close()
		if os.Getenv("GOPLS_WRITER_PARITY_KEEP") != "" {
			progress("gopls-writer-parity: kept the workspace at %s", workspace)
		} else {
			goplsfixture.RemoveTree(workspace)
		}
	}()
	table := writerRows(ctx)
	only := os.Getenv("GOPLS_WRITER_PARITY_ONLY")
	selected := table
	full := only == ""
	if !full {
		wanted := map[string]bool{}
		for _, name := range strings.Split(only, ",") {
			name = strings.TrimSpace(name)
			name = strings.TrimLeft(name, "Rr")
			wanted[strings.ToLower(name)] = true
		}
		filtered := []*Row{}
		for _, row := range table {
			if wanted[strings.ToLower(row.name)] {
				filtered = append(filtered, row)
			}
		}
		if len(filtered) == 0 {
			fmt.Fprintf(os.Stderr, "gopls-writer-parity: --only named no row of the table: %s\n", only)
			return 2
		}
		needed := map[string]bool{}
		for _, row := range filtered {
			needed[row.name] = true
		}
		changed := true
		for changed {
			changed = false
			for _, row := range table {
				if needed[row.name] && row.copyFrom != "" {
					ancestor := strings.TrimPrefix(row.copyFrom, "R")
					if !needed[ancestor] {
						needed[ancestor] = true
						changed = true
					}
				}
			}
		}
		selected = []*Row{}
		for _, row := range table {
			if needed[row.name] {
				selected = append(selected, row)
			}
		}
	}
	suite.Check("the table declares every row of the plan", len(table) == rowCount,
		fmt.Sprintf("%d declarations for %d rows", len(table), rowCount))
	families := map[string]bool{}
	for _, row := range table {
		families[row.family] = true
	}
	familyList := make([]string, 0, len(families))
	for family := range families {
		familyList = append(familyList, family)
	}
	sort.Strings(familyList)
	if len(familyList) > 3 {
		familyList = familyList[:3]
	}
	progress("gopls-writer-parity: rows=%d selected=%d families=%s...",
		len(table), len(selected), strings.Join(familyList, " "))
	names := []string{}
	for _, row := range table {
		names = append(names, "R"+row.name)
	}
	progress("gopls-writer-parity: table %s", strings.Join(names, " "))
	for index, row := range selected {
		ctx.execute(row, index+1, len(selected))
	}
	runs := ctx.runsOrder
	stubControl(ctx, suite, runs)
	if r01 := ctx.runs["R01"]; len(r01) > 0 {
		comparatorControls(ctx, suite, r01[0])
		normalizerControls(ctx, suite, r01[0])
	} else {
		progress("gopls-writer-parity: R01 did not run, so SC-2/SC-3 were not exercised")
	}
	mappingControl(suite)
	if full {
		labels := map[string]bool{}
		for _, run := range runs {
			labels[run.Describe()] = true
		}
		frozenNames := map[string]bool{}
		for name := range frozenDocument {
			frozenNames[name] = true
		}
		missing := []string{}
		for name := range frozenNames {
			if !labels[name] {
				missing = append(missing, name)
			}
		}
		sort.Strings(missing)
		suite.Check("every frozen entry is a comparison this table ran", len(missing) == 0,
			fmt.Sprintf("%v", missing))
		extra := []string{}
		for name := range labels {
			if !frozenNames[name] {
				extra = append(extra, name)
			}
		}
		sort.Strings(extra)
		suite.Check("every comparison has a frozen entry", len(extra) == 0, fmt.Sprintf("%v", extra))
	}
	progress("")
	progress("gopls-writer-parity: %d rows, %d comparisons, %d compared paths, %d recorded children",
		ctx.rowsRun, ctx.comparisons, ctx.comparedFiles, ctx.childrenLogged)
	progress("gopls-writer-parity: floors rows>=%d comparisons>=%d paths-per-publish-row>=%d requests>=%d children>=%d",
		rowCount, minComparisons, minComparedFiles, minRequests, minChildren)
	suite.Check("the row count is the frozen one", ctx.rowsRun == rowCount,
		fmt.Sprintf("%d, frozen %d", ctx.rowsRun, rowCount))
	if full {
		suite.Check("the comparison count is at or above the frozen floor",
			ctx.comparisons >= minComparisons,
			fmt.Sprintf("%d, floor %d", ctx.comparisons, minComparisons))
	}
	for _, row := range selected {
		if row.publishes {
			suite.Check(fmt.Sprintf("R%s compared at least %d paths", row.name, minComparedFiles),
				row.comparedFiles >= minComparedFiles, fmt.Sprintf("%d paths", row.comparedFiles))
		} else if row.comparedFiles > 0 {
			progress("gopls-writer-parity: R%s compared %d paths (a refusal row: no publish floor)",
				row.name, row.comparedFiles)
		}
	}
	if full {
		suite.Check("the children log has at least the frozen floor",
			ctx.childrenLogged >= minChildren, fmt.Sprintf("%d children", ctx.childrenLogged))
	}
	if suite.passed != expectedChecks {
		suite.failures = append(suite.failures,
			fmt.Sprintf("expected %d checks, observed %d", expectedChecks, suite.passed))
	}
	if len(suite.failures) > 0 {
		return 1
	}
	return 0
}

// --- supervisor -------------------------------------------------------------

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

func superviseWriter(goRoot, workspace string) int {
	root, err := goplsfixture.TempDir("gopls-writer-parity-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	defer goplsfixture.RemoveTree(root)
	launcher := filepath.Join(root, "bin")
	goplsfixture.Must(os.MkdirAll(launcher, 0o755))
	if err := goplsfixture.RecordSupervisor(root); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	tools := goplsfixture.ResolvedWriterTools(goplsfixture.WriterPath(goRoot, launcher))
	toolsJSON, _ := json.Marshal(tools)
	goplsfixture.Must(os.WriteFile(filepath.Join(root, goplsfixture.WriterToolsFile), append(toolsJSON, '\n'), 0o644))
	unlisted := goplsfixture.ResolveUnlistedBinary(tools)
	unlistedJSON, _ := json.Marshal(map[string]any{"path": unlisted})
	goplsfixture.Must(os.WriteFile(filepath.Join(root, goplsfixture.UnlistedFile), append(unlistedJSON, '\n'), 0o644))
	binary, err := goplsfixture.BuildFixtureWriter(goRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: %v\n", err)
		return 1
	}
	env := goplsfixture.MergeEnv(map[string]string{
		insideVariable:       "1",
		insideRootVariable:   root,
		insideWorkVariable:   workspace,
		insideBinVariable:    binary,
		insideGoRootVariable: goRoot,
	}, goplsfixture.SandboxedEnv, "FIXTURE_EXEC_RESTRICTED")
	cmd := exec.Command(os.Args[0])
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "gopls-writer-parity: cannot start the inside run: %v\n", err)
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return exitStatus(err)
		default:
			if _, statErr := os.Stat(filepath.Join(root, signalRequest)); statErr == nil {
				verdict := goplsfixture.ConsumeRequest(root, cmd.Process.Pid)
				_ = os.WriteFile(filepath.Join(root, signalResult), []byte(verdict+"\n"), 0o644)
			}
			if _, statErr := os.Stat(filepath.Join(root, probeRequest)); statErr == nil {
				goplsfixture.AnswerProbe(root)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestMain(m *testing.M) {
	if os.Getenv(insideVariable) == "1" {
		suite := &writerSuite{}
		root := os.Getenv(insideRootVariable)
		workspace := os.Getenv(insideWorkVariable)
		binary := os.Getenv(insideBinVariable)
		goRoot := os.Getenv(insideGoRootVariable)
		if info, err := os.Stat(filepath.Join(root, "bin")); err != nil || !info.IsDir() {
			fmt.Fprintln(os.Stderr, "gopls-writer-parity: --inside needs the supervisor scratch root")
			os.Exit(2)
		}
		if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
			workspace = resolved
		}
		if resolved, err := filepath.EvalSymlinks(binary); err == nil {
			binary = resolved
		}
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		frozenDocument = loadFrozen(filepath.Join(repoRootOrDie(), "script", "test", "fixtures", "gopls-closure", "frozen-writer.json"), suite)
		status := runInsideWriter(suite, goRoot, root, workspace, binary)
		if len(suite.failures) > 0 {
			fmt.Println()
			for _, failure := range suite.failures {
				fmt.Fprintf(os.Stderr, "gopls-writer-parity: %s\n", failure)
			}
			fmt.Fprintf(os.Stderr, "gopls-writer-parity: %d failure(s), %d check(s) passed\n",
				len(suite.failures), suite.passed)
			os.Exit(1)
		}
		if status == 0 {
			fmt.Printf("gopls-writer-parity: all %d checks closed\n", suite.passed)
		}
		os.Exit(status)
	}
	flag.Parse()
	filtered := false
	if selected := flag.Lookup("test.run"); selected != nil {
		filtered = selected.Value.String() != "" && selected.Value.String() != ".*"
	}
	if filtered && os.Getenv(partialAcknowledgement) != "1" {
		fmt.Fprintf(os.Stderr,
			"goplswriter: -run selected a subset, so the case floor was not measured; a filtered run is not a gate, set %s=1 to run one anyway\n",
			partialAcknowledgement)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func repoRootOrDie() string {
	root, err := goplsfixture.RepositoryRoot()
	if err != nil {
		panic(err)
	}
	return root
}

func TestGoplsWriterParity(t *testing.T) {
	repoRoot, err := goplsfixture.RepositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	goRoot, err := goplsfixture.GoRoot(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := goplsfixture.TempDir("gopls-writer-parity-work-")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(goplsfixture.FrozenLine)
	status := superviseWriter(goRoot, workspace)
	if status != 0 {
		t.Fatalf("gopls-writer-parity: suite exited %d", status)
	}
}

var _ = bytes.Equal
