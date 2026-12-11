package fixture

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// The three lines an undecided or incomplete outcome prints, and the one a failed
// scratch removal prints. They are the owner's own words, so a case compares
// them literally and reads the directory out of them rather than deriving it.
const (
	retainedPrefix = "recovery material retained at "
	ownerPrefix    = "owner scratch retained at "
	cleanupPrefix  = "owner scratch cleanup failed ("
	// diagnosticPrefix is the dsh writer's own line prefix. The publication prints the two
	// retention lines bare; a writer that decides a retention itself prints the same
	// sentence under its diagnostic prefix, so the one reader reads both owners' words.
	diagnosticPrefix = "error: "
)

// requireRecord reads a record a case asserts on, refusing a missing, unreadable or
// empty one.
//
// An assertion green over an artefact that is missing, empty or the wrong shape
// is the failure mode this accessor exists to prevent: a `copies.log` that does
// not exist would otherwise yield an empty walk, which equals the walk of a
// publication that copied nothing.
func requireRecord(r reporter, path string) []byte {
	r.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		r.Fatalf("the record %s is missing: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		r.Fatalf("the record %s is not a regular file", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		r.Fatalf("the record %s cannot be read: %v", path, err)
	}
	if len(body) == 0 {
		r.Fatalf("the record %s is empty", path)
	}
	return body
}

// Copies is the destination indices the publication's own copy hook recorded, in
// order, for one kind of step.
//
// Every line must be one of the three documented shapes: an unrecognised line is
// a failure rather than a line to skip, because a hook that started writing a
// fourth shape would otherwise compare as a shorter walk.
func (f *Case) Copies(kind string) []int {
	f.t.Helper()
	body := requireRecord(f.t, f.copiesLog())
	indices := []int{}
	for index, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		step, position, problem := copyStep(line, index+1)
		if problem != "" {
			f.t.Fatalf("%s", problem)
			return nil
		}
		if step == kind {
			indices = append(indices, position)
		}
	}
	return indices
}

// CopySteps is every step the copy log recorded, in order, as "step index". It is
// what a case asserts on when the subject is the absence of a step.
func (f *Case) CopySteps() []string {
	f.t.Helper()
	body := requireRecord(f.t, f.copiesLog())
	steps := []string{}
	for _, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			steps = append(steps, line)
		}
	}
	return steps
}

// copyStep reads one copy-log line as a step and an index, naming what is wrong with it.
func copyStep(line string, number int) (string, int, string) {
	fields := strings.Split(line, " ")
	if len(fields) != 2 {
		return "", 0, fmt.Sprintf("the copy log line %d is %q, want a step and one index", number, line)
	}
	step := fields[0]
	switch step {
	case "backup", "publish", "restore":
	default:
		return "", 0, fmt.Sprintf("the copy log line %d names the unknown step %q", number, step)
	}
	position := 0
	if _, err := fmt.Sscanf(fields[1], "%d", &position); err != nil {
		return "", 0, fmt.Sprintf("the copy log line %d has the index %q, which is not a number", number, fields[1])
	}
	return step, position, ""
}

// RequireDestinations is the publication's own destination record against the five targets
// this case staged, in the pins file's order, and against the files a publication must
// never write (another project's manifest). It returns no path: a row that could hold one
// could compare it with a composition of its own instead of with what the case staged.
func (f *Case) RequireDestinations(t *testing.T) {
	t.Helper()
	body := requireRecord(t, filepath.Join(f.capture, "destinations.json"))
	var recorded []string
	if err := json.Unmarshal(body, &recorded); err != nil {
		t.Fatalf("the destinations record is not a JSON string list: %v", err)
	}
	if strings.Join(recorded, "\n") != strings.Join(f.targets, "\n") {
		t.Fatalf("destinations %v, want the five staged targets %v", recorded, f.targets)
	}
	for _, source := range []string{"images/tools/pi/package.json", "images/tools/pi/bridge/package.json"} {
		for _, destination := range recorded {
			if destination == filepath.Join(f.root, source) {
				t.Fatalf("the publication wrote another project's file: %s", destination)
			}
		}
	}
}

// Report is the owner's own lines, split by what they say. It is opaque: a row asks
// whether something was retained, and requires what must be under it by name relative to
// the directory the product itself printed, so no row holds the printed path.
type Report struct {
	retained string
	owner    string
	cleanup  []string
}

// Report reads the owner's three lines and reports every way the output is not
// zero-or-one-of-a-kind.
func (f *Case) Report(t *testing.T, out Outcome) Report {
	t.Helper()
	report, problems := ownerLines(out.output)
	for _, problem := range problems {
		t.Fatalf("%s\n%s", problem, out.output)
	}
	return report
}

// HasRetention reports whether the owner retained recovery material.
func (r Report) HasRetention() bool { return r.retained != "" }

// HasOwner reports whether the owner retained its own scratch directory.
func (r Report) HasOwner() bool { return r.owner != "" }

// CleanupCount is how many cleanup-failure lines the owner printed.
func (r Report) CleanupCount() int { return len(r.cleanup) }

// RequireDirectory requires the retained recovery directory to be a directory.
func (r Report) RequireDirectory(t *testing.T) {
	t.Helper()
	requireDirectory(t, r.retained)
}

// RequireOwnerDirectory requires the retained owner directory to be a directory.
func (r Report) RequireOwnerDirectory(t *testing.T) {
	t.Helper()
	requireDirectory(t, r.owner)
}

// RequireFile requires one file under the retained recovery directory, named relative to
// the directory the owner printed.
func (r Report) RequireFile(t *testing.T, name string) {
	t.Helper()
	requireRegular(t, filepath.Join(r.retained, name))
}

