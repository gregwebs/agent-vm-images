// Package census is the per-rotation case roster and counter grading shared by
// the black-box pin suites that do not carry a confinement roster of their own.
//
// A rotation is one full execution of the package's cases: the first pass of
// `go test` counts as one, and `-count=2` produces two. Grading compares the
// completed cases and the reviewed counter map with what the package declared,
// then resets both so each rotation is graded separately.
package census

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Census grades one package's rotations.
type Census struct {
	name            string
	acknowledgement string
	roster          []string
	floor           int
	expected        map[string]int

	mutex      sync.Mutex
	registered map[string]bool
	completed  []string
	counters   map[string]int
	graded     int
	rotations  int
	failures   []error
}

// Snapshot is the part of a rotation an in-case retry must discount when the
// attempt is discarded.
type Snapshot struct {
	completed []string
	counters  map[string]int
}

// New declares the literal floor, reviewed roster and counter counts for one
// package. acknowledgement names the environment variable that allows a
// filtered run. The floor is independent of the roster length so deleting a
// case and its roster entry cannot lower the bar.
func New(name, acknowledgement string, floor int, roster []string, expected map[string]int) *Census {
	counts := make(map[string]int, len(expected))
	for key, value := range expected {
		counts[key] = value
	}
	return &Census{
		name:            name,
		acknowledgement: acknowledgement,
		roster:          append([]string(nil), roster...),
		floor:           floor,
		expected:        counts,
		registered:      map[string]bool{},
		counters:        map[string]int{},
	}
}

// Register records that a case started. A repeated name closes and grades the
// rotation that just ended, which is how `-count=2` grades each rotation.
func (c *Census) Register(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.registered[name] {
		c.gradeLocked()
	}
	c.registered[name] = true
}

// Complete records a case whose body returned normally.
func (c *Census) Complete(name string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.completed = append(c.completed, name)
}

// Add increments one reviewed counter for the current rotation.
func (c *Census) Add(counter string, delta int) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.counters[counter] += delta
}

// Counter returns the current rotation's value of one counter.
func (c *Census) Counter(counter string) int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.counters[counter]
}

// Counters copies the current rotation's counters.
func (c *Census) Counters() map[string]int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	counters := make(map[string]int, len(c.counters))
	for key, value := range c.counters {
		counters[key] = value
	}
	return counters
}

// Snapshot copies the current rotation's completed set and counters so a
// discarded attempt can be restored without leaving its counts behind.
func (c *Census) Snapshot() Snapshot {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	counters := make(map[string]int, len(c.counters))
	for key, value := range c.counters {
		counters[key] = value
	}
	return Snapshot{completed: append([]string(nil), c.completed...), counters: counters}
}

// Restore puts a snapshot back.
func (c *Census) Restore(snapshot Snapshot) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.completed = append([]string(nil), snapshot.completed...)
	c.counters = make(map[string]int, len(snapshot.counters))
	for key, value := range snapshot.counters {
		c.counters[key] = value
	}
}

// Finish grades the last rotation and reports what this process executed.
// A process that graded no rotation is a failure.
func (c *Census) Finish() (int, int, []error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if len(c.registered) > 0 || len(c.completed) > 0 || len(c.counters) > 0 {
		c.gradeLocked()
	}
	if c.rotations == 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"no rotation ran: nothing graded the %d-case roster, so the counters were never measured", c.floor))
	}
	return c.graded, c.rotations, append([]error(nil), c.failures...)
}

