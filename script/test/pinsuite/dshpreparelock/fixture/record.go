package fixture

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// storeCall is the envelope call: the identity check runs first and takes no store, and the
// resolution or install after it is the call whose private store is the claim.
const storeCall = 1

// missingStoreValue is what the manager records when the last `--store-dir` it was handed had no
// value: a manager refuses that option rather than keeping the one before it.
const missingStoreValue = "<missing --store-dir value>"

// managerStateDirs are the six private-state directories every manager call is handed, by the
// variable the driver exports and the directory name inside the invocation's scratch.
//
// The coupling to the product's layout is deliberate and stated once: `processEnvironment` in
// `internal/dsh/manager.go` names these six and the directories under the invocation's work, so a
// rename there must change this table -- and if only one side changes, the diagnostic names the
// variable and both paths.
var managerStateDirs = []struct{ variable, directory string }{
	{"HOME", "home"},
	{"XDG_CONFIG_HOME", "config"},
	{"XDG_CACHE_HOME", "cache"},
	{"XDG_DATA_HOME", "data"},
	{"XDG_STATE_HOME", "state"},
	{"TMPDIR", "tmp"},
}

// callBlock is one manager invocation's recorded environment and facts. The manager writes the
// block when the invocation ends, so its facts are inside the call that produced them and the
// terminator can never arrive before them.
type callBlock struct {
	index  int
	values map[string]string
	facts  map[string]string
}

// Call is one manager invocation the validator accepted: its environment block and its facts.
// The record it came from is not reachable from here, so a row cannot read a line the validator
// has not read.
type Call struct {
	block callBlock
}

// Index is the call's position in the invocation sequence, counting from one.
func (c Call) Index() int { return c.block.index }

// Value is one value of this call's environment block -- its working directory, its scratch, its
// private state -- read from this call only.
func (c Call) Value(t *testing.T, key string) string {
	t.Helper()
	value, recorded := c.block.values[key]
	if !recorded {
		t.Fatalf("call %d recorded no %s", c.block.index, key)
	}
	return value
}

// Facts is this call's fact block: what the manager learned after its argv was recorded.
func (c Call) Facts() Facts {
	return Facts{index: c.block.index, values: c.block.facts}
}

// Facts is one call's fact block, named with the call it belongs to so a failure says whose fact
// was missing: a fact cannot be read from a neighbouring call, which is what "the last line in
// the log" allowed.
type Facts struct {
	index  int
	values map[string]string
}

// Require is one fact this call recorded.
func (f Facts) Require(t *testing.T, key string) string {
	t.Helper()
	value, recorded := f.values[key]
	if !recorded {
		t.Fatalf("call %d recorded no %s", f.index, key)
	}
	return value
}

// Get is one fact and whether this call recorded it.
func (f Facts) Get(key string) (string, bool) {
	value, recorded := f.values[key]
	return value, recorded
}

// checkManagerState parses the record, requires one block per invocation, and checks every
// call's private state and store. It is the single statement of the private-state rule, and every
// accessor a row can call runs it: Argv, Calls, Call, Env, EnvValues, InstallCall, RequireSeed,
// RequireCalls and the rest all go through here, and so do Prepare, Install, StartPrepare and
// StartInstall through runEntry and Entry.Wait.
func (c *Case) checkManagerState(t *testing.T) []Call {
	t.Helper()
	c.settle(t)
	blocks, err := parseCallBlocks(c.envLog)
	if err != nil {
		t.Fatalf("%v", err)
	}
	invocations := len(c.rawManagerLines(t))
	if invocations != len(blocks) {
		t.Fatalf("the manager ran %d time(s) and recorded %d environment block(s): %s",
			invocations, len(blocks), blockShortfall(invocations, len(blocks)))
	}
	for _, block := range blocks {
		facts := blockFacts(block, c.run.fixtureRoot)
		if len(facts.scratches) != 1 {
			t.Fatalf("call %d saw %d invocation scratches, and its private state is one invocation's: %v",
				block.index, len(facts.scratches), facts.scratches)
		}
		links, reals := statePairs(t, block)
		for _, state := range managerStateDirs {
			value := block.values[state.variable]
			expected := filepath.Join(facts.scratches[0], state.directory)
			if value != expected {
				t.Fatalf("call %d: %s is %q, and this invocation's private %s is %q",
					block.index, state.variable, value, state.variable, expected)
			}
			if links[state.variable] != "no" {
				t.Fatalf("call %d: %s is a symlink, so the bytes would land outside this invocation's scratch: %s",
					block.index, state.variable, value)
			}
			if reals[state.variable] != filepath.Join(facts.resolved[0], state.directory) {
				t.Fatalf("call %d: %s resolves to %q, which is not this invocation's private %s %q",
					block.index, state.variable, reals[state.variable], state.variable,
					filepath.Join(facts.resolved[0], state.directory))
			}
		}
		// Only the envelope call carries a store: the identity check runs before it and takes
		// none, which is the product's own order. The envelope call is the last one.
		if block.index == len(blocks) && len(blocks) > 1 {
			if err := storeProblem(facts); err != nil {
				t.Fatalf("call %d: %v", block.index, err)
			}
		}
	}
	calls := make([]Call, len(blocks))
	for index, block := range blocks {
		calls[index] = Call{block: block}
	}
	return calls
}

