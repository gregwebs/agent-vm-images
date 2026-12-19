// Command avm-pin is the maintainer pin writer.
//
// One binary per audience (ADR 0017): every pin writer is a subcommand here, and
// maintainers reach it through the `.sh` wrappers at the paths CONTRIBUTING names.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/alexflint/go-arg"

	"github.com/gregwebs/agent-vm-images/internal/agywriter"
	"github.com/gregwebs/agent-vm-images/internal/artifactpin"
	"github.com/gregwebs/agent-vm-images/internal/artifactwriter"
	"github.com/gregwebs/agent-vm-images/internal/baseinputs"
	"github.com/gregwebs/agent-vm-images/internal/claudewriter"
	"github.com/gregwebs/agent-vm-images/internal/codewriter"
	"github.com/gregwebs/agent-vm-images/internal/dshwriter"
	"github.com/gregwebs/agent-vm-images/internal/goplsstage"
	"github.com/gregwebs/agent-vm-images/internal/goplswriter"
)

type arguments struct {
	Artifact      *artifactCommand             `arg:"subcommand:artifact" help:"refresh the Node or GitHub CLI release-artifact pin"`
	Agy           *agyCommand                  `arg:"subcommand:agy" help:"refresh the agy release-artifact pin"`
	Claude        *claudeCommand               `arg:"subcommand:claude" help:"refresh the Claude native payload closure"`
	Codex         *codexCommand                `arg:"subcommand:codex" help:"refresh the Codex payload closure"`
	Rust          *rustToolchainCommand        `arg:"subcommand:rust-toolchain" help:"stage the rust-dev example's toolchain pin"`
	Gopls         *goplsCommand                `arg:"subcommand:gopls" help:"stage the go-dev example's gopls closure"`
	Publish       *publishCommand              `arg:"subcommand:publish" help:"publish staged files through the shared transaction"`
	DshUpgrade    *dshUpgradeCommand           `arg:"subcommand:dsh-upgrade" help:"upgrade the dsh pin through its staged contract"`
	GoplsUpgrade  *goplsUpgradeCommand         `arg:"subcommand:gopls-upgrade" help:"stage the gopls closure and publish it in-process"`
	BaseInputs    *baseInputsCommand           `arg:"subcommand:base-inputs" help:"render or verify the committed base-input manifest"`
	AgentVersions *agentVersionsCommand        `arg:"subcommand:agent-versions" help:"resolve and stage the single-slot installer versions"`
	AdoptPi       *adoptPiCommand              `arg:"subcommand:adopt-pi-bridge-pnpm" help:"adopt the first pnpm inputs for Pi or its bridge"`
	ChromeMCP     *chromeMCPUpgradeCommand     `arg:"subcommand:chrome-mcp-upgrade" help:"upgrade the Chrome example MCP pin"`
	RustUpgrade   *rustToolchainUpgradeCommand `arg:"subcommand:rust-toolchain-upgrade" help:"stage and publish the rust-dev toolchain pin"`
	ParentPins    *parentPinsCommand           `arg:"subcommand:parent-pins" help:"plan or stage the parent-pin inventory"`
	RefreshPins   *refreshParentPinsCommand    `arg:"subcommand:refresh-parent-pins" help:"refresh and publish the parent pins"`
}

func (arguments) Description() string {
	return "Maintainer pin writers. CI refuses all of them."
}

type artifactCommand struct {
	Name     string `arg:"--artifact" placeholder:"NAME" help:"node or gh"`
	Version  string `arg:"--version" placeholder:"X.Y.Z" help:"the exact upstream release"`
	Key      string `arg:"--key" placeholder:"FILE" help:"the Node release key (default: the committed one)"`
	Root     string `arg:"--root" placeholder:"DIR" help:"the repository to publish into (default: the working directory)"`
	Check    bool   `arg:"--check" help:"re-verify the committed pins offline; writes nothing"`
	Fixtures string `arg:"--fixture-upstream" placeholder:"DIR" help:"serve upstream bytes from DIR instead of the network (suites only)"`
}