func (c *Census) gradeLocked() {
	rotation := c.rotations + 1
	c.rotations++
	c.graded = len(c.completed)
	if len(c.roster) != c.floor {
		c.failures = append(c.failures, fmt.Errorf(
			"rotation %d: the declared roster has %d %s, but the literal floor is %d",
			rotation, len(c.roster), caseWord(len(c.roster)), c.floor))
	}
	if c.graded != c.floor {
		c.failures = append(c.failures, fmt.Errorf(
			"rotation %d: executed %d %s (floor %d): a case stopped running or an extra case ran",
			rotation, c.graded, caseWord(c.graded), c.floor))
	}
	if missing, unexpected := diff(c.roster, c.completed); len(missing) > 0 || len(unexpected) > 0 {
		c.failures = append(c.failures, fmt.Errorf(
			"rotation %d: the cases that ran were not the roster: missing %v, unexpected %v",
			rotation, missing, unexpected))
	}
	missing, unexpected := diffInts(c.expected, c.counters)
	mismatch := false
	for key, wanted := range c.expected {
		if got, ok := c.counters[key]; ok && got != wanted {
			mismatch = true
		}
	}
	if len(missing) > 0 || len(unexpected) > 0 || mismatch {
		c.failures = append(c.failures, fmt.Errorf(
			"rotation %d: the counters were not the reviewed counts: %s",
			rotation, counterDiff(c.expected, c.counters)))
	}
	c.registered = map[string]bool{}
	c.completed = nil
	c.counters = map[string]int{}
}

func diffInts(want, got map[string]int) (missing, unexpected []string) {
	for key := range want {
		if _, ok := got[key]; !ok {
			missing = append(missing, key)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			unexpected = append(unexpected, key)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	return missing, unexpected
}

func counterDiff(want, got map[string]int) string {
	keys := map[string]bool{}
	for key := range want {
		keys[key] = true
	}
	for key := range got {
		keys[key] = true
	}
	names := make([]string, 0, len(keys))
	for key := range keys {
		names = append(names, key)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		wanted, wantPresent := want[name]
		gotValue, gotPresent := got[name]
		switch {
		case !gotPresent && wantPresent:
			parts = append(parts, fmt.Sprintf("%s=<missing>(want %d)", name, wanted))
		case gotPresent && !wantPresent:
			parts = append(parts, fmt.Sprintf("%s=%d(want <none>)", name, gotValue))
		default:
			parts = append(parts, fmt.Sprintf("%s=%d(want %d)", name, gotValue, wanted))
		}
	}
	return strings.Join(parts, ", ")
}

func diff(want, got []string) (missing, unexpected []string) {
	happened := map[string]bool{}
	for _, name := range got {
		happened[name] = true
	}
	required := map[string]bool{}
	for _, name := range want {
		required[name] = true
		if !happened[name] {
			missing = append(missing, name)
		}
	}
	for name := range happened {
		if !required[name] {
			unexpected = append(unexpected, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	return missing, unexpected
}

// RunMain is the TestMain body: flag parsing, the filtered-run rule, census
// grading and the per-rotation report. It returns the process status.
func (c *Census) RunMain(m *testing.M) int {
	flag.Parse()
	filtered := SelectedSubset()
	status := m.Run()
	switch {
	case filtered && os.Getenv(c.acknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"%s: %s selected a subset, so the roster and counters were not measured; a filtered run is not a gate,"+
				" set %s=1 to run one anyway\n", c.name, FilteredBy(), c.acknowledgement)
		status = 1
	case filtered:
		fmt.Printf("%s: %s selected a subset, so the roster and counters were not measured\n", c.name, FilteredBy())
	default:
		executed, rotations, failures := c.Finish()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "%s: %v\n", c.name, failure)
			status = 1
		}
		if len(failures) == 0 {
			fmt.Printf("%s: executed %d %s (floor %d) in %d %s\n",
				c.name, executed, caseWord(executed), c.floor, rotations, rotationWord(rotations))
		}
	}
	return status
}

// SelectedSubset reports whether this run narrowed or emptied the case set.
func SelectedSubset() bool {
	for _, name := range subsetFlags {
		if narrowedFlag(name) {
			return true
		}
	}
	return false
}

// FilteredBy names the flag that narrowed this run.
func FilteredBy() string {
	for _, name := range subsetFlags {
		if narrowedFlag(name) {
			return "-" + name
		}
	}
	return "a filter"
}

func narrowedFlag(name string) bool {
	selected := flag.Lookup("test." + name)
	if selected == nil {
		return false
	}
	value := selected.Value.String()
	if value == "" {
		return false
	}
	return name != "run" || value != ".*"
}

var subsetFlags = []string{"run", "skip", "list"}

func caseWord(count int) string {
	if count == 1 {
		return "case"
	}
	return "cases"
}

func rotationWord(count int) string {
	if count == 1 {
		return "rotation"
	}
	return "rotations"
}
