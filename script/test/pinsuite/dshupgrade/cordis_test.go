package dshupgrade

import (
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/orderedjson"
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
		fixture := fx.New(t, "repin")
		fixture.FastGate()
		out := fixture.Run(fixture.Call().Mode("repin"))
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		requireAbsentText(t, out.Output(), "ambiguous family selection")
		// The committed workspace already says 1.1.4, so the published value alone
		// would be green over a run that never re-pinned: the publication's own lines
		// are what make the re-pin a measurement (P267).
		requireContains(t, out.Output(), "==> pinned @deepseek-ai/dsh@"+fx.DSH)
		published := fixture.PublishedWorkspace(t)
		if got := mapValue(t, published, "overrides", fx.TimerSelector); got != "1.1.4" {
			t.Fatalf("the published workspace names %q, want 1.1.4", got)
		}
		// The publication copied all five destinations, so the pin above came from a
		// run that published rather than from the staged bytes.
		if got := fixture.Copies("publish"); len(got) != 5 {
			t.Fatalf("publish walk %v, want five destinations", got)
		}
		fixture.RequireClean()
	})

	// The ambiguity stop advertises `--cordis-overrides`; that route must really
	// decide the graph instead of re-entering the stop. A reviewed value that is not
	// a candidate fails and names the candidates instead of picking one.
	run(t, "reviewed-ambiguity", func(t *testing.T) {
		fixture := fx.New(t, "reviewed-ambiguity")
		fixture.FastGate()
		fixture.ReviewedMap(t, "reviewed.json", "1.1.6")
		out := fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("ambiguous"))
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		requireAbsentText(t, out.Output(), "ambiguous family selection")
		published := fixture.PublishedWorkspace(t)
		if got := mapValue(t, published, "overrides", fx.TimerSelector); got != "1.1.6" {
			t.Fatalf("the published workspace names %q, want 1.1.6", got)
		}
		requireContains(t, out.Output(), "==> pinned @deepseek-ai/dsh@"+fx.DSH)
		fixture.RequireClean()
	})

	run(t, "reviewed-not-a-candidate", func(t *testing.T) {
		fixture := fx.New(t, "reviewed-not-a-candidate")
		fixture.FastGate()
		fixture.ReviewedMap(t, "reviewed.json", "1.1.7")
		out := fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("ambiguous"))
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "candidates: 1.1.5, 1.1.6")
		requireContains(t, out.Output(), "reviewed value 1.1.7 is not one of the candidates")
		// Premise for "no docker child": this run reached the ambiguity stop, which is
		// past the resolutions; the gate it must precede is one that could have run.
		fixture.RequireKindRole(t, out, eventlog.KindPNPM, eventlog.RoleResolve)
		fixture.RequireNoDockerChild(t, out)
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	// The proposal route writes the reviewed map the caller asked for, and the
	// reviewed route then decides the graph. Both legs are asserted: a proposal that
	// is written but not honoured passes the first and fails the second.
	run(t, "proposal", func(t *testing.T) {
		fixture := fx.New(t, "proposal")
		fixture.FastGate()
		out := fixture.Run(fixture.Call().
			Args("--propose-cordis-overrides", fx.Name("proposal.json")).Mode("changed-map"))
		if out.Status() != 0 {
			t.Fatalf("leg 1: status %d, want 0\n%s", out.Status(), out.Output())
		}
		written := decodeObject(t, fixture.Read(t, "proposal.json"), "the proposal")
		if got := timerValue(t, written); got != "1.1.5" {
			t.Fatalf("leg 1: the proposal names %q, want 1.1.5", got)
		}
		for _, selector := range fx.ReviewedOverrides().Keys() {
			if selector == fx.TimerSelector {
				continue
			}
			if got := stringValue(t, written, selector); got != stringValue(t, fx.ReviewedOverrides(), selector) {
				t.Fatalf("leg 1: the proposal changed %s to %q", selector, got)
			}
		}
		fixture.Unchanged(t)
		fixture.RequireNoDockerChild(t, out)
		out = fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("proposal.json")).Mode("changed-map"))
		if out.Status() != 0 {
			t.Fatalf("leg 2: status %d, want 0\n%s", out.Status(), out.Output())
		}
		// Leg 2 published: the reviewed value reached the committed workspace and the
		// report says so (P267), so a stub exiting 0 cannot pass this row.
		requireContains(t, out.Output(), "==> pinned @deepseek-ai/dsh@"+fx.DSH)
		published := fixture.PublishedWorkspace(t)
		if got := mapValue(t, published, "overrides", fx.TimerSelector); got != "1.1.5" {
			t.Fatalf("leg 2: the published workspace names %q, want 1.1.5", got)
		}
		fixture.RequireClean()
	})

	// Two drifts the reviewed map cannot absorb. The first publishes a graph whose
	// declared requirement disagrees with the independent requirements even though it
	// resolves to the reviewed instance; the second resolves a family the unchanged
	// reviewed map pins to another version, so the map is not honoured.
	run(t, "final-drift", func(t *testing.T) {
		fixture := fx.New(t, "final-drift")
		fixture.FastGate()
		fixture.ReviewedMap(t, "reviewed.json", "1.1.5")
		out := fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("final-drift"))
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "requirement drift")
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	run(t, "family-drift", func(t *testing.T) {
		fixture := fx.New(t, "family-drift")
		fixture.FastGate()
		// The committed map, unchanged: the published graph moved the family anyway.
		fixture.Write(t, "reviewed.json", orderedjsonCompactOf(fx.ReviewedOverrides()))
		out := fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("family-drift"))
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "override 1.1.4, got @deepseek-ai/cordis-plugin-timer@1.1.5")
		fixture.Unchanged(t)
		fixture.RequireClean()
	})

	// The five malformed maps, each refused with the owner's own words.
	malformed := []struct {
		name      string
		document  string
		message   string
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
			fixture := fx.New(t, row.name)
			fixture.FastGate()
			var document string
			switch row.name {
			case "stale":
				// The committed map itself, with no timer change: the tentative
				// resolution moved and the review did not.
				document = string(orderedjsonCompactOf(fx.ReviewedOverrides()))
			case "extra":
				document = string(orderedjsonCompactOf(withExtra(fx.ReviewedOverrides())))
			case "missing-map":
				document = "{}"
			case "duplicate-map":
				document = `{"x":"1.0.0","x":"1.0.0"}`
			case "range":
				document = string(orderedjsonCompactOf(withTimer(fx.ReviewedOverrides(), "^1.1.5")))
			}
			fixture.Write(t, "reviewed.json", []byte(document))
			out := fixture.Run(fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).Mode("changed-map"))
			if out.Status() != 1 {
				t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
			}
			requireContains(t, out.Output(), row.message)
			fixture.Unchanged(t)
			fixture.RequireClean()
		})
	}
}

