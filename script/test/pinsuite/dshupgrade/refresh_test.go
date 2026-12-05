package dshupgrade

import (
	"encoding/json"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	fx "github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/fixture"
)

// TestRefresh is the unseeded refresh: the manifest and the reviewed workspace are
// a resolution's only inputs, so an upstream fix replaces a deprecated record
// instead of restating it.
func TestRefresh(t *testing.T) {
	run(t, "refresh-drops-changed-metadata", func(t *testing.T) {
		fixture := fx.New(t, "refresh-drops-changed-metadata")
		fixture.FastGate()
		out := fixture.Run(fixture.Call().Upstream("deprecated-dropped"))
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		var published struct {
			Packages map[string]struct {
				Deprecated string `json:"deprecated"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(fixture.Read(t, fx.Lock), &published); err != nil {
			t.Fatalf("the published lock is not JSON: %v", err)
		}
		if _, kept := published.Packages["leaf@1.0.1"]; !kept {
			t.Fatalf("the published lock does not carry leaf@1.0.1")
		}
		if _, stale := published.Packages["leaf@1.0.0"]; stale {
			t.Fatalf("the published lock still carries leaf@1.0.0")
		}
		for name, entry := range published.Packages {
			if entry.Deprecated != "" {
				t.Fatalf("%s still carries the upstream deprecation", name)
			}
		}
		fixture.RequireClean()
	})

	// Retaining the record is refused: the freeze does not absorb new metadata.
	for _, row := range []struct {
		name     string
		reviewed bool
	}{
		{"refresh-retains-changed-metadata", false},
		{"reviewed-map-retains-changed-metadata", true},
	} {
		row := row
		run(t, row.name, func(t *testing.T) {
			fixture := fx.New(t, row.name)
			fixture.FastGate()
			call := fixture.Call().Upstream("deprecated-retained")
			if row.reviewed {
				fixture.ReviewedMap(t, "reviewed.json", "1.1.5")
				call = fixture.Call().Args("--cordis-overrides", fx.Name("reviewed.json")).
					Mode("changed-map").Upstream("deprecated-retained")
			}
			out := fixture.Run(call)
			if out.Status() != 1 {
				t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
			}
			requireContains(t, out.Output(), "retained archive changed: leaf@1.0.0")
			// Premise for "no docker child": the run reached the comparison that names
			// the retained record, which is past the resolutions.
			fixture.RequireKindRole(t, out, eventlog.KindPNPM, eventlog.RoleResolve)
			fixture.RequireNoDockerChild(t, out)
			fixture.Unchanged(t)
			fixture.RequireClean()
		})
	}

	// A changed selection with a changed map completes with no resolver seed: the
	// unchanged-map half is TestSuccess/exact, through prepare-lock.sh.
	run(t, "changed-selection-reviewed-map", func(t *testing.T) {
		fixture := fx.New(t, "changed-selection-reviewed-map")
		fixture.FastGate()
		fixture.ReviewedMap(t, "reviewed.json", "1.1.5")
		out := fixture.Run(fixture.Call().Args("0.1.5-rc.1", "--cordis-overrides", fx.Name("reviewed.json")).
			Mode("changed-map").Upstream("deprecated-dropped"))
		if out.Status() != 0 {
			t.Fatalf("status %d, want 0\n%s", out.Status(), out.Output())
		}
		if selection := manifestSelection(t, fixture); selection != "0.1.5-rc.1" {
			t.Fatalf("package.json selects %q, want 0.1.5-rc.1", selection)
		}
		published := fixture.PublishedWorkspace(t)
		if got := mapValue(t, published, "overrides", fx.TimerSelector); got != "1.1.5" {
			t.Fatalf("the published workspace names %q, want 1.1.5", got)
		}
		var lock struct {
			Packages map[string]any `json:"packages"`
		}
		if err := json.Unmarshal(fixture.Read(t, fx.Lock), &lock); err != nil {
			t.Fatalf("the published lock is not JSON: %v", err)
		}
		if _, kept := lock.Packages["leaf@1.0.1"]; !kept {
			t.Fatalf("the published lock does not carry leaf@1.0.1")
		}
		if _, stale := lock.Packages["leaf@1.0.0"]; stale {
			t.Fatalf("the published lock still carries leaf@1.0.0")
		}
		fixture.RequireDockerfileCarries(t, "${AGENT_VERSION_DSH:-0.1.5-rc.1}")
		fixture.RequireClean()
	})

	// An unreachable addition fails on the refresh path too. The assertion names the
	// rule ('orphan archive'), not the fixture key it mentions.
	run(t, "refresh-orphan", func(t *testing.T) {
		fixture := fx.New(t, "refresh-orphan")
		fixture.FastGate()
		out := fixture.Run(fixture.Call().Mode("orphan"))
		if out.Status() != 1 {
			t.Fatalf("status %d, want 1\n%s", out.Status(), out.Output())
		}
		requireContains(t, out.Output(), "orphan archive")
		fixture.Unchanged(t)
		fixture.RequireClean()
	})
}
