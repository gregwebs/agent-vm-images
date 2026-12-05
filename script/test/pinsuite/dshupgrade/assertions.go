package dshupgrade

import (
	"strings"
	"testing"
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
