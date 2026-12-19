package goplswriter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/goplsfixture"
)

func (r *Run) extraString(name string) string {
	if r.extra == nil {
		return ""
	}
	if value, ok := r.extra[name].(string); ok {
		return value
	}
	return ""
}

func (r *Run) extraStrings(name string) []string {
	if r.extra == nil {
		return nil
	}
	if value, ok := r.extra[name].([]string); ok {
		return value
	}
	return nil
}

func publishedBoth(run *RowRun, expect expectFn, modes map[string]int) {
	if modes == nil {
		modes = publishedModes
	}
	if !run.row.compared {
		run.comparedFiles += len(destinations)
	}
	for _, relative := range destinations {
		expect("the Go writer published "+relative, run.goRun.File(relative) != nil, "")
		if mode, ok := modes[relative]; ok {
			expect(fmt.Sprintf("the Go writer gave %s mode %04o", relative, mode),
				run.goRun.Mode(relative) == mode, fmt.Sprintf("%d", run.goRun.Mode(relative)))
		}
	}
}

func publishedNoScratchPaths(run *RowRun, expect expectFn) {
	needles := []string{run.goRun.root, realPath(run.goRun.root), run.goRun.tmpdir}
	for _, relative := range destinations {
		text := string(run.goRun.File(relative))
		for _, needle := range needles {
			if needle != "" {
				expect(relative+" carries no scratch path", !strings.Contains(text, needle), needle)
			}
		}
		for _, prefix := range []string{"upgrade-gopls.publish.", "upgrade-gopls.", "gopls-closure-proposal."} {
			found := findScratchPrefix(text, prefix)
			expect(relative+" carries no scratch prefix", found == "", found)
		}
	}
}

func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func directories(run *RowRun, expect expectFn, kept bool) {
	state := "is"
	if !kept {
		state = "is not"
	}
	for _, name := range []string{"examples/layers/go-dev/data", dataPath} {
		expect(fmt.Sprintf("the Go data directory %s kept: %s", state, name),
			run.goRun.Kept(name) == kept, fmt.Sprintf("%v, declared %v", run.goRun.Kept(name), kept))
	}
}

func untouched(run *RowRun, expect expectFn, names []string) {
	if names == nil {
		names = destinations
	}
	for _, relative := range names {
		expect("the Go writer left "+relative+" untouched", runUnchanged(run.goRun, relative),
			fmt.Sprintf("%v -> %v", run.goRun.treeBefore[relative], run.goRun.treeAfter[relative]))
	}
}

func runUnchanged(run *Run, relative string) bool {
	before, okB := run.treeBefore[relative]
	after, okA := run.treeAfter[relative]
	if okB != okA {
		return false
	}
	if !okB {
		return true
	}
	return before == after
}

func restored(run *RowRun, expect expectFn, names []string) {
	if names == nil {
		names = destinations
	}
	for _, relative := range names {
		before, okB := run.goRun.treeBefore[relative]
		after, okA := run.goRun.treeAfter[relative]
		if !okB {
			expect("the Go writer created nothing at "+relative, !okA, fmt.Sprintf("%v", after))
			continue
		}
		expect("the Go writer restored "+relative,
			okA && after.Mode == before.Mode && after.Digest == before.Digest,
			fmt.Sprintf("before %v after %v", before, after))
	}
}

func prints(run *RowRun, expect expectFn, kinds []string, wanted bool) {
	for _, kind := range kinds {
		printed := len(tokensOfKind(run.goRun.Tokes(), kind)) > 0
		if wanted {
			expect("the Go side printed a "+kind+" token", printed, describeTokens(run.goRun.Tokes(), 10))
		} else {
			expect("the Go side printed no "+kind+" token (D1/D8/D13)", !printed,
				describeTokens(run.goRun.Tokes(), 10))
		}
	}
}

func refusesWith(run *RowRun, expect expectFn, text string, wanted bool) {
	printed := run.goRun.NormalizedStdout() + run.goRun.NormalizedStderr()
	if wanted {
		detail := run.goRun.NormalizedStderr()
		if detail == "" {
			detail = run.goRun.NormalizedStdout()
		}
		expect(fmt.Sprintf("the Go refusal names '%s'", text), strings.Contains(printed, text),
			lastN(detail, 300))
	} else {
		expect(fmt.Sprintf("the Go refusal does not name '%s'", text), !strings.Contains(printed, text),
			lastN(printed, 300))
	}
}

func lastN(value string, count int) string {
	if len(value) <= count {
		return value
	}
	return value[len(value)-count:]
}

