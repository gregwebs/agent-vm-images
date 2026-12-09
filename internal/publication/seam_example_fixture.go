//go:build example_fixture

package publication

// A `-tags example_fixture` build may install the transaction's window seam and two
// fault seams; the shipped build compiles neither this file nor anything that names
// them. The five tool-layer upgrades end in `exec avm-pin publish`, so a suite cannot
// pass a flag through the entry point it drives: the grammar is one environment
// variable, `AVM_PIN_FIXTURE_SEAMS`, which only this file parses. That is the same
// boundary ADR 0017 decision D1 draws for the example helpers — a seam that exists
// only in a differently built binary — reached through the channel a `exec`-ing shell
// entry point can actually carry.
//
// A pause blocks until the delivered signal is recorded, never on a timer: the suite
// sends the signal, the handler records it before it takes the transaction's lock, and
// the pause returns on that record. #248's lesson is that the reader owns the
// atomicity; a sleep would be a guess about the scheduler.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FixtureSeams is what a fixture build may install. The zero value pauses nowhere and
// fails nothing; NoFixtureSeams makes that explicit at the call site.
type FixtureSeams struct {
	// Pause names the one window that blocks until a signal arrives, spelled
	// `backup:N`, `publish:N`, `returned` or `decided`.
	Pause string
	// FailWrite is the destination index whose publication copy writes partial bytes
	// and then fails, or -1.
	FailWrite int
	// FailRestore is the destination index whose restore fails, or -1.
	FailRestore int
	// KeepOwner makes the transaction's own removal of the caller's scratch report success
	// without removing it, so the shipped verification of that removal — the line that says
	// a "successful" removal left the directory behind — has a witness.
	KeepOwner bool
	// Capture names a directory a suite watches: the staged bytes this request carries
	// are written there, and every copy the transaction attempts is appended to
	// `copies.log` as `backup N`, `publish N` or `restore N`. The shell suites used to
	// read that order out of a fake `cp`; with the publisher in Go, this is the same
	// observation taken from the transaction's own hook, and it is compiled into the
	// fixture build only.
	Capture string
}

// NoFixtureSeams is a publication with no seam installed.
func NoFixtureSeams() FixtureSeams {
	return FixtureSeams{FailWrite: -1, FailRestore: -1}
}

// ParseFixtureSeams reads the `AVM_PIN_FIXTURE_SEAMS` grammar: comma-separated
// `pause-at=…`, `fail-write=N`, `fail-restore=N`, `capture=DIR` and `keep-owner` tokens. An unparsed token is refused
// rather than ignored, so a suite that misspells a seam cannot pass by doing nothing.
func ParseFixtureSeams(spec string) (FixtureSeams, error) {
	seams := NoFixtureSeams()
	for _, token := range strings.Split(spec, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		// A switch names no value; every other seam does, and its own parser says so.
		name, value, _ := strings.Cut(token, "=")
		switch name {
		case "pause-at":
			if _, _, err := parsePause(value); err != nil {
				return FixtureSeams{}, err
			}
			seams.Pause = value
		case "keep-owner":
			if value != "" && value != "1" {
				return FixtureSeams{}, fmt.Errorf("fixture seam %q accepts no value", token)
			}
			seams.KeepOwner = true
		case "capture":
			// The directory a suite watches: the staged bytes and every copy attempt. It is
			// the observation a row's copy floor is counted from, so an empty value would
			// record nothing rather than the default.
			if value == "" {
				return FixtureSeams{}, fmt.Errorf("fixture seam %q needs a directory", token)
			}
			seams.Capture = value
		case "fail-write", "fail-restore":
			index, err := strconv.Atoi(value)
			if err != nil || index < 0 {
				return FixtureSeams{}, fmt.Errorf("fixture seam %q needs a destination index", token)
			}
			if name == "fail-write" {
				seams.FailWrite = index
			} else {
				seams.FailRestore = index
			}
		default:
			return FixtureSeams{}, fmt.Errorf("unknown fixture seam %q", name)
		}
	}
	return seams, nil
}

// PublishWithSeams runs one publication with the seams installed.
func PublishWithSeams(request Request, seams FixtureSeams) int {
	return request.publish(seams.install)
}

// parsePause maps a pause token onto the window it names and the index the hook must
// be reached at. `returned` is the window after every copy returned, whose index is the
// destination count; `decided` is the window after the outcome was taken and before it
// is reported.
func parsePause(value string) (window, int, error) {
	switch value {
	case "returned":
		return windowCopied, -1, nil
	case "decided":
		return windowDecided, 0, nil
	case "cleanup":
		// The one window past the outcome: the transaction's commit has happened and the
		// registered directories are still there. It is not a transaction window because
		// nothing in the transaction owns the outcome any more -- the signal is answered
		// by the losing handler, which is what the row observes.
		return window("cleanup"), -1, nil
	case "adopt":
		// The ownership adjudication itself: the guard hook pauses before the
		// publication's adoption, so a suite can deliver a signal to the losing owner.
		return window("adopt"), -1, nil
	}
	phase, index, found := strings.Cut(value, ":")
	if !found {
		return "", 0, fmt.Errorf("fixture pause %q names no destination index", value)
	}
	at, err := strconv.Atoi(index)
	if err != nil || at < 0 {
		return "", 0, fmt.Errorf("fixture pause %q needs a destination index", value)
	}
	// The window names a suite spells are the phases a maintainer reads, not the
	// transaction's own identifiers: `publish:N` is the copy window, because that is
	// what the shell engine called the phase this one replaced.
	switch phase {
	case "backup":
		return windowBackup, at, nil
	case "publish":
		return windowCopy, at, nil
	}
	return "", 0, fmt.Errorf("unknown fixture pause %q", value)
}

