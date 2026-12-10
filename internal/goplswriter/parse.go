package goplswriter

// The argv grammar of `avm-pin gopls-upgrade` (#253, plan §2 row 1). The shell writer's
// loop is ported by hand for the same two reasons internal/dshwriter's is: an option at
// most once, and a value that looks like an option is refused rather than taken.
//
// One rule is not parity: the shell writer accepted `VERSION --check` and swallowed the
// version, running only the check. Here `--check` stands alone (declared difference D1,
// status 2), because an invocation that names both a write and a check has no meaning.

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
)

// Prefix is the writer's frozen diagnostic prefix. The shell writer printed its own
// refusals under it, and both the launcher and the suites match it.
const Prefix = "gopls-closure"

// Usage is this verb's grammar. It differs from the shell writer's usage text on purpose:
// the Go writer has no `python3` prerequisite to name (D12).
const Usage = "usage: gopls-upgrade --root DIR VERSION " +
	"[--review-determination YYYY-MM-DD --reviewer NAME] [--proposal DIR]\n" +
	"       gopls-upgrade --root DIR --check"

// rootOption is the launcher's own prefix: `--root DIR` is the checkout the locator
// already resolved, so the verb never guesses which repository it is upgrading. The
// caller's grammar begins after it and a second occurrence is refused there.
const rootOption = "--root"

// ErrHelp is `--help`/`-h`: the usage line and status 0.
var ErrHelp = errors.New("help")

// Refusal is a decision this writer will not make. Message is the text after
// `gopls-closure: refusing `; Grammar prints the usage line instead, because a malformed
// invocation is reported as the grammar rather than as a refusal.
type Refusal struct {
	Status  int
	Message string
	Grammar bool
}

func (r *Refusal) Error() string { return r.Message }

func refusal(format string, arguments ...any) *Refusal {
	return &Refusal{Status: 1, Message: fmt.Sprintf(format, arguments...)}
}

func usageRefusal() *Refusal { return &Refusal{Status: 2, Grammar: true} }

// Report prints one decision as the line the contract names and returns its status. A
// malformed invocation is the usage text; a refusal is prefixed; anything else is the
// writer's own diagnostic under the same prefix.
func Report(out io.Writer, err error) int {
	var decision *Refusal
	if errors.As(err, &decision) {
		if decision.Grammar {
			_, _ = io.WriteString(out, Usage+"\n")
		} else {
			_, _ = io.WriteString(out, Prefix+": refusing "+decision.Message+"\n")
		}
		return decision.Status
	}
	_, _ = io.WriteString(out, Prefix+": "+trimNewlines(err.Error())+"\n")
	return 1
}

// trimNewlines is the one spelling of "one line": every contract line this package
// prints ends with exactly one newline, whatever a wrapped error carried.
func trimNewlines(text string) string {
	for len(text) > 0 && text[len(text)-1] == '\n' {
		text = text[:len(text)-1]
	}
	return text
}

// Arguments is the caller's grammar after parsing.
type Arguments struct {
	// Release is the exact gopls release to stage; zero for `--check`.
	Release closure.ReleaseVersion
	// ReviewedOn and Reviewer are the day a human reviewed the new scope and who they
	// are. They are given together or not at all.
	ReviewedOn *closure.Date
	Reviewer   string
	// Proposal is the retained proposal a renewal is bound to, or empty.
	Proposal string
	// Check is `--check`: verify the committed closure offline and write nothing.
	Check bool
}

// Invocation is the launcher's location plus the caller's arguments.
type Invocation struct {
	Root      string
	Arguments Arguments
}

// Parse reads the launcher's `--root DIR` and then the caller's grammar.
func Parse(args []string) (Invocation, error) {
	if len(args) < 2 || args[0] != rootOption || !filepath.IsAbs(args[1]) {
		return Invocation{}, usageRefusal()
	}
	invocation := Invocation{Root: filepath.Clean(args[1])}
	arguments := &invocation.Arguments
	version := ""
	for index := 2; index < len(args); index++ {
		token := args[index]
		switch {
		case token == "--help" || token == "-h":
			return Invocation{}, ErrHelp
		case token == "--check":
			// `--check` is the whole grammar after --root (D1): a version, a review or a
			// proposal beside it is refused rather than silently ignored.
			if arguments.Check || index != 2 || len(args) != 3 {
				return Invocation{}, usageRefusal()
			}
			arguments.Check = true
		case token == "--review-determination" || token == "--reviewer" ||
			token == "--proposal":
			value, next, err := optionValue(args, index)
			if err != nil {
				return Invocation{}, err
			}
			switch token {
			case "--review-determination":
				if arguments.ReviewedOn != nil {
					return Invocation{}, usageRefusal()
				}
				date, err := closure.ParseDate(value, token)
				if err != nil {
					// Message is the text *after* `gopls-closure: refusing ` (the
					// prefix is Report's): including it here printed it twice.
					return Invocation{}, &Refusal{Status: 2, Message: "a review date other than YYYY-MM-DD: " + value}
				}
				arguments.ReviewedOn = &date
			case "--reviewer":
				if arguments.Reviewer != "" {
					return Invocation{}, usageRefusal()
				}
				arguments.Reviewer = value
			default:
				if arguments.Proposal != "" {
					return Invocation{}, usageRefusal()
				}
				arguments.Proposal = value
			}
			index = next
		case strings.HasPrefix(token, "-"):
			return Invocation{}, usageRefusal()
		default:
			if version != "" || token == "" {
				return Invocation{}, usageRefusal()
			}
			version = token
		}
	}
	if arguments.Check {
		// The loop already refused every neighbour of --check; a version before it would
		// have been seen as a second positional and refused there.
		return invocation, nil
	}
	if version == "" {
		return Invocation{}, usageRefusal()
	}
	release, err := closure.ParseReleaseVersion(version, "--version")
	if err != nil {
		return Invocation{}, &Refusal{Status: 2, Message: "a version other than exact vX.Y.Z: " + version}
	}
	arguments.Release = release
	if (arguments.ReviewedOn == nil) != (arguments.Reviewer == "") {
		return Invocation{}, usageRefusal()
	}
	return invocation, nil
}

// optionValue is the value of the flag at index: present, non-empty and not another
// option, so a mistyped flag cannot consume the next one as a value.
func optionValue(args []string, index int) (string, int, error) {
	if index+1 >= len(args) {
		return "", index, usageRefusal()
	}
	value := args[index+1]
	if value == "" || strings.HasPrefix(value, "--") {
		return "", index, usageRefusal()
	}
	return value, index + 1, nil
}