func (artifactCommand) Description() string {
	return "Resolve one exact upstream release, verify its evidence and publish the pin."
}

type agyCommand struct {
	Version  string `arg:"--version" placeholder:"X.Y.Z" help:"the exact agy release"`
	Root     string `arg:"--root" placeholder:"DIR" help:"the repository to publish into (default: the working directory)"`
	Check    bool   `arg:"--check" help:"re-verify the committed pin offline; writes nothing"`
	Fixtures string `arg:"--fixture-upstream" placeholder:"DIR" help:"serve upstream bytes from DIR instead of the network (suites only)"`
}

func (agyCommand) Description() string {
	return "Resolve one exact agy release, corroborate it on both channels and publish the pin."
}

type claudeCommand struct {
	Version  string `arg:"--version" placeholder:"X.Y.Z" help:"the exact Claude Code release"`
	Root     string `arg:"--root" placeholder:"DIR" help:"the repository to publish into (default: the working directory)"`
	Check    bool   `arg:"--check" help:"re-verify the committed closure offline; writes nothing"`
	Fixtures string `arg:"--fixture-upstream" placeholder:"DIR" help:"serve upstream bytes from DIR instead of the network (suites only)"`
	Signer   string `arg:"--signer" placeholder:"FINGERPRINT" help:"hold the pin to this primary instead of the reviewed signer (suites only)"`
}

func (claudeCommand) Description() string {
	return "Resolve one exact Claude Code release, verify its signature and publish the closure."
}

type codexCommand struct {
	Version      string `arg:"--version" placeholder:"TAG" help:"the exact openai/codex release tag, rust-v<VERSION>"`
	Root         string `arg:"--root" placeholder:"DIR" help:"the repository to publish into (default: the working directory)"`
	Fixtures     string `arg:"--fixture-upstream" placeholder:"DIR" help:"serve upstream bytes from DIR instead of the network (suites only)"`
	Cosign       string `arg:"--cosign" placeholder:"FILE" help:"the reviewed cosign (v2.4.1); required for a write run"`
	ProbeCosign  string `arg:"--probe-cosign" placeholder:"FILE" help:"require FILE to be the reviewed verifier and print it; writes nothing"`
	StageDir     string `arg:"--stage-dir" placeholder:"DIR" help:"write the six-file proposal into DIR instead of publishing it"`
	PublishStage string `arg:"--publish-stage" placeholder:"DIR" help:"publish that staged proposal as one transaction"`
	Check        bool   `arg:"--check" help:"validate the committed inputs offline; writes nothing"`
}

func (codexCommand) Description() string {
	return "Resolve one exact Codex release, verify both bundles and publish the closure."
}

type agentVersionsCommand struct{}

func (agentVersionsCommand) Description() string {
	return "Resolve upstream releases and stage the single-slot installer versions."
}

type baseInputsCommand struct {
	Root      string   `arg:"--root" placeholder:"DIR" help:"the repository root (default: the working directory)"`
	Check     bool     `arg:"--check" help:"render and fail if the committed manifest or default differs"`
	Write     bool     `arg:"--write" help:"render and publish both files transactionally"`
	Stage     bool     `arg:"--stage" help:"render from an images-shaped overlay tree into OUT"`
	Arguments []string `arg:"positional" placeholder:"ARG"`
}

