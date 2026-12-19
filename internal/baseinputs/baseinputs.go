// Package baseinputs is the host generator and drift gate for the committed
// repository base-input manifest (#95). It replaces script/build/base-inputs.sh
// behind the `avm-pin base-inputs` verb.
package baseinputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gregwebs/agent-vm-images/internal/publication"
)

const (
	ManifestPath  = "images/base-inputs.sha256"
	ExtensionPath = "examples/base-extension/Dockerfile"
	IdentityArg   = "AGENT_VM_BASE_IDENTITY"
	Prefix        = "base-inputs: "
)

// InputRoots is the canonical images/ root list, in the order `inputs` prints.
var InputRoots = []string{
	".dockerignore", "Dockerfile", "apt-policy", "artifacts", "install-artifact.sh",
	"install-build-ca.sh", "install-pnpm.sh", "install-zellij.sh", "pnpm",
	"recipe-contract", "verify-base-inputs.sh",
}

// Refusal is one maintenance refusal; callers print it under the tool prefix.
type Refusal struct{ Message string }

func (r *Refusal) Error() string { return r.Message }

func refuse(format string, args ...any) error {
	return &Refusal{Message: fmt.Sprintf(format, args...)}
}

// Options carries the process streams and an optional publication entry point
// (a fixture build installs its seams there).
type Options struct {
	Root       string
	Stdout     io.Writer
	Stderr     io.Writer
	StderrFile *os.File
	Publish    func(publication.Request) int
}

// RunInputs prints the roots one per line.
func RunInputs(stdout io.Writer) {
	for _, root := range InputRoots {
		_, _ = fmt.Fprintln(stdout, root)
	}
}

// RunCheck renders the manifest and extension default and reports drift.
func RunCheck(options Options) int {
	root, err := resolveRoot(options.Root)
	if err != nil {
		return fail(options, err.Error())
	}
	rendered, err := RenderManifest(root, filepath.Join(root, "images"), nil)
	if err != nil {
		return fail(options, err.Error())
	}
	drift := []string{}
	committedPath := filepath.Join(root, ManifestPath)
	if committed, err := os.ReadFile(committedPath); err == nil {
		drift = append(drift, manifestDrift(rendered, committed)...)
		if !bytes.Equal(rendered, committed) && len(drift) == 0 {
			drift = append(drift, fmt.Sprintf("  format: %s is not byte-identical to the rendered manifest", ManifestPath))
		}
	} else if errors.Is(err, os.ErrNotExist) {
		drift = append(drift, "  missing: "+ManifestPath)
	} else {
		return fail(options, fmt.Sprintf("cannot read %s: %v", ManifestPath, err))
	}
	identity := ManifestIdentity(rendered)
	committedExtension, err := CommittedExtensionIdentity(root)
	if err != nil {
		return fail(options, err.Error())
	}
	if identity != committedExtension {
		from := committedExtension
		if from == "" {
			from = "absent"
		}
		drift = append(drift, fmt.Sprintf("  default: %s -> %s in %s", from, identity, ExtensionPath))
	}
	if len(drift) > 0 {
		_, _ = fmt.Fprintf(options.Stderr, "base-inputs: inputs/default drift; run: bash script/build/base-inputs.sh --write\n")
		for _, line := range drift {
			_, _ = fmt.Fprintln(options.Stderr, line)
		}
		return 1
	}
	_, _ = fmt.Fprintf(options.Stdout, "base-inputs: inputs and %s default agree (%s)\n", IdentityArg, identity)
	return 0
}

