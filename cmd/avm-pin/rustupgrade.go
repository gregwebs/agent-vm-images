package main

import (
	"fmt"
	"os"

	"github.com/gregwebs/agent-vm-images/examples/layers/rust-dev/helper/toolchain"
	"github.com/gregwebs/agent-vm-images/internal/rustupgrade"
)

type rustToolchainUpgradeCommand struct{}

func (rustToolchainUpgradeCommand) Description() string {
	return "Stage, verify and publish the rust-dev example's toolchain pin. Never in CI."
}

func runRustToolchainUpgrade(args []string) int {
	root := ""
	if len(args) > 0 && args[0] == "--root" {
		if len(args) > 1 {
			root = args[1]
			args = args[2:]
		}
	}
	var fixture rustToolchainFixtureArguments
	check := len(args) == 1 && args[0] == "--check"
	trust, err := fixture.trust()
	if err != nil {
		fmt.Fprintln(os.Stderr, rustupgrade.CheckPrefix+err.Error())
		return 1
	}
	var transport toolchain.Transport
	if !check {
		transport, err = fixture.transport()
		if err != nil {
			fmt.Fprintln(os.Stderr, rustupgrade.CheckPrefix+err.Error())
			return 1
		}
	}
	return rustupgrade.Run(rustupgrade.Options{
		Root: root, Arguments: args, Stdout: os.Stdout, Stderr: os.Stderr, StderrFile: os.Stderr,
		Trust: trust, Transport: transport, Publish: rustUpgradePublish(),
	})
}
