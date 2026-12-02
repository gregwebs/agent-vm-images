package dshupgrade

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
)

// requireRecord reads a file a case asserts on, refusing a missing, unreadable or
// empty one.
//
// An assertion green over an artefact that is missing, empty or the wrong shape
// is the failure mode this accessor exists to prevent: a `copies.log` that does
// not exist would otherwise yield an empty walk, which equals the walk of a
// publication that copied nothing.
func requireRecord(t reporter, path string) []byte {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("the record %s is missing: %v", path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("the record %s is not a regular file", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the record %s cannot be read: %v", path, err)
	}
	if len(body) == 0 {
		t.Fatalf("the record %s is empty", path)
	}
	return body
}

// copies is the destination indices the publication's own copy hook recorded, in
// order, for one kind of step.
//
// Every line must be one of the three documented shapes: an unrecognised line is
// a failure rather than a line to skip, because a hook that started writing a
// fourth shape would otherwise compare as a shorter walk.
func (f *caseFixture) copies(kind string) []int {
	f.t.Helper()
	body := requireRecord(f.t, f.copiesLog())
	indices := []int{}
	for index, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		fields := strings.Split(line, " ")
		if len(fields) != 2 {
			f.t.Fatalf("the copy log line %d is %q, want a step and one index", index+1, line)
		}
		step, position := fields[0], fields[1]
		switch step {
		case "backup", "publish", "restore":
		default:
			f.t.Fatalf("the copy log line %d names the unknown step %q", index+1, step)
		}
		number := 0
		if _, err := fmt.Sscanf(position, "%d", &number); err != nil {
			f.t.Fatalf("the copy log line %d has the index %q, which is not a number", index+1, position)
		}
		if step == kind {
			indices = append(indices, number)
		}
	}
	return indices
}

