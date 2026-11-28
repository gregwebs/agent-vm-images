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
	"fmt"
	"os"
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
}

// NoFixtureSeams is a publication with no seam installed.
func NoFixtureSeams() FixtureSeams {
	return FixtureSeams{FailWrite: -1, FailRestore: -1}
}

// ParseFixtureSeams reads the `AVM_PIN_FIXTURE_SEAMS` grammar: comma-separated
// `pause-at=…`, `fail-write=N` and `fail-restore=N` tokens. An unparsed token is refused
// rather than ignored, so a suite that misspells a seam cannot pass by doing nothing.
func ParseFixtureSeams(spec string) (FixtureSeams, error) {
	seams := NoFixtureSeams()
	for _, token := range strings.Split(spec, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		name, value, found := strings.Cut(token, "=")
		if !found {
			return FixtureSeams{}, fmt.Errorf("fixture seam %q names no value", token)
		}
		switch name {
		case "pause-at":
			if _, _, err := parsePause(value); err != nil {
				return FixtureSeams{}, err
			}
			seams.Pause = value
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
	if seams.FailWrite >= 0 || seams.FailRestore >= 0 {
		real := transaction.copyFile
		if real == nil {
			real = copyFile
		}
		transaction.copyFile = func(source, destination string, mode os.FileMode) error {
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

func destinationAt(transaction *Transaction, index int) string {
	if index >= len(transaction.Destinations) {
		return ""
	}
	return transaction.Destinations[index]
}
