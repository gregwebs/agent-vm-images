package parentpins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gregwebs/agent-vm-images/internal/baseinputs"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// RefreshOptions is one refresh-parent-pins invocation.
type RefreshOptions struct {
	Root       string
	Arguments  []string
	Stdout     io.Writer
	Stderr     io.Writer
	StderrFile *os.File
	Now        func() time.Time
	Publish    func(*publication.Guard, publication.Request) int
	StageRun   func(selection []string, root, out string, stdout, stderr io.Writer) int
	PlanRun    func(selection []string, root string) ([]string, error)
}

type refreshState struct {
	options      RefreshOptions
	root         string
	request      Request
	selection    []string
	bootstrap    bool
	work         string
	lock         string
	guard        *publication.Guard
	destinations []string
	targets      []string
	inputs       []string
	inputSet     map[string]bool
}

// RunRefresh runs the maintainer parent-pin refresh and returns its status.
func RunRefresh(options RefreshOptions) int {
	if options.Stdout == nil {
		options.Stdout = os.Stdout
	}
	if options.Stderr == nil {
		options.Stderr = os.Stderr
	}
	if options.StderrFile == nil {
		options.StderrFile = os.Stderr
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	state := &refreshState{options: options, inputSet: map[string]bool{}}
	return state.run()
}

func (s *refreshState) plain(format string, args ...any) int {
	_, _ = fmt.Fprintf(s.options.Stderr, "parent-pins: "+format+"\n", args...)
	return 1
}

func (s *refreshState) conclude(status int, message string) int {
	if s.guard == nil {
		_, _ = fmt.Fprint(s.options.Stderr, message)
		return status
	}
	return s.guard.Conclude(status, nil, func() { _, _ = fmt.Fprint(s.options.Stderr, message) })
}

func (s *refreshState) run() int {
	args := s.options.Arguments
	if len(args) == 0 {
		_, _ = fmt.Fprint(s.options.Stderr, usageText)
		return 2
	}
	switch args[0] {
	case "--bootstrap":
		if len(args) != 1 {
			_, _ = fmt.Fprint(s.options.Stderr, usageText)
			return 2
		}
		s.bootstrap = true
	case "debian", "golang-builder":
		if len(args) != 1 {
			_, _ = fmt.Fprint(s.options.Stderr, usageText)
			return 2
		}
	case "standard-release":
		if len(args) != 2 {
			_, _ = fmt.Fprint(s.options.Stderr, usageText)
			return 2
		}
	default:
		_, _ = fmt.Fprint(s.options.Stderr, usageText)
		return 2
	}
	s.selection = append([]string{}, args...)
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		_, _ = fmt.Fprintln(s.options.Stderr, "parent-pins: refusing GitHub Actions; pin refresh is maintainer-host maintenance (#105)")
		return 2
	}
	for _, argument := range args {
		if argument == "latest" || strings.HasSuffix(argument, ":latest") || strings.HasSuffix(argument, "@latest") {
			_, _ = fmt.Fprintf(s.options.Stderr, "parent-pins: refusing a floating selector: %s\n", argument)
			return 2
		}
	}
	if args[0] == "standard-release" {
		if !regexpReleaseVersion(args[1]) {
			_, _ = fmt.Fprintln(s.options.Stderr, "parent-pins: refusing a release selection other than X.Y.Z")
			return 2
		}
	}
	var pinArg, selectionArg *string
	if !s.bootstrap {
		pinArg = &args[0]
		if len(args) > 1 {
			selectionArg = &args[1]
		}
	}
	request, err := parseSelection(pinArg, selectionArg, s.bootstrap)
	if err != nil {
		_, _ = fmt.Fprintf(s.options.Stderr, "parent-pins: %s\n", err.Error())
		return 1
	}
	s.request = request
	root, err := resolveRoot(s.options.Root)
	if err != nil {
		return s.plain("%s", err.Error())
	}
	s.root = root
	for _, tool := range []string{"docker", "git", "gh", "sha256sum", "cmp", "diff", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			_, _ = fmt.Fprintf(s.options.Stderr, "missing prerequisite: %s\n", tool)
			return 1
		}
	}
	if _, _, status, err := runCapture([]string{"docker", "info"}, 120*time.Second, nil, nil); err != nil || status != 0 {
		_, _ = fmt.Fprintln(s.options.Stderr, "the Docker daemon is not reachable")
		return 1
	}
	if _, _, status, err := runCapture([]string{"docker", "buildx", "version"}, 120*time.Second, nil, nil); err != nil || status != 0 {
		_, _ = fmt.Fprintln(s.options.Stderr, "Docker buildx is required")
		return 1
	}
	if _, _, status, err := runCapture([]string{"gh", "attestation", "verify", "--help"}, 120*time.Second, nil, nil); err != nil || status != 0 {
		_, _ = fmt.Fprintln(s.options.Stderr, "gh with `attestation verify` is required (tested 2.97.0)")
		return 1
	}
	gitDirText, err := gitCommand(s.root, []string{"rev-parse", "--absolute-git-dir"}, nil, nil)
	if err != nil {
		_, _ = fmt.Fprintf(s.options.Stderr, "parent-pins: cannot locate the git directory of %s\n", s.root)
		return 1
	}
	gitDir := strings.TrimSpace(gitDirText)
	s.lock = filepath.Join(gitDir, "parent-pins.lock")
	if err := os.Mkdir(s.lock, 0o755); err != nil {
		_, _ = fmt.Fprintf(s.options.Stderr, "parent-pins: another refresh holds %s; remove it only if no refresh is running\n", s.lock)
		return 1
	}
	s.guard = publication.StartGuard(publication.GuardOptions{
		Prefix: "", Stderr: s.options.StderrFile, Scratch: s.lock,
	})
	parent := os.Getenv("TMPDIR")
	if parent == "" {
		parent = os.TempDir()
	}
	if absolute, err := filepath.Abs(parent); err == nil {
		parent = absolute
	}
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		parent = resolved
	}
	work, err := s.guard.NewScratch(parent, "refresh-parent-pins.")
	if err != nil {
		return s.conclude(1, fmt.Sprintf("parent-pins: mktemp -d failed: %v\n", err))
	}
	s.work = work
	if status := s.preflight("before-network"); status != 0 {
		return status
	}
	if s.bootstrap {
		if output, err := gitCommand(s.root, []string{"cat-file", "-e", "HEAD:" + Inventory}, nil, nil); err == nil {
			_ = output
			return s.conclude(1, "parent-pins: refusing partial adoption; restore or recover before refreshing\n")
		}
	}
	if status := s.snapshotInputs(filepath.Join(s.work, "inputs.before")); status != 0 {
		return status
	}
	if status := s.stageCandidates(); status != 0 {
		return status
	}
	if status := s.printProposal(); status != 0 {
		return status
	}
	if s.unchanged() {
		message := fmt.Sprintf("parent-pins: unchanged (%s); nothing published\n", strings.Join(s.selection, " "))
		return s.guard.Conclude(0, nil, func() { _, _ = fmt.Fprint(s.options.Stdout, message) })
	}
	if status := s.preflight("before-publication"); status != 0 {
		return status
	}
	if status := s.snapshotInputs(filepath.Join(s.work, "inputs.after")); status != 0 {
		return status
	}
	before, _ := os.ReadFile(filepath.Join(s.work, "inputs.before"))
	after, _ := os.ReadFile(filepath.Join(s.work, "inputs.after"))
	if !bytes.Equal(before, after) {
		return s.conclude(1, "parent-pins: refusing a checked input changed during resolution; rerun the refresh\n")
	}
	files := make([]publication.Staged, 0, len(s.destinations))
	for _, relative := range s.destinations {
		raw, err := os.ReadFile(filepath.Join(s.work, "stage", "staged", filepath.FromSlash(relative)))
		if err != nil {
			return s.conclude(1, fmt.Sprintf("parent-pins: %v\n", err))
		}
		files = append(files, publication.Staged{Path: relative, Raw: raw})
	}
	report := []string{fmt.Sprintf("parent-pins: published (%s):", strings.Join(s.selection, " "))}
	for _, relative := range s.destinations {
		report = append(report, "  "+relative)
	}
	report = append(report, "", "Review before committing:",
		"  git diff -- images examples",
		"  go test ./script/test/pinsuite/parentpins",
		"  bash script/test/contracts.sh",
		"  bash images/build.sh base",
		"  bash images/build.sh standard")
	requestPublication := publication.Request{
		Prefix: "", Root: s.root, TempRoot: os.Getenv("TMPDIR"), TempPrefix: "refresh-parent-pins.",
		Stderr: s.options.StderrFile, Report: publication.Report{To: s.options.Stdout, Lines: report},
		Owner: s.work, Files: files,
	}
	if s.options.Publish != nil {
		return s.options.Publish(s.guard, requestPublication)
	}
	return s.guard.Publish(requestPublication)
}