// RequireOwnerFile requires one file under the retained owner directory, by a name relative
// to it.
func (r Report) RequireOwnerFile(t *testing.T, name string) {
	t.Helper()
	requireRegular(t, filepath.Join(r.owner, name))
}

// ownerLines reads the owner's three lines and reports every way the output is
// not zero-or-one-of-a-kind.
//
// A helper that folded a collection to its first element is how a case reports
// "one line" over an output that printed two, so two lines of one kind is a
// problem rather than "the first one", and a relative path is a problem: the
// owner printed an absolute directory or it printed something else.
func ownerLines(output string) (Report, []string) {
	var report Report
	var problems []string
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimPrefix(raw, diagnosticPrefix)
		switch {
		case strings.HasPrefix(line, retainedPrefix):
			if report.retained != "" {
				problems = append(problems, fmt.Sprintf(`two %q lines must be refused`, retainedPrefix))
				continue
			}
			path, problem := ownerPath(line, retainedPrefix)
			if problem != "" {
				problems = append(problems, problem)
				continue
			}
			report.retained = path
		case strings.HasPrefix(line, ownerPrefix):
			if report.owner != "" {
				problems = append(problems, fmt.Sprintf(`two %q lines must be refused`, ownerPrefix))
				continue
			}
			path, problem := ownerPath(line, ownerPrefix)
			if problem != "" {
				problems = append(problems, problem)
				continue
			}
			report.owner = path
		case strings.HasPrefix(line, cleanupPrefix):
			// `owner scratch cleanup failed (<reason>; <path> left behind)`.
			report.cleanup = append(report.cleanup, line)
		}
	}
	return report, problems
}

// ownerPath is one line's directory, which must be absolute.
func ownerPath(line, prefix string) (string, string) {
	path := strings.TrimPrefix(line, prefix)
	path = strings.TrimSuffix(path, " left behind")
	if !filepath.IsAbs(path) {
		return "", fmt.Sprintf("the line %q does not name an absolute directory", line)
	}
	return path, ""
}

// Leftover is the directory a failed scratch removal named. It is opaque for the same
// reason Report is: the path is the product's, and a row requires things about it rather
// than holding it.
type Leftover struct{ path string }

// CleanupLeftover requires exactly one cleanup-failure line and returns the directory it
// named.
func (f *Case) CleanupLeftover(t *testing.T, report Report) Leftover {
	t.Helper()
	if len(report.cleanup) != 1 {
		t.Fatalf("the output carries %d cleanup-failure lines, want exactly one", len(report.cleanup))
	}
	line := report.cleanup[0]
	// `owner scratch cleanup failed (<reason>; <path> left behind)`.
	body := strings.TrimPrefix(line, cleanupPrefix)
	body = strings.TrimSuffix(body, ")")
	separator := strings.Index(body, "; ")
	if separator < 0 {
		t.Fatalf("the cleanup line %q names no leftover", line)
	}
	path := strings.TrimSuffix(strings.TrimSpace(body[separator+2:]), " left behind")
	if !filepath.IsAbs(path) {
		t.Fatalf("the cleanup line names %q, which is not absolute", path)
	}
	return Leftover{path: path}
}

// RequireDirectory requires the leftover to be a directory.
func (l Leftover) RequireDirectory(t *testing.T) {
	t.Helper()
	requireDirectory(t, l.path)
}

// RequireDirectlyInCase requires the leftover to sit directly in the case root.
func (l Leftover) RequireDirectlyInCase(t *testing.T, f *Case) {
	t.Helper()
	if filepath.Dir(l.path) != f.root {
		t.Fatalf("the leftover %s is not directly in the case root %s", l.path, f.root)
	}
}

// RequireScratchName requires the leftover's name to be a dsh-upgrade scratch.
func (l Leftover) RequireScratchName(t *testing.T) {
	t.Helper()
	if !scratchName(filepath.Base(l.path)) {
		t.Fatalf("the leftover's name %q is not a dsh-upgrade scratch", filepath.Base(l.path))
	}
}

