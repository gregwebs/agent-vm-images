package goplswriter

// The route from staged bytes to a publication (#253, plan §2 rows "supplied proposal
// shape", "no-op", "existed/targets, six-file transaction", "print proposal", "success
// report"). One order matters and is stated at `decide`: the supplied-proposal bind
// precedes the no-op decision.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/gregwebs/agent-vm-images/examples/layers/go-dev/helper/closure"
	"github.com/gregwebs/agent-vm-images/internal/goplsstage"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// ProposalFile is the retained two-pass artifact: it is not a readable pin, because its
// review fields are null.
const ProposalFile = goplsstage.ProposalFile

// decide is the supplied-proposal bind followed by the no-op decision.
//
// The bind comes first on purpose (declared difference D2): the shell writer compared a
// supplied proposal only on the publishing route, so a renewal whose proposal had drifted
// and whose staged bytes changed nothing published nothing and reported success.
func (w *writer) decide(staged string) (bool, error) {
	if w.arguments.Proposal != "" {
		if err := Bind(w.arguments.Proposal, staged); err != nil {
			return false, err
		}
	}
	return Unchanged(w.root, staged)
}

// Unchanged reports the no-op route: every staged file is a regular file, and every
// destination already holds exactly those bytes.
func Unchanged(root, staged string) (bool, error) {
	unchanged := true
	for _, destination := range destinations() {
		source := stagedPath(staged, destination)
		info, err := os.Lstat(source)
		if err != nil || !info.Mode().IsRegular() {
			return false, refusal("the stager did not produce %s", destination)
		}
		proposed, err := os.ReadFile(source)
		if err != nil {
			return false, refusal("cannot read the staged %s: %v", destination, err)
		}
		committed, err := os.ReadFile(filepath.Join(root, destination))
		if err != nil || !bytes.Equal(proposed, committed) {
			unchanged = false
		}
	}
	return unchanged, nil
}

// Bind refuses unless the staged bytes equal the proposal a human reviewed.
//
// The four data files and the Dockerfile are compared byte for byte; the two pin
// documents are compared as decoded documents with the review date and reviewer cleared,
// because those are the two fields a renewal is allowed to add. It is therefore four byte
// comparisons, one byte comparison of the recipe and a semantic comparison of the record.
func Bind(proposalRoot, stagedRoot string) error {
	proposal := filepath.Join(proposalRoot, "gopls-closure")
	staged := filepath.Join(stagedRoot, "gopls-closure")
	info, err := os.Stat(proposalRoot)
	if err != nil || !info.IsDir() {
		return refusal("--proposal is not a directory: %s", proposalRoot)
	}
	if _, err := os.Stat(filepath.Join(proposal, ProposalFile)); err != nil {
		return refusal("--proposal is not a retained proposal: missing %s", ProposalFile)
	}
	for _, name := range []closure.Filename{closure.FileGoMod, closure.FileGoSum,
		closure.FileRootGoMod, closure.FileLicenses} {
		if !sameBytes(filepath.Join(proposal, string(name)),
			filepath.Join(staged, string(name))) {
			return refusal("the reviewed proposal changed since it was retained: %s", name)
		}
	}
	proposalDockerfile := filepath.Join(proposalRoot, "Dockerfile")
	if _, err := os.Stat(proposalDockerfile); err != nil {
		return refusal("--proposal does not look like a retained proposal: missing Dockerfile")
	}
	if !sameBytes(proposalDockerfile, filepath.Join(stagedRoot, "Dockerfile")) {
		return refusal("the reviewed proposal changed since it was retained: Dockerfile")
	}
	proposalDocument, err := readDocument(filepath.Join(proposal, ProposalFile))
	if err != nil {
		return err
	}
	stagedDocument, err := readDocument(filepath.Join(staged, string(closure.FilePin)))
	if err != nil {
		return err
	}
	for _, document := range []map[string]any{proposalDocument, stagedDocument} {
		authentication, ok := document["authentication"].(map[string]any)
		if !ok {
			return refusal("the reviewed proposal changed since it was retained: no " +
				"authentication record to compare")
		}
		authentication["reviewed_on"] = nil
		authentication["reviewer"] = nil
	}
	if !reflect.DeepEqual(proposalDocument, stagedDocument) {
		return refusal("the reviewed proposal changed since it was retained: %s",
			differingKeys(proposalDocument, stagedDocument))
	}
	return nil
}

// readDocument decodes one retained record. The proposal is not a readable pin (its review
// fields are null), so it is compared as a document rather than loaded.
func readDocument(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, refusal("the reviewed proposal changed since it was retained: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, refusal("the reviewed proposal changed since it was retained: %v", err)
	}
	return document, nil
}

// differingKeys names the members two decoded records disagree on.
func differingKeys(left, right map[string]any) string {
	names := []string{}
	for key := range left {
		if !reflect.DeepEqual(left[key], right[key]) {
			names = append(names, key)
		}
	}
	for key := range right {
		if _, present := left[key]; present {
			continue
		}
		names = append(names, key)
	}
	if len(names) == 0 {
		return "the documents differ"
	}
	return strings.Join(names, ", ")
}

// sameBytes compares two files' bytes, treating an unreadable side as a difference.
func sameBytes(left, right string) bool {
	leftRaw, leftErr := os.ReadFile(left)
	rightRaw, rightErr := os.ReadFile(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftRaw, rightRaw)
}

