//go:build layerbuild_fixture

package layerbuild

import (
	"fmt"
	"strings"
)

// fixtureOptions is the suite-only timing seam. Only a layerbuild_fixture build
// accepts these flags, keeping the production binary's grammar clean.
type fixtureOptions struct {
	HasBounds      bool
	Bounds         Bounds
	EgressWatchdog string
}

func consumeFixtureArgs(argv []string) (fixtureOptions, []string, error) {
	var fixture fixtureOptions
	var boundsSpec string
	var boundsSet, watchdogSet bool
	remaining := make([]string, 0, len(argv))
	for index := 0; index < len(argv); index++ {
		token := argv[index]
		switch {
		case token == "--fixture-egress-bounds":
			if index+1 >= len(argv) {
				return fixtureOptions{}, nil, fmt.Errorf("option --fixture-egress-bounds requires a value")
			}
			boundsSpec = argv[index+1]
			if boundsSpec == "" {
				return fixtureOptions{}, nil, fmt.Errorf("option --fixture-egress-bounds requires a non-empty value")
			}
			boundsSet = true
			index++
		case strings.HasPrefix(token, "--fixture-egress-bounds="):
			boundsSpec = strings.TrimPrefix(token, "--fixture-egress-bounds=")
			if boundsSpec == "" {
				return fixtureOptions{}, nil, fmt.Errorf("option --fixture-egress-bounds requires a non-empty value")
			}
			boundsSet = true
		case token == "--fixture-egress-watchdog":
			if index+1 >= len(argv) {
				return fixtureOptions{}, nil, fmt.Errorf("option --fixture-egress-watchdog requires a value")
			}
			fixture.EgressWatchdog = argv[index+1]
			if fixture.EgressWatchdog == "" {
				return fixtureOptions{}, nil, fmt.Errorf("option --fixture-egress-watchdog requires a non-empty value")
			}
			watchdogSet = true
			index++
		case strings.HasPrefix(token, "--fixture-egress-watchdog="):
			fixture.EgressWatchdog = strings.TrimPrefix(token, "--fixture-egress-watchdog=")
			if fixture.EgressWatchdog == "" {
				return fixtureOptions{}, nil, fmt.Errorf("option --fixture-egress-watchdog requires a non-empty value")
			}
			watchdogSet = true
		default:
			remaining = append(remaining, token)
		}
	}
	if watchdogSet && !boundsSet {
		return fixtureOptions{}, nil, fmt.Errorf("--fixture-egress-watchdog requires --fixture-egress-bounds")
	}
	if boundsSet {
		bounds, err := ParseFixtureEgressBounds(boundsSpec)
		if err != nil {
			return fixtureOptions{}, nil, err
		}
		fixture.HasBounds = true
		fixture.Bounds = bounds
	}
	return fixture, remaining, nil
}