func regexpReleaseVersion(text string) bool {
	if text == "" {
		return false
	}
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, character := range part {
			if character < '0' || character > '9' {
				return false
			}
		}
	}
	return true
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
	if info, err := os.Stat(absolute); err != nil || !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", root)
	}
	return absolute, nil
}

func (s *refreshState) rememberInput(relative string) {
	if s.inputSet[relative] {
		return
	}
	s.inputSet[relative] = true
	s.inputs = append(s.inputs, relative)
}

func (s *refreshState) checkAncestors(relative string) error {
	parts := strings.Split(relative, "/")
	for index := 1; index < len(parts); index++ {
		prefix := strings.Join(parts[:index], "/")
		absolute := filepath.Join(s.root, filepath.FromSlash(prefix))
		info, err := os.Lstat(absolute)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return errors.New("symlinked destination ancestor: " + prefix)
			}
			if info.IsDir() {
				continue
			}
			return errors.New("non-directory destination ancestor: " + prefix)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if s.bootstrap && prefix == "images/apt-policy" {
			continue
		}
		return errors.New("missing destination ancestor: " + prefix)
	}
	if info, err := os.Lstat(filepath.Join(s.root, filepath.FromSlash(relative))); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlinked destination: " + relative)
	}
	return nil
}

func (s *refreshState) checkClean(relative string) error {
	if _, err := gitCommand(s.root, []string{"ls-files", "--error-unmatch", "--", relative}, nil, nil); err != nil {
		if _, statErr := os.Lstat(filepath.Join(s.root, filepath.FromSlash(relative))); statErr == nil {
			return refusal("dirty or untracked input/destination: %s", relative)
		}
		return nil
	}
	if _, err := gitCommand(s.root, []string{"diff", "--quiet", "--", relative}, nil, nil); err != nil {
		return refusal("dirty or untracked input/destination: %s", relative)
	}
	if _, err := gitCommand(s.root, []string{"diff", "--cached", "--quiet", "--", relative}, nil, nil); err != nil {
		return refusal("dirty or untracked input/destination: %s", relative)
	}
	return nil
}