// Calls is every manager invocation, validated.
func (c *Case) Calls(t *testing.T) []Call {
	t.Helper()
	return c.checkManagerState(t)
}

// Call is the manager invocation at index, validated, so a row names a call by number and gets
// that call's evidence back.
func (c *Case) Call(t *testing.T, index int) Call {
	t.Helper()
	calls := c.checkManagerState(t)
	if index >= len(calls) {
		t.Fatalf("the manager recorded %d calls, and call %d was asked for", len(calls), index+1)
	}
	return calls[index]
}

// RequireCalls asserts the exact sequence of manager invocations. An empty expectation is how a
// row proves it started no manager at all.
func (c *Case) RequireCalls(t *testing.T, want string) {
	t.Helper()
	if actual := c.managerCalls(t); actual != want {
		t.Fatalf("unexpected manager calls:\n--- expected\n%s\n--- actual\n%s", want, actual)
	}
}

// managerCalls is the fake manager's own record of the argv it was started with, as one string.
func (c *Case) managerCalls(t *testing.T) string {
	t.Helper()
	c.checkManagerState(t)
	return string(harness.ReadFile(t, c.managerLog))
}

// rawManagerLines is the argv record without validation, for the validator itself.
func (c *Case) rawManagerLines(t *testing.T) []string {
	t.Helper()
	record := strings.TrimRight(string(harness.ReadFile(t, c.managerLog)), "\n")
	if record == "" {
		return nil
	}
	return strings.Split(record, "\n")
}

// RequireTwoCalls asserts the identity check followed by exactly one envelope call and returns
// the second call: every case about a manager-driven outcome is that shape.
func (c *Case) RequireTwoCalls(t *testing.T) Call {
	t.Helper()
	calls := c.checkManagerState(t)
	if len(calls) != 2 {
		t.Fatalf("exactly two manager calls expected, got %d:\n%s", len(calls), c.managerCalls(t))
	}
	if lines := c.rawManagerLines(t); lines[0] != identityCall {
		t.Fatalf("the first manager call must be the identity check, got %q", lines[0])
	}
	return calls[1]
}

// RequireResolutionFlags asserts the second call is the unseeded lockfile-only resolution, with
// the policy flags and an invocation-private store.
func (c *Case) RequireResolutionFlags(t *testing.T) {
	t.Helper()
	c.RequireTwoCalls(t)
	second := c.rawManagerLines(t)[1]
	for _, flag := range resolutionFlags {
		if !strings.Contains(second, " "+flag) {
			t.Fatalf("manager call missing %s: %s", flag, second)
		}
	}
	if strings.Contains(second, "--prod ") {
		t.Fatalf("the resolution must not be a production install: %s", second)
	}
	c.requirePrivateStore(t, storeCall)
}

// RequireFrozenInstallFlags asserts the second call is the frozen production install.
func (c *Case) RequireFrozenInstallFlags(t *testing.T) {
	t.Helper()
	c.RequireTwoCalls(t)
	second := c.rawManagerLines(t)[1]
	if !strings.HasPrefix(second, "install --prod --frozen-lockfile ") {
		t.Fatalf("not a frozen production install: %s", second)
	}
	for _, flag := range frozenInstallFlags {
		if !strings.Contains(second, " "+flag) {
			t.Fatalf("install call missing %s: %s", flag, second)
		}
	}
	if strings.Contains(second, "--no-optional") {
		t.Fatalf("install must retain optionals: %s", second)
	}
	c.requirePrivateStore(t, storeCall)
}

