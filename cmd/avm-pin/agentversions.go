package main

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/agentversions"
)

func runAgentVersions(args []string) int {
	root := ""
	if len(args) > 0 && args[0] == "--root" {
		if len(args) > 1 {
			root = args[1]
			args = args[2:]
		}
	}
	// The wrapper passes the checkout it stands in; a caller's --repo-root wins.
	options := agentversions.Options{DefaultRoot: root, Arguments: args, Stdout: os.Stdout, Stderr: os.Stderr}
	return agentversions.Run(options)
}