// Remove restores the permissions P6's read-only directory took away and removes what is
// left, so the suite stays re-runnable (also under -count=2).
func (l Leftover) Remove(t *testing.T) {
	t.Helper()
	_ = filepath.WalkDir(l.path, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(l.path); err != nil {
		t.Fatalf("cannot remove the leftover %s: %v", l.path, err)
	}
}

// RequireGone requires the leftover to be gone.
func (l Leftover) RequireGone(t *testing.T) {
	t.Helper()
	if problem := absenceProblem(l.path); problem != "" {
		t.Fatalf("the leftover was not removed: %s", problem)
	}
}

// observedScratch is every absolute `<case>/dsh-upgrade.<digits>` that prefixes a
// string in any event this run recorded: the scratch directories the run itself
// named, as full paths. Deduplication is by path, not by basename, so two scratches
// with the same name under different parents are two entries.
//
// It replaces the Python suite's five checks for `pin-publish.*` at the case root,
// which were vacuous: the publication's work directory lives inside the owner's
// scratch, so a check at the root could never see it.
func observedScratch(t *testing.T, events []eventlog.Event, root string) []string {
	t.Helper()
	found := map[string]bool{}
	var scratch []string
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case string:
			marker := root + string(os.PathSeparator)
			at := strings.Index(typed, marker+"dsh-upgrade.")
			if at < 0 {
				return
			}
			// The whole path, root included: a basename would be resolved against this
			// process's working directory by the `os.Lstat` below, find nothing, and
			// report "gone" over a directory that never existed -- which is how these
			// five rows were vacuous while passing.
			path := typed[at:]
			if cut := strings.IndexAny(path[len(marker):], string(os.PathSeparator)); cut >= 0 {
				path = path[:len(marker)+cut]
			}
			if !scratchName(filepath.Base(path)) || found[path] {
				return
			}
			found[path] = true
			scratch = append(scratch, path)
		case map[string]any:
			for _, item := range typed {
				walk(item)
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	for _, event := range events {
		var decoded any
		decoder := json.NewDecoder(strings.NewReader(string(event.Value)))
		decoder.UseNumber()
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatalf("an event's value is not JSON: %v", err)
		}
		walk(decoded)
	}
	sort.Strings(scratch)
	return scratch
}

// scratchName reports whether a leaf is `dsh-upgrade.<digits>`.
func scratchName(leaf string) bool {
	if !strings.HasPrefix(leaf, "dsh-upgrade.") {
		return false
	}
	digits := strings.TrimPrefix(leaf, "dsh-upgrade.")
	if digits == "" {
		return false
	}
	for _, character := range digits {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

// RequireScratchGone requires at least one scratch directory this run named, and
// every one of them gone by `os.Lstat`.
func (f *Case) RequireScratchGone(t *testing.T, out Outcome) {
	t.Helper()
	for _, problem := range scratchProblems(t, out.events, f.root) {
		t.Fatalf("%s", problem)
	}
}

// RequireScratchNamed requires the run to have named at least one scratch directory under
// the case root, so a later absence is a measurement rather than a claim.
func (f *Case) RequireScratchNamed(t *testing.T, out Outcome) {
	t.Helper()
	if len(observedScratch(t, out.events, f.root)) == 0 {
		t.Fatalf("the run named no scratch directory under %s, so its absence is not measured", f.root)
	}
}

// RequireNoScratchAtRoot requires no `dsh-upgrade.*` directory at the case root: the scratch
// lives there because TMPDIR is the case, which the earlier legs prove.
func (f *Case) RequireNoScratchAtRoot(t *testing.T) {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(f.root, "dsh-upgrade.*"))
	if err != nil {
		t.Fatalf("cannot list the case root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("the refused run left scratch at the case root: %v", entries)
	}
}

// RequireOnlyRetainedScratch requires the printed retained directory to be the only
// `dsh-upgrade.*` directory left at the case root.
//
// The tail keeps the directories the caller names and removes every other one it
// registered; this writer registers exactly one scratch, so "the named one survives and
// nothing else does" is measured as one survivor -- and it is the directory the product
// printed, not one the row composed.
func (f *Case) RequireOnlyRetainedScratch(t *testing.T, report Report) {
	t.Helper()
	if report.retained == "" {
		t.Fatalf("the run named no retained directory, so its survival is not measured")
	}
	entries, err := filepath.Glob(filepath.Join(f.root, "dsh-upgrade.*"))
	if err != nil {
		t.Fatalf("cannot list the case root: %v", err)
	}
	if len(entries) != 1 || entries[0] != report.retained {
		t.Fatalf("the case root holds %v, want exactly the retained scratch %s", entries, report.retained)
	}
}

// scratchProblems is the check RequireScratchGone runs, as values: at least one
// scratch directory this run named, and every one of them gone.
func scratchProblems(t *testing.T, events []eventlog.Event, root string) []string {
	t.Helper()
	scratch := observedScratch(t, events, root)
	if len(scratch) == 0 {
		return []string{fmt.Sprintf("the run named no scratch directory under %s, so its absence is not measured", root)}
	}
	var problems []string
	for _, path := range scratch {
		if _, err := os.Lstat(path); err == nil {
			problems = append(problems, fmt.Sprintf("the run's scratch %s survived", path))
		} else if !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, fmt.Sprintf("cannot inspect %s: %v", path, err))
		}
	}
	return problems
}

// requireClean is the fake docker client's state: no container and no volume.
func (f *Case) requireClean() { f.requireCleanWith(f.fail) }

// RequireClean is requireClean for a row.
func (f *Case) RequireClean() { f.requireClean() }

// requireCleanWith is requireClean against a reporter, so a control can put each
// shape to the function the rows actually call rather than to its helper.
func (f *Case) requireCleanWith(r reporter) {
	r.Helper()
	for _, problem := range dockerStateProblems(requireRecord(r, f.state)) {
		r.Fatalf("%s", problem)
	}
}

// dockerStateProblems is the check requireClean runs, as values, so a control can put
// each shape to it. Both members must be *present* and of the expected shape before
// they can be empty: a struct decode turns an absent member into nil, which made `{}`
// and `{"containers":[]}` pass as "no state left behind".
func dockerStateProblems(body []byte) []string {
	var state map[string]any
	if err := json.Unmarshal(body, &state); err != nil {
		return []string{fmt.Sprintf("the docker state is not a JSON object: %v", err)}
	}
	containers, present := state["containers"]
	if !present {
		return []string{fmt.Sprintf("the docker state has no `containers` member: %s", strings.TrimSpace(string(body)))}
	}
	list, isList := containers.([]any)
	if !isList {
		return []string{fmt.Sprintf("the docker state's `containers` is %T, not a list", containers)}
	}
	volume, present := state["volume"]
	if !present {
		return []string{fmt.Sprintf("the docker state has no `volume` member: %s", strings.TrimSpace(string(body)))}
	}
	var problems []string
	if len(list) > 0 {
		problems = append(problems, fmt.Sprintf("the docker client left %d container(s) behind", len(list)))
	}
	if volume != nil {
		problems = append(problems, fmt.Sprintf("the docker client left a volume behind: %v", volume))
	}
	return problems
}

// dockerState is the fake docker client's state file, through requireRecord.
func (f *Case) dockerState() map[string]any {
	f.t.Helper()
	var state map[string]any
	if err := json.Unmarshal(requireRecord(f.t, f.state), &state); err != nil {
		f.t.Fatalf("the docker state is not JSON: %v", err)
	}
	return state
}

// RequireUploadedFinalInputs requires the gate to have uploaded exactly `want` files, every
// source a final input and none tentative.
func (f *Case) RequireUploadedFinalInputs(t *testing.T, want int) {
	t.Helper()
	state := f.dockerState()
	uploaded, _ := state["uploads"].(map[string]any)
	if len(uploaded) != want {
		t.Fatalf("the gate uploaded %d files, want exactly %d: %v", len(uploaded), want, state)
	}
	for _, source := range uploaded {
		text, isString := source.(string)
		if !isString {
			t.Fatalf("an upload source is %T, not a path", source)
		}
		if !strings.Contains(text, "/final/") || strings.Contains(text, "/tentative/") {
			t.Fatalf("the gate uploaded a source that is not a final input: %s", text)
		}
	}
}

// publishedWorkspace is the published workspace map, decoded through the composed
// helper's own parser: the grammar has one owner.
func (f *Case) PublishedWorkspace(t *testing.T) *orderedjson.Object {
	t.Helper()
	helper := filepath.Join(f.nativeContract, "recipe-contract")
	result := exec.Command(helper, "pnpm-yaml", f.targets[2])
	body, err := result.Output()
	if err != nil {
		t.Fatalf("cannot read the published workspace: %v", err)
	}
	value, err := orderedjson.Decode(body)
	if err != nil {
		t.Fatalf("the published workspace is not JSON: %v", err)
	}
	return requireObject(t, value, "the published workspace")
}

// requireObject is the object, or a failure naming what was there instead.
func requireObject(t *testing.T, value orderedjson.Value, where string) *orderedjson.Object {
	t.Helper()
	object, err := orderedjson.ObjectValue(value, where)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return object
}

// The rule every event comparison in this suite follows.
//
// An event identifies a process only by its **full recorded argv**; a kind identifies a
// class, and a prefix identifies a family. Nothing else may stand in. A nested
// `avm-pin dsh-upgrade --help` is the same kind and the same prefix as the entry point
// and a different process, so a kind test or a prefix test removes it from the child
// list instead of counting it -- which is a false green over every row that says no
// child ran.
// eventArgv is the recorder's joined argv, which is how an invocation is identified.
func eventArgv(event eventlog.Event) (string, bool) {
	if event.Kind != eventlog.KindAVMPin {
		return "", false
	}
	var argv []string
	if err := json.Unmarshal(event.Value, &argv); err != nil || len(argv) != 1 {
		return "", false
	}
	return argv[0], true
}

// Children are the events of every fixture-mediated child a run started, in order. It is
// opaque so a row can combine the legs of one case and ask what they started without
// holding the events themselves.
type Children struct{ events []eventlog.Event }

// Children are the events of every fixture-mediated child the run started, in order. The
// policy's own event is not a child: the avm-pin line is the entry point handing itself to
// the writer.
//
// The boundary, stated once here because the claim is read from this function: a "child"
// is a call the fixture answered, because the PATH routed the name to the fixture. A
// linked host tool (jq, dirname) is not a persona, so its invocation is not recorded and
// is not a child here; `bash` is one since #333, so a by-name shell is a child. What bounds
// the *exec* is not this log but the OS boundary in confinement.go: the rows that claim "no
// child" run confined, and requireConfined refuses an outcome that was not. Confinement
// still does not observe a swallowed denial, which declaredLimits states.
func (f *Case) Children(out Outcome) Children {
	var started []eventlog.Event
	removed := false
	for _, event := range out.events {
		if !removed {
			if argv, isRecorder := eventArgv(event); isRecorder && argv == out.entryPoint {
				removed = true
				continue
			}
		}
		started = append(started, event)
	}
	return Children{events: started}
}

// Append is one run's children followed by another's, so a case with several legs can ask
// the reference-floor question over all of them.
func (c Children) Append(other Children) Children {
	return Children{events: append(append([]eventlog.Event{}, c.events...), other.events...)}
}

// Len is how many children the combined runs started.
func (c Children) Len() int { return len(c.events) }

// RequireNoChildren requires no child at all, over a confined run: the event log carries
// nothing but the entry point's own recorder.
//
// The premise is the boundary, not the log: an unconfined run can exec by absolute path
// and is invisible here, so requireConfined refuses it first. The residue -- a subject
// that discards a denied exec -- is declared and witnessed in declaredLimits.
func (f *Case) RequireNoChildren(t *testing.T, out Outcome) {
	t.Helper()
	f.requireNoChildren(t, out)
}

func (f *Case) requireNoChildren(r reporter, out Outcome) {
	r.Helper()
	requireConfined(r, out, "RequireNoChildren")
	if started := f.Children(out); started.Len() != 0 {
		r.Fatalf("the refused run started fixture-mediated children: %v\n%s", childKinds(started.events), out.output)
	}
}

// RequireEveryKind requires every kind to appear among the children, so a reference floor
// is a measurement and not a list.
func (f *Case) RequireEveryKind(t *testing.T, children Children, kinds ...eventlog.Kind) {
	t.Helper()
	for _, kind := range kinds {
		if !hasKind(children.events, kind) {
			t.Fatalf("the reference floor records no %s child: %v", kind, childKinds(children.events))
		}
	}
}

// RequireGoVersionCallsOnly requires every go call to be a version check: the fixture's go
// refuses to build, so a build would be a fixture defect rather than the row's subject.
func (f *Case) RequireGoVersionCallsOnly(t *testing.T, children Children) {
	t.Helper()
	for _, call := range goCalls(t, Outcome{events: children.events}) {
		if len(call) == 0 || call[0] != "version" {
			t.Fatalf("a go call was %v, and the fixture's go refuses to build", call)
		}
	}
}

// requireConfined is the premise both no-child helpers read first, and it lives in one
// place because the sentence is the rule: whatever the event log says, a run that could
// exec by absolute path cannot support a no-child claim.
func requireConfined(r reporter, out Outcome, claim string) {
	r.Helper()
	if out.confinedBy == "" {
		r.Fatalf("%s: the no-child claim is read only over a confined run (#288); this run was not confined, so a child started by absolute path is invisible to it", claim)
	}
}

// RequireEntryPointRecorded requires the policy's own event, which is the premise every
// reading of a refusal is made over.
func (f *Case) RequireEntryPointRecorded(t *testing.T, out Outcome) {
	t.Helper()
	f.requireEntryPointRecorded(t, out)
}

func (f *Case) requireEntryPointRecorded(r reporter, out Outcome) {
	r.Helper()
	if !hasKind(out.events, eventlog.KindAVMPin) {
		r.Fatalf("the run recorded no avm-pin event, so its refusals are not measured\n%s", out.output)
	}
}

// RequireKindRole requires a child of one kind under one role.
func (f *Case) RequireKindRole(t *testing.T, out Outcome, kind eventlog.Kind, role eventlog.Role) {
	t.Helper()
	if !hasKindRole(out.events, kind, role) {
		t.Fatalf("the run recorded no %s %s event, so the rule that must precede it is not measured\n%s",
			kind, role, out.output)
	}
}

// RequireNoDockerChild requires the run to have started no fixture-mediated docker child.
//
// It is declared unconfined in declaredLimits, and that declaration is data this function
// enforces rather than a sentence beside it: these rows legitimately start python3, node
// and the positive path's host tools, so an exec allowlist for them would be the host. A
// confined outcome reaching this helper means the declaration is stale, and the failure
// says so.
func (f *Case) RequireNoDockerChild(t *testing.T, out Outcome) {
	t.Helper()
	f.requireNoDockerChild(t, out)
}

func (f *Case) requireNoDockerChild(r reporter, out Outcome) {
	r.Helper()
	if out.confinedBy != "" {
		r.Fatalf("RequireNoDockerChild is declared unconfined in declaredLimits, and this run was confined by %s: the declaration is over -- delete the entry and read the confined claim", out.confinedBy)
	}
	if hasKind(out.events, eventlog.KindDocker) {
		r.Fatalf("the refused run started a fixture-mediated docker child: %v", childKinds(f.Children(out).events))
	}
}

// RequireOnlyEntryPointEvents asserts a refused run's *whole* event list: every event
// must be the entry point's own recorder (`avm-pin`), the first must be that recorder,
// and any other event fails naming it. A kind list ("no npm, pnpm or docker") is a
// second reading of the grammar that the next persona is added to without anyone
// noticing -- a fixture-mediated `python3` child before a refusal is exactly that.
//
// It cannot see a child started by the entry interpreter's absolute path: the allowance
// must permit that file and no event names a path. unrecordedAllowances declares it; by
// name, `bash` is recorded (#333).
func (f *Case) RequireOnlyEntryPointEvents(t *testing.T, out Outcome) {
	t.Helper()
	f.requireOnlyEntryPointEvents(t, out)
}

func (f *Case) requireOnlyEntryPointEvents(r reporter, out Outcome) {
	r.Helper()
	requireConfined(r, out, "RequireOnlyEntryPointEvents")
	if len(out.events) == 0 {
		r.Fatalf("the run recorded no events at all, so its refusals are not measured\n%s", out.output)
		return
	}
	if len(out.events) != 1 {
		// Two invocations of the recorder are indistinguishable by kind; the second is a
		// call the policy did not make, and its argv is what names it.
		r.Fatalf("the refused run recorded %d events (%s), want exactly the entry point's own invocation (%s)\n%s",
			len(out.events), eventList(out.events), out.entryPoint, out.output)
		return
	}
	if got := eventArgvOf(out.events[0]); got != out.entryPoint {
		r.Fatalf("the run's only event is %s %s (%q), want the entry point's own invocation %q\n%s",
			out.events[0].Kind, string(out.events[0].Value), got, out.entryPoint, out.output)
	}
}

// RequireFirstEventIsEntryPoint is the prefix claim (#292, decision b): a run's *first*
// event is the policy handing itself to the writer, identified by its **full recorded
// argv**, and everything after it is whatever the row asserts about it by role. It does
// not assert the whole child sequence.
//
// The prefix and not the sequence, because a success or window row's subject is what the
// upgrade did: naming every reviewer-visible child in order would redden those rows on a
// legitimate reordering for no gain, while the class worth catching -- something ran
// before the entry point, which the product never does -- costs one assertion per row. The
// refusal rows assert the whole list instead (RequireOnlyEntryPointEvents), because there
// the list is the claim.
//
// Argv, not kind: a nested `avm-pin dsh-upgrade --help` is the same kind as the entry point
// and a different process, so a kind test -- or a prefix test -- would accept it. That is
// why the entry point's own argv is compared in full, exactly as Children removes it.
//
// The limit of the claim is declared, not left unsaid: these runs are unconfined, so a host
// program started by absolute path before the entry point records no event, and the prefix
// is a claim about the children the fixture answers. unconfinedInvisibilities names that
// entry -- claim, mutant, witness, reason -- and TestConfinementControl witnesses it from
// both sides.
func (f *Case) RequireFirstEventIsEntryPoint(t *testing.T, what string, out Outcome) {
	t.Helper()
	f.requireFirstEventIsEntryPoint(t, what, out)
}

func (f *Case) requireFirstEventIsEntryPoint(r reporter, what string, out Outcome) {
	r.Helper()
	if len(out.events) == 0 {
		r.Fatalf("%s recorded no events at all, so what ran before the entry point is not measured", what)
		return
	}
	if got := eventArgvOf(out.events[0]); got != out.entryPoint {
		r.Fatalf("%s begins with %s %s (%q), not the policy's own invocation %q: something ran before the entry point\n%s",
			what, out.events[0].Kind, string(out.events[0].Value), got, out.entryPoint, out.output)
	}
}

// RequireNoCopies requires the copy log to be absent: nothing was copied. A publication
// that reached its destination record but copied nothing is still "nothing was published",
// and the rows say which record is their subject.
func (f *Case) RequireNoCopies(t *testing.T) {
	t.Helper()
	if problem := absenceProblem(f.copiesLog()); problem != "" {
		t.Fatalf("the run copied something: %s", problem)
	}
}

// RequireNoPublication requires the publication's two records to be absent: the gate ran
// and nothing was copied or handed over.
func (f *Case) RequireNoPublication(t *testing.T) {
	t.Helper()
	for _, name := range []string{"copies.log", "destinations.json"} {
		path := filepath.Join(f.capture, name)
		if problem := absenceProblem(path); problem != "" {
			t.Fatalf("the gate failure published something: %s", problem)
		}
	}
}

// eventArgvOf is eventArgv or the empty string, for a message that prints what it got.
func eventArgvOf(event eventlog.Event) string {
	argv, _ := eventArgv(event)
	return argv
}

// childKinds names the kinds a run started, for a "no fixture-mediated child" failure.
func childKinds(events []eventlog.Event) []string {
	kinds := make([]string, 0, len(events))
	for _, event := range events {
		kinds = append(kinds, string(event.Kind))
	}
	return kinds
}

// eventList is every event as kind and value, for a failure that must name what it found
// rather than count it.
func eventList(events []eventlog.Event) string {
	parts := make([]string, 0, len(events))
	for _, event := range events {
		parts = append(parts, string(event.Kind)+" "+string(event.Value))
	}
	return strings.Join(parts, "; ")
}

// hasKind reports whether a run started a child of one kind.
func hasKind(events []eventlog.Event, kind eventlog.Kind) bool {
	for _, event := range events {
		if event.Kind == kind {
			return true
		}
	}
	return false
}

// hasKindRole reports whether a run recorded a child of one kind under one role.
func hasKindRole(events []eventlog.Event, kind eventlog.Kind, role eventlog.Role) bool {
	for _, event := range events {
		if event.Kind == kind && event.Role == role {
			return true
		}
	}
	return false
}

// managerRoles is the classification sequence of the manager calls.
func managerRoles(out Outcome) []eventlog.Role {
	var roles []eventlog.Role
	for _, event := range out.events {
		if event.Kind == eventlog.KindPNPM {
			roles = append(roles, event.Role)
		}
	}
	return roles
}

// npmQueries is every npm argv recorded under one role.
func npmQueries(t *testing.T, out Outcome, role eventlog.Role) [][]string {
	t.Helper()
	queries := [][]string{}
	for _, event := range out.events {
		if event.Kind != eventlog.KindNPM || event.Role != role {
			continue
		}
		var argv []string
		if err := json.Unmarshal(event.Value, &argv); err != nil {
			t.Fatalf("an npm event's value is not an argv: %v", err)
		}
		queries = append(queries, argv)
	}
	return queries
}

// dockerConfigs is the client configuration directory of every docker call, with
// nil for "the caller named none".
func dockerConfigs(t *testing.T, out Outcome) []*string {
	t.Helper()
	configs := []*string{}
	for _, event := range out.events {
		if event.Kind != eventlog.KindDocker {
			continue
		}
		var value struct {
			Args   []string `json:"args"`
			Config *string  `json:"config"`
		}
		if err := json.Unmarshal(event.Value, &value); err != nil {
			t.Fatalf("a docker event's value is not the recorded shape: %v", err)
		}
		configs = append(configs, value.Config)
	}
	return configs
}

// goCalls is every go argv recorded.
func goCalls(t *testing.T, out Outcome) [][]string {
	t.Helper()
	calls := [][]string{}
	for _, event := range out.events {
		if event.Kind != eventlog.KindGo {
			continue
		}
		var argv []string
		if err := json.Unmarshal(event.Value, &argv); err != nil {
			t.Fatalf("a go event's value is not an argv: %v", err)
		}
		calls = append(calls, argv)
	}
	return calls
}

// requireExactlyOneQuery is the one npm query under a role, with the failure text naming
// the role and the queries.
func requireExactlyOneQuery(t *testing.T, out Outcome, role eventlog.Role) []string {
	t.Helper()
	queries := npmQueries(t, out, role)
	if len(queries) != 1 {
		t.Fatalf("npm %s queries %v, want exactly one", role, queries)
	}
	return queries[0]
}

// RequireQueries is E8 and E9: exactly one dist-tags query and exactly one metadata
// query, each compared as a whole argv.
//
// The Python rows used `next(q for q in queries if 'dist-tags' in q)`, which folds
// the collection to its first element: a second query, or a query for another
// package, was invisible. Here the role is what the fixture recorded and the count
// is exact.
func (f *Case) RequireQueries(t *testing.T, out Outcome, selection string) {
	t.Helper()
	resolver := requireExactlyOneQuery(t, out, eventlog.RoleDistTags)
	want := []string{"view", "@deepseek-ai/dsh", "dist-tags", "versions", "time", "--json"}
	if strings.Join(resolver, " ") != strings.Join(want, " ") {
		t.Fatalf("npm dist-tags queries %v, want %v", resolver, want)
	}
	metadata := requireExactlyOneQuery(t, out, eventlog.RoleMetadata)
	want = []string{"view", "@deepseek-ai/dsh@" + selection, "version", "dist", "peerDependencies", "--json"}
	if strings.Join(metadata, " ") != strings.Join(want, " ") {
		t.Fatalf("npm metadata queries %v, want %v", metadata, want)
	}
}

// RequireManagerCalls is E7 and E13: four manager calls -- two version checks, the
// tentative resolution, and the final preparation -- in that role order, each
// having passed the fake's own policy checks (a missing flag is a violation the
// funnel refuses), and no Docker container or volume left behind.
func (f *Case) RequireManagerCalls(t *testing.T, out Outcome) {
	t.Helper()
	roles := managerRoles(out)
	want := []eventlog.Role{eventlog.RoleVersion, eventlog.RoleResolve, eventlog.RoleVersion, eventlog.RoleResolve}
	if len(roles) != len(want) {
		t.Fatalf("the manager was called %d times (%v), want %d", len(roles), roles, len(want))
	}
	for index := range want {
		if roles[index] != want[index] {
			t.Fatalf("the manager role sequence %v, want %v", roles, want)
		}
	}
}

// RequireRealGate is the real focused gate's own claims: its success line precedes
// the publication's report on the one combined stream (E10), the capture exists
// (E11), and the client really uploaded the four final inputs (E12).
func (f *Case) RequireRealGate(t *testing.T, out Outcome) {
	t.Helper()
	gate := "standard-node-consumers: dsh PASS"
	if !strings.Contains(out.output, gate) {
		t.Fatalf("expected the output to carry %q\n%s", gate, out.output)
	}
	at := strings.Index(out.output, gate)
	published := strings.Index(out.output, "==> pinned @deepseek-ai/dsh@")
	if published < 0 {
		t.Fatalf("the output carries no pinned line\n%s", out.output)
	}
	if at > published {
		t.Fatalf("the gate's success line follows the publication's report\n%s", out.output)
	}
	// E11: the capture exists and is a non-empty record, read through the accessor
	// that refuses a missing or empty one.
	if steps := f.CopySteps(); len(steps) == 0 {
		t.Fatalf("the capture holds no copy steps")
	}
	// E12: exactly four uploads, every source under /final/, none tentative.
	f.RequireUploadedFinalInputs(t, 4)
}

// RequireSelection is E2-E6: the pinned dependency, the label, the absence of the
// old pnpm label, the helper's own bytes for the Dockerfile, and the untouched
// pnpm pin.
func (f *Case) RequireSelection(t *testing.T, selection string) {
	t.Helper()
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(f.Read(t, Manifest), &manifest); err != nil {
		t.Fatalf("the published package.json is not JSON: %v", err)
	}
	if got := manifest.Dependencies["@deepseek-ai/dsh"]; got != selection {
		t.Fatalf("package.json selects %q, want %q", got, selection)
	}
	dockerfile := string(f.Read(t, Dockerfile))
	if !strings.Contains(dockerfile, "${AGENT_VERSION_DSH:-"+selection+"}") {
		t.Fatalf("the Dockerfile does not carry the %s label fallback", selection)
	}
	if strings.Contains(dockerfile, "org.agent-vm.version.pnpm=") {
		t.Fatalf("the Dockerfile still carries the retired pnpm label")
	}
	// The subject is the helper the run uses: the suite runs dockerfile-label.sh on
	// the original bytes, so a hand-written regex here cannot agree with a broken
	// helper.
	if got := f.Read(t, Dockerfile); string(got) != string(f.DockerfileWithLabel(selection)) {
		t.Fatalf("the Dockerfile is not the helper's own bytes for %s:\n%s", selection, diffBody(f.DockerfileWithLabel(selection), got))
	}
	repository := harness.Repository(t)
	if got := f.Read(t, "images/pnpm/pin.json"); string(got) !=
		string(harness.ReadFile(t, repository+"/images/pnpm/pin.json")) {
		t.Fatalf("images/pnpm/pin.json changed")
	}
}

// RequireTargetUnchanged requires one of the five published targets to still hold the bytes
// the case committed. The index is the pins file's order, which is the publication's.
func (f *Case) RequireTargetUnchanged(t *testing.T, index int) {
	t.Helper()
	body := harness.ReadFile(t, f.targets[index])
	if string(body) != string(f.before[index]) {
		t.Fatalf("%s changed: %s", filepath.Base(f.targets[index]), diffBody(f.before[index], body))
	}
}

// RequireTargetChanged requires one target to have moved off its committed bytes.
func (f *Case) RequireTargetChanged(t *testing.T, index int) {
	t.Helper()
	body := harness.ReadFile(t, f.targets[index])
	if string(body) == string(f.before[index]) {
		t.Fatalf("destination %d is back to the committed bytes, and the refused restore was supposed to leave it published", index)
	}
}

// RequireRestoreIncomplete is the owner's own line for a refused restore: the message names
// the destination, which is the only evidence left when the staged bytes equal the
// committed ones.
func (f *Case) RequireRestoreIncomplete(t *testing.T, out Outcome, index int) {
	t.Helper()
	needle := fmt.Sprintf("restore incomplete (%s: ", f.targets[index])
	if !strings.Contains(out.output, needle) {
		t.Fatalf("expected the output to carry %q\n%s", needle, out.output)
	}
}

// RequireManifestCarries requires the published manifest to carry a substring.
func (f *Case) RequireManifestCarries(t *testing.T, needle string) {
	t.Helper()
	if body := string(f.Read(t, Manifest)); !strings.Contains(body, needle) {
		t.Fatalf("the published package.json does not carry %q:\n%s", needle, body)
	}
}

// RequireDockerfileCarries requires the published Dockerfile to carry a substring.
func (f *Case) RequireDockerfileCarries(t *testing.T, needle string) {
	t.Helper()
	if body := string(f.Read(t, Dockerfile)); !strings.Contains(body, needle) {
		t.Fatalf("the published Dockerfile does not carry %q:\n%s", needle, body)
	}
}

// RequireBackups compares every retained backup with the bytes the case started
// with. The five are compared, not a sample: a backup set that lost one is exactly
// what "the complete backup set" claims it has not.
func (f *Case) RequireBackups(t *testing.T, report Report) {
	t.Helper()
	for index, original := range f.before {
		body := harness.ReadFile(t, filepath.Join(report.retained, "backup", fmt.Sprint(index)))
		if string(body) != string(original) {
			t.Fatalf("backup/%d does not hold the committed bytes: %s", index, diffBody(original, body))
		}
	}
}

// RequireRetainedInputs compares the four staged inputs under the retained directory with
// the bytes the case started with. It is RequireBackups' claim for a retained
// *preparation*: a retained directory is the way back only if its inputs are the committed
// ones, and the names are the ones the writer stages them under.
func (f *Case) RequireRetainedInputs(t *testing.T, report Report) {
	t.Helper()
	if report.retained == "" {
		t.Fatalf("the run named no retained directory, so its material is not measured")
	}
	for index, name := range inputs {
		body := harness.ReadFile(t, filepath.Join(report.retained, "final", name))
		if string(body) != string(f.before[index]) {
			t.Fatalf("final/%s does not hold the committed bytes: %s", name, diffBody(f.before[index], body))
		}
	}
}

// RequireDockerConfigIsOperator requires every docker call to have been given exactly the
// operator's own configuration directory, so neither the redirect's HOME nor an invented
// path was used. The count is asserted first: over an empty list "every config is the
// operator's" would be green and would measure nothing.
func (f *Case) RequireDockerConfigIsOperator(t *testing.T, out Outcome) {
	t.Helper()
	configs := dockerConfigs(t, out)
	if len(configs) == 0 {
		t.Fatalf("the gate ran no docker client, so its configuration is not measured\n%s", out.output)
	}
	operator := filepath.Join(suite.operatorHome, ".docker")
	for _, config := range configs {
		if config == nil {
			t.Fatalf("a docker event recorded no configuration, want the operator's")
		}
		if *config != operator {
			t.Fatalf("the docker client was given %s, want the operator's %s", *config, operator)
		}
	}
}

// RequireBareDockerAbsent requires a caller with neither DOCKER_CONFIG nor $HOME/.docker to
// have had no directory invented for it.
func (f *Case) RequireBareDockerAbsent(t *testing.T) {
	t.Helper()
	if problem := absenceProblem(filepath.Join(suite.bareHome, ".docker")); problem != "" {
		t.Fatalf("a bare home gained a docker configuration: %s", problem)
	}
}

// recordBody is a child-written record file, read through the record rule: a marker is not a
// case file, so a name that climbs or reaches a link is refused here as it is everywhere
// else.
func (f *Case) recordBody(t *testing.T, relative string) []byte {
	t.Helper()
	path, problem := f.resolveRecord(relative)
	if problem != "" {
		t.Fatalf("%s", problem)
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the record %s cannot be read: %v", relative, err)
		return nil
	}
	return body
}

// ReadPid is a record file holding one pid: a manager or a nested manager that wrote it once
// it started.
func (f *Case) ReadPid(t *testing.T, relative string) int {
	t.Helper()
	body := strings.TrimSpace(string(f.recordBody(t, relative)))
	pid := 0
	for _, character := range body {
		if character < '0' || character > '9' {
			t.Fatalf("%s holds %q, not a pid", relative, body)
		}
		pid = pid*10 + int(character-'0')
	}
	if pid <= 0 {
		t.Fatalf("%s holds no pid", relative)
	}
	return pid
}

// ReadPids is a record file holding one pid per line.
func (f *Case) ReadPids(t *testing.T, relative string) []int {
	t.Helper()
	body := f.recordBody(t, relative)
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		pid := 0
		for _, character := range line {
			if character < '0' || character > '9' {
				t.Fatalf("%s holds %q, not a pid", relative, line)
			}
			pid = pid*10 + int(character-'0')
		}
		pids = append(pids, pid)
	}
	return pids
}