// requirePrivateStore asserts the store the *manager* says it would use is this invocation's
// own. The block it reads is the one the manager writes for that call, and checkManagerState has
// already refused a record whose blocks do not match its invocations.
func (c *Case) requirePrivateStore(t *testing.T, call int) {
	t.Helper()
	blocks, err := parseCallBlocks(c.envLog)
	if err != nil {
		t.Fatalf("%v", err)
	}
	if call >= len(blocks) {
		t.Fatalf("the manager recorded %d calls, and the store-bearing one is %d", len(blocks), call+1)
	}
	if err := storeProblem(blockFacts(blocks[call], c.run.fixtureRoot)); err != nil {
		t.Fatalf("manager call %d: %v", call+1, err)
	}
}

// RequireSeed asserts the single resolution's own record: the staged lock's dsh selection when
// one was staged, `none` when the resolution started without it. An empty expectation means no
// resolution ran.
func (c *Case) RequireSeed(t *testing.T, want string) {
	t.Helper()
	c.checkManagerState(t)
	// The fake manager writes one line, so the record is compared the way `$(cat)` read it.
	if actual := strings.TrimSpace(string(harness.ReadFile(t, c.stageLog))); actual != want {
		t.Fatalf("resolver seed: expected %q, got %q", want, actual)
	}
}