func childrenAreTheCompiler(run *RowRun, expect expectFn, goRoot string) {
	programs := []string{}
	for _, line := range run.goRun.extraStrings("children") {
		part := line
		if tab := strings.Index(line, "\t"); tab >= 0 {
			part = line[:tab]
		}
		programs = append(programs, part)
	}
	expect("the Go writer asked its runner for a child", len(programs) >= minChildren,
		fmt.Sprintf("%d children", len(programs)))
	expected := filepath.Join(goRoot, "bin", "go")
	strangers := []string{}
	for _, program := range programs {
		if program != expected {
			strangers = append(strangers, program)
		}
	}
	detail := ""
	if len(strangers) > 3 {
		detail = fmt.Sprintf("%v", strangers[:3])
	} else {
		detail = fmt.Sprintf("%v", strangers)
	}
	expect("every Go child is the resolved compiler", len(strangers) == 0, detail)
}

func noSurvivingChildren(run *RowRun, expect expectFn) {
	if run.goRun.supervisorRoot == "" {
		return
	}
	survivors, ok := goplsfixture.RequestProbe(run.goRun.supervisorRoot, run.goRun.tmpdir, 120*time.Second)
	detail := ""
	if !ok {
		detail = "the supervisor did not answer"
	} else if len(survivors) > 2 {
		detail = fmt.Sprintf("%v", survivors[:2])
	} else {
		detail = fmt.Sprintf("%v", survivors)
	}
	expect("the Go run left no child naming its scratch", ok && len(survivors) == 0, detail)
}

func zeroRequests(run *RowRun, expect expectFn) {
	requests := run.goRun.requests
	detail := fmt.Sprintf("%v", requests)
	if len(requests) > 3 {
		detail = fmt.Sprintf("%v", requests[:3])
	}
	expect("the Go side asked the proxy for nothing", len(requests) == 0, detail)
}

func reminderMtimes(reminder map[string]any) map[string]any {
	if reminder == nil {
		return map[string]any{}
	}
	if mtimes, ok := reminder["mtimes"].(map[string]any); ok {
		return mtimes
	}
	return map[string]any{}
}

func preRunMtimes(reminder map[string]any) map[string]int64 {
	if reminder == nil {
		return nil
	}
	mtimes, _ := reminder["mtimes"].(map[string]any)
	if mtimes == nil {
		return nil
	}
	perSide, _ := mtimes["go"].(map[string]int64)
	return perSide
}

func mtimesUnchanged(run *RowRun, expect expectFn, before map[string]any) {
	names := append(append([]string{}, destinations...), "examples/layers/go-dev/data", dataPath)
	expect("the row captured the pre-run mtimes", before != nil && before["go"] != nil,
		fmt.Sprintf("%v", before))
	observed := run.goRun
	namesForSide := []string{}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(observed.root, name)); err == nil {
			namesForSide = append(namesForSide, name)
		}
	}
	after := goplsfixture.Mtimes(observed.root, namesForSide)
	expected, _ := before["go"].(map[string]int64)
	matches := true
	for name, value := range after {
		expectedValue, ok := expected[name]
		if !ok || expectedValue != value {
			matches = false
		}
	}
	expect("the Go writer changed no mtime", matches,
		fmt.Sprintf("before %v after %v", expected, after))
}

func touchedByNeither(run *RowRun, expect expectFn) {
	for _, relative := range destinations {
		expect("the Go writer left "+relative+" untouched", runUnchanged(run.goRun, relative),
			fmt.Sprintf("%v -> %v", run.goRun.treeBefore[relative], run.goRun.treeAfter[relative]))
	}
}

func restoredMtimes(run *RowRun, expect expectFn) {
	before := preRunMtimes(run.reminder)
	names := append(append([]string{}, destinations...), "examples/layers/go-dev/data", dataPath)
	expect("the row captured the pre-run mtimes", before != nil, fmt.Sprintf("%v", before))
	after := goplsfixture.Mtimes(run.goRun.root, names)
	restored := []string{}
	for _, name := range names {
		expected, ok := before[name]
		if ok && expected >= 0 && after[name] != expected {
			restored = append(restored, name)
		}
	}
	expect("the Go writer's restore time differs from the original mtime (D10)",
		len(restored) > 0, "no destination changed its mtime")
}

func retainedRecovery(run *RowRun, expect expectFn) {
	entries := sortedMapKeys(run.goRun.tmpAfter)
	has := func(match func(string) bool) bool {
		for _, entry := range entries {
			if match(entry) {
				return true
			}
		}
		return false
	}
	firstSix := entries
	if len(firstSix) > 6 {
		firstSix = firstSix[:6]
	}
	detail := fmt.Sprintf("%v", firstSix)
	expect("the Go writer retained a recovery record", has(func(e string) bool { return strings.HasSuffix(e, "/recovery.json") }), detail)
	expect("the Go writer retained its backups under backup/", has(func(e string) bool { return strings.Contains(e, "/backup/") }), detail)
	expect("the Go writer recorded completed backups", has(func(e string) bool { return strings.HasSuffix(e, "/backup/.complete") }), detail)
	expect("the Go writer retained its staged closure", has(func(e string) bool { return strings.Contains(e, "/staged/") }), detail)
}

func sortedMapKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func proposalComplete(run *Run) bool {
	path := run.extraString("proposal")
	if path == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(path, "gopls-closure"))
	if err != nil {
		return false
	}
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	expected := []string{"THIRD_PARTY_LICENSES", "go.mod", "go.sum", "gopls.go.mod", "pin.proposal.json"}
	sort.Strings(expected)
	if strings.Join(names, "\n") != strings.Join(expected, "\n") {
		return false
	}
	info, err := os.Stat(filepath.Join(path, "Dockerfile"))
	return err == nil && info.Mode().IsRegular()
}

func firstRetained(run *Run, name string) string {
	for _, entry := range sortedMapKeys(run.tmpAfter) {
		if strings.HasSuffix(entry, "/"+name) {
			return filepath.Join(run.tmpdir, entry)
		}
	}
	return ""
}

func jsonStrings(value any) []string {
	found := []string{}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			found = append(found, key)
			found = append(found, jsonStrings(child)...)
		}
	case []any:
		for _, child := range typed {
			found = append(found, jsonStrings(child)...)
		}
	case string:
		found = append(found, typed)
	}
	return found
}

func recoveryJSONParse(run *RowRun, expect expectFn) {
	record := firstRetained(run.goRun, "recovery.json")
	expect("the Go writer retained a recovery record", record != "", "")
	if record == "" {
		return
	}
	raw, err := os.ReadFile(record)
	content := string(raw)
	var document any
	parsed := err == nil && json.Unmarshal(raw, &document) == nil
	detail := content
	if len(detail) > 200 {
		detail = detail[:200]
	}
	expect("the Go record is valid JSON with a quoted TMPDIR (D5)", parsed, detail)
	if parsed {
		found := false
		for _, value := range jsonStrings(document) {
			if strings.Contains(value, run.goRun.tmpdir) {
				found = true
				break
			}
		}
		display := fmt.Sprint(document)
		if len(display) > 300 {
			display = display[:300]
		}
		expect("the Go record escapes the scratch path", found, display)
	}
}

func stopNames(run *RowRun, expect expectFn, wanted bool) {
	expected := []string{"STOP: recover <TMP>/<PUBWORK> together with <TMP>/<WORK> before further edits/builds/commits"}
	printed := strings.Split(run.goRun.NormalizedStdout()+run.goRun.NormalizedStderr(), "\n")
	found := []string{}
	for _, line := range printed {
		if strings.HasPrefix(line, "STOP: ") {
			found = append(found, line)
		}
	}
	if wanted {
		expect("the Go STOP sentence is its declared one",
			len(found) == len(expected) && found[0] == expected[0], fmt.Sprintf("%v", found))
	} else {
		expect("the Go writer printed no STOP sentence (D8)", len(found) == 0, fmt.Sprintf("%v", found))
	}
}

func rerunHint(run *RowRun, expect expectFn) {
	lines := strings.Split(run.goRun.NormalizedStderr(), "\n")
	found := false
	for _, line := range lines {
		if strings.HasPrefix(line, "    avm-pin gopls-upgrade --root") &&
			strings.Contains(line, "--proposal <TMP>/<PROPOSAL>") {
			found = true
		}
	}
	last := ""
	if len(lines) > 0 {
		last = lines[len(lines)-1]
	}
	expect("the Go rerun hint is one command line (D16)", found, fmt.Sprintf("%v", []string{last}))
}

func usageNamed(run *RowRun, expect expectFn) {
	text := run.goRun.stdout + run.goRun.stderr
	expect("the Go usage names gopls-upgrade", strings.Contains(text, "gopls-upgrade"), text)
}

const gateIntro = "Next gates for this change:"

var gateHints = []string{
	`  avm-pin gopls-upgrade --root "$PWD" --check`,
	"  go test -count=1 ./internal/publication/... ./internal/goplsstage/... ./internal/goplswriter/...",
	"  bash script/test/contracts.sh",
}

func gateBlock(stdout string) []string {
	lines := strings.Split(stdout, "\n")
	index := -1
	for i, line := range lines {
		if line == gateIntro {
			index = i
			break
		}
	}
	if index < 0 {
		return nil
	}
	block := []string{}
	for _, line := range lines[index+1:] {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		block = append(block, line)
	}
	return block
}

func declaredGates(run *RowRun, expect expectFn) {
	found := gateBlock(run.goRun.stdout)
	expect("the Go next-gates hint is its declared one (D17)",
		strings.Join(found, "\n") == strings.Join(gateHints, "\n"), fmt.Sprintf("%v", found))
}

