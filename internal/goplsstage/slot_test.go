package goplsstage

// The Dockerfile slot reader (#253): one line, or a refusal. Both the writer's preflight
// and the candidate's rewrite read through it, so these cases are the whole of what "the
// one ARG assertion" means.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlotReadsTheOneArgumentLine(t *testing.T) {
	raw := []byte("FROM golang:1.27.3\n\nARG GO_VERSION=1.27.3\nARG GOPLS_VERSION=v1.2.3\n")
	value, err := Slot(raw, "GOPLS_VERSION")
	if err != nil {
		t.Fatalf("Slot: %v", err)
	}
	if value != "v1.2.3" {
		t.Fatalf("Slot returned %q, want the line's value", value)
	}
	if value, err := Slot(raw, "GO_VERSION"); err != nil || value != "1.27.3" {
		t.Fatalf("Slot(GO_VERSION) = %q, %v", value, err)
	}
}

func TestSlotRefusesAnAbsentOrDuplicatedLine(t *testing.T) {
	for _, test := range []struct{ name, raw string }{
		{"absent", "FROM golang:1.27.3\nARG GO_VERSION=1.27.3\n"},
		{"duplicated", "ARG GOPLS_VERSION=v1.2.3\nARG GOPLS_VERSION=v1.2.4\n"},
		{"commented", "# ARG GOPLS_VERSION=v1.2.3\n"},
	} {
		_, err := Slot([]byte(test.raw), "GOPLS_VERSION")
		if err == nil {
			t.Fatalf("%s: Slot accepted a Dockerfile with no single GOPLS_VERSION line",
				test.name)
		}
		if !strings.Contains(err.Error(), "expected exactly one ARG GOPLS_VERSION line") {
			t.Fatalf("%s: Slot refused with %q", test.name, err)
		}
	}
}

func TestSlotFileReadsTheLayerDockerfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(path, []byte("ARG GO_VERSION=1.27.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if value, err := SlotFile(path, "GO_VERSION"); err != nil || value != "1.27.3" {
		t.Fatalf("SlotFile = %q, %v", value, err)
	}
	if _, err := SlotFile(filepath.Join(t.TempDir(), "absent"), "GO_VERSION"); err == nil {
		t.Fatal("SlotFile accepted an absent Dockerfile")
	}
}