// Env is the first recorded value of one manager environment key.
func (c *Case) Env(t *testing.T, key string) string {
	t.Helper()
	values := c.EnvValues(t, key)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// EnvValues is every recorded value of one key, one per manager call: the fake appends one block
// per invocation, so a call whose environment differs cannot hide behind the first one.
func (c *Case) EnvValues(t *testing.T, key string) []string {
	t.Helper()
	c.checkManagerState(t)
	var values []string
	for _, line := range strings.Split(string(harness.ReadFile(t, c.envLog)), "\n") {
		if value, found := strings.CutPrefix(line, key+"="); found {
			values = append(values, value)
		}
	}
	return values
}

// InstallCall is the call that ran the frozen install: the argv log has one line per call, so
// the block whose argv names `install --prod` is the one whose facts the layout rows read.
func (c *Case) InstallCall(t *testing.T) Call {
	t.Helper()
	calls := c.checkManagerState(t)
	for _, call := range calls {
		if strings.HasPrefix(c.rawManagerLines(t)[call.Index()-1], "install --prod ") {
			return call
		}
	}
	t.Fatalf("no manager call was a frozen install: %s", c.managerCalls(t))
	return Call{}
}

// storeFacts is everything the store assertion is allowed to know, read from one block.
type storeFacts struct {
	scratches       []string // the entries the invocation created, as spelled
	resolved        []string // the same entries resolved, or "<symlink>" for a link
	home            string
	homeReal        string
	homeLink        string
	store           string
	storeLink       string
	storeKind       string
	storeParentReal string
	root            string
}

// storeKindWords names a recorded store shape for a diagnostic. A shape this package does not
// know is refused rather than accepted: a fact the checker cannot read is not a directory either.
var storeKindWords = map[string]string{
	"file":  "a regular file",
	"other": "a special file",
}

// storeProblem is the whole of what "this invocation's own store" means, as a value: the one
// scratch the invocation created, the HOME and store the manager was given both as spelled and
// as resolved, the shape of the store path, and the root the scratch lives under.
//
// The spelling comparisons are exact, not cleaned: a normalised spelling (`<scratch>/./home`) is
// a different spelling, and comparing the resolution instead would accept it -- which is why the
// two rules are separate statements with separate diagnostics. The same exactness is what refuses
// an *equivalent* in-tree spelling whose parent is a link that resolves to the same directory:
// the shape resolves to the private HOME and is still refused, and a resolution-only rule would
// accept a path whose parent a later link can repoint.
func storeProblem(facts storeFacts) error {
	switch {
	case len(facts.scratches) == 0:
		return fmt.Errorf("the invocation created no scratch under %s when the manager ran", facts.root)
	case len(facts.scratches) > 1:
		return fmt.Errorf("the fixture root held %d invocation scratches when the manager ran, so this call's own scratch is ambiguous: %v",
			len(facts.scratches), facts.scratches)
	}
	spelling, resolved := facts.scratches[0], facts.resolved[0]
	if resolved == "<symlink>" {
		return fmt.Errorf("the invocation's scratch is a symlink, so the manager would work in a directory this invocation does not own: %s", spelling)
	}
	if !strings.HasPrefix(spelling+"/", facts.root+"/dsh-") {
		return fmt.Errorf("the invocation's scratch %s is not a scratch under %s", spelling, facts.root)
	}
	if !strings.HasPrefix(resolved+"/", facts.root+"/dsh-") {
		return fmt.Errorf("the invocation's scratch %s resolves to %s, which is not a scratch under %s", spelling, resolved, facts.root)
	}
	if facts.home != filepath.Join(spelling, "home") {
		return fmt.Errorf("the manager's HOME is spelled %q, and this invocation's private HOME is spelled %q",
			facts.home, filepath.Join(spelling, "home"))
	}
	if facts.homeLink != "no" {
		return fmt.Errorf("the manager's HOME is a symlink, so its private state is somewhere else: %s", facts.home)
	}
	if filepath.Clean(facts.homeReal) != filepath.Join(resolved, "home") {
		return fmt.Errorf("the manager's HOME resolves to %q, which is not this invocation's private HOME %q",
			facts.homeReal, filepath.Join(resolved, "home"))
	}
	if facts.store == "" {
		return fmt.Errorf("the manager saw no --store-dir, so it would use a caller or image cache")
	}
	if facts.store == missingStoreValue {
		return fmt.Errorf("the manager was handed a --store-dir with no value, which a manager refuses")
	}
	if facts.store != filepath.Join(spelling, "store") {
		return fmt.Errorf("the manager's store is spelled %q, and this invocation's own store is spelled %q",
			facts.store, filepath.Join(spelling, "store"))
	}
	if facts.storeLink != "no" {
		return fmt.Errorf("the manager's store is a symlink, so the bytes would land outside this invocation's scratch: %s", facts.store)
	}
	if filepath.Clean(facts.storeParentReal) != resolved {
		return fmt.Errorf("the manager's store resolves to %q, which is not this invocation's own store %q",
			facts.storeParentReal, filepath.Join(resolved, "store"))
	}
	// A private store is a directory the manager creates at that path. Absence is the ordinary
	// reading -- the manager records its facts before it writes anything -- and a directory is the
	// store it made; anything else was put there by someone else, hardlink included, and pnpm
	// cannot use it. The shape is checked here rather than by the record's link flag because a
	// hardlinked regular file is not a link.
	switch facts.storeKind {
	case "absent", "directory":
		return nil
	case "":
		return fmt.Errorf("the manager recorded no shape for its store %s, so this invocation cannot say the store is a directory it created", facts.store)
	}
	words, known := storeKindWords[facts.storeKind]
	if !known {
		words = fmt.Sprintf("of an unknown shape %q", facts.storeKind)
	}
	return fmt.Errorf("the manager's store %s is %s, and a private store is a directory pnpm creates: the bytes at that path are not this invocation's store",
		facts.store, words)
}

// recordSettle bounds the wait for a killed manager to finish writing the block it writes on its
// way out. A manager that survives the hook for a moment is normal -- the envelope TERMs its group
// and the hook exits at once -- so reading the record without this wait would report a shortfall
// that is only a race. The wait is bounded, and a record that never completes still fails.
const recordSettle = 5 * time.Second

// settle waits, bounded, for the record to catch up with the invocations.
func (c *Case) settle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(recordSettle)
	for time.Now().Before(deadline) {
		blocks, err := parseCallBlocks(c.envLog)
		if err == nil && len(blocks) == len(c.rawManagerLines(t)) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// parseCallBlocks reads the record as a value: one terminated block per invocation, no line
// outside a block, and a fact block that names the call whose window it appears in -- after that
// call started and before the next one did. One fact block per call, and one value per key.
func parseCallBlocks(path string) ([]callBlock, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var blocks []callBlock
	var current *callBlock
	var facts *callBlock
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("the manager recorded a line with no value: %q", line)
		}
		switch name {
		case "call":
			if current != nil {
				return nil, fmt.Errorf("call %s started before call %d ended", value, current.index)
			}
			if facts != nil {
				return nil, fmt.Errorf("call %s started before the fact block for call %d ended", value, facts.index)
			}
			index, err := recordIndex(value)
			if err != nil {
				return nil, err
			}
			current = &callBlock{index: index, values: map[string]string{}}
		case "call-end":
			if current == nil {
				return nil, fmt.Errorf("a call-end marker with no call started: %q", line)
			}
			if end, err := recordIndex(value); err != nil || end != current.index {
				return nil, fmt.Errorf("call %d ended as call %s", current.index, value)
			}
			blocks = append(blocks, *current)
			current = nil
		case "fact-call":
			if facts != nil {
				return nil, fmt.Errorf("a fact block started before the one for call %d ended", facts.index)
			}
			owner, err := recordIndex(value)
			if err != nil {
				return nil, err
			}
			// The window: the call must have started and ended, and the next call must not
			// have started. A fact recorded outside its call's window could not have been
			// produced by it, so it is refused rather than attributed to a neighbour.
			ended := len(blocks)
			if ended == 0 || blocks[ended-1].index != owner {
				return nil, fmt.Errorf("a fact block names call %d, whose window is not open", owner)
			}
			if current != nil {
				return nil, fmt.Errorf("a fact block names call %d while call %d has not ended", owner, current.index)
			}
			if blocks[ended-1].facts != nil {
				return nil, fmt.Errorf("call %d recorded two fact blocks, and a call has one", owner)
			}
			facts = &blocks[ended-1]
			facts.facts = map[string]string{}
		case "fact-end":
			if facts == nil {
				return nil, fmt.Errorf("a fact-end marker with no fact block started: %q", line)
			}
			if end, err := recordIndex(value); err != nil || end != facts.index {
				return nil, fmt.Errorf("the fact block for call %d ended as call %s", facts.index, value)
			}
			facts = nil
		default:
			switch {
			case current != nil:
				if _, twice := current.values[name]; twice {
					return nil, fmt.Errorf("call %d recorded %s twice, and a call records it once",
						current.index, name)
				}
				current.values[name] = value
			case facts != nil:
				if _, twice := facts.facts[name]; twice {
					return nil, fmt.Errorf("call %d recorded the fact %s twice", facts.index, name)
				}
				facts.facts[name] = value
			default:
				return nil, fmt.Errorf("the manager recorded %q outside any call block", line)
			}
		}
	}
	if current != nil {
		return nil, fmt.Errorf("call %d was never terminated, so its environment is incomplete", current.index)
	}
	if facts != nil {
		return nil, fmt.Errorf("the fact block for call %d was never terminated", facts.index)
	}
	for index, block := range blocks {
		if block.index != index+1 {
			return nil, fmt.Errorf("the recorded call blocks are not contiguous: block %d says call %d", index+1, block.index)
		}
	}
	return blocks, nil
}

