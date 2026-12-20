package layerbuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// testRepoRoot walks up from the package directory to the checkout root.
func testRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("cannot resolve working directory: %v", err)
	}
	for {
		if info, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil && !info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the package directory")
		}
		dir = parent
	}
}

func TestBudgetInvariants(t *testing.T) {
	bounds := DefaultBounds()
	if err := bounds.Validate(); err != nil {
		t.Errorf("default bounds are invalid: %v", err)
	}
	root := testRepoRoot(t)
	command := exec.Command(filepath.Join(root, "script/test/network-requests-egress.sh"), "--print-budget")
	command.Dir = root
	output, err := command.Output()
	if err != nil {
		t.Fatalf("cannot query the egress runner budget: %v", err)
	}
	budget := map[string]int{}
	for _, field := range strings.Fields(string(output)) {
		key, value, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil {
			t.Fatalf("egress runner budget field %q is not an integer: %v", field, parseErr)
		}
		budget[key] = parsed
	}
	for _, key := range []string{"ACTIVE_SECONDS", "FINALIZE_SECONDS", "MAX_SECONDS"} {
		if _, ok := budget[key]; !ok {
			t.Fatalf("egress runner budget has no %s: %s", key, output)
		}
	}
	phasesWithout := bounds.PreflightSeconds + bounds.PullPhaseSeconds + bounds.BuildPhaseSeconds +
		bounds.InspectPhaseSeconds + bounds.CleanupSeconds
	phasesWith := phasesWithout + bounds.EgressPhaseSeconds
	checks := []struct {
		name string
		ok   bool
	}{
		{"the runner maximum includes its finalizer",
			budget["MAX_SECONDS"] > budget["ACTIVE_SECONDS"]},
		{"the egress grace outlasts the runner finalizer",
			bounds.EgressKillGraceSeconds > budget["FINALIZE_SECONDS"]},
		{"the egress bound outlasts the runner maximum",
			bounds.EgressSeconds > budget["MAX_SECONDS"]},
		{"the EGRESS phase covers its runner and both escalation windows",
			bounds.EgressPhaseSeconds == bounds.EgressSeconds+2*bounds.EgressKillGraceSeconds},
		{"the supervisor grace covers both nested windows and the cleanup",
			bounds.EgressSupervisorGraceSeconds > float64(2*bounds.EgressKillGraceSeconds+bounds.CleanupSeconds)},
		{"the supervisor grace covers the cleanup",
			bounds.SupervisorGraceSeconds > float64(bounds.CleanupSeconds)},
		{"the phase sum without EGRESS fits its supervisor",
			phasesWithout < bounds.SupervisorSeconds},
		{"the phase sum with EGRESS fits its supervisor",
			phasesWith < bounds.EgressSupervisorSeconds},
	}
	for _, check := range checks {
		if !check.ok {
			t.Errorf("budget invariant failed: %s", check.name)
			continue
		}
		t.Logf("layerbuild: ok %s", check.name)
	}
}

func TestFixtureEgressBounds(t *testing.T) {
	valid := []struct {
		spec       string
		seconds    int
		killGrace  int
		supervisor float64
		cleanup    int
		phase      int
	}{
		{"5:2:4000:3", 5, 2, 4000, 3, 9},
		{"12:4:11.5:3", 12, 4, 11.5, 3, 20},
		{"12:4:7.5:3", 12, 4, 7.5, 3, 20},
	}
	for _, row := range valid {
		bounds, err := ParseFixtureEgressBounds(row.spec)
		if err != nil {
			t.Fatalf("%s: unexpected refusal: %v", row.spec, err)
		}
		if bounds.EgressSeconds != row.seconds || bounds.EgressKillGraceSeconds != row.killGrace ||
			bounds.EgressSupervisorGraceSeconds != row.supervisor || bounds.CleanupSeconds != row.cleanup ||
			bounds.EgressPhaseSeconds != row.phase {
			t.Errorf("%s: parsed %+v", row.spec, bounds)
		}
		if bounds.CleanupCommandSeconds != 1 || bounds.CleanupEscalationSeconds != 1 || bounds.CleanupReserveSeconds != 0 {
			t.Errorf("%s: cleanup command bounds not scaled: %+v", row.spec, bounds)
		}
		egress := bounds.ForEgress(EgressYes)
		if egress.SupervisorSeconds != EgressSupervisorSeconds ||
			egress.SupervisorGraceSeconds != row.supervisor {
			t.Errorf("%s: egress supervisor is %d/%v", row.spec, egress.SupervisorSeconds, egress.SupervisorGraceSeconds)
		}
		none := bounds.ForEgress(EgressNone)
		if none.SupervisorSeconds != SupervisorSeconds || none.SupervisorGraceSeconds != SupervisorGraceSeconds {
			t.Errorf("%s: non-fixture supervisor changed: %d/%v", row.spec, none.SupervisorSeconds, none.SupervisorGraceSeconds)
		}
	}
	for _, spec := range []string{
		"", "5:2:4000", "5:2:4000:3:9", "0:2:4000:3", "5:0:4000:3",
		"5:2:0:3", "5:2:11.5:0", "5:2:-1:3", "a:2:4000:3", "5:2:NaN:3",
		"5:2:inf:3", "5:2:4000:3.5",
	} {
		if _, err := ParseFixtureEgressBounds(spec); err == nil {
			t.Errorf("%q was accepted as fixture bounds", spec)
		}
	}
}

func TestValidateRefusesBrokenRelations(t *testing.T) {
	base := DefaultBounds()
	if err := base.Validate(); err != nil {
		t.Fatalf("default bounds invalid: %v", err)
	}
	mutations := []struct {
		name   string
		mutate func(*Bounds)
	}{
		{"egress phase formula", func(b *Bounds) { b.EgressPhaseSeconds-- }},
		{"egress supervisor grace", func(b *Bounds) { b.EgressSupervisorGraceSeconds = 260 }},
		{"supervisor grace", func(b *Bounds) { b.SupervisorGraceSeconds = 60 }},
		{"phases without egress", func(b *Bounds) { b.SupervisorSeconds = 4444 }},
		{"phases with egress", func(b *Bounds) { b.EgressSupervisorSeconds = 5584 }},
	}
	for _, row := range mutations {
		bounds := base
		row.mutate(&bounds)
		if err := bounds.Validate(); err == nil {
			t.Errorf("%s: invalid bounds were accepted", row.name)
		}
	}
}

func TestFormatGrace(t *testing.T) {
	rows := map[float64]string{90: "90", 290: "290", 11.5: "11.5", 7.5: "7.5", 4000: "4000"}
	for value, want := range rows {
		if got := formatGrace(value); got != want {
			t.Errorf("formatGrace(%v) = %q, want %q", value, got, want)
		}
	}
}
