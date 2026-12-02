package dshupgrade

import (
	"path/filepath"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestCordis is the reviewed-map routes: the no-op re-pin, an ambiguous family the
// review decides, a reviewed value that is not a candidate, the proposal, and the
// five malformed maps.
//
// Each reviewed value is read back through the composed helper's own parser
// (`pnpm-yaml`), not by matching a line: the changed map is re-serialized by the
// product's encoder, so a line match would be a second reading of that grammar.
func TestCordis(t *testing.T) {
	// A no-op re-pin: a root range selects a newer timer beside the reviewed 1.1.4,
	// both satisfy every declaration, and the reviewed value is one of the survivors,
	// so the unchanged map keeps it and publishes normally.
	run(t, "repin", func(t *testing.T) {
		fixture := newCase(t, "repin")
		fixture.fastGate()
		out := fixture.run(invocation{mode: "repin"})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		requireAbsentText(t, out.output, "ambiguous family selection")
		// The committed workspace already says 1.1.4, so the published value alone
		// would be green over a run that never re-pinned: the publication's own lines
		// are what make the re-pin a measurement (P267).
		requireContains(t, out.output, "==> pinned @deepseek-ai/dsh@"+fixtureDSH)
		published := fixture.publishedWorkspace()
		if got := mapValue(t, published, "overrides", timerSelector); got != "1.1.4" {
			t.Fatalf("the published workspace names %q, want 1.1.4", got)
		}
		// The publication copied all five destinations, so the pin above came from a
		// run that published rather than from the staged bytes.
		if got := fixture.copies("publish"); len(got) != 5 {
			t.Fatalf("publish walk %v, want five destinations", got)
		}
		fixture.requireClean()
	})

	// The ambiguity stop advertises `--cordis-overrides`; that route must really
	// decide the graph instead of re-entering the stop. A reviewed value that is not
	// a candidate fails and names the candidates instead of picking one.
	run(t, "reviewed-ambiguity", func(t *testing.T) {
		fixture := newCase(t, "reviewed-ambiguity")
		fixture.fastGate()
		proposal := fixture.reviewedMap("reviewed.json", "1.1.6")
		out := fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "ambiguous"})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		requireAbsentText(t, out.output, "ambiguous family selection")
		published := fixture.publishedWorkspace()
		if got := mapValue(t, published, "overrides", timerSelector); got != "1.1.6" {
			t.Fatalf("the published workspace names %q, want 1.1.6", got)
		}
		requireContains(t, out.output, "==> pinned @deepseek-ai/dsh@"+fixtureDSH)
		fixture.requireClean()
	})

	run(t, "reviewed-not-a-candidate", func(t *testing.T) {
		fixture := newCase(t, "reviewed-not-a-candidate")
		fixture.fastGate()
		proposal := fixture.reviewedMap("reviewed.json", "1.1.7")
		out := fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "ambiguous"})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "candidates: 1.1.5, 1.1.6")
		requireContains(t, out.output, "reviewed value 1.1.7 is not one of the candidates")
		// Premise for "no docker child": this run reached the ambiguity stop, which is
		// past the resolutions; the gate it must precede is one that could have run.
		if !hasKindRole(out.events, eventlog.KindPNPM, eventlog.RoleResolve) {
			t.Fatalf("the run recorded no manager resolution\n%s", out.output)
		}
		if hasKind(out.events, eventlog.KindDocker) {
			t.Fatalf("the refused run started a docker child")
		}
		fixture.unchanged()
		fixture.requireClean()
	})

	// The proposal route writes the reviewed map the caller asked for, and the
	// reviewed route then decides the graph. Both legs are asserted: a proposal that
	// is written but not honoured passes the first and fails the second.
	run(t, "proposal", func(t *testing.T) {
		fixture := newCase(t, "proposal")
		fixture.fastGate()
		proposal := filepath.Join(fixture.root, "proposal.json")
		out := fixture.run(invocation{args: []string{"--propose-cordis-overrides", proposal}, mode: "changed-map"})
		if out.status != 0 {
			t.Fatalf("leg 1: status %d, want 0\n%s", out.status, out.output)
		}
		written := readObject(t, proposal)
		if got := timerValue(t, written); got != "1.1.5" {
			t.Fatalf("leg 1: the proposal names %q, want 1.1.5", got)
		}
		for _, selector := range overrides().Keys() {
			if selector == timerSelector {
				continue
			}
			if got := stringValue(t, written, selector); got != stringValue(t, overrides(), selector) {
				t.Fatalf("leg 1: the proposal changed %s to %q", selector, got)
			}
		}
		fixture.unchanged()
		if hasKind(out.events, eventlog.KindDocker) {
			t.Fatalf("leg 1: the proposal run started a docker child")
		}
		out = fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "changed-map"})
		if out.status != 0 {
			t.Fatalf("leg 2: status %d, want 0\n%s", out.status, out.output)
		}
		// Leg 2 published: the reviewed value reached the committed workspace and the
		// report says so (P267), so a stub exiting 0 cannot pass this row.
		requireContains(t, out.output, "==> pinned @deepseek-ai/dsh@"+fixtureDSH)
		published := fixture.publishedWorkspace()
		if got := mapValue(t, published, "overrides", timerSelector); got != "1.1.5" {
			t.Fatalf("leg 2: the published workspace names %q, want 1.1.5", got)
		}
		fixture.requireClean()
	})

	// Two drifts the reviewed map cannot absorb. The first publishes a graph whose
	// declared requirement disagrees with the independent requirements even though it
	// resolves to the reviewed instance; the second resolves a family the unchanged
	// reviewed map pins to another version, so the map is not honoured.
	run(t, "final-drift", func(t *testing.T) {
		fixture := newCase(t, "final-drift")
		fixture.fastGate()
		proposal := fixture.reviewedMap("reviewed.json", "1.1.5")
		out := fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "final-drift"})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "requirement drift")
		fixture.unchanged()
		fixture.requireClean()
	})

	run(t, "family-drift", func(t *testing.T) {
		fixture := newCase(t, "family-drift")
		fixture.fastGate()
		// The committed map, unchanged: the published graph moved the family anyway.
		proposal := filepath.Join(fixture.root, "reviewed.json")
		harness.WriteFile(t, proposal, orderedjsonCompactOf(overrides()))
		out := fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "family-drift"})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "override 1.1.4, got @deepseek-ai/cordis-plugin-timer@1.1.5")
		fixture.unchanged()
		fixture.requireClean()
	})

	// The five malformed maps, each refused with the owner's own words.
	malformed := []struct {
		name      string
		document  string
		message   string
		conforms  func(*caseFixture) string
		hasDocker bool
	}{
		{name: "stale", message: "reviewed map differs from independent tentative requirements"},
		{name: "extra", message: "unexpected key: unexpected"},
		{name: "missing-map", message: "missing key: @deepseek-ai/dsh>@deepseek-ai/cordis"},
		{name: "duplicate-map", message: "Map keys must be unique"},
		{name: "range", message: "not canonical exact semver: ^1.1.5"},
	}
	for _, row := range malformed {
		row := row
		run(t, row.name, func(t *testing.T) {
			fixture := newCase(t, row.name)
			fixture.fastGate()
			proposal := filepath.Join(fixture.root, "reviewed.json")
			var document string
			switch row.name {
			case "stale":
				// The committed map itself, with no timer change: the tentative
				// resolution moved and the review did not.
				document = string(orderedjsonCompactOf(overrides()))
			case "extra":
				document = string(orderedjsonCompactOf(withExtra(overrides())))
			case "missing-map":
				document = "{}"
			case "duplicate-map":
				document = `{"x":"1.0.0","x":"1.0.0"}`
			case "range":
				document = string(orderedjsonCompactOf(withTimer(overrides(), "^1.1.5")))
			}
			harness.WriteFile(t, proposal, []byte(document))
			out := fixture.run(invocation{args: []string{"--cordis-overrides", proposal}, mode: "changed-map"})
			if out.status != 1 {
				t.Fatalf("status %d, want 1\n%s", out.status, out.output)
			}
			requireContains(t, out.output, row.message)
			fixture.unchanged()
			fixture.requireClean()
		})
	}
}