// blockShortfall names how a record and its invocations disagree, in words: a diagnostic that
// says "-1 call(s) would never be checked" is a defect of its own.
func blockShortfall(invocations, recorded int) string {
	switch {
	case recorded < invocations:
		return fmt.Sprintf("%d call(s) were never checked", invocations-recorded)
	case recorded > invocations:
		return fmt.Sprintf("%d surplus block(s), and the manager records one block per invocation", recorded-invocations)
	default:
		return "the counts agree"
	}
}

// recordIndex reads one call marker.
func recordIndex(value string) (int, error) {
	index, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("the manager recorded a marker that is not a call index: %q", value)
	}
	return index, nil
}

// statePairs reads the per-variable link and resolution records of one block.
func statePairs(t *testing.T, block callBlock) (links, reals map[string]string) {
	t.Helper()
	read := func(key string) map[string]string {
		pairs := map[string]string{}
		for _, entry := range strings.Fields(block.values[key]) {
			name, value, found := strings.Cut(entry, "=")
			if !found {
				t.Fatalf("call %d recorded an unreadable %s entry: %q", block.index, key, entry)
			}
			pairs[name] = value
		}
		return pairs
	}
	return read("state-links"), read("state-reals")
}

// blockFacts is one block as the store assertion reads it.
func blockFacts(block callBlock, root string) storeFacts {
	return storeFacts{
		scratches:       strings.Fields(block.values["scratches"]),
		resolved:        strings.Fields(block.values["scratch-reals"]),
		home:            block.values["HOME"],
		homeReal:        block.values["home-real"],
		homeLink:        block.values["home-link"],
		store:           block.values["effective-store"],
		storeLink:       block.values["store-link"],
		storeKind:       block.values["store-kind"],
		storeParentReal: block.values["store-parent-real"],
		root:            root,
	}
}

// RequireManagerGone asserts the resolver this case signalled is no longer running. A pid file is
// the only live evidence the fake manager leaves, and a resolver that outlived the hook would
// rewrite the staged graph after the caller removed it.
func (c *Case) RequireManagerGone(t *testing.T) {
	t.Helper()
	body := strings.TrimSpace(string(harness.ReadFile(t, c.pidFile)))
	if body == "" {
		t.Fatalf("the manager recorded no pid")
	}
	pid := 0
	if _, err := fmt.Sscanf(body, "%d", &pid); err != nil || pid <= 1 {
		t.Fatalf("the recorded manager pid %q is not a usable pid", body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, syscall.Signal(0)); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("the resolver survived the signal: pid %d is still running", pid)
}