func retainedBackups(run *RowRun, expect expectFn) {
	kept := []string{}
	for _, entry := range sortedMapKeys(run.goRun.tmpAfter) {
		if slash := strings.Index(entry, "/"); slash >= 0 {
			rest := entry[slash+1:]
			if strings.HasPrefix(rest, "backup/") {
				kept = append(kept, rest)
			}
		}
	}
	expect("the Go writer retained its backups under backup/ (D4)", len(kept) > 0,
		fmt.Sprintf("%v", sortedMapKeys(run.goRun.tmpAfter)))
}

func writerRows(ctx *Context) []*Row {
	proposalOf := func(rowName string) string {
		runs := ctx.runs[rowName]
		if len(runs) == 0 {
			panic("gopls-writer-parity: " + rowName + " did not run, so this row cannot start from its result")
		}
		path := runs[len(runs)-1].goRun.extraString("proposal")
		if path == "" {
			panic("gopls-writer-parity: " + rowName + " retained no proposal, so this row cannot bind to one")
		}
		return path
	}
	boundArguments := func(context *Context, c *rowCase) []string {
		return append(append([]string{"v0.0.3"}, reviewArgs...), "--proposal", proposalOf("R04"))
	}
	driftedArguments := func(context *Context, c *rowCase) []string {
		return append(append([]string{"v0.0.3"}, reviewArgs...), "--proposal", proposalOf("R04"))
	}
	missingArguments := func(context *Context, c *rowCase) []string {
		return append(append([]string{"v0.0.3"}, reviewArgs...), "--proposal", "/nonexistent")
	}
	driftProposals := func(context *Context, row *Row, seed *Run) {
		for _, previous := range context.runs["R04"] {
			path := previous.goRun.extraString("proposal")
			if path == "" {
				continue
			}
			goSum := filepath.Join(path, "gopls-closure", "go.sum")
			body, err := os.ReadFile(goSum)
			goplsfixture.Must(err)
			goplsfixture.Must(os.WriteFile(goSum, append(body, '\n'), 0o644))
		}
	}
	partialState := func(context *Context, row *Row, seed *Run) {
		directory := filepath.Join(seed.root, dataPath)
		goplsfixture.Must(os.MkdirAll(directory, 0o755))
		goplsfixture.Must(os.WriteFile(filepath.Join(directory, "go.mod"),
			[]byte("module golang.org/x/tools/gopls\n"), 0o644))
	}
	emptyDataDirectory := func(context *Context, row *Row, seed *Run) {
		goplsfixture.Must(os.MkdirAll(filepath.Join(seed.root, "examples/layers/go-dev"), 0o755))
	}
	symlinkedAncestor := func(context *Context, row *Row, seed *Run) {
		target := filepath.Join(filepath.Dir(filepath.Dir(seed.root)), "symlink-target")
		goplsfixture.Must(os.MkdirAll(target, 0o755))
		goplsfixture.Must(os.Symlink(target, filepath.Join(seed.root, "examples/layers/go-dev/data")))
	}
	twoSlots := func(context *Context, row *Row, seed *Run) {
		goplsfixture.Must(os.WriteFile(filepath.Join(seed.root, dockerfilePath),
			[]byte(goplsfixture.DockerfileText(goplsfixture.PinnedGo, "v0.0.1")+"ARG GOPLS_VERSION=v0.0.1\n"), 0o644))
	}
	mismatchedSlot := func(context *Context, row *Row, seed *Run) {
		goplsfixture.Must(os.WriteFile(filepath.Join(seed.root, dockerfilePath),
			[]byte(fmt.Sprintf("ARG GO_VERSION=%s\nFROM fixture\nARG GOPLS_VERSION=v0.0.9\n", goplsfixture.PinnedGo)), 0o644))
	}
	changedPin := func(context *Context, row *Row, seed *Run) {
		path := filepath.Join(seed.root, dataPath, "pin.json")
		body, err := os.ReadFile(path)
		goplsfixture.Must(err)
		record := goplsfixture.AsObject(goplsfixture.DecodeJSON(body))
		digest := goplsfixture.AsObject(record["files"])["go.mod"].(string)
		flipped := "1"
		if digest[0] != '0' {
			flipped = "0"
		}
		flipped += digest[1:]
		text := strings.Replace(string(body), fmt.Sprintf(`"go.mod": "%s"`, digest),
			fmt.Sprintf(`"go.mod": "%s"`, flipped), 1)
		if flipped == digest || !strings.Contains(text, fmt.Sprintf(`"go.mod": "%s"`, flipped)) {
			panic("the changed-pin mutation did not apply")
		}
		goplsfixture.Must(os.WriteFile(path, []byte(text), 0o644))
	}
	treeScratch := func(context *Context, row *Row, seed *Run) {
		goplsfixture.Must(os.MkdirAll(filepath.Join(seed.root, "scratch"), 0o755))
	}
	rememberMtimes := func(context *Context, row *Row, seed *Run, label string) {
		names := append(append([]string{}, destinations...), "examples/layers/go-dev/data", dataPath)
		context.scratch["R"+row.name+"/"+label] = map[string]any{
			"mtimes": map[string]any{"go": goplsfixture.Mtimes(seed.root, names)},
		}
	}
	prepareMtimes := func(label string) func(*Context, *Row, *Run) {
		return func(context *Context, row *Row, seed *Run) {
			rememberMtimes(context, row, seed, label)
		}
	}
	appendToDockerfile := func(root string) func() {
		return func() {
			path := filepath.Join(root, dockerfilePath)
			body, err := os.ReadFile(path)
			goplsfixture.Must(err)
			goplsfixture.Must(os.WriteFile(path, append(body, []byte("# changed while staging\n")...), 0o644))
		}
	}
	publishedChecks := func(run *RowRun, expect expectFn) {
		publishedBoth(run, expect, nil)
		publishedNoScratchPaths(run, expect)
		directories(run, expect, true)
		prints(run, expect, []string{"report-published", "proposal-intro"}, true)
		expect("the report names the six destinations",
			len(tokensOfKind(run.goRun.Tokes(), "report-destination")) == 6,
			fmt.Sprintf("%d", len(tokensOfKind(run.goRun.Tokes(), "report-destination"))))
	}
	firstAdoptionChecks := func(run *RowRun, expect expectFn) {
		publishedChecks(run, expect)
		declaredGates(run, expect)
		childrenAreTheCompiler(run, expect, ctx.goRoot)
	}
	rollbackChecks := func(run *RowRun, expect expectFn) {
		restored(run, expect, nil)
		directories(run, expect, true)
		prints(run, expect, []string{"diagnostic"}, true)
	}
	statusPtr := func(value int) *int { return &value }
	newRow := func(name, family string, configure func(*Row)) *Row {
		row := &Row{name: name, family: family, compared: true, comparesRequests: true,
			signalled: []string{"go"}}
		if configure != nil {
			configure(row)
		}
		return row
	}
	checks1 := func(checks ...checkFunc) []checkFunc { return checks }
	table := []*Row{
		newRow("01", "first adoption", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goStatuses = []int{0}
			r.publishes = true
			r.checks = checks1(firstAdoptionChecks)
		}),
		newRow("02", "retry after a failed first adoption", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goStatuses = []int{1}
			r.publishes = true
			r.cases = []*rowCase{
				{label: "leg1", seams: "fail-write=5", hasSeams: true,
					checks: checks1(
						func(run *RowRun, expect expectFn) { untouched(run, expect, nil) },
						func(run *RowRun, expect expectFn) { directories(run, expect, false) },
						func(run *RowRun, expect expectFn) { prints(run, expect, []string{"publish-failed"}, true) },
						func(run *RowRun, expect expectFn) {
							expect("the Go writer attempted at least one copy",
								len(run.goRun.extraStrings("copies")) > 0, "")
						})},
				{label: "leg2", goStatus: statusPtr(0), checks: checks1(firstAdoptionChecks)},
			}
		}),
		newRow("03", "no-touch repeat", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"v0.0.1"}
			r.goStatuses = []int{0}
			r.cases = []*rowCase{{label: "", prepare: prepareMtimes("")}}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"report-unchanged"}, true) },
				func(run *RowRun, expect expectFn) { untouched(run, expect, nil) },
				func(run *RowRun, expect expectFn) {
					mtimesUnchanged(run, expect, reminderMtimes(run.reminder))
				})
		}),
		newRow("04", "review required", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"v0.0.3"}
			r.goStatuses = []int{1}
			r.retains = []string{"go"}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) {
					prints(run, expect, []string{"proposal-retained", "proposal-hint"}, true)
				},
				rerunHint,
				func(run *RowRun, expect expectFn) {
					refusesWith(run, expect, "module-channel determination requires renewed review", true)
				},
				func(run *RowRun, expect expectFn) { untouched(run, expect, nil) })
		}),
		newRow("05", "renewal bound to its proposal", func(r *Row) {
			r.copyFrom = "R04"
			r.goStatuses = []int{0}
			r.argumentsFn = boundArguments
			r.publishes = true
			r.checks = checks1(publishedChecks,
				func(run *RowRun, expect expectFn) {
					expect("the Go writer reported no proposal bind (D16)",
						!strings.Contains(run.goRun.stdout+run.goRun.stderr, "proposal bound"), "")
				})
		}),
		newRow("06", "proposal drift", func(r *Row) {
			r.copyFrom = "R04"
			r.argumentsFn = driftedArguments
			r.goStatuses = []int{1}
			r.cases = []*rowCase{{label: "", prepare: driftProposals,
				checks: checks1(
					func(run *RowRun, expect expectFn) {
						refusesWith(run, expect, "the reviewed proposal changed since it was retained: go.sum", true)
					},
					func(run *RowRun, expect expectFn) { untouched(run, expect, nil) })}}
		}),
		newRow("07", "proposal drift on the no-op route (D2)", func(r *Row) {
			r.copyFrom = "R05"
			r.goStatuses = []int{1}
			r.argumentsFn = driftedArguments
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"report-unchanged"}, false) },
				func(run *RowRun, expect expectFn) {
					refusesWith(run, expect, "the reviewed proposal changed since it was retained: go.sum", true)
				},
				func(run *RowRun, expect expectFn) { touchedByNeither(run, expect) })
		}),
		newRow("08", "supplied proposal missing on the no-op route", func(r *Row) {
			r.copyFrom = "R05"
			r.goStatuses = []int{1}
			r.argumentsFn = missingArguments
			r.checks = checks1(
				func(run *RowRun, expect expectFn) {
					refusesWith(run, expect, "--proposal is not a directory", true)
				},
				func(run *RowRun, expect expectFn) { untouched(run, expect, nil) })
		}),
		newRow("09", "a destination changed during staging", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goStatuses = []int{1}
			r.hold = &holdSpec{rootModule, "v0.0.3", "zip"}
			r.mutate = appendToDockerfile
			r.checks = checks1(
				func(run *RowRun, expect expectFn) {
					refusesWith(run, expect, "a destination changed during staging; rerun the upgrade", true)
				},
				func(run *RowRun, expect expectFn) {
					expect("the change made during staging survived",
						strings.HasSuffix(string(run.goRun.File(dockerfilePath)), "# changed while staging\n"),
						"the Dockerfile lost the edit")
				},
				func(run *RowRun, expect expectFn) {
					names := []string{}
					for _, name := range destinations {
						if name != dockerfilePath {
							names = append(names, name)
						}
					}
					untouched(run, expect, names)
				})
		}),
		newRow("10", "complete rollback", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "fail-write=3"
			r.goStatuses = []int{1}
			r.cases = []*rowCase{{label: "", prepare: prepareMtimes(""),
				checks: checks1(rollbackChecks, restoredMtimes)}}
		}),
		newRow("11", "partial (incomplete) rollback", func(r *Row) {
			r.copyFrom = "R10"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "fail-write=3,fail-restore=0"
			r.goStatuses = []int{3}
			r.retains = []string{"go"}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { stopNames(run, expect, true) },
				func(run *RowRun, expect expectFn) { stopNames(run, expect, true) },
				func(run *RowRun, expect expectFn) { retainedRecovery(run, expect) })
		}),
		newRow("12", "owned directories the run did not create (D6)", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goSeams = "fail-write=5"
			r.goStatuses = []int{1}
			r.compared = false
			r.cases = []*rowCase{{label: "", prepare: emptyDataDirectory,
				checks: checks1(
					func(run *RowRun, expect expectFn) { directories(run, expect, true) },
					func(run *RowRun, expect expectFn) { untouched(run, expect, nil) })}}
		}),
		newRow("13a", "signal while staging", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.hold = &holdSpec{rootModule, "v0.0.3", "zip"}
			r.signalAt = "hold"
			r.goStatuses = []int{143}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { untouched(run, expect, nil) },
				func(run *RowRun, expect expectFn) { noSurvivingChildren(run, expect) },
				func(run *RowRun, expect expectFn) {
					requests := moduleRequests(run.goRun.requests)
					found := false
					for _, path := range requests {
						if path == "/"+rootModule+"/@v/v0.0.3.zip" {
							found = true
						}
					}
					expect("the Go writer asked the proxy for the release this row held", found,
						fmt.Sprintf("Go %v", requests))
				},
				func(run *RowRun, expect expectFn) {
					expect("the Go writer reported what the signal interrupted (D15)",
						strings.Contains(run.goRun.NormalizedStdout()+run.goRun.NormalizedStderr(),
							"interrupted before publication; sources unchanged"),
						lastN(run.goRun.NormalizedStderr(), 200))
				})
		}),
		newRow("13b", "signal in the backup phase (D3)", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "pause-at=backup:2"
			r.signalAt = "pause"
			r.goStatuses = []int{143}
			r.retains = []string{}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { untouched(run, expect, nil) },
				func(run *RowRun, expect expectFn) {
					prints(run, expect, []string{"pause-observed", "interrupted-before-publication"}, true)
				},
				func(run *RowRun, expect expectFn) { stopNames(run, expect, false) })
		}),
		newRow("13c", "signal mid-copy", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "pause-at=publish:2"
			r.signalAt = "pause"
			r.goStatuses = []int{143}
			r.retains = []string{"go"}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { restored(run, expect, nil) },
				retainedBackups)
		}),
		newRow("13d", "signal after the copies, before the outcome", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "pause-at=returned"
			r.signalAt = "pause"
			r.goStatuses = []int{3}
			r.publishes = true
			r.retains = []string{"go"}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { publishedBoth(run, expect, nil) },
				func(run *RowRun, expect expectFn) { retainedRecovery(run, expect) })
		}),
		newRow("13e", "signal after the outcome, before the report", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "pause-at=decided"
			r.signalAt = "pause"
			r.goStatuses = []int{3}
			r.publishes = true
			r.retains = []string{"go"}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { publishedBoth(run, expect, nil) },
				func(run *RowRun, expect expectFn) { retainedRecovery(run, expect) },
				func(run *RowRun, expect expectFn) {
					expect("the Go writer did not claim the publication succeeded",
						len(tokensOfKind(run.goRun.Tokes(), "report-published")) == 0,
						describeTokens(run.goRun.Tokes(), 10))
				})
		}),
		newRow("13f", "signal during post-commit cleanup (D8)", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "pause-at=cleanup"
			r.signalAt = "cleanup"
			r.goStatuses = []int{0}
			r.publishes = true
			r.retains = []string{}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { publishedBoth(run, expect, nil) },
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"pause-observed"}, true) },
				func(run *RowRun, expect expectFn) {
					prints(run, expect, []string{"stop-recover", "undecided"}, false)
				},
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"report-published"}, true) })
		}),
		newRow("13g", "signal during refusal cleanup (D9)", func(r *Row) {
			r.copyFrom = "R04"
			r.arguments = []string{"v0.0.3"}
			r.goSeams = "pause-at=cleanup"
			r.signalAt = "cleanup"
			r.goStatuses = []int{1}
			r.retains = []string{"go"}
			r.signalled = []string{}
			r.checks = checks1(
				func(run *RowRun, expect expectFn) {
					expect("the Go writer kept its retained proposal", proposalComplete(run.goRun),
						run.goRun.extraString("proposal"))
				},
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"pause-observed"}, false) },
				func(run *RowRun, expect expectFn) {
					expect("the Go writer printed no pause observation (D9)",
						!strings.Contains(run.goRun.NormalizedStdout()+run.goRun.NormalizedStderr(),
							"avm-pin-fixture: paused at"), "")
				})
		}),
		newRow("14a", "offline --check", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"--check"}
			r.goStatuses = []int{0}
			r.comparesRequests = false
			r.cases = []*rowCase{{label: "", prepare: prepareMtimes(""),
				checks: checks1(
					func(run *RowRun, expect expectFn) {
						prints(run, expect, []string{"check-verified", "check-gopls", "check-go"}, true)
					},
					func(run *RowRun, expect expectFn) { zeroRequests(run, expect) },
					func(run *RowRun, expect expectFn) { mtimesUnchanged(run, expect, reminderMtimes(run.reminder)) })}}
		}),
		newRow("14b", "offline --check with one changed byte", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"--check"}
			r.goStatuses = []int{1}
			r.comparesRequests = false
			r.cases = []*rowCase{{label: "", prepare: changedPin,
				checks: checks1(func(run *RowRun, expect expectFn) { zeroRequests(run, expect) })}}
		}),
		newRow("14c", "offline --check against a mismatched Dockerfile slot", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"--check"}
			r.goStatuses = []int{1}
			r.comparesRequests = false
			r.cases = []*rowCase{{label: "", prepare: mismatchedSlot,
				checks: checks1(func(run *RowRun, expect expectFn) { zeroRequests(run, expect) })}}
		}),
		newRow("14d", "VERSION --check (D1)", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"v0.0.1", "--check"}
			r.goStatuses = []int{2}
			r.comparesRequests = false
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"check-verified"}, false) },
				func(run *RowRun, expect expectFn) {
					expect("the Go writer answered with its usage text and status 2 (D1)",
						run.goRun.status == 2 && strings.Contains(run.goRun.NormalizedStderr(), "usage: gopls-upgrade --root"),
						lastN(run.goRun.NormalizedStderr(), 200))
				},
				func(run *RowRun, expect expectFn) { zeroRequests(run, expect) })
		}),
		newRow("14e", "--check without python3 on PATH (D13)", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = []string{"--check"}
			r.goStatuses = []int{0}
			r.comparesRequests = false
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { zeroRequests(run, expect) },
				func(run *RowRun, expect expectFn) {
					prints(run, expect, []string{"missing-prerequisite"}, false)
				},
				func(run *RowRun, expect expectFn) { prints(run, expect, []string{"check-verified"}, true) })
		}),
		newRow("15", "argv", func(r *Row) {
			r.goStatuses = []int{2}
			r.comparesRequests = false
			r.cases = []*rowCase{
				{label: "missing version", goArguments: []string{}, hasGoArguments: true},
				{label: "inexact version", goArguments: []string{"v1.2"}, hasGoArguments: true},
				{label: "reviewer alone", goArguments: []string{"v0.0.1", "--reviewer", "x"}, hasGoArguments: true},
				{label: "bad date", goArguments: []string{"v0.0.1", "--review-determination", "02/01/2026", "--reviewer", "x"}, hasGoArguments: true},
				{label: "in CI", goArguments: []string{"v0.0.1"}, hasGoArguments: true,
					goEnv: map[string]string{"GITHUB_ACTIONS": "true"}},
				{label: "unknown option", goArguments: []string{"v0.0.1", "--bogus"}, hasGoArguments: true},
			}
			r.caseChecks = map[string][]checkFunc{
				"*": {
					func(run *RowRun, expect expectFn) { zeroRequests(run, expect) },
					func(run *RowRun, expect expectFn) { untouched(run, expect, nil) },
				},
				"missing version": {usageNamed},
				"reviewer alone":  {usageNamed},
				"unknown option":  {usageNamed},
				"inexact version": {
					func(run *RowRun, expect expectFn) {
						refusesWith(run, expect, "a version other than exact vX.Y.Z: v1.2", true)
					}},
				"bad date": {
					func(run *RowRun, expect expectFn) {
						refusesWith(run, expect, "a review date other than YYYY-MM-DD: 02/01/2026", true)
					}},
				"in CI": {
					func(run *RowRun, expect expectFn) {
						refusesWith(run, expect, "GitHub Actions; pin maintenance is maintainer-host work", true)
					}},
			}
		}),
		newRow("16", "scratch base", func(r *Row) {
			r.goStatuses = []int{1}
			r.comparesRequests = false
			r.cases = []*rowCase{
				{label: "inside the tree", goArguments: append([]string{"v0.0.1"}, reviewArgs...),
					hasGoArguments: true, prepare: treeScratch, goTmpdirInTree: "scratch"},
				{label: "relative", goArguments: append([]string{"v0.0.1"}, reviewArgs...),
					hasGoArguments: true, goTmpdirLiteral: "relative-tmp"},
			}
			r.caseChecks = map[string][]checkFunc{
				"*": {
					func(run *RowRun, expect expectFn) { refusesWith(run, expect, "TMPDIR", true) },
					func(run *RowRun, expect expectFn) { zeroRequests(run, expect) },
					func(run *RowRun, expect expectFn) { untouched(run, expect, nil) },
				},
			}
		}),
		newRow("17", "partial pinned state", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goStatuses = []int{1}
			r.comparesRequests = false
			r.cases = []*rowCase{{label: "", prepare: partialState,
				checks: checks1(func(run *RowRun, expect expectFn) {
					refusesWith(run, expect, "partial or unrecognized gopls closure data", true)
				})}}
		}),
		newRow("18", "symlinked ancestor", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goStatuses = []int{1}
			r.comparesRequests = false
			r.cases = []*rowCase{{label: "", prepare: symlinkedAncestor,
				checks: checks1(
					func(run *RowRun, expect expectFn) {
						refusesWith(run, expect, "symlinked destination ancestor", true)
					},
					func(run *RowRun, expect expectFn) {
						target := filepath.Join(filepath.Dir(filepath.Dir(run.goRun.root)), "symlink-target")
						entries, _ := os.ReadDir(target)
						expect("the symlink target stayed empty", len(entries) == 0, "the target gained entries")
					})}}
		}),
		newRow("19", "Dockerfile slot", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goStatuses = []int{1}
			r.comparesRequests = false
			r.cases = []*rowCase{{label: "", prepare: twoSlots,
				checks: checks1(
					func(run *RowRun, expect expectFn) {
						refusesWith(run, expect, "expected exactly one ARG GOPLS_VERSION line", true)
					},
					func(run *RowRun, expect expectFn) {
						prints(run, expect, []string{"dockerfile-slot"}, true)
					})}}
		}),
		newRow("20", "recovery JSON escaping (D5)", func(r *Row) {
			r.copyFrom = "R01"
			r.arguments = append([]string{"v0.0.3"}, reviewArgs...)
			r.goSeams = "fail-write=3,fail-restore=0"
			r.goStatuses = []int{3}
			r.retains = []string{"go"}
			r.tmpdirQuote = true
			r.checks = checks1(func(run *RowRun, expect expectFn) { recoveryJSONParse(run, expect) })
		}),
		newRow("21", "new-file mode under a restrictive umask (D14)", func(r *Row) {
			r.arguments = append([]string{"v0.0.1"}, reviewArgs...)
			r.goStatuses = []int{0}
			umask := 0o077
			r.umask = &umask
			r.publishes = true
			r.compared = false
			r.checks = checks1(
				func(run *RowRun, expect expectFn) { publishedBoth(run, expect, map[string]int{}) },
				func(run *RowRun, expect expectFn) {
					all := true
					detail := []string{}
					for _, relative := range destinations {
						mode := run.goRun.Mode(relative)
						if mode != 0o644 {
							all = false
						}
						detail = append(detail, fmt.Sprintf("(%s,%d)", relative, mode))
					}
					expect("the Go writer published 0644 files under umask 077 (D14)", all,
						strings.Join(detail, " "))
				})
		}),
	}
	return table
}
