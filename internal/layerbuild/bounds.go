// Package layerbuild runs one cold example-layer build on one native
// architecture and owns its evidence, bounds and cleanup (ADR 0010, ADR 0014,
// ADR 0017, #384).
package layerbuild

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// EgressMode is the filesystem answer to whether a layer has an egress fixture.
type EgressMode string

const (
	// EgressNone means no fixture directory exists for the layer.
	EgressNone EgressMode = "none"
	// EgressYes means a real fixture directory exists and EGRESS runs.
	EgressYes EgressMode = "yes"
	// EgressSymlink means the fixture path is a symlink and PREFLIGHT refuses it.
	EgressSymlink EgressMode = "symlink"
)

// Production bounds. Each phase includes its children's escalation windows, and
// the supervisor outlasts their sum; the relations are asserted by Validate.
const (
	PreflightSeconds             = 300
	PullPhaseSeconds             = 1022
	BuildPhaseSeconds            = 3002
	InspectPhaseSeconds          = 60
	EgressPhaseSeconds           = 1140
	CleanupSeconds               = 60
	SupervisorSeconds            = 4500
	SupervisorGraceSeconds       = 90
	EgressSupervisorSeconds      = 5700
	EgressSupervisorGraceSeconds = 290
	DiscoverySeconds             = 30
	BuilderGuardSeconds          = 120
	PullSeconds                  = 900
	ParentInspectSeconds         = 120
	BuildSeconds                 = 3000
	KillGraceSeconds             = 1
	CleanupCommandSeconds        = 5
	CleanupEscalationSeconds     = 1
	CleanupReserveSeconds        = 2
	EgressSeconds                = 940
	EgressKillGraceSeconds       = 100

	// ParentRepository is the only accepted released parent repository.
	ParentRepository = "ghcr.io/gregwebs/agent-vm-standard"
)

// Bounds is the complete timing budget for one run. Production values are
// DefaultBounds; fixture builds scale only EGRESS and cleanup bounds.
type Bounds struct {
	PreflightSeconds             int
	PullPhaseSeconds             int
	BuildPhaseSeconds            int
	InspectPhaseSeconds          int
	EgressPhaseSeconds           int
	CleanupSeconds               int
	SupervisorSeconds            int
	SupervisorGraceSeconds       float64
	EgressSupervisorSeconds      int
	EgressSupervisorGraceSeconds float64
	DiscoverySeconds             int
	BuilderGuardSeconds          int
	PullSeconds                  int
	ParentInspectSeconds         int
	BuildSeconds                 int
	KillGraceSeconds             int
	CleanupCommandSeconds        int
	CleanupEscalationSeconds     int
	CleanupReserveSeconds        int
	EgressSeconds                int
	EgressKillGraceSeconds       int
}

// DefaultBounds returns the production budgets.
func DefaultBounds() Bounds {
	return Bounds{
		PreflightSeconds:             PreflightSeconds,
		PullPhaseSeconds:             PullPhaseSeconds,
		BuildPhaseSeconds:            BuildPhaseSeconds,
		InspectPhaseSeconds:          InspectPhaseSeconds,
		EgressPhaseSeconds:           EgressPhaseSeconds,
		CleanupSeconds:               CleanupSeconds,
		SupervisorSeconds:            SupervisorSeconds,
		SupervisorGraceSeconds:       SupervisorGraceSeconds,
		EgressSupervisorSeconds:      EgressSupervisorSeconds,
		EgressSupervisorGraceSeconds: EgressSupervisorGraceSeconds,
		DiscoverySeconds:             DiscoverySeconds,
		BuilderGuardSeconds:          BuilderGuardSeconds,
		PullSeconds:                  PullSeconds,
		ParentInspectSeconds:         ParentInspectSeconds,
		BuildSeconds:                 BuildSeconds,
		KillGraceSeconds:             KillGraceSeconds,
		CleanupCommandSeconds:        CleanupCommandSeconds,
		CleanupEscalationSeconds:     CleanupEscalationSeconds,
		CleanupReserveSeconds:        CleanupReserveSeconds,
		EgressSeconds:                EgressSeconds,
		EgressKillGraceSeconds:       EgressKillGraceSeconds,
	}
}

// ForEgress selects the outer supervisor pair from fixture discovery.
func (b Bounds) ForEgress(mode EgressMode) Bounds {
	if mode == EgressYes {
		b.SupervisorSeconds = b.EgressSupervisorSeconds
		b.SupervisorGraceSeconds = b.EgressSupervisorGraceSeconds
	}
	return b
}

