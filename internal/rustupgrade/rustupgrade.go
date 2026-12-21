// Package rustupgrade is the maintenance writer for the rust-dev example's
// committed toolchain closure (#102). It replaces the body of
// script/dev/upgrade-rust-toolchain.sh behind `avm-pin rust-toolchain-upgrade`.
package rustupgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gregwebs/agent-vm-images/examples/layers/rust-dev/helper/toolchain"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

const (
	Prefix      = "rust-toolchain: "
	StagePrefix = "rust-toolchain-update: "
	CheckPrefix = "rust_toolchain: "
	Example     = "examples/layers/rust-dev"
	Data        = Example + "/data/rust-toolchain"
	Dockerfile  = Example + "/Dockerfile"
	Usage       = "usage: upgrade-rust-toolchain.sh CHANNEL [--rustup VERSION] [--key PATH]\n       [--review-bootstrap-exception YYYY-MM-DD --reviewer NAME]\n       upgrade-rust-toolchain.sh --check\n"
)

var (
	channelPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	datePattern    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// Options is one invocation's parsed environment.
type Options struct {
	Root       string
	Arguments  []string
	Stdout     io.Writer
	Stderr     io.Writer
	StderrFile *os.File
	Trust      toolchain.TrustPolicy
	Transport  toolchain.Transport
	Publish    func(*publication.Guard, publication.Request) int
}

type invocation struct {
	Channel    string
	Rustup     string
	Key        string
	ReviewedOn string
	Reviewer   string
	Check      bool
}

// Run executes one invocation.
func Run(options Options) int {
	if options.Stdout == nil {
		options.Stdout = os.Stdout
	}
	if options.Stderr == nil {
		options.Stderr = os.Stderr
	}
	if options.StderrFile == nil {
		options.StderrFile = os.Stderr
	}
	parsed, status := parse(options.Arguments)
	if status != 0 {
		return status
	}
	root, err := resolveRoot(options.Root)
	if err != nil {
		return refuse(options, err.Error())
	}
	data := filepath.Join(root, Data)
	dockerfile := filepath.Join(root, Dockerfile)
	if parsed.Check {
		return checkMode(options, root, data, dockerfile)
	}
	if !channelPattern.MatchString(parsed.Channel) {
		_, _ = fmt.Fprintf(options.Stderr, "rust-toolchain: refusing a channel other than exact X.Y.Z: %s\n", parsed.Channel)
		return 2
	}
	if parsed.ReviewedOn != "" || parsed.Reviewer != "" {
		if parsed.ReviewedOn == "" || parsed.Reviewer == "" {
			_, _ = fmt.Fprint(options.Stderr, Usage)
			return 2
		}
		if !datePattern.MatchString(parsed.ReviewedOn) {
			_, _ = fmt.Fprintf(options.Stderr, "rust-toolchain: refusing a review date other than YYYY-MM-DD: %s\n", parsed.ReviewedOn)
			return 2
		}
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		_, _ = fmt.Fprintln(options.Stderr, "rust-toolchain: refusing GitHub Actions; pin maintenance is maintainer-host work")
		return 2
	}
	for _, tool := range []string{"gpg", "sha256sum", "cmp"} {
		if _, err := exec.LookPath(tool); err != nil {
			_, _ = fmt.Fprintf(options.Stderr, "missing prerequisite: %s\n", tool)
			return 1
		}
	}
	destinations := destinationList()
	work, err := os.MkdirTemp(os.Getenv("TMPDIR"), "upgrade-rust-toolchain.")
	if err != nil {
		return refuse(options, err.Error())
	}
	if resolved, err := filepath.EvalSymlinks(work); err == nil {
		work = resolved
	}
	if absolute, err := filepath.Abs(work); err == nil {
		work = absolute
	}
	guard := publication.StartGuard(publication.GuardOptions{
		Prefix: "", Stderr: options.StderrFile, Scratch: work,
	})
	conclude := func(status int, report func()) int {
		return guard.Conclude(status, nil, report)
	}
	refuseGuard := func(message string) int {
		return conclude(1, func() { refuse(options, message) })
	}
	if err := preflight(root, data, destinations, options.Trust); err != nil {
		return refuseGuard(err.Error())
	}
	before, err := snapshot(root, destinations)
	if err != nil {
		return refuseGuard(err.Error())
	}
	var previous *toolchain.Pin
	if info, err := os.Stat(data); err == nil && info.IsDir() {
		loaded, loadErr := toolchain.LoadPin(data, options.Trust)
		if loadErr != nil {
			return refuseGuard("partial or unrecognized Rust toolchain data; recover or restore it before publishing")
		}
		previous = &loaded
	}
	rustupText := parsed.Rustup
	if rustupText == "" {
		if previous == nil {
			return conclude(1, func() {
				_, _ = fmt.Fprintln(options.Stdout, StagePrefix+"first adoption needs --rustup VERSION")
			})
		}
		rustupText = string(previous.RustupVersion)
	}
	rustup, semverErr := toolchain.ParseSemver(rustupText, "--rustup")
	if semverErr != nil {
		return conclude(2, func() {
			_, _ = fmt.Fprintln(options.Stdout, StagePrefix+semverErr.Error())
		})
	}
	channel, parseChannelErr := toolchain.ParseChannel(parsed.Channel, "--channel")
	if parseChannelErr != nil {
		return conclude(2, func() {
			_, _ = fmt.Fprintln(options.Stdout, StagePrefix+parseChannelErr.Error())
		})
	}
	request := toolchain.StageRequest{
		Channel: channel, Rustup: rustup, KeyFile: parsed.Key, Current: data,
		Out: filepath.Join(work, "stage"), Dockerfile: dockerfile, Reviewer: parsed.Reviewer,
	}
	if parsed.ReviewedOn != "" {
		reviewedOn, dateErr := toolchain.ParseDate(parsed.ReviewedOn, "--verify-bootstrap-exception")
		if dateErr != nil {
			return conclude(2, func() {
				_, _ = fmt.Fprintln(options.Stdout, StagePrefix+dateErr.Error())
			})
		}
		request.ReviewedOn = &reviewedOn
	}
	proposal, stageErr := toolchain.Stage(context.Background(), request, toolchain.StageDependencies{
		Transport: options.Transport, Trust: options.Trust,
		GitHubActions: os.Getenv("GITHUB_ACTIONS") == "true",
	})
	if stageErr != nil {
		return conclude(1, func() {
			_, _ = fmt.Fprintln(options.Stdout, StagePrefix+strings.TrimSpace(stageErr.Error()))
		})
	}
	proposalText := proposal.Describe(previous) + "\n"
	_, _ = fmt.Fprint(options.Stdout, proposalText)
	if err := os.WriteFile(filepath.Join(work, "stage", "summary.txt"), []byte(proposalText), 0o644); err != nil {
		return refuseGuard(err.Error())
	}
	stageDir := filepath.Join(work, "stage")
	unchanged := true
	stagedPaths := map[string]string{}
	for _, relative := range destinations {
		staged := filepath.Join(stageDir, "rust-toolchain", strings.TrimPrefix(relative, Data+"/"))
		if relative == Dockerfile {
			staged = filepath.Join(stageDir, "Dockerfile")
		}
		info, err := os.Lstat(staged)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return refuseGuard("the stager did not produce " + relative)
		}
		stagedPaths[relative] = staged
		if !sameBytes(staged, filepath.Join(root, relative)) {
			unchanged = false
		}
	}
	if unchanged {
		return guard.Conclude(0, nil, func() {
			_, _ = fmt.Fprintf(options.Stdout, "%sunchanged (%s); nothing published\n", Prefix, parsed.Channel)
		})
	}
	_, _ = fmt.Fprint(options.Stdout, "Review before publishing is automatic; review the diff before committing:\n")
	_, _ = fmt.Fprintf(options.Stdout, "  git diff -- %s %s\n\n", Data, Dockerfile)
	if err := preflight(root, data, destinations, options.Trust); err != nil {
		return refuseGuard(err.Error())
	}
	after, err := snapshot(root, destinations)
	if err != nil {
		return refuseGuard(err.Error())
	}
	if !equalSnapshots(before, after) {
		return refuseGuard("a destination changed during staging; rerun the upgrade")
	}
	files := make([]publication.Staged, 0, len(destinations))
	for _, relative := range destinations {
		raw, err := os.ReadFile(stagedPaths[relative])
		if err != nil {
			return refuseGuard(err.Error())
		}
		files = append(files, publication.Staged{Path: relative, Raw: raw})
	}
	reportLines := []string{fmt.Sprintf("rust-toolchain: published (%s):", parsed.Channel)}
	for _, relative := range destinations {
		reportLines = append(reportLines, "  "+relative)
	}
	reportLines = append(reportLines,
		"",
		"Next gates for this change:",
		"  bash script/dev/upgrade-rust-toolchain.sh --check",
		"  bash script/build/example-helper.sh rust-dev --root . --os \"$(uname -s | tr A-Z a-z)\" check \\",
		"    examples/layers/rust-dev/data/rust-toolchain --expect-channel CHANNEL",
		"  python3 script/test/rust-toolchain-pins.py",
		"  go test ./script/test/pinsuite/rustmaintenance",
		"  bash script/test/example-layers.sh --self-test",
		"  bash script/test/contracts.sh")
	publicationRequest := publication.Request{
		Prefix: "", Root: root, TempRoot: os.Getenv("TMPDIR"), TempPrefix: "pin-publish.",
		Stderr: options.StderrFile, Report: publication.Report{To: options.Stdout, Lines: reportLines},
		Owner: work, Files: files,
	}
	if options.Publish != nil {
		return options.Publish(guard, publicationRequest)
	}
	return guard.Publish(publicationRequest)
}