// RunWrite renders, displays the diff and publishes both files in one transaction.
func RunWrite(options Options) int {
	root, err := resolveRoot(options.Root)
	if err != nil {
		return fail(options, err.Error())
	}
	rendered, err := RenderManifest(root, filepath.Join(root, "images"), nil)
	if err != nil {
		return fail(options, err.Error())
	}
	identity := ManifestIdentity(rendered)
	extension, err := RenderExtension(root, identity)
	if err != nil {
		return fail(options, err.Error())
	}
	manifestPath := filepath.Join(root, ManifestPath)
	extensionPath := filepath.Join(root, ExtensionPath)
	existingManifest, manifestErr := os.ReadFile(manifestPath)
	existingExtension, extensionErr := os.ReadFile(extensionPath)
	if manifestErr == nil && extensionErr == nil &&
		bytes.Equal(rendered, existingManifest) && bytes.Equal(extension, existingExtension) {
		_, _ = fmt.Fprintf(options.Stdout, "base-inputs: unchanged (%s)\n", identity)
		return 0
	}
	if manifestErr != nil && !errors.Is(manifestErr, os.ErrNotExist) {
		return fail(options, fmt.Sprintf("cannot read %s: %v", ManifestPath, manifestErr))
	}
	if extensionErr != nil && !errors.Is(extensionErr, os.ErrNotExist) {
		return fail(options, fmt.Sprintf("cannot read %s: %v", ExtensionPath, extensionErr))
	}
	_, _ = fmt.Fprint(options.Stdout, unifiedDiff("a/"+ManifestPath, "b/"+ManifestPath, existingManifest, rendered))
	_, _ = fmt.Fprint(options.Stdout, unifiedDiff("a/"+ExtensionPath, "b/"+ExtensionPath, existingExtension, extension))
	request := publication.Request{
		Root:       root,
		TempRoot:   os.Getenv("TMPDIR"),
		TempPrefix: "base-inputs.",
		Stderr:     options.StderrFile,
		Report: publication.Report{
			To: options.Stdout,
			Lines: []string{fmt.Sprintf("base-inputs: published (%s): %s %s",
				identity, ManifestPath, ExtensionPath)},
		},
		Files: []publication.Staged{
			{Path: ManifestPath, Raw: rendered},
			{Path: ExtensionPath, Raw: extension},
		},
	}
	publish := options.Publish
	if publish == nil {
		publish = publication.Publish
	}
	return publish(request)
}

// RunStage renders both outputs from an images-shaped overlay into a new directory.
func RunStage(options Options, tree, out string) int {
	root, err := resolveRoot(options.Root)
	if err != nil {
		return fail(options, err.Error())
	}
	treeAbs, err := filepath.Abs(tree)
	if err != nil {
		return fail(options, err.Error())
	}
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return fail(options, err.Error())
	}
	if _, err := os.Lstat(outAbs); err == nil {
		return fail(options, "refusing an existing output directory: "+out)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(options, err.Error())
	}
	if err := os.Mkdir(outAbs, 0o755); err != nil {
		return fail(options, err.Error())
	}
	rendered, err := RenderManifest(root, treeAbs, nil)
	if err != nil {
		return fail(options, err.Error())
	}
	identity := ManifestIdentity(rendered)
	extension, err := RenderExtension(root, identity)
	if err != nil {
		return fail(options, err.Error())
	}
	if err := os.WriteFile(filepath.Join(outAbs, "base-inputs.sha256"), rendered, 0o644); err != nil {
		return fail(options, err.Error())
	}
	if err := os.WriteFile(filepath.Join(outAbs, "extension.Dockerfile"), extension, 0o644); err != nil {
		return fail(options, err.Error())
	}
	_, _ = fmt.Fprintf(options.Stderr, "base-inputs: staged %s into %s\n", identity, out)
	return 0
}

func fail(options Options, message string) int {
	_, _ = fmt.Fprintf(options.Stderr, "%s%s\n", Prefix, message)
	return 1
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
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		absolute = resolved
	}
	if info, err := os.Stat(absolute); err != nil || !info.IsDir() {
		return "", refuse("not a directory: %s", root)
	}
	return absolute, nil
}