func (baseInputsCommand) Description() string {
	return "Render or verify the committed base-input manifest and extension default."
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// `dsh-upgrade` carries its own grammar (dshwriter.Parse): the wrapper's
	// --project, then VERSION/--pnpm/one Cordis option, with "at most once" and
	// "an option-looking value is refused" rules go-arg cannot express.
	if len(args) > 0 && args[0] == "dsh-upgrade" {
		return runDshUpgrade(args[1:])
	}
	// `gopls-upgrade` is the same shape (#253): goplswriter.Parse owns the grammar, and
	// `--root` is the launcher's own prefix consumed before the caller's.
	if len(args) > 0 && args[0] == "gopls-upgrade" {
		return runGoplsUpgrade(args[1:])
	}
	if len(args) > 0 && args[0] == "agent-versions" {
		return runAgentVersions(args[1:])
	}
	if len(args) > 0 && args[0] == "rust-toolchain-upgrade" {
		return runRustToolchainUpgrade(args[1:])
	}
	if len(args) > 0 && args[0] == "parent-pins" {
		return runParentPins(args[1:])
	}
	if len(args) > 0 && args[0] == "refresh-parent-pins" {
		return runRefreshParentPins(args[1:])
	}
	var parsed arguments
	parser, err := arg.NewParser(arg.Config{Program: "avm-pin"}, &parsed)
	if err != nil {
		return diagnose(err.Error())
	}
	if err := parser.Parse(args); err != nil {
		// The caller exec'd, so its EXIT trap is gone: a refusal that happens before the
		// flags are accepted must still dispose of the scratch the raw argv named, or
		// report that it will not.
		disposeHandover(args)
		if errors.Is(err, arg.ErrHelp) {
			parser.WriteHelp(os.Stdout)
			return 0
		}
		_, _ = os.Stderr.WriteString(prefixFor(args) + err.Error() + "\n")
		parser.WriteHelp(os.Stderr)
		return 2
	}
	if parsed.Artifact == nil && parsed.Agy == nil && parsed.Claude == nil &&
		parsed.Codex == nil && parsed.Rust == nil && parsed.Gopls == nil &&
		parsed.Publish == nil && parsed.BaseInputs == nil && parsed.AgentVersions == nil &&
		parsed.AdoptPi == nil && parsed.ChromeMCP == nil && parsed.RustUpgrade == nil &&
		parsed.ParentPins == nil && parsed.RefreshPins == nil {
		// No subcommand: the same disposal, because the same handover may be in the argv.
		disposeHandover(args)
		parser.WriteHelp(os.Stderr)
		return 2
	}
	if parsed.Publish != nil {
		return runPublish(parsed.Publish)
	}
	if parsed.BaseInputs != nil {
		return runBaseInputs(parsed.BaseInputs)
	}
	if parsed.AdoptPi != nil {
		return runAdoptPi(parsed.AdoptPi)
	}
	if parsed.ChromeMCP != nil {
		return runChromeMCP(parsed.ChromeMCP)
	}
	if parsed.Agy != nil {
		return runAgy(parsed.Agy)
	}
	if parsed.Claude != nil {
		return runClaude(parsed.Claude)
	}
	if parsed.Codex != nil {
		return runCodex(parsed.Codex)
	}
	if parsed.Rust != nil {
		return runRustToolchain(parsed.Rust)
	}
	if parsed.Gopls != nil {
		return runGopls(parsed.Gopls)
	}
	command := parsed.Artifact
	root, err := resolveRoot(command.Root)
	if err != nil {
		return diagnose(err.Error())
	}
	environment := artifactwriter.Environment{
		Root:       root,
		Artifacts:  filepath.Join(root, "images", "artifacts"),
		Dockerfile: filepath.Join(root, "images", "Dockerfile"),
		TempRoot:   os.Getenv("TMPDIR"),
		Variables:  variables(),
		Path:       os.Getenv("PATH"),
	}
	client := artifactwriter.New(environment, os.Stdout, os.Stderr)
	if command.Fixtures != "" {
		// The fixture source is a flag, not an inherited variable: a pin written
		// from fixture bytes still records the canonical upstream URL, so the seam
		// has to be something the maintainer typed.
		fixture, err := artifactwriter.NewFixtureFetcher(command.Fixtures)
		if err != nil {
			return diagnose(err.Error())
		}
		client.Fetch = fixture
	}
	if command.Check {
		if command.Name != "" || command.Version != "" || command.Key != "" {
			return usage("--check takes no other argument")
		}
		return client.Check()
	}
	if command.Name == "" || command.Version == "" {
		return usage("both --artifact and --version are required")
	}
	name, err := artifactpin.ParseName(command.Name)
	if err != nil {
		return usage(err.Error())
	}
	version, err := artifactpin.ParseVersion(command.Version, "--version")
	if err != nil {
		return usage(err.Error())
	}
	key := command.Key
	if key != "" {
		absolute, err := filepath.Abs(key)
		if err != nil {
			return diagnose(err.Error())
		}
		key = absolute
	}
	return client.Refresh(context.Background(), artifactwriter.Options{
		Name:    name,
		Version: version,
		Key:     key,
	})
}