func parse(arguments []string) (invocation, int) {
	result := invocation{}
	checkCount := 0
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch argument {
		case "--check":
			if len(arguments) != 1 {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			checkCount++
			result.Check = true
		case "--rustup":
			if index+1 >= len(arguments) {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			index++
			result.Rustup = arguments[index]
		case "--key":
			if index+1 >= len(arguments) {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			index++
			result.Key = arguments[index]
		case "--review-bootstrap-exception":
			if index+1 >= len(arguments) {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			index++
			result.ReviewedOn = arguments[index]
		case "--reviewer":
			if index+1 >= len(arguments) {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			index++
			result.Reviewer = arguments[index]
		default:
			if strings.HasPrefix(argument, "-") {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			if result.Channel != "" {
				_, _ = fmt.Fprint(os.Stderr, Usage)
				return invocation{}, 2
			}
			result.Channel = argument
		}
	}
	if result.Check {
		return result, 0
	}
	if result.Channel == "" {
		_, _ = fmt.Fprint(os.Stderr, Usage)
		return invocation{}, 2
	}
	return result, 0
}

func resolveRoot(root string) (string, error) {
	if root == "" {
		working, err := os.Getwd()
		if err != nil {
			return "", err
		}
		root = working
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	return absolute, nil
}

func refuse(options Options, message string) int {
	_, _ = fmt.Fprintf(options.Stderr, Prefix+"refusing %s\n", message)
	return 1
}

func destinationList() []string {
	destinations := []string{
		Data + "/pin.json",
		Data + "/channel.toml",
		Data + "/channel.toml.sha256",
		Data + "/channel.toml.asc",
		Data + "/rust-release-key.asc",
	}
	for _, arch := range []string{"amd64", "arm64"} {
		destinations = append(destinations, Data+"/evidence/rustup-"+arch+".sha256")
		for _, pkg := range []string{"rustc", "cargo", "rust-std", "clippy-preview", "rustfmt-preview"} {
			destinations = append(destinations, Data+"/evidence/"+arch+"-"+pkg+".asc")
		}
		destinations = append(destinations, Data+"/evidence/"+arch+"-rust-std-musl.asc")
	}
	destinations = append(destinations, Dockerfile)
	return destinations
}

func dockerfileChannel(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := []string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "ARG RUST_TOOLCHAIN=") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		return "", fmt.Errorf("expected exactly one ARG RUST_TOOLCHAIN line in %s", Dockerfile)
	}
	return strings.TrimPrefix(lines[0], "ARG RUST_TOOLCHAIN="), nil
}

func checkMode(options Options, root, data, dockerfile string) int {
	if info, err := os.Stat(data); err != nil || !info.IsDir() {
		return refuse(options, "no committed Rust toolchain data at "+Data)
	}
	if _, err := toolchain.CheckOffline(context.Background(), data, nil, options.Trust); err != nil {
		_, _ = fmt.Fprintf(options.Stderr, CheckPrefix+"%s\n", strings.TrimSpace(err.Error()))
		return 1
	}
	pin, err := toolchain.LoadPin(data, options.Trust)
	if err != nil {
		_, _ = fmt.Fprintf(options.Stderr, CheckPrefix+"%s\n", strings.TrimSpace(err.Error()))
		return 1
	}
	expected, err := dockerfileChannel(dockerfile)
	if err != nil {
		return refuse(options, err.Error())
	}
	current := fmt.Sprintf("channel=%s\nrustup=%s\nreviewed_on=%s\nreviewer=%s\n",
		pin.Channel, pin.RustupVersion, pin.BootstrapException.ReviewedOn, pin.BootstrapException.Reviewer)
	if string(pin.Channel) != expected {
		return refuse(options, fmt.Sprintf("Dockerfile ARG RUST_TOOLCHAIN=%s does not equal the pinned channel %s", expected, pin.Channel))
	}
	_, _ = fmt.Fprintln(options.Stdout, "rust-toolchain: committed closure verified")
	_, _ = fmt.Fprint(options.Stdout, current)
	return 0
}

var ownedDirectories = []string{
	Example + "/data", Data, Data + "/evidence",
}

func preflight(root, data string, destinations []string, trust toolchain.TrustPolicy) error {
	for _, relative := range destinations {
		if err := checkAncestors(root, relative); err != nil {
			return err
		}
	}
	if info, err := os.Lstat(data); err == nil || info != nil {
		if _, checkErr := toolchain.CheckOffline(context.Background(), data, nil, trust); checkErr != nil {
			return errors.New("partial or unrecognized Rust toolchain data; recover or restore it before publishing")
		}
	}
	return nil
}

func checkAncestors(root, relative string) error {
	components := strings.Split(relative, "/")
	for index := 1; index < len(components); index++ {
		prefix := strings.Join(components[:index], "/")
		absolute := filepath.Join(root, filepath.FromSlash(prefix))
		info, err := os.Lstat(absolute)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("symlinked destination ancestor: %s", prefix)
			}
			if info.IsDir() {
				continue
			}
			return fmt.Errorf("non-directory destination ancestor: %s", prefix)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		allowed := false
		for _, owned := range ownedDirectories {
			if prefix == owned {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("missing destination ancestor: %s", prefix)
		}
	}
	if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(relative))); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("symlinked destination: %s", relative)
	}
	return nil
}

func snapshot(root string, destinations []string) (map[string]string, error) {
	result := map[string]string{}
	for _, relative := range destinations {
		path := filepath.Join(root, filepath.FromSlash(relative))
		if info, err := os.Lstat(path); err == nil {
			_ = info
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(raw)
			result[relative] = hex.EncodeToString(sum[:]) + "  " + relative
		} else if errors.Is(err, os.ErrNotExist) {
			result[relative] = "absent  " + relative
		} else {
			return nil, err
		}
	}
	return result, nil
}

func equalSnapshots(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func sameBytes(left, right string) bool {
	leftRaw, leftErr := os.ReadFile(left)
	rightRaw, rightErr := os.ReadFile(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return bytes.Equal(leftRaw, rightRaw)
}

// MarshalRecovery is unused by production publication; kept here only so the
// package documents the retained record shape when tests inspect it.
var _ = json.Marshal
