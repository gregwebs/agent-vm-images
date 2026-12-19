package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

type adoptPiCommand struct {
	Root        string `arg:"--root" placeholder:"DIR" help:"the repository root"`
	Consumer    string `arg:"--consumer,required" placeholder:"pi|bridge" help:"the project to adopt"`
	Proposal    string `arg:"--proposal,required" placeholder:"DIR" help:"the proposal directory under the scratch root"`
	Baseline    string `arg:"--baseline" placeholder:"COMMIT" help:"the reviewed baseline commit"`
	KeepPayload string `arg:"--keep-payload" placeholder:"DIR" help:"retain the extracted payload here"`
}

func (adoptPiCommand) Description() string {
	return "Adopt the first pnpm inputs for the Pi or bridge project."
}

func runAdoptPi(command *adoptPiCommand) int {
	if command.Consumer != "pi" && command.Consumer != "bridge" {
		fmt.Fprintln(os.Stderr, "adopt-pi-bridge-pnpm: --consumer must be pi or bridge")
		return 2
	}
	if os.Getenv("AGENT_VM_SCRATCH_ROOT") == "" && os.Getenv("AGENT_VM_FIXTURE_ROOT") == "" {
		fmt.Fprint(os.Stderr, "adopt-pi-bridge-pnpm: set AGENT_VM_SCRATCH_ROOT to the owning root "+
			"that will hold the proposal\n")
		return 2
	}
	root := command.Root
	if root == "" {
		working, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "adopt-pi-bridge-pnpm: %v\n", err)
			return 1
		}
		root = working
	}
	driver := filepath.Join(root, "images", "tools", "pi", "prepare-project.py")
	argv := []string{driver, "--consumer", command.Consumer, "adopt", command.Proposal}
	if command.Baseline != "" {
		argv = append(argv, "--baseline", command.Baseline)
	}
	if command.KeepPayload != "" {
		argv = append(argv, "--keep-payload", command.KeepPayload)
	}
	child := exec.Command("python3", argv...)
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	child.Stdin = os.Stdin
	if err := child.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "adopt-pi-bridge-pnpm: %v\n", err)
		return 1
	}
	return 0
}