// MarkerPresent is whether a record file a child was asked to write is there, refusing every
// error but absence.
func (f *Case) MarkerPresent(t *testing.T, relative string) bool {
	t.Helper()
	path, problem := f.resolveRecord(relative)
	if problem != "" {
		t.Fatalf("%s", problem)
		return false
	}
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true
	case errors.Is(err, fs.ErrNotExist):
		return false
	default:
		t.Fatalf("cannot inspect the record %s: %v", relative, err)
		return false
	}
}

// ManagerPid is the pid a manager wrote into its ready marker, as JSON.
func (f *Case) ManagerPid(t *testing.T, relative string) int { return f.managerPid(t, relative) }

// managerPid is the pid a manager wrote into its ready marker, as JSON.
func (f *Case) managerPid(t *testing.T, relative string) int {
	t.Helper()
	var marker struct {
		Pid int `json:"pid"`
	}
	if err := json.Unmarshal(f.recordBody(t, relative), &marker); err != nil {
		t.Fatalf("the manager's ready marker is unreadable: %v", err)
	}
	if marker.Pid <= 0 {
		t.Fatalf("the manager's ready marker holds no pid: %d", marker.Pid)
	}
	return marker.Pid
}

// RequireDirectory is an `os.Lstat` at a path that must be a directory.
func requireDirectory(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s is missing: %v", path, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", path)
	}
}

// requireRegular is an `os.Lstat` at a path that must be a regular file.
func requireRegular(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s is missing: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular file", path)
	}
}