// prefixFor is the prefix of the subcommand the arguments name, so a parse failure is
// reported by the tool the maintainer actually invoked.
func prefixFor(args []string) string {
	for _, argument := range args {
		switch argument {
		case "claude":
			return claudewriter.Prefix
		case "codex":
			return codewriter.Prefix
		case "agy":
			return agywriter.Prefix
		case "rust-toolchain":
			return rustToolchainPrefix
		case "gopls":
			return goplsstage.Prefix
		case "publish":
			return publishPrefix
		case "dsh-upgrade":
			return dshwriter.Prefix
		case "gopls-upgrade":
			return goplswriter.Prefix
		case "base-inputs":
			return baseinputs.Prefix
		case "adopt-pi-bridge-pnpm":
			return "adopt-pi-bridge-pnpm: "
		case "chrome-mcp-upgrade":
			return "error: "
		case "rust-toolchain-upgrade":
			return "rust-toolchain: "
		case "parent-pins":
			return "parent-pins: "
		case "refresh-parent-pins":
			return "parent-pins: "
		}
	}
	return artifactwriter.Prefix
}

// usage writes one contract line for the artifact writer and returns the usage
// status: a malformed invocation, which the tool's statuses report apart from a
// refusal.
func usage(message string) int { return refuse(artifactwriter.Prefix, 2, message) }

// runAgy refreshes the agy selection: the writer publishes the pin, its three
// evidence files and the Dockerfile ARG default as one transaction.
func runAgy(command *agyCommand) int {
	root, err := resolveRoot(command.Root)
	if err != nil {
		return refuse(agywriter.Prefix, 1, err.Error())
	}
	client := agywriter.New(agywriter.Environment{
		Root:      root,
		TempRoot:  os.Getenv("TMPDIR"),
		Variables: variables(),
	}, os.Stdout, os.Stderr)
	if command.Fixtures != "" {
		// The fixture source is a flag, not an inherited variable: a pin written from
		// fixture bytes still records the canonical upstream URL, so the seam has to
		// be something the maintainer typed.
		fixture, err := artifactwriter.NewFixtureFetcher(command.Fixtures)
		if err != nil {
			return refuse(agywriter.Prefix, 1, err.Error())
		}
		client.Fetch = fixture
	}
	if command.Check {
		if command.Version != "" {
			return refuse(agywriter.Prefix, 2, "--check takes only --root")
		}
		return client.Check()
	}
	if command.Version == "" {
		return refuse(agywriter.Prefix, 2, "--version is required for a write run")
	}
	// A version that cannot name a release is a refusal, not a malformed
	// invocation: the flag was given and is well formed as an argument, so the tool's
	// own status for "this cannot be pinned" is 1 -- which is the status the writer
	// this replaced used, and the one `avm-pin codex` uses for the same input.
	version, err := artifactpin.ParseVersion(command.Version, "--version")
	if err != nil {
		return refuse(agywriter.Prefix, 1, err.Error())
	}
	return client.Refresh(context.Background(), agywriter.Options{Version: version})
}

