// Package dshwriter is the policy of the dsh upgrade, `avm-pin dsh-upgrade`
// (#263): the argv grammar, the refusals, the scratch, the two resolutions, the
// Cordis derivation, the focused gate and the in-process publication.
//
// It is the developer counterpart of `internal/dshupgrade`, and it must not link it.
// The staging rules live in the composed helper (`recipe-contract
// dsh-upgrade-stage|dsh-cordis-overrides|pnpm-lock`) and run from the directory
// `project.py contract-dir` authorized; this package starts them as children and
// never calls them in-process, because the guard authorized that directory and not
// this binary. `cmd/avm-pin` holds that boundary with a `go list -deps` test.
//
// # Rule table
//
// `images/tools/dsh/upgrade-dsh.sh` at fa0f008 is the oracle: same statuses and
// meanings. Each row names the witness that fails when the rule is deleted; the
// deletion mutations were run in the #263 PR, and whether each produced acceptance or
// only a different message is recorded there.
//
//	rule                                                    witness
//	argv grammar: VERSION, --pnpm once, one Cordis option    TestGrammar; pinsuite/dshupgrade TestRefusals/duplicate, /missing, /unknown
//	an option-looking value is refused                       TestGrammar
//	runtime injection is refused before any child the fixture answers;
//	what the boundary permits, prevents and cannot see is declared in
//	pinsuite/dshupgrade/fixture/confinement.go               pinsuite/dshupgrade TestRules/runtime-injection
//	the CI refusal is scoped to the real manager             pinsuite/dshupgrade TestRules/ci-refusal, /ci-refusal-scoped
//	the base pin is the reviewed 11.11.0                     pinsuite/dshupgrade TestRules/unsupported-base
//	--pnpm equals the base; an empty value means "unset"     pinsuite/dshupgrade TestRefusals/pnpm12, TestRules/pnpm-empty and TestHostCheckout/host-checkout (child claim: the rule above)
//	packageManager (owned by the dsh project reader)         pinsuite/dshupgrade TestRules/package-manager-mismatch
//	                                                         (unchanged map: the reader first, prepare-lock behind it;
//	                                                          changed map: the reader only)
//	the refusals precede the native adapter and every fixture-mediated child
//	                                                         pinsuite/dshupgrade TestHostCheckout/host-checkout (recipe-build event; the compile
//	                                                         is not observable in the fixture, stated as the weaker claim;
//	                                                         "no child" means fixture-mediated, #288 for the rest)
//	the guard, contract-dir and pnpm-lock check              pinsuite/dshupgrade TestSuccess/default
//	the scratch, HOME/XDG redirect, DOCKER_CONFIG kept        pinsuite/dshupgrade TestDockerClientConfig/*
//	the PNPM_CONFIG_* policy                                  pinsuite/dshupgrade/upgradetools (a missing flag is a violation)
//	the npm metadata query is private and bounded            pinsuite/dshupgrade TestRefusals/query-failure
//	the resolver and metadata argv name the package           pinsuite/dshupgrade TestSuccess/default (exactly one query per role)
//	the tentative stage, host manager, version check         pinsuite/dshupgrade TestSuccess/default and TestRefusals/manager12
//	the Cordis derivation and the propose route              pinsuite/dshupgrade TestCordis/proposal
//	a relative caller path is resolved once                  pinsuite/dshupgrade TestRules/relative-cordis
//	the reviewed map decides the graph                        pinsuite/dshupgrade TestCordis/reviewed-ambiguity
//	both resolutions                                         pinsuite/dshupgrade TestRefresh/changed-selection-reviewed-map
//	check-final, the node_modules check, the focused gate    pinsuite/dshupgrade TestRules/lock-installed-tree (real gate)
//	the label stays one owner, driven through the entry point pinsuite/dshupgrade TestRules/duplicate-label
//	the report is printed only after a decided 0             pinsuite/dshupgrade TestPublicationWindows P1-P5
//	the pre-publication signal owns the run                  pinsuite/dshupgrade TestPrePublicationSignals/pre-publication-signal;
//	                                                         publication: TestGuardSignalEndsTheChildGroupAndRemovesTheScratch
//	a cancelled child does not decide the status              pinsuite/dshupgrade TestPrePublicationSignals/pre-publication-signal-term-error
//	the ownership word adjudicates who decides                pinsuite/dshupgrade TestPrePublicationSignals/adoption-race;
//	                                                         publication: TestGuardForwardsASignalTheTransactionOwns
//	forwarding kills retained child groups first              pinsuite/dshupgrade TestPrePublicationSignals/signal-leaves-descendant;
//	                                                         publication: TestGuardForwardsAfterEndingRetainedGroups
//	adoption happens after preparation                        publication: TestTransactionSurvivesASignalBeforePreparation
//	a live handler over a failed preparation                  publication: TestGuardAdoptedPreparationFailureIsReported
//	the grace bounds the group, not one leader                dshwriter: TestDeadlineGraceBoundsTheGroup, TestDeadlineGraceBoundsALeaderThatIgnoresTerm
//	the grace outlasts a nested helper's escalation           pinsuite/dshupgrade TestPrePublicationSignals/nested-manager-escalation
//	record before kill: a commit cannot win in the grace      publication: TestRecordBeforeKillStopsACommit
//	the work directory is created and registered in one step  publication: TestGuardRemovesRegisteredScratch
//	the commit removes with delivery live, then drains        publication: TestCommitRemovalSurvivesASignal, TestFinishBeforeExitDrainsAPendingSignal
//	a failure before publication removes nothing here; the     pinsuite/dshupgrade TestAbandonRemovesNothing (#347); what it
//	guard's tail is the one remover, after the decision        cannot distinguish is stated at abandon
//	a scratch is refused once the signal owns the run         publication: TestNewScratchRefusesAfterTheSignal
//	(these three are the lifecycle's own subject; #278 designs it as one)
//	a child group includes its descendants                    publication: TestGuardEndsADescendantInTheChildGroup
//	a deadline ends the group                                 dshwriter: TestDeadlineEndsTheGrandchild
//	avm-pin does not link the staging package                 cmd/avm-pin: TestAVMPinDoesNotLinkTheDshStagePackage
//
// # What stays a child, and why
//
// The recipe-contract verbs stay children because the guard authorized that
// directory; the manager stays under `run-pnpm.sh` because that envelope is its
// confinement; `standard-node-consumers.sh` is the focused harness; `prepare-lock.sh`
// keeps its own refresh rule; `project.py` and `host-manager.py` are Python until
// #62; `git ls-files`, npm, `resolve_npm_version` and `set_version_label` keep one
// owner each until their last shell caller ports (#62–#65, #191). None is
// reimplemented here.
//
// # The scratch
//
// This program creates its own temporary directory, so it owns it outright and no
// handover marker is involved: the marker in `script/build/publication-handover.sh`
// exists for a scratch a shell made and can no longer dispose of. The directory is
// handed to the publication as its owner, which removes it on a decided outcome and
// retains and prints it otherwise. A failure before publication leaves the removal to
// the guard's tail, which runs it after the ownership word is decided, verifies it, and
// names a directory that would not go; this package removes nothing itself, and
// `abandon` states why that ordering is the rule rather than a tidy-up.
package dshwriter

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Usage is the wrapper's documented grammar. It is frozen: CONTRIBUTING prints it.
const Usage = "usage: upgrade-dsh.sh [VERSION] [--pnpm EXACT] " +
	"[--propose-cordis-overrides FILE | --cordis-overrides FILE]"

