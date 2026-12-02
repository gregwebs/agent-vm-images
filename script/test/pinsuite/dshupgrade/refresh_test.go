package dshupgrade

import (
	"encoding/json"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/eventlog"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestRefresh is the unseeded refresh: the manifest and the reviewed workspace are
// a resolution's only inputs, so an upstream fix replaces a deprecated record
// instead of restating it.
func TestRefresh(t *testing.T) {
	run(t, "refresh-drops-changed-metadata", func(t *testing.T) {
		fixture := newCase(t, "refresh-drops-changed-metadata")
		fixture.fastGate()
		out := fixture.run(invocation{upstream: "deprecated-dropped"})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		var published struct {
			Packages map[string]struct {
				Deprecated string `json:"deprecated"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(harness.ReadFile(t, fixture.targets[1]), &published); err != nil {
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
		fixture.requireClean()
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
			fixture := newCase(t, row.name)
			fixture.fastGate()
			inv := invocation{upstream: "deprecated-retained"}
			if row.reviewed {
				proposal := fixture.reviewedMap("reviewed.json", "1.1.5")
				inv = invocation{args: []string{"--cordis-overrides", proposal}, mode: "changed-map",
					upstream: "deprecated-retained"}
			}
			out := fixture.run(inv)
			if out.status != 1 {
				t.Fatalf("status %d, want 1\n%s", out.status, out.output)
			}
			requireContains(t, out.output, "retained archive changed: leaf@1.0.0")
			// Premise for "no docker child": the run reached the comparison that names
			// the retained record, which is past the resolutions.
			if !hasKindRole(out.events, eventlog.KindPNPM, eventlog.RoleResolve) {
				t.Fatalf("the run recorded no manager resolution\n%s", out.output)
			}
			if hasKind(out.events, eventlog.KindDocker) {
				t.Fatalf("the refused run started a docker child")
			}
			fixture.unchanged()
			fixture.requireClean()
		})
	}

	// A changed selection with a changed map completes with no resolver seed: the
	// unchanged-map half is TestSuccess/exact, through prepare-lock.sh.
	run(t, "changed-selection-reviewed-map", func(t *testing.T) {
		fixture := newCase(t, "changed-selection-reviewed-map")
		fixture.fastGate()
		proposal := fixture.reviewedMap("reviewed.json", "1.1.5")
		out := fixture.run(invocation{args: []string{"0.1.5-rc.1", "--cordis-overrides", proposal},
			mode: "changed-map", upstream: "deprecated-dropped"})
		if out.status != 0 {
			t.Fatalf("status %d, want 0\n%s", out.status, out.output)
		}
		var manifest struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if err := json.Unmarshal(harness.ReadFile(t, fixture.targets[0]), &manifest); err != nil {
			t.Fatalf("the published package.json is not JSON: %v", err)
		}
		if got := manifest.Dependencies["@deepseek-ai/dsh"]; got != "0.1.5-rc.1" {
			t.Fatalf("package.json selects %q, want 0.1.5-rc.1", got)
		}
		published := fixture.publishedWorkspace()
		if got := mapValue(t, published, "overrides", timerSelector); got != "1.1.5" {
			t.Fatalf("the published workspace names %q, want 1.1.5", got)
		}
		var lock struct {
			Packages map[string]any `json:"packages"`
		}
		if err := json.Unmarshal(harness.ReadFile(t, fixture.targets[1]), &lock); err != nil {
			t.Fatalf("the published lock is not JSON: %v", err)
		}
		if _, kept := lock.Packages["leaf@1.0.1"]; !kept {
			t.Fatalf("the published lock does not carry leaf@1.0.1")
		}
		if _, stale := lock.Packages["leaf@1.0.0"]; stale {
			t.Fatalf("the published lock still carries leaf@1.0.0")
		}
		requireContains(t, string(harness.ReadFile(t, fixture.targets[4])), "${AGENT_VERSION_DSH:-0.1.5-rc.1}")
		fixture.requireClean()
	})

	// An unreachable addition fails on the refresh path too. The assertion names the
	// rule ('orphan archive'), not the fixture key it mentions.
	run(t, "refresh-orphan", func(t *testing.T) {
		fixture := newCase(t, "refresh-orphan")
		fixture.fastGate()
		out := fixture.run(invocation{mode: "orphan"})
		if out.status != 1 {
			t.Fatalf("status %d, want 1\n%s", out.status, out.output)
		}
		requireContains(t, out.output, "orphan archive")
		fixture.unchanged()
		fixture.requireClean()
	})
}
