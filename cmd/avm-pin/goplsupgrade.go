package main

// `avm-pin gopls-upgrade`: the body of script/dev/upgrade-gopls.sh (#253, plan §4.2). The
// launcher (step 8) resolves the checkout from `BASH_SOURCE` and execs
// `gopls-upgrade --root DIR …`; everything the script used to decide is in
// internal/goplswriter.
//
// The verb is dispatched before go-arg because the grammar is its own: `--root` is the
// launcher's, an option may appear at most once, and `--check` stands alone — none of
// which go-arg expresses.

import (
	"errors"
	"fmt"
	"os"

	"github.com/gregwebs/agent-vm-images/internal/goplswriter"
)

type goplsUpgradeCommand struct{}

func (goplsUpgradeCommand) Description() string {
	return "Stage the gopls closure and publish it in-process. Never in CI."
}

// runGoplsUpgrade parses the launcher's location and the caller's grammar, then runs the
// policy. A refusal is printed by the package that decided it, so the verb and the
// package cannot print two different lines for one rule.
func runGoplsUpgrade(args []string) int {
	invocation, err := goplswriter.Parse(args)
	if errors.Is(err, goplswriter.ErrHelp) {
		_, _ = fmt.Fprintln(os.Stderr, goplswriter.Usage)
		return 0
	}
	if err != nil {
		return goplswriter.Report(os.Stderr, err)
	}
	seams, err := goplsUpgradeSeams()
	if err != nil {
		return goplswriter.Report(os.Stderr, err)
	}
	return goplswriter.Upgrade(goplswriter.Request{
		Invocation: invocation,
		Seams:      seams,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		StderrFile: os.Stderr,
	})
}
