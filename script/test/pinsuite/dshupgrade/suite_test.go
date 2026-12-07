package dshupgrade

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestMain builds the one fixture every case stages inside, and then reports the
// case census.
//
// The fixture tree -- the built fake, the fixture writer the entry point finds on PATH,
// the composed helper, and the two home directories the docker-client cases name -- is
// built once in fixture.Setup because it outlives a case. What this function keeps is the
// census and the filter rule, which are properties of the rows and not of the tree.
func TestMain(m *testing.M) {
	if status := runMain(m); status != 0 {
		os.Exit(status)
	}
	os.Exit(0)
}

func runMain(m *testing.M) int {
	fixture.Setup(fixture.MainReporter())
	defer fixture.Close()

	// The floor is a property of the whole suite, so a filtered run cannot report
	// it. It says so and fails unless this run acknowledged that it is not a gate.
	//
	// The detected filter forms are named rather than guessed: `-run`, `-skip` and
	// `-list` can each empty or narrow the run, and `-skip '.*'` empties it
	// completely while leaving `-run` empty. Everything else fails closed through
	// the census: a run that grades no rotation is a failure, so a filter shape
	// this block does not know is red rather than green.
	flag.Parse()
	filtered := selectedSubset()
	status := m.Run()
	switch {
	case filtered && os.Getenv(partialRunAcknowledgement) != "1":
		fmt.Fprintf(os.Stderr,
			"dshupgrade: %s selected a subset, so the case floor was not measured; a filtered run is not a gate,"+
				" set %s=1 to run one anyway\n", filteredBy(), partialRunAcknowledgement)
		status = 1
	case filtered:
		fmt.Printf("dshupgrade: %s selected a subset, so the case floor was not measured\n", filteredBy())
	default:
		executed, rotations, failures := caseCensus.finish()
		for _, failure := range failures {
			fmt.Fprintf(os.Stderr, "dshupgrade: %v\n", failure)
			status = 1
		}
		// The confinement line comes from the same grading as the floor: it names the
		// mechanism this host proved and the roster it was compared with, so a reader can
		// tell what boundary the no-child claims were read over.
		confined := caseCensus.confinedCases()
		fmt.Printf("dshupgrade: executed %d %s (floor %d) in %d %s\n",
			executed, caseWord(executed), caseFloor, rotations, rotationWord(rotations))
		fmt.Printf("dshupgrade: confined %d %s by %s (roster %d)\n",
			confined, caseWord(confined), fixture.ConfinementMechanism(), len(confinedRoster))
	}
	return status
}

// selectedSubset reports whether this run narrowed or emptied the case set.
func selectedSubset() bool {
	for _, name := range subsetFlags {
		if narrowedFlag(name) {
			return true
		}
	}
	return false
}

// narrowedFlag reports whether one flag was given a value that selects less than
// everything. `-run=.*` is the whole set spelled out, so it is not a filter.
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

// subsetFlags are the flag names, in the order the message prefers, that can
// narrow or empty the run.
var subsetFlags = []string{"run", "skip", "list"}

// filteredBy names the flag that narrowed this run, so the message says which one.
func filteredBy() string {
	for _, name := range subsetFlags {
		if narrowedFlag(name) {
			return "-" + name
		}
	}
	return "a filter"
}