func (s *refreshState) checkCleanInputs() int {
	if len(s.inputs) == 0 {
		return 0
	}
	arguments := append([]string{"ls-files", "-z", "--"}, s.inputs...)
	trackedOut, err := gitCommand(s.root, arguments, nil, nil)
	if err != nil {
		return s.conclude(1, fmt.Sprintf("parent-pins: %s\n", err.Error()))
	}
	tracked := map[string]bool{}
	for _, entry := range strings.Split(trackedOut, "\x00") {
		if entry != "" {
			tracked[entry] = true
		}
	}
	for _, relative := range s.inputs {
		if tracked[relative] {
			continue
		}
		if _, statErr := os.Lstat(filepath.Join(s.root, filepath.FromSlash(relative))); statErr == nil {
			return s.conclude(1, fmt.Sprintf("parent-pins: refusing dirty or untracked input/destination: %s\n", relative))
		}
	}
	for _, arguments := range [][]string{
		append([]string{"diff", "--quiet", "--"}, s.inputs...),
		append([]string{"diff", "--cached", "--quiet", "--"}, s.inputs...),
	} {
		if _, err := gitCommand(s.root, arguments, nil, nil); err != nil {
			for _, relative := range s.inputs {
				if cleanErr := s.checkClean(relative); cleanErr != nil {
					return s.conclude(1, "parent-pins: refusing "+cleanErr.Error()+"\n")
				}
			}
		}
	}
	return 0
}

