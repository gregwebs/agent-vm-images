package parentpins

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Command is `avm-pin parent-pins`, the non-network part of the resolver: a
// caller can print the destination plan or stage a proposal into a directory.
func Command(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "destinations" && args[0] != "stage") {
		_, _ = fmt.Fprintln(stderr, "usage: parent-pins {destinations|stage} [PIN [SELECTION]] --root DIR [--out DIR] [--bootstrap]")
		return 2
	}
	command := args[0]
	args = args[1:]
	root := ""
	out := ""
	bootstrap := false
	positional := []string{}
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--root":
			if index+1 >= len(args) {
				_, _ = fmt.Fprintln(stderr, "parent-pins: --root requires a value")
				return 2
			}
			index++
			root = args[index]
		case "--out":
			if index+1 >= len(args) {
				_, _ = fmt.Fprintln(stderr, "parent-pins: --out requires a value")
				return 2
			}
			index++
			out = args[index]
		case "--bootstrap":
			bootstrap = true
		default:
			if strings.HasPrefix(args[index], "--") {
				_, _ = fmt.Fprintf(stderr, "parent-pins: unknown option %s\n", args[index])
				return 2
			}
			positional = append(positional, args[index])
		}
	}
	if root == "" {
		_, _ = fmt.Fprintln(stderr, "parent-pins: --root is required")
		return 2
	}
	var pinArg, selectionArg *string
	if len(positional) > 0 {
		pinArg = &positional[0]
	}
	if len(positional) > 1 {
		selectionArg = &positional[1]
	}
	if len(positional) > 2 {
		_, _ = fmt.Fprintln(stderr, "parent-pins: too many arguments")
		return 2
	}
	request, err := parseSelection(pinArg, selectionArg, bootstrap)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "parent-pins: %s\n", err)
		return 1
	}
	resolvedRoot, err := resolveRoot(root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "parent-pins: %s\n", err)
		return 1
	}
	if command == "destinations" {
		inventory, err := requireState(request, resolvedRoot)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "parent-pins: %s\n", err)
			return 1
		}
		paths, err := destinationPaths(request, resolvedRoot, inventory)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "parent-pins: %s\n", err)
			return 1
		}
		for _, path := range paths {
			_, _ = fmt.Fprintln(stdout, path)
		}
		return 0
	}
	if out == "" {
		_, _ = fmt.Fprintln(stderr, "parent-pins: stage requires --out")
		return 1
	}
	if !strings.HasPrefix(out, "/") {
		_, _ = fmt.Fprintln(stderr, "parent-pins: --out must be absolute")
		return 2
	}
	if _, err := Stage(request, resolvedRoot, out, Date(time.Now().UTC().Format("2006-01-02"))); err != nil {
		_, _ = fmt.Fprintf(stderr, "parent-pins: %s\n", err)
		return 1
	}
	return 0
}

var _ = os.Stdout
