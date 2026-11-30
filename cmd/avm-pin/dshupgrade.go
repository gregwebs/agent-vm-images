package main

// `avm-pin dsh-upgrade`: the policy of images/tools/dsh/upgrade-dsh.sh (#263). The
// wrapper locates this binary, resolves the project directory it stands in and execs
// `dsh-upgrade --project DIR …`; everything the shell used to decide is in
// internal/dshwriter.
//
// The wrapper's `--project` is consumed by dshwriter.Parse before the caller's grammar
// begins, so a caller cannot name a second checkout: the flag is not part of the user
// grammar and a later occurrence is a usage refusal.

import (
	"errors"
	"fmt"
	"os"

	"github.com/gregwebs/agent-vm-images/internal/dshwriter"
)

type dshUpgradeCommand struct{}

func (dshUpgradeCommand) Description() string {
	return "Upgrade the dsh pin through its staged contract and publish it in-process."
}

// runDshUpgrade parses the wrapper's location and the caller's grammar, then runs the
// policy. The grammar is this verb's own (dshwriter.Parse): go-arg cannot express "at
// most once" or "an option-looking value is refused", and both decide a status the
// suites hold.
func runDshUpgrade(args []string) int {
	invocation, err := dshwriter.Parse(args)
	if errors.Is(err, dshwriter.ErrHelp) {
		_, _ = fmt.Fprintln(os.Stderr, dshwriter.Usage)
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, dshwriter.Usage)
		return 2
	}
	return dshwriter.Upgrade(dshwriter.Request{
		Project:    invocation.Project,
		Arguments:  invocation.Arguments,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		StderrFile: os.Stderr,
		Publish:    dshPublish(),
	})
}
