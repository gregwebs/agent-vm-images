package main

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/baseinputs"
)

func runBaseInputs(command *baseInputsCommand) int {
	mode := ""
	switch {
	case command.Check:
		mode = "check"
	case command.Write:
		mode = "write"
	case command.Stage:
		mode = "stage"
	case len(command.Arguments) == 1 && command.Arguments[0] == "inputs":
		mode = "inputs"
		command.Arguments = nil
	default:
		mode = "usage"
	}
	options := baseinputs.Options{
		Root:       command.Root,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		StderrFile: os.Stderr,
		Publish:    baseInputsPublish(),
	}
	return baseinputs.Run(options, mode, command.Arguments)
}
