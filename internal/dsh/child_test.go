package dsh

import (
	"errors"
	"strings"
	"testing"
)

// TestRefuseRuntimeInjection is this boundary's own witness (#282). The rule is refused
// three times on the way to a manager -- here, by `pnpmenv.Check` and by the Python
// pre-Node guard -- and the two later boundaries answer with this same message, so a
// test that drove the shipped entry point would stay green with this refusal deleted.
// The gate is therefore called directly, and the names are stated here rather than read
// from the authority so that a name disappearing from it is red too.
func TestRefuseRuntimeInjection(t *testing.T) {
	const injected = "--require=/fixture/preload.js"
	for _, key := range []string{"NODE_OPTIONS", "NODE_PATH", "BUN_OPTIONS"} {
		t.Run(key, func(t *testing.T) {
			for _, other := range []string{"NODE_OPTIONS", "NODE_PATH", "BUN_OPTIONS"} {
				t.Setenv(other, "")
			}
			if err := refuseRuntimeInjection(""); err != nil {
				t.Fatalf("clean environment = %v, want no refusal", err)
			}
			// An empty value is a caller passing nothing through, which is what an
			// inherited-but-blank variable looks like; only a value is a refusal.
			t.Setenv(key, "")
			if err := refuseRuntimeInjection(""); err != nil {
				t.Fatalf("empty %s = %v, want no refusal", key, err)
			}
			t.Setenv(key, injected)
			for _, testCase := range []struct{ prefix, want string }{
				{"", "unsupported manager runtime override: " + key},
				{"dsh: ", "dsh: unsupported manager runtime override: " + key},
			} {
				err := refuseRuntimeInjection(testCase.prefix)
				if err == nil || err.Error() != testCase.want {
					t.Fatalf("%s with prefix %q = %v, want %q", key, testCase.prefix, err, testCase.want)
				}
				var refusalError *Refusal
				if !errors.As(err, &refusalError) || statusOf(err) != 1 {
					t.Fatalf("%s = %v, want a refusal (status 1)", key, err)
				}
				if strings.Contains(err.Error(), key+" is not supported") {
					t.Fatalf("%s = %v, want the one message the rule states", key, err)
				}
			}
		})
	}
}