// copySteps is every step the copy log recorded, in order, as "step index". It is
// what a case asserts on when the subject is the absence of a step.
func (f *caseFixture) copySteps() []string {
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

// destinations is the five targets the publication was handed, in order.
func (f *caseFixture) destinations() []string {
	f.t.Helper()
	body := requireRecord(f.t, filepath.Join(f.capture, "destinations.json"))
	var recorded []string
	if err := json.Unmarshal(body, &recorded); err != nil {
		f.t.Fatalf("the destinations record is not a JSON string list: %v", err)
	}
	return recorded
}

// ownerReport is the owner's own lines, split by what they say.
type ownerReport struct {
	retained string
	owner    string
	cleanup  []string
}

// ownerLines reads the owner's three lines and reports every way the output is
// not zero-or-one-of-a-kind.
//
// A helper that folded a collection to its first element is how a case reports
// "one line" over an output that printed two, so two lines of one kind is a
// problem rather than "the first one", and a relative path is a problem: the
// owner printed an absolute directory or it printed something else.
func ownerLines(output string) (ownerReport, []string) {
	var report ownerReport
	var problems []string
	for _, line := range strings.Split(output, "\n") {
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

// ownerReportOrFail is ownerLines for a case.
func ownerReportOrFail(t *testing.T, output string) ownerReport {
	t.Helper()
	report, problems := ownerLines(output)
	for _, problem := range problems {
		t.Fatalf("%s\n%s", problem, output)
	}
	return report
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

// requireScratchGone requires at least one scratch directory this run named, and
// every one of them gone by `os.Lstat`.
func requireScratchGone(t *testing.T, events []eventlog.Event, root string) {
	t.Helper()
	for _, problem := range scratchProblems(t, events, root) {
		t.Fatalf("%s", problem)
	}
}

// scratchProblems is the check requireScratchGone runs, as values: at least one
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

// reporter is the failure surface the require helpers write to: *testing.T in a case,
// and a recorder in the control that drives them with a bad state on purpose.
type reporter interface {
	Helper()
	Fatalf(format string, args ...any)
}

// requireClean is the fake docker client's state: no container and no volume.
func (f *caseFixture) requireClean() { f.requireCleanWith(f.fail) }

// requireCleanWith is requireClean against a reporter, so a control can put each
// shape to the function the rows actually call rather than to its helper.
func (f *caseFixture) requireCleanWith(r reporter) {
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
func (f *caseFixture) dockerState() map[string]any {
	f.t.Helper()
	var state map[string]any
	if err := json.Unmarshal(requireRecord(f.t, f.state), &state); err != nil {
		f.t.Fatalf("the docker state is not JSON: %v", err)
	}
	return state
}

// requireContains is a positive assertion on the product's own words, with the
// failure text the mutation table refers to.
func requireContains(t *testing.T, output, needle string) {
	t.Helper()
	if !strings.Contains(output, needle) {
		t.Fatalf("expected the output to carry %q\n%s", needle, output)
	}
}

// requireAbsentText is a negative assertion whose premise the caller has already
// established in the same case; the message names what was there.
func requireAbsentText(t *testing.T, output, needle string) {
	t.Helper()
	if strings.Contains(output, needle) {
		t.Fatalf("the output carries %q\n%s", needle, output)
	}
}

// publishedWorkspace is the published workspace map, decoded through the composed
// helper's own parser: the grammar has one owner.
func (f *caseFixture) publishedWorkspace() *orderedjson.Object {
	f.t.Helper()
	helper := filepath.Join(f.nativeContract, "recipe-contract")
	result := exec.Command(helper, "pnpm-yaml", f.targets[2])
	body, err := result.Output()
	if err != nil {
		f.t.Fatalf("cannot read the published workspace: %v", err)
	}
	value, err := orderedjson.Decode(body)
	if err != nil {
		f.t.Fatalf("the published workspace is not JSON: %v", err)
	}
	return requireObject(f.t, value, "the published workspace")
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

// children are the events of every fixture-mediated child the run started,
// in order. The policy's own event is not a child: the avm-pin line is the entry point
// handing itself to the writer.
//
// The limit, stated where the claim is read: the fixture records a child because the
// PATH routed its name to the fixture, so a subject that execs an *absolute* path with
// its own PATH is outside this boundary and no event, sentinel or closed PATH can see
// it. Confinement at the OS level is #288; a userspace harness cannot make this claim
// stronger. What it can do is keep the two directions it *can* see red -- the `npx`
// sentinel (a PATH lookup routed to the fixture, which records a violation) and
// `curl --version` on a closed PATH (status 127, the child cannot run at all).
func children(out outcome) []eventlog.Event {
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
	return started
}

// requireOnlyEntryPointEvents asserts a refused run's *whole* event list: every event
// must be the entry point's own recorder (`avm-pin`), the first must be that recorder,
// and any other event fails naming it. A kind list ("no npm, pnpm or docker") is a
// second reading of the grammar that the next persona is added to without anyone
// noticing -- a fixture-mediated `python3` child before a refusal is exactly that.
func requireOnlyEntryPointEvents(t *testing.T, out outcome, wantArgv []string) {
	t.Helper()
	if len(out.events) == 0 {
		t.Fatalf("the run recorded no events at all, so its refusals are not measured")
	}
	if len(out.events) != 1 {
		// Two invocations of the recorder are indistinguishable by kind; the second is a
		// call the policy did not make, and its argv is what names it.
		for index, event := range out.events {
			t.Logf("event %d: %s %s", index+1, event.Kind, string(event.Value))
		}
		t.Fatalf("the refused run recorded %d events, want exactly the entry point's own invocation (%s)",
			len(out.events), strings.Join(wantArgv, " "))
	}
	if got, want := eventArgvOf(out.events[0]), strings.Join(wantArgv, " "); got != want {
		t.Fatalf("the run's only event is %s %s (%q), want the entry point's own invocation %q",
			out.events[0].Kind, string(out.events[0].Value), got, want)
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

// hasKind reports whether a run started a child of one kind.
func hasKind(events []eventlog.Event, kind eventlog.Kind) bool {
	for _, event := range events {
		if event.Kind == kind {
			return true
		}
	}
	return false
}

// managerRoles is the classification sequence of the manager calls.
func managerRoles(out outcome) []eventlog.Role {
	var roles []eventlog.Role
	for _, event := range out.events {
		if event.Kind == eventlog.KindPNPM {
			roles = append(roles, event.Role)
		}
	}
	return roles
}

// npmQueries is every npm argv recorded under one role.
func npmQueries(t *testing.T, out outcome, role eventlog.Role) [][]string {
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
func dockerConfigs(t *testing.T, out outcome) []*string {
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
func goCalls(t *testing.T, out outcome) [][]string {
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

// requireExactlyOneQuery is requireOne over an npm query role, with the failure
// text naming the role and the queries.
func requireExactlyOneQuery(t *testing.T, out outcome, role eventlog.Role) []string {
	t.Helper()
	queries := npmQueries(t, out, role)
	if len(queries) != 1 {
		t.Fatalf("npm %s queries %v, want exactly one", role, queries)
	}
	return queries[0]
}

var _ = harness.ReadFile

// jsonUnmarshal decodes one fixture file into a value.
func jsonUnmarshal(body []byte, value any) error { return json.Unmarshal(body, value) }