// decodeObject decodes one case file the fixture read, naming it in the failure.
func decodeObject(t *testing.T, body []byte, where string) *orderedjson.Object {
	t.Helper()
	value, err := orderedjson.Decode(body)
	if err != nil {
		t.Fatalf("%s is not JSON: %v", where, err)
	}
	object, err := orderedjson.ObjectValue(value, where)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return object
}

// mapValue is one string member of one map member, for a map the product wrote.
func mapValue(t *testing.T, object *orderedjson.Object, member, key string) string {
	t.Helper()
	value, found := object.Get(member)
	if !found {
		t.Fatalf("the map carries no %q", member)
	}
	mapObject, err := orderedjson.ObjectValue(value, member)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return stringValue(t, mapObject, key)
}

// stringValue is one member that must be a string.
func stringValue(t *testing.T, object *orderedjson.Object, key string) string {
	t.Helper()
	value, found := object.Get(key)
	if !found {
		t.Fatalf("the map carries no %q", key)
	}
	text, isString := value.(string)
	if !isString {
		t.Fatalf("%q is %s, not a string", key, orderedjson.Kind(value))
	}
	return text
}

// orderedjsonCompactOf is a map's bytes as the fixture writes them.
func orderedjsonCompactOf(object *orderedjson.Object) []byte { return orderedjson.Compact(object) }

// withTimer is the committed map with the timer substituted.
func withTimer(object *orderedjson.Object, timer string) *orderedjson.Object {
	copied := orderedjson.New()
	for _, member := range object.Members {
		if member.Key == fx.TimerSelector {
			copied.Set(member.Key, orderedjson.Value(timer))
			continue
		}
		copied.Set(member.Key, member.Value)
	}
	return copied
}

// withExtra is the committed map with one key the reviewed set does not have.
func withExtra(object *orderedjson.Object) *orderedjson.Object {
	copied := withTimer(object, "1.1.5")
	copied.Set("unexpected", orderedjson.Value("1.0.0"))
	return copied
}

// timerValue is the timer override a proposal or a workspace names.
func timerValue(t *testing.T, object *orderedjson.Object) string {
	t.Helper()
	value, found := object.Get(fx.TimerSelector)
	if !found {
		t.Fatalf("the map carries no %s", fx.TimerSelector)
	}
	text, isString := value.(string)
	if !isString {
		t.Fatalf("%s is %s, not a version", fx.TimerSelector, orderedjson.Kind(value))
	}
	return text
}