// runClaude refreshes the Claude closure: the writer publishes the pin, its two
// evidence files and the Dockerfile ARG default as one transaction.
func runClaude(command *claudeCommand) int {
	root, err := resolveRoot(command.Root)
	if err != nil {
		return refuse(claudewriter.Prefix, 1, err.Error())
	}
	client := claudewriter.New(claudewriter.Environment{
		Root:      root,
		TempRoot:  os.Getenv("TMPDIR"),
		Variables: variables(),
	}, os.Stdout, os.Stderr)
	if command.Fixtures != "" {
		fixture, err := artifactwriter.NewFixtureFetcher(command.Fixtures)
		if err != nil {
			return refuse(claudewriter.Prefix, 1, err.Error())
		}
		client.Fetch = fixture
	}
	if command.Signer != "" {
		// A fixture closure is signed by a throwaway key. The seam is a flag, not an
		// inherited variable: the reviewed signer is the pin's whole authority.
		client.Signer = command.Signer
	}
	if command.Check {
		if command.Version != "" {
			return refuse(claudewriter.Prefix, 2, "--check takes only --root")
		}
		return client.Check()
	}
	if command.Version == "" {
		return refuse(claudewriter.Prefix, 2, "--version is required for a write run")
	}
	return client.Refresh(context.Background(), claudewriter.Options{Version: command.Version})
}

// runCodex refreshes the Codex closure: the writer publishes the pin, its four
// evidence files and the Dockerfile ARG default as one transaction, and the bumper
// stages that proposal instead so it can publish several owners together.
func runCodex(command *codexCommand) int {
	root, err := resolveRoot(command.Root)
	if err != nil {
		return refuse(codewriter.Prefix, 1, err.Error())
	}
	client := codewriter.New(codewriter.Environment{
		Root:      root,
		TempRoot:  os.Getenv("TMPDIR"),
		Variables: variables(),
	}, os.Stdout, os.Stderr)
	if command.Fixtures != "" {
		// The fixture source is a flag, not an inherited variable: a pin written from
		// fixture bytes still records the canonical upstream URL, so the seam has to
		// be something the maintainer typed.
		fixture, err := artifactwriter.NewFixtureFetcher(command.Fixtures)
		if err != nil {
			return refuse(codewriter.Prefix, 1, err.Error())
		}
		client.Fetch = fixture
	}
	if command.Check {
		if command.Version != "" || command.Cosign != "" || command.ProbeCosign != "" ||
			command.StageDir != "" || command.PublishStage != "" {
			return refuse(codewriter.Prefix, 2, "--check takes no other argument")
		}
		return client.Check()
	}
	if command.ProbeCosign != "" {
		if command.Version != "" || command.Cosign != "" || command.StageDir != "" ||
			command.PublishStage != "" {
			return refuse(codewriter.Prefix, 2, "--probe-cosign takes only --root")
		}
		return client.ProbeCosign(command.ProbeCosign)
	}
	if command.PublishStage != "" {
		if command.Version != "" || command.Cosign != "" || command.StageDir != "" {
			return refuse(codewriter.Prefix, 2, "--publish-stage takes only --root")
		}
		return client.PublishStage(command.PublishStage)
	}
	if command.Version == "" {
		return refuse(codewriter.Prefix, 2, "--version is required for a write run")
	}
	return client.Refresh(context.Background(), codewriter.Options{
		Version:  command.Version,
		Cosign:   command.Cosign,
		StageDir: command.StageDir,
	})
}

// diagnose writes one contract line for the artifact writer and returns the refusal
// status.
func diagnose(message string) int { return refuse(artifactwriter.Prefix, 1, message) }

// refuse writes one contract line under the caller's own prefix. The prefix is part
// of each tool's contract -- the suites and the hooks match it -- so it is never
// borrowed from whichever writer was written last.
func refuse(prefix string, status int, message string) int {
	_, _ = os.Stderr.WriteString(prefix +
		strings.TrimSuffix(message, "\n") + "\n")
	return status
}

// resolveRoot is the repository a refresh publishes into. It is absolute because
// every path the transaction and gpg see is derived from it, and gpg runs in the
// work directory rather than in the caller's.
func resolveRoot(requested string) (string, error) {
	root := requested
	if root == "" {
		directory, err := os.Getwd()
		if err != nil {
			return "", err
		}
		root = directory
	}
	return filepath.Abs(root)
}

func variables() map[string]string {
	values := map[string]string{}
	for _, entry := range os.Environ() {
		if index := strings.IndexByte(entry, '='); index >= 0 {
			values[entry[:index]] = entry[index+1:]
		}
	}
	return values
}