// unchangedLine is the no-op route's one line, frozen with the shell writer's wording.
func unchangedLine(release closure.ReleaseVersion) string {
	return Prefix + ": unchanged (" + string(release) + "); nothing published\n"
}

// proposalBlock is what the maintainer reads before anything is published: the candidate's
// own summary and the diff to review. `git` is printed, never run (plan §4.4).
func proposalBlock(staged string) (string, error) {
	summary, err := os.ReadFile(filepath.Join(staged, "summary.txt"))
	if err != nil {
		return "", refusal("cannot read the staged summary: %v", err)
	}
	block := &strings.Builder{}
	block.Write(summary)
	block.WriteString("\n")
	block.WriteString("Publishing does not approve anything; review the diff before committing:\n")
	fmt.Fprintf(block, "  git diff -- %s %s\n\n", DataRelative, DockerfileRelative)
	return block.String(), nil
}

// reportLines is the publication's success report and the next-gates hint (declared
// difference D17): the commands a maintainer runs next are Go and the repository's own
// gates, never the Python tools the shell writer named.
func reportLines(release closure.ReleaseVersion) []string {
	lines := []string{Prefix + ": published (" + string(release) + "):"}
	for _, destination := range destinations() {
		lines = append(lines, "  "+destination)
	}
	return append(lines, "",
		"Next gates for this change:",
		"  avm-pin gopls-upgrade --root \"$PWD\" --check",
		"  go test -count=1 ./internal/publication/... ./internal/goplsstage/... ./internal/goplswriter/...",
		"  bash script/test/contracts.sh")
}

// publicationRequest is the one mapping from the staged bytes to the transaction: the six
// destinations relative to the root, the report that describes a decided 0, and the owner
// the guard created.
func (w *writer) publicationRequest(staged string) (publication.Request, error) {
	files := make([]publication.Staged, 0, len(destinations()))
	for _, destination := range destinations() {
		raw, err := os.ReadFile(stagedPath(staged, destination))
		if err != nil {
			return publication.Request{}, refusal("cannot read the staged %s: %v", destination, err)
		}
		files = append(files, publication.Staged{Path: destination, Raw: raw})
	}
	return publication.Request{
		Prefix:     "",
		Root:       w.root,
		TempRoot:   w.base,
		TempPrefix: "upgrade-gopls.publish.",
		Stderr:     w.request.StderrFile,
		Report:     publication.Report{To: w.stdout(), Lines: reportLines(w.arguments.Release)},
		Owner:      w.owner,
		Files:      files,
	}, nil
}

// retainProposal keeps the exact bytes a renewal must be reviewed against. The stager
// wrote them under Out, which is inside an owner the guard removes, so they are copied
// into a directory registered as kept before the decision is taken. An empty result means
// the stager left no proposal to retain.
func (w *writer) retainProposal(guard Guard, staged string) (string, error) {
	info, err := os.Lstat(filepath.Join(staged, "gopls-closure", ProposalFile))
	if err != nil || !info.Mode().IsRegular() {
		return "", nil
	}
	kept, err := guard.NewScratch(w.base, "gopls-closure-proposal.")
	if err != nil {
		return "", refusal("cannot retain the proposal (%v)", err)
	}
	if err := copyTree(filepath.Join(staged, "gopls-closure"),
		filepath.Join(kept, "gopls-closure")); err != nil {
		return "", refusal("cannot retain the proposal in %s (%v)", kept, err)
	}
	if err := copyFile(filepath.Join(staged, "Dockerfile"),
		filepath.Join(kept, "Dockerfile")); err != nil {
		return "", refusal("cannot retain the proposed Dockerfile in %s (%v)", kept, err)
	}
	// The transcript is the shell writer's `proposal.txt`. Its copy failing is not a
	// failure there either (`cp … || true`): the reviewed bytes are what was retained.
	_ = copyFile(filepath.Join(w.owner, "stage.log"), filepath.Join(kept, "proposal.txt"))
	return kept, nil
}

// retainedHint is what a renewal prints when a proposal was retained: the directory, why
// it is there, and the command that binds the next run to those bytes.
func retainedHint(kept string) string {
	return "gopls-closure: proposal retained at " + kept + "\n" +
		"  review those exact bytes, then rerun the renewal against them:\n" +
		"    avm-pin gopls-upgrade --root \"$PWD\" VERSION --review-determination " +
		"YYYY-MM-DD --reviewer NAME --proposal " + kept + "\n"
}

// copyTree copies one directory of regular files. A symlink is refused rather than
// followed: the retained material must be the bytes the stager wrote, not a path out of
// the proposal.
func copyTree(source, destination string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(source, entry.Name()), filepath.Join(destination, entry.Name())
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symlink", from)
		case entry.IsDir():
			if err := copyTree(from, to); err != nil {
				return err
			}
		default:
			if err := copyFile(from, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyFile copies bytes and the source's mode.
func copyFile(source, destination string) error {
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if err := os.WriteFile(destination, raw, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chmod(destination, info.Mode().Perm())
}

// writeTranscript writes the stager's own output where a retained proposal can copy it as
// `proposal.txt`, and returns it for the run to print. A transcript that could not be
// written is still printed: the diagnostic is not the file.
func (w *writer) writeTranscript(text string) string {
	_ = os.WriteFile(filepath.Join(w.owner, "stage.log"), []byte(text), 0o644)
	return text
}

// printOut writes transcript material that is a diagnostic rather than an outcome claim.
func (w *writer) printOut(text string) {
	if text == "" {
		return
	}
	_, _ = io.WriteString(w.stdout(), text)
}
