//go:build !layerbuild_fixture

package layerbuild

// fixtureOptions is the suite-only timing seam. The shipped build has no flags
// for it, so consumeFixtureArgs is the identity and the flag names are absent
// from the binary.
type fixtureOptions struct {
	HasBounds      bool
	Bounds         Bounds
	EgressWatchdog string
}

func consumeFixtureArgs(argv []string) (fixtureOptions, []string, error) {
	return fixtureOptions{}, argv, nil
}