func trackedListing(repoRoot string, environment []string) ([]string, error) {
	arguments := []string{"-C", repoRoot, "ls-files", "-s", "-z", "--"}
	for _, root := range InputRoots {
		arguments = append(arguments, "images/"+root)
	}
	command := exec.Command("git", arguments...)
	if len(environment) > 0 {
		command.Env = append(os.Environ(), environment...)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return nil, refuse("git ls-files failed: %s", strings.TrimSpace(stderr.String()))
	}
	paths := []string{}
	for _, record := range strings.Split(stdout.String(), "\x00") {
		if record == "" {
			continue
		}
		meta, path, found := strings.Cut(record, "\t")
		if !found {
			return nil, refuse("unsupported base input path: %s", record)
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 {
			return nil, refuse("malformed git index record for: %s", path)
		}
		if fields[0] != "100644" && fields[0] != "100755" {
			return nil, refuse("tracked base input is not a regular file: %s", path)
		}
		if fields[2] != "0" {
			return nil, refuse("tracked base input is not at index stage 0: %s", path)
		}
		if !strings.HasPrefix(path, "images/") {
			return nil, refuse("tracked base input is outside images/: %s", path)
		}
		relative := strings.TrimPrefix(path, "images/")
		if err := validatePath(relative); err != nil {
			return nil, err
		}
		if !underRoots(relative) {
			return nil, refuse("tracked file does not belong to a base input root: %s", relative)
		}
		paths = append(paths, relative)
	}
	if len(paths) == 0 {
		return nil, refuse("the tracked base input set is empty")
	}
	return paths, nil
}

func validatePath(path string) error {
	if path == "" || strings.HasPrefix(path, "/") {
		return refuse("unsupported base input path: %s", path)
	}
	for _, character := range path {
		if (character >= 'A' && character <= 'Z') || (character >= 'a' && character <= 'z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("._/-", character) {
			continue
		}
		return refuse("unsupported character in base input path: %s", path)
	}
	for _, component := range strings.Split(path, "/") {
		if component == "" || component == "." || component == ".." {
			return refuse("unsupported base input path component in: %s", path)
		}
	}
	return nil
}

func underRoots(relative string) bool {
	for _, root := range InputRoots {
		if relative == root || strings.HasPrefix(relative, root+"/") {
			return true
		}
	}
	return false
}

func checkTreeFile(tree, relative string) error {
	parts := strings.Split(relative, "/")
	current := tree
	for index, component := range parts {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if index < len(parts)-1 {
					return refuse("missing base input directory: %s", strings.Join(parts[:index+1], "/"))
				}
				return refuse("missing or non-regular base input: %s", relative)
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if index < len(parts)-1 {
				return refuse("symlinked base input component: %s", strings.Join(parts[:index+1], "/"))
			}
			return refuse("symlinked base input: %s", relative)
		}
		if index < len(parts)-1 {
			if !info.IsDir() {
				return refuse("missing base input directory: %s", strings.Join(parts[:index+1], "/"))
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return refuse("missing or non-regular base input: %s", relative)
		}
	}
	return nil
}

// RenderManifest hashes the tracked base inputs from imagesTree.
func RenderManifest(repoRoot, imagesTree string, environment []string) ([]byte, error) {
	info, err := os.Stat(imagesTree)
	if err != nil || !info.IsDir() {
		return nil, refuse("not a directory: %s", imagesTree)
	}
	paths, err := trackedListing(repoRoot, environment)
	if err != nil {
		return nil, err
	}
	for _, relative := range paths {
		if err := checkTreeFile(imagesTree, relative); err != nil {
			return nil, err
		}
	}
	sort.Strings(paths)
	for index := 1; index < len(paths); index++ {
		if paths[index] == paths[index-1] {
			return nil, refuse("duplicate base input: %s", paths[index])
		}
	}
	for _, root := range InputRoots {
		found := false
		for _, relative := range paths {
			if relative == root || strings.HasPrefix(relative, root+"/") {
				found = true
				break
			}
		}
		if !found {
			return nil, refuse("base input root contributes no tracked file: %s", root)
		}
	}
	var out bytes.Buffer
	for _, relative := range paths {
		raw, err := os.ReadFile(filepath.Join(imagesTree, filepath.FromSlash(relative)))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		_, _ = fmt.Fprintf(&out, "%s  %s\n", hex.EncodeToString(sum[:]), relative)
	}
	return out.Bytes(), nil
}

// ManifestIdentity returns the sha256:<hex> identity of a manifest.
func ManifestIdentity(manifest []byte) string {
	sum := sha256.Sum256(manifest)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// RenderExtension rewrites the single global identity default in the extension.
func RenderExtension(root, identity string) ([]byte, error) {
	if !isIdentity(identity) {
		return nil, refuse("not a base identity: %s", identity)
	}
	raw, err := os.ReadFile(filepath.Join(root, ExtensionPath))
	if err != nil {
		return nil, err
	}
	lines := splitLines(string(raw))
	count := 0
	for _, line := range lines {
		if isIdentityArgLine(line) {
			count++
		}
	}
	if count != 1 {
		return nil, refuse("expected exactly one global %s default in %s, found %d",
			IdentityArg, ExtensionPath, count)
	}
	sawFrom := false
	var out strings.Builder
	for _, line := range lines {
		updated := line
		trimmed := strings.TrimLeft(line, " \t")
		if !sawFrom && hasFromPrefix(trimmed) {
			sawFrom = true
		}
		if !sawFrom && isIdentityArgLine(line) {
			equals := strings.Index(updated, "=")
			if equals >= 0 {
				ending := ""
				if strings.HasSuffix(updated, "\n") {
					ending = "\n"
					updated = strings.TrimSuffix(updated, "\n")
				}
				updated = updated[:equals+1] + identity + ending
			}
		}
		out.WriteString(updated)
	}
	return []byte(out.String()), nil
}

// CommittedExtensionIdentity returns the identity the committed extension declares.
func CommittedExtensionIdentity(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, ExtensionPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	for _, line := range splitLines(string(raw)) {
		if isIdentityArgLine(line) {
			line = strings.TrimSuffix(line, "\n")
			if equals := strings.Index(line, "="); equals >= 0 {
				return line[equals+1:], nil
			}
		}
	}
	return "", nil
}

func isIdentity(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if (character >= '0' && character <= '9') || (character >= 'a' && character <= 'f') {
			continue
		}
		return false
	}
	return true
}

func isIdentityArgLine(line string) bool {
	trimmed := strings.TrimLeft(strings.TrimSuffix(line, "\n"), " \t")
	if len(trimmed) < 3 || !strings.EqualFold(trimmed[:3], "arg") {
		return false
	}
	rest := trimmed[3:]
	if len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
		return false
	}
	rest = strings.TrimLeft(rest, " \t")
	return strings.HasPrefix(rest, IdentityArg+"=")
}

