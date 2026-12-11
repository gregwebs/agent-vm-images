package dshupgrade

import (
	"strings"
	"testing"

	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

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

// duplicateDshLabel writes the case's Dockerfile with its one dsh label duplicated, so
// the label step -- which the writer runs after the focused gate and before the
// publication -- refuses.
//
// The premise is asserted rather than assumed: the fixture Dockerfile carries exactly
// one dsh label, so "exactly one" is a rule a duplicate can break. The shell suite took
// the label by position and would have passed over any number.
func duplicateDshLabel(t *testing.T, fixture *fx.Case) {
	t.Helper()
	body := string(fixture.Read(t, fx.Dockerfile))
	var labelled []string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "org.agent-vm.version.dsh=") {
			labelled = append(labelled, line)
		}
	}
	if len(labelled) != 1 {
		t.Fatalf("the fixture Dockerfile carries %d dsh labels, want exactly one", len(labelled))
	}
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	for index, line := range lines {
		if line == labelled[0] {
			lines = append(lines[:index], append([]string{line}, lines[index:]...)...)
			break
		}
	}
	fixture.Write(t, fx.Dockerfile, []byte(strings.Join(lines, "\n")+"\n"))
}

// cleanupFailureLines are the run's scratch-cleanup failure lines, whatever label they
// carry. The guard's tail prints one per directory it could not remove; a writer that
// removed its own scratch before it decided prints a second, naming its own removal.
// Counting the lines rather than one label is what makes the count a claim about how
// many removers ran.
func cleanupFailureLines(output string) []string {
	var found []string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "cleanup failed (") {
			found = append(found, line)
		}
	}
	return found
}
