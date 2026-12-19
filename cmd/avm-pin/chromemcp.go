package main

import (
	"os"

	"github.com/gregwebs/agent-vm-images/internal/chromemcp"
)

type chromeMCPUpgradeCommand struct {
	Root      string   `arg:"--root" placeholder:"DIR" help:"the repository root"`
	Arguments []string `arg:"positional" placeholder:"VERSION"`
}

func (chromeMCPUpgradeCommand) Description() string {
	return "Resolve, pin, verify and publish the Chrome example's MCP selection."
}

func runChromeMCP(command *chromeMCPUpgradeCommand) int {
	return chromemcp.Run(chromemcp.Options{
		Root: command.Root, Stdout: os.Stdout, Stderr: os.Stderr, StderrFile: os.Stderr,
		Publish: chromeMCPPublish(),
	}, command.Arguments)
}
