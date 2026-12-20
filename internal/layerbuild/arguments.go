package layerbuild

import (
	"errors"
	"fmt"
	"io"
	"strings"

	arg "github.com/alexflint/go-arg"
)

// options are the validated command arguments. Values are not shape-checked
// here: the shell allocated and cleared evidence before refusing an invalid
// layer or platform in PREFLIGHT, so that grammar stays in PREFLIGHT.
type options struct {
	Layer       string
	Platform    string
	EvidenceDir string
}

type cliOptions struct {
	Layer       string `arg:"--layer"`
	Platform    string `arg:"--platform"`
	EvidenceDir string `arg:"--evidence-dir"`
}

const usageLine = "usage: avm-ci layer-build --layer NAME --platform linux/amd64|linux/arm64 [--evidence-dir DIR]"

var errHelp = errors.New("help requested")

// scanArguments preserves the shell loop's edge cases and adds the declared
// --flag=VALUE extension. Options stop at nothing special, a following token
// beginning with '-' is a value, and an empty value is a usage error.
func scanArguments(argv []string) ([]string, error) {
	var normalized []string
	for index := 0; index < len(argv); index++ {
		token := argv[index]
		switch {
		case token == "--help" || token == "-h":
			return nil, errHelp
		case token == "--layer" || token == "--platform" || token == "--evidence-dir":
			if index+1 >= len(argv) {
				return nil, fmt.Errorf("option %s requires a value", token)
			}
			value := argv[index+1]
			if value == "" {
				return nil, fmt.Errorf("option %s requires a non-empty value", token)
			}
			normalized = append(normalized, token+"="+value)
			index++
		case strings.HasPrefix(token, "--layer=") ||
			strings.HasPrefix(token, "--platform=") ||
			strings.HasPrefix(token, "--evidence-dir="):
			name, value, _ := strings.Cut(token, "=")
			if value == "" {
				return nil, fmt.Errorf("option %s requires a non-empty value", name)
			}
			normalized = append(normalized, token)
		case strings.HasPrefix(token, "-"):
			return nil, fmt.Errorf("unknown argument %s", token)
		default:
			return nil, fmt.Errorf("unexpected argument %s", token)
		}
	}
	return normalized, nil
}

// parseOptions binds the scanned values through go-arg. The scan already
// enforces the shell's usage rules, and go-arg's binding keeps one declaration
// of the option names and their argument grammar.
func parseOptions(argv []string) (options, error) {
	normalized, err := scanArguments(argv)
	if err != nil {
		return options{}, err
	}
	var parsed cliOptions
	parser, err := arg.NewParser(arg.Config{
		Program:   "avm-ci layer-build",
		IgnoreEnv: true,
		Out:       io.Discard,
		Exit:      func(int) {},
	}, &parsed)
	if err != nil {
		return options{}, err
	}
	if err := parser.Parse(normalized); err != nil {
		return options{}, err
	}
	return options(parsed), nil
}

func usageError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "layer-build: %v\n", err)
	_, _ = fmt.Fprintln(stderr, usageLine)
	return 2
}