func (s *refreshState) preflight(phase string) int {
	// Fresh destination and input plan for this phase; the first preflight fills
	// the remembered input set and every later phase reuses the same ordering.
	previousInputs := append([]string{}, s.inputs...)
	previousSet := map[string]bool{}
	for key, value := range s.inputSet {
		previousSet[key] = value
	}
	inventory, stateErr := requireState(s.request, s.root)
	if stateErr != nil {
		return s.conclude(1, fmt.Sprintf("parent-pins: %s\n", stateErr.Error()))
	}
	var paths []string
	var err error
	if s.options.PlanRun != nil {
		paths, err = s.options.PlanRun(s.selection, s.root)
		if err == nil && paths == nil {
			paths, err = destinationPaths(s.request, s.root, inventory)
		}
	} else {
		paths, err = destinationPaths(s.request, s.root, inventory)
	}
	if err != nil {
		return s.conclude(1, fmt.Sprintf("parent-pins: %s\n", err.Error()))
	}
	s.destinations = nil
	s.targets = nil
	s.inputs = nil
	s.inputSet = map[string]bool{}
	for _, relative := range paths {
		if strings.HasPrefix(relative, "/") || relative == ".." || strings.HasPrefix(relative, "../") ||
			strings.Contains(relative, "/../") || strings.HasSuffix(relative, "/..") {
			return s.conclude(1, fmt.Sprintf("parent-pins: refusing non-checkout-relative destination: %s\n", relative))
		}
		s.destinations = append(s.destinations, relative)
		s.targets = append(s.targets, filepath.Join(s.root, filepath.FromSlash(relative)))
		s.rememberInput(relative)
		if err := s.checkAncestors(relative); err != nil {
			return s.conclude(1, fmt.Sprintf("parent-pins: refusing %s\n", err.Error()))
		}
	}
	if len(s.destinations) == 0 {
		return s.conclude(1, "parent-pins: refusing the stager reported no destinations\n")
	}
	dependencyPaths := []string{}
	for _, dependency := range baseinputs.InputRoots {
		if _, err := os.Stat(filepath.Join(s.root, "images", dependency)); err != nil {
			continue
		}
		dependencyPaths = append(dependencyPaths, "images/"+dependency)
	}
	if len(dependencyPaths) > 0 {
		arguments := append([]string{"ls-files", "--"}, dependencyPaths...)
		out, err := gitCommand(s.root, arguments, nil, nil)
		if err != nil {
			return s.conclude(1, fmt.Sprintf("parent-pins: %s\n", err.Error()))
		}
		for _, line := range strings.Split(out, "\n") {
			if line != "" {
				s.rememberInput(line)
			}
		}
	}
	_ = previousInputs
	_ = previousSet
	if status := s.checkCleanInputs(); status != 0 {
		return status
	}
	_, _ = fmt.Fprintf(s.options.Stdout, "parent-pins: preflight (%s) ok: %d destinations\n", phase, len(s.destinations))
	return 0
}

func (s *refreshState) snapshotInputs(target string) int {
	var out bytes.Buffer
	for _, relative := range s.inputs {
		path := filepath.Join(s.root, filepath.FromSlash(relative))
		if _, err := os.Lstat(path); err == nil {
			raw, err := os.ReadFile(path)
			if err != nil {
				return s.conclude(1, fmt.Sprintf("parent-pins: %v\n", err))
			}
			_, _ = fmt.Fprintf(&out, "%x  %s\n", hashSHA256(raw), relative)
		} else {
			_, _ = fmt.Fprintf(&out, "absent  %s\n", relative)
		}
	}
	if err := os.WriteFile(target, out.Bytes(), 0o644); err != nil {
		return s.conclude(1, fmt.Sprintf("parent-pins: %v\n", err))
	}
	return 0
}