func hasFromPrefix(trimmed string) bool {
	if len(trimmed) < 4 || !strings.EqualFold(trimmed[:4], "from") {
		return false
	}
	return len(trimmed) == 4 || trimmed[4] == ' ' || trimmed[4] == '\t'
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := []string{}
	for len(text) > 0 {
		index := strings.IndexByte(text, '\n')
		if index < 0 {
			lines = append(lines, text)
			break
		}
		lines = append(lines, text[:index+1])
		text = text[index+1:]
	}
	return lines
}

func manifestDrift(rendered, committed []byte) []string {
	wanted := map[string]string{}
	found := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(rendered), "\n"), "\n") {
		if len(line) > 66 {
			wanted[line[66:]] = line[:64]
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(committed), "\n"), "\n") {
		if len(line) > 66 {
			found[line[66:]] = line[:64]
		}
	}
	lines := []string{}
	for path, hash := range wanted {
		other, ok := found[path]
		if !ok {
			lines = append(lines, "  new: "+path)
		} else if other != hash {
			lines = append(lines, "  changed: "+path)
		}
	}
	for path := range found {
		if _, ok := wanted[path]; !ok {
			lines = append(lines, "  missing: "+path)
		}
	}
	sort.Strings(lines)
	return lines
}

// unifiedDiff is a compact unified diff with three lines of context.
func unifiedDiff(oldLabel, newLabel string, oldBytes, newBytes []byte) string {
	oldLines := splitDiffLines(string(oldBytes))
	newLines := splitDiffLines(string(newBytes))
	var out strings.Builder
	_, _ = fmt.Fprintf(&out, "--- %s\n+++ %s\n", oldLabel, newLabel)
	prefix, suffix := commonAffixes(oldLines, newLines)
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

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	return lines
}

func commonAffixes(oldLines, newLines []string) (int, int) {
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	return prefix, suffix
}

// Run executes one parsed base-inputs invocation. `mode` is inputs, check,
// write, or stage.
func Run(options Options, mode string, arguments []string) int {
	switch mode {
	case "inputs":
		if len(arguments) != 0 {
			_, _ = fmt.Fprintf(options.Stderr, "base-inputs: usage: inputs|--check|--write|--stage TREE OUT\n")
			return 2
		}
		RunInputs(options.Stdout)
		return 0
	case "check":
		if len(arguments) != 0 {
			_, _ = fmt.Fprintf(options.Stderr, "base-inputs: usage: inputs|--check|--write|--stage TREE OUT\n")
			return 2
		}
		return RunCheck(options)
	case "write":
		if len(arguments) != 0 {
			_, _ = fmt.Fprintf(options.Stderr, "base-inputs: usage: inputs|--check|--write|--stage TREE OUT\n")
			return 2
		}
		return RunWrite(options)
	case "stage":
		if len(arguments) != 2 {
			_, _ = fmt.Fprintf(options.Stderr, "base-inputs: usage: inputs|--check|--write|--stage TREE OUT\n")
			return 2
		}
		return RunStage(options, arguments[0], arguments[1])
	default:
		_, _ = fmt.Fprintf(options.Stderr, "base-inputs: usage: inputs|--check|--write|--stage TREE OUT\n")
		return 2
	}
}