// WithFixtureEgress applies the test-only EGRESS scaling seam. The supervisor
// seconds stay production values; only the fixture grace and cleanup budget move.
func (b Bounds) WithFixtureEgress(seconds, killGrace int, supervisorGrace float64, cleanup int) (Bounds, error) {
	if seconds <= 0 || killGrace <= 0 || cleanup <= 0 {
		return Bounds{}, fmt.Errorf("fixture egress bounds must be positive: seconds=%d grace=%d cleanup=%d", seconds, killGrace, cleanup)
	}
	if supervisorGrace <= 0 || math.IsNaN(supervisorGrace) || math.IsInf(supervisorGrace, 0) {
		return Bounds{}, fmt.Errorf("fixture egress supervisor grace must be positive and finite: %v", supervisorGrace)
	}
	b.EgressSeconds = seconds
	b.EgressKillGraceSeconds = killGrace
	b.EgressSupervisorGraceSeconds = supervisorGrace
	b.CleanupSeconds = cleanup
	b.EgressPhaseSeconds = seconds + 2*killGrace
	b.CleanupCommandSeconds = 1
	b.CleanupEscalationSeconds = 1
	b.CleanupReserveSeconds = 0
	return b, nil
}

// ParseFixtureEgressBounds parses the shell fixture seam
// seconds:grace:supervisor-grace:cleanup.
func ParseFixtureEgressBounds(spec string) (Bounds, error) {
	fields := strings.Split(spec, ":")
	if len(fields) != 4 {
		return Bounds{}, fmt.Errorf("fixture egress bounds must be seconds:grace:supervisor-grace:cleanup, got %q", spec)
	}
	seconds, err := strconv.Atoi(fields[0])
	if err != nil {
		return Bounds{}, fmt.Errorf("fixture egress seconds is not an integer: %q", fields[0])
	}
	killGrace, err := strconv.Atoi(fields[1])
	if err != nil {
		return Bounds{}, fmt.Errorf("fixture egress grace is not an integer: %q", fields[1])
	}
	supervisorGrace, err := strconv.ParseFloat(fields[2], 64)
	if err != nil {
		return Bounds{}, fmt.Errorf("fixture egress supervisor grace is not a number: %q", fields[2])
	}
	cleanup, err := strconv.Atoi(fields[3])
	if err != nil {
		return Bounds{}, fmt.Errorf("fixture egress cleanup is not an integer: %q", fields[3])
	}
	return DefaultBounds().WithFixtureEgress(seconds, killGrace, supervisorGrace, cleanup)
}

// Validate asserts the budget relations the supervisor chain depends on.
func (b Bounds) Validate() error {
	if b.PreflightSeconds <= 0 || b.PullPhaseSeconds <= 0 || b.BuildPhaseSeconds <= 0 ||
		b.InspectPhaseSeconds <= 0 || b.EgressPhaseSeconds <= 0 || b.CleanupSeconds <= 0 ||
		b.SupervisorSeconds <= 0 || b.EgressSupervisorSeconds <= 0 {
		return fmt.Errorf("phase bounds must be positive: %+v", b)
	}
	if b.EgressPhaseSeconds != b.EgressSeconds+2*b.EgressKillGraceSeconds {
		return fmt.Errorf("EGRESS phase %d does not cover runner %d and both %d-second windows",
			b.EgressPhaseSeconds, b.EgressSeconds, b.EgressKillGraceSeconds)
	}
	if !(b.EgressSupervisorGraceSeconds > float64(2*b.EgressKillGraceSeconds+b.CleanupSeconds)) {
		return fmt.Errorf("egress supervisor grace %v does not outlast 2 x %d + %d",
			b.EgressSupervisorGraceSeconds, b.EgressKillGraceSeconds, b.CleanupSeconds)
	}
	if !(b.SupervisorGraceSeconds > float64(b.CleanupSeconds)) {
		return fmt.Errorf("supervisor grace %v does not outlast cleanup %d",
			b.SupervisorGraceSeconds, b.CleanupSeconds)
	}
	without := b.PreflightSeconds + b.PullPhaseSeconds + b.BuildPhaseSeconds +
		b.InspectPhaseSeconds + b.CleanupSeconds
	if without >= b.SupervisorSeconds {
		return fmt.Errorf("phase sum %d without EGRESS does not fit supervisor %d", without, b.SupervisorSeconds)
	}
	with := without + b.EgressPhaseSeconds
	if with >= b.EgressSupervisorSeconds {
		return fmt.Errorf("phase sum %d with EGRESS does not fit supervisor %d", with, b.EgressSupervisorSeconds)
	}
	return nil
}

// formatGrace prints a grace the way the shell's evidence and watchdog argv did.
func formatGrace(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
