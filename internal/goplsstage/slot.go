package goplsstage

// The Dockerfile slot reader (#253). One `ARG NAME=` line and no other: the writer may
// neither pick among duplicates nor invent an absent one, so the preflight's
// GO_VERSION read and the candidate's GOPLS_VERSION rewrite are one parser with one
// refusal. The shell writer read the same line twice, with `grep -c` then `sed`.

import (
	"fmt"
	"os"
	"strings"
)

// SlotFile reads one `ARG NAME=` slot from the layer Dockerfile on disk.
func SlotFile(path, name string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read the Dockerfile: %v", err)
	}
	return Slot(raw, name)
}

// Slot reads the one `ARG NAME=` line of a Dockerfile's bytes.
func Slot(raw []byte, name string) (string, error) {
	lines := strings.Split(string(raw), "\n")
	index, err := slotLine(lines, name)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(lines[index], "ARG "+name+"="), nil
}

// slotLine is the index of the one `ARG NAME=` line, or the refusal naming the slot.
func slotLine(lines []string, name string) (int, error) {
	prefix := "ARG " + name + "="
	matches := []int{}
	for index, line := range lines {
		if strings.HasPrefix(line, prefix) {
			matches = append(matches, index)
		}
	}
	if len(matches) != 1 {
		return 0, refusal("expected exactly one ARG %s line", name)
	}
	return matches[0], nil
}
