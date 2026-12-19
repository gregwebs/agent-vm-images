package main

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/parentpins"
)

type parentPinsCommand struct{}

func (parentPinsCommand) Description() string {
	return "Print the parent-pin destination plan or stage a parent-pin proposal."
}

type refreshParentPinsCommand struct{}

func (refreshParentPinsCommand) Description() string {
	return "Refresh the committed parent pins and publish them transactionally."
}

func runParentPins(args []string) int {
	return parentpins.Command(args, os.Stdout, os.Stderr)
}

func runRefreshParentPins(args []string) int {
	root := ""
	if len(args) > 0 && args[0] == "--root" {
		if len(args) > 1 {
			root = args[1]
			args = args[2:]
		}
	}
	return parentpins.RunRefresh(parentpins.RefreshOptions{
		Root: root, Arguments: args, Stdout: os.Stdout, Stderr: os.Stderr,
		StderrFile: os.Stderr, Publish: refreshPublish(), StageRun: refreshStageRun(),
		PlanRun: refreshPlanRun(),
	})
}