func (seams FixtureSeams) install(transaction *Transaction) {
	if seams.KeepOwner {
		real := transaction.removeAll
		if real == nil {
			real = os.RemoveAll
		}
		transaction.removeAll = func(path string) error {
			if path == transaction.owner {
				return nil
			}
			return real(path)
		}
	}
	if seams.Capture != "" {
		captureStaged(transaction, seams.Capture)
	}
	if seams.Capture != "" || seams.FailWrite >= 0 || seams.FailRestore >= 0 {
		real := transaction.copyFile
		if real == nil {
			real = copyFile
		}
		transaction.copyFile = func(source, destination string, mode os.FileMode) error {
			if seams.Capture != "" {
				logCopy(seams.Capture, transaction, source, destination)
			}
			// The source is what tells the two halves of a transaction apart: a
			// publication reads from `staged/`, a restore reads a numbered backup.
			if seams.FailWrite >= 0 && destinationAt(transaction, seams.FailWrite) == destination &&
				strings.HasPrefix(source, transaction.stagedDir()) {
				if err := os.WriteFile(destination, []byte("partial\n"), mode); err != nil {
					return err
				}
				return fmt.Errorf("%s: the fixture refused the write", destination)
			}
			if seams.FailRestore >= 0 && destinationAt(transaction, seams.FailRestore) == destination &&
				strings.HasPrefix(source, transaction.backupDir()) {
				return fmt.Errorf("%s: the fixture refused the restore", destination)
			}
			return real(source, destination, mode)
		}
	}
	if seams.Pause == "cleanup" {
		// Decided, notifications still live, before the tail's removal: the seam is the
		// transaction's own field, so a build without this tag compiles no such call.
		transaction.cleanupHook = func() {
			fmt.Fprintf(os.Stderr, "avm-pin-fixture: paused at cleanup\n")
			if guard := transaction.guard; guard != nil && guard.terminationSeen != nil {
				<-guard.terminationSeen
			}
		}
		return
	}
	if seams.Pause == "" {
		return
	}
	at, index, err := parsePause(seams.Pause)
	if err != nil {
		// ParseFixtureSeams refused this spelling already; a pause that cannot name a
		// window must not turn into a pause nothing releases.
		return
	}
	transaction.hook = func(reached window, reachedIndex int) {
		if reached != at || (index >= 0 && reachedIndex != index) {
			return
		}
		fmt.Fprintf(os.Stderr, "avm-pin-fixture: paused at %s\n", seams.Pause)
		<-transaction.interrupted
	}
}

// captureStaged writes the bytes this request carries, so a suite can compare what was
// published with what was asked for instead of with a version number. Its failures go to
// stderr and never to the publication: a fixture that cannot record is a suite bug, not a
// maintainer's publication error.
func captureStaged(transaction *Transaction, directory string) {
	staged := filepath.Join(directory, "staged")
	if err := os.MkdirAll(staged, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot capture the staged bytes: %v\n", err)
		return
	}
	// The copy log is created by the first copy, not here: an adoption that loses to a
	// signal writes nothing, and a suite must be able to tell that apart from a
	// publication that ran. A stale log from an earlier run is removed.
	if err := os.Remove(filepath.Join(directory, "copies.log")); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot clear the copy log: %v\n", err)
	}
	for index, raw := range transaction.Staged {
		if err := os.WriteFile(filepath.Join(staged, strconv.Itoa(index)), raw, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot capture staged %d: %v\n", index, err)
		}
	}
	// The destinations are the request's own: with the publication in-process there is
	// no publisher argv for a suite to read, so the same claim — which files this
	// invocation may write — is recorded here.
	if raw, err := json.Marshal(transaction.Destinations); err == nil {
		if err := os.WriteFile(filepath.Join(directory, "destinations.json"), raw, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot record the destinations: %v\n", err)
		}
	}
}

// logCopy appends one copy attempt, before it runs, so a refused restore is still part of
// the recorded order.
func logCopy(directory string, transaction *Transaction, source, destination string) {
	kind, index := "", -1
	for at, name := range transaction.Destinations {
		switch {
		case name == destination && strings.HasPrefix(source, transaction.stagedDir()):
			kind, index = "publish", at
		case name == destination && strings.HasPrefix(source, transaction.backupDir()):
			kind, index = "restore", at
		case name == source && strings.HasPrefix(destination, transaction.backupDir()):
			kind, index = "backup", at
		}
		if kind != "" {
			break
		}
	}
	if kind == "" {
		return
	}
	file, err := os.OpenFile(filepath.Join(directory, "copies.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot record the copy: %v\n", err)
		return
	}
	if _, err := fmt.Fprintf(file, "%s %d\n", kind, index); err != nil {
		fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot record the copy: %v\n", err)
	}
	if err := file.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "avm-pin-fixture: cannot record the copy: %v\n", err)
	}
}

func destinationAt(transaction *Transaction, index int) string {
	if index >= len(transaction.Destinations) {
		return ""
	}
	return transaction.Destinations[index]
}

// PublishWithSeamsGuard runs one publication with the pre-publication guard adopted and
// the seams installed. A writer that started a Guard still gets the same transaction;
// the guard is what makes the run's one signal notification cover its children too.
func PublishWithSeamsGuard(request Request, guard *Guard, seams FixtureSeams) int {
	if seams.Pause == "adopt" {
		// The pause is before the adoption's comparison and is released by the
		// delivered signal, never by a timer. A signal that arrives here wins the
		// ownership word; the adoption then loses and writes nothing.
		guard.hook = func() {
			fmt.Fprintf(os.Stderr, "avm-pin-fixture: paused at adopt\n")
			<-guard.interrupted
		}
	}
	return request.publishWithGuard(guard, seams.install)
}