// invoke is the wrapper's own prefix: `--project DIR` is the location the locator
// already resolved, so the verb never guesses which checkout it is upgrading. The
// user's grammar begins after it, and a second occurrence is refused there rather
// than being allowed to name another repository.
const projectOption = "--project"

// Arguments is the caller's grammar after parsing.
type Arguments struct {
	// Version is the requested selection: empty for the `latest` dist-tag.
	Version string
	// Pnpm is `--pnpm`'s value: empty when the flag was not given with a value.
	Pnpm string
	// Proposal is `--propose-cordis-overrides`'s file, or empty.
	Proposal string
	// Approved is `--cordis-overrides`'s file, or empty.
	Approved string
}

// UsageError is a malformed invocation, which exits 2.
type UsageError struct{ Message string }

func (e *UsageError) Error() string { return e.Message }

// ErrHelp is `--help`/`-h`: the usage line and status 0.
var ErrHelp = errors.New("help")

// Invocation is the wrapper's location plus the caller's arguments.
type Invocation struct {
	Project   string
	Arguments Arguments
}

// Parse reads the wrapper's `--project DIR` and then the caller's grammar.
//
// The grammar is hand-written rather than go-arg's because two of its rules are not
// expressible there: an option at most once, and a value that looks like an option is
// refused rather than taken. Both decide an exit status that the suites hold.
func Parse(args []string) (Invocation, error) {
	if len(args) < 2 || args[0] != projectOption || !filepath.IsAbs(args[1]) {
		return Invocation{}, &UsageError{Message: Usage}
	}
	invocation := Invocation{Project: args[1]}
	arguments := &invocation.Arguments
	seenPnpm := false
	for index := 2; index < len(args); index++ {
		token := args[index]
		switch {
		case token == "--help" || token == "-h":
			return Invocation{}, ErrHelp
		case token == "--pnpm":
			// The documented interface accepts empty-or-base, and the script this
			// replaces treated an empty value as "not given". Parity, not a choice.
			value, next, err := optionValueAllowingEmpty(args, index)
			if err != nil {
				return Invocation{}, err
			}
			if seenPnpm {
				return Invocation{}, &UsageError{Message: Usage}
			}
			seenPnpm = true
			arguments.Pnpm = value
			index = next
		case token == "--propose-cordis-overrides" || token == "--cordis-overrides":
			value, next, err := optionValue(args, index)
			if err != nil {
				return Invocation{}, err
			}
			if arguments.Proposal != "" || arguments.Approved != "" {
				return Invocation{}, &UsageError{Message: Usage}
			}
			if token == "--propose-cordis-overrides" {
				arguments.Proposal = value
			} else {
				arguments.Approved = value
			}
			index = next
		case strings.HasPrefix(token, "-"):
			return Invocation{}, &UsageError{Message: Usage}
		default:
			if arguments.Version != "" || token == "" {
				return Invocation{}, &UsageError{Message: Usage}
			}
			arguments.Version = token
		}
	}
	return invocation, nil
}