func (s *refreshState) stageCandidates() int {
	stageDir := filepath.Join(s.work, "stage")
	if s.options.StageRun != nil {
		status := s.options.StageRun(s.selection, s.root, stageDir, s.options.Stdout, s.options.Stderr)
		if status < 0 {
			today := Date(s.options.Now().UTC().Format("2006-01-02"))
			if _, err := Stage(s.request, s.root, stageDir, today); err != nil {
				return s.conclude(1, fmt.Sprintf("parent-pins: %s\n", err.Error()))
			}
		} else if status != 0 {
			return s.guard.Conclude(status, nil, nil)
		}
	} else {
		today := Date(s.options.Now().UTC().Format("2006-01-02"))
		if _, err := Stage(s.request, s.root, stageDir, today); err != nil {
			return s.conclude(1, fmt.Sprintf("parent-pins: %s\n", err.Error()))
		}
	}
	listPath := filepath.Join(stageDir, "destinations.json")
	listRaw, err := os.ReadFile(listPath)
	if err != nil || len(listRaw) == 0 {
		return s.conclude(1, "parent-pins: refusing the stager wrote no destination list\n")
	}
	var reported []string
	if err := json.Unmarshal(listRaw, &reported); err != nil || len(reported) == 0 {
		return s.conclude(1, "parent-pins: refusing the stager destination list is malformed\n")
	}
	result := []string{}
	for _, relative := range reported {
		planned := false
		for _, destination := range s.destinations {
			if relative == destination {
				planned = true
				break
			}
		}
		if !planned {
			return s.conclude(1, fmt.Sprintf("parent-pins: refusing the stager reported an unplanned destination: %s\n", relative))
		}
		staged := filepath.Join(stageDir, "staged", filepath.FromSlash(relative))
		info, err := os.Lstat(staged)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return s.conclude(1, fmt.Sprintf("parent-pins: refusing the stager reported a missing or non-regular file: %s\n", relative))
		}
		result = append(result, relative)
	}
	if len(result) != len(s.destinations) {
		return s.conclude(1, "parent-pins: refusing the stager destination list is incomplete\n")
	}
	for _, destination := range s.destinations {
		found := false
		for _, relative := range result {
			if relative == destination {
				found = true
				break
			}
		}
		if !found {
			return s.conclude(1, fmt.Sprintf("parent-pins: refusing the stager did not stage a planned destination: %s\n", destination))
		}
	}
	return 0
}

func (s *refreshState) printProposal() int {
	summaryRaw, err := os.ReadFile(filepath.Join(s.work, "stage", "summary.txt"))
	if err != nil {
		return s.conclude(1, fmt.Sprintf("parent-pins: %v\n", err))
	}
	_, _ = fmt.Fprint(s.options.Stdout, string(summaryRaw))
	for _, relative := range s.destinations {
		staged, err := os.ReadFile(filepath.Join(s.work, "stage", "staged", filepath.FromSlash(relative)))
		if err != nil {
			return s.conclude(1, fmt.Sprintf("parent-pins: %v\n", err))
		}
		committed, committedErr := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(relative)))
		if committedErr != nil {
			committed = nil
		}
		_, _ = fmt.Fprint(s.options.Stdout, unifiedDiff("a/"+relative, "b/"+relative, string(committed), string(staged)))
	}
	return 0
}

func (s *refreshState) unchanged() bool {
	for _, relative := range s.destinations {
		committed, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(relative)))
		if err != nil {
			return false
		}
		staged, err := os.ReadFile(filepath.Join(s.work, "stage", "staged", filepath.FromSlash(relative)))
		if err != nil || !bytes.Equal(committed, staged) {
			return false
		}
	}
	return true
}

func unifiedDiff(oldLabel, newLabel, oldText, newText string) string {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	var out strings.Builder
	_, _ = fmt.Fprintf(&out, "--- %s\n+++ %s\n", oldLabel, newLabel)
	for _, line := range oldLines[:prefix] {
		out.WriteString(" " + line + "\n")
	}
	for _, line := range oldLines[prefix : len(oldLines)-suffix] {
		out.WriteString("-" + line + "\n")
	}
	for _, line := range newLines[prefix : len(newLines)-suffix] {
		out.WriteString("+" + line + "\n")
	}
	for _, line := range oldLines[len(oldLines)-suffix:] {
		out.WriteString(" " + line + "\n")
	}
	return out.String()
}

const usageText = `usage: refresh-parent-pins.sh debian
       refresh-parent-pins.sh golang-builder
       refresh-parent-pins.sh standard-release X.Y.Z
       refresh-parent-pins.sh --bootstrap

Resolve the selected parents against their registries, authenticate the
released-standard metadata, and publish images/parent-pins.json plus the
recipes and the extracted Debian apt baseline in one transaction. Ordinary
builds never run this. --bootstrap is the single first adoption of every pin.

Prerequisites: Docker with a reachable Linux daemon and buildx, git,
GNU coreutils (sha256sum), diff, jq, and gh with ` + "`attestation verify`" + ` (tested
2.97.0). ` + "`gh`" + ` needs no login: parent attestations are checked anonymously.
`