// optionValue is the value of the flag at index: present, non-empty and not another
// option. The last rule is the shell's `case "$2" in --*) usage`, which stopped a
// mistyped `--pnpm --cordis-overrides` from consuming the next flag as a version.
func optionValue(args []string, index int) (string, int, error) {
	value, next, err := optionValueAllowingEmpty(args, index)
	if err != nil {
		return "", index, err
	}
	if value == "" {
		return "", index, &UsageError{Message: Usage}
	}
	return value, next, nil
}

// optionValueAllowingEmpty is optionValue for `--pnpm`, whose empty value the previous
// entry point accepted as "not given".
func optionValueAllowingEmpty(args []string, index int) (string, int, error) {
	if index+1 >= len(args) {
		return "", index, &UsageError{Message: Usage}
	}
	value := args[index+1]
	if strings.HasPrefix(value, "--") {
		return "", index, &UsageError{Message: Usage}
	}
	return value, index + 1, nil
}

// CallerPath is a path the caller spelled, resolved once against the directory they
// ran from.
//
// It is a newtype because the resolution is a rule and not a convenience: `git -C
// <root> ls-files example.json` resolves against the root while the contract child
// resolves against the caller's directory, so the tracked-collision check and the
// write used to see two different files. One absolute spelling is used everywhere.
type CallerPath string

// resolveCallerPath makes the spelling absolute against the caller's working
// directory, which is where the shell that exec'd this program stood.
func resolveCallerPath(spelling string) (CallerPath, error) {
	if spelling == "" {
		return "", nil
	}
	absolute, err := filepath.Abs(spelling)
	if err != nil {
		return "", fmt.Errorf("cannot resolve %s (%s)", spelling, err)
	}
	return CallerPath(absolute), nil
}
