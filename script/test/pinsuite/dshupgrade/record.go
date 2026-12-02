package dshupgrade

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/differential"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// recordVariable turns the run funnel's record hook on. It is one of the two
// parity-only seams of this port and is deleted with the differential: a suite
// whose cases are the record does not need a second copy of them.
const recordVariable = "AGENT_VM_DSHUPGRADE_RECORD"

// The record hook writes one file per rotation, `<prefix>-<rotation>.jsonl`, in
// the shape the differential's Go side reads: a header, one cell per invocation,
// and a trailer the suite writes when the process ends.

// recordCell is the pending cell: what startRecord measured before the run.
type recordCell struct {
	raw  differential.Raw
	path string
}

// startRecord measures the pre-run fixture tree and the invocation, before the
// child starts.
func (f *caseFixture) startRecord(spec harness.Spec, argv []string) {
	prefix := os.Getenv(recordVariable)
	if prefix == "" {
		return
	}
	f.t.Helper()
	rotation := suite.census.rotation()
	path := fmt.Sprintf("%s-%d.jsonl", prefix, rotation)
	if err := ensureRecordHeader(path, spec); err != nil {
		f.t.Fatalf("cannot start the record: %v", err)
	}
	pre, err := differential.Census(f.root)
	if err != nil {
		f.t.Fatalf("cannot census the case before the run: %v", err)
	}
	ordinal := nextOrdinal(rotation, f.name)
	f.record = &recordCell{path: path, raw: differential.Raw{
		Kind: "cell", Case: f.name, Ordinal: ordinal, Rotation: rotation,
		Argv: argv, Cwd: spec.Dir, Env: spec.Env, Pre: pre,
		Roots: differential.Roots{Case: f.root, Repo: harness.Repository(f.t),
			Home: spec.Env["HOME"], Tmp: spec.Env["TMPDIR"]},
	}}
}

// finishRecord appends the cell: the status, the combined output, the events and
// the post-run tree.
func (f *caseFixture) finishRecord(status int, output string) {
	if f.record == nil {
		return
	}
	f.t.Helper()
	post, err := differential.Census(f.root)
	if err != nil {
		f.t.Fatalf("cannot census the case after the run: %v", err)
	}
	events, err := os.ReadFile(f.log)
	if err != nil {
		f.t.Fatalf("cannot read the event log for the record: %v", err)
	}
	cell := f.record.raw
	cell.Status = status
	cell.OutputB64 = base64.StdEncoding.EncodeToString([]byte(output))
	cell.EventsB64 = base64.StdEncoding.EncodeToString(events)
	cell.Post = post
	cell.Completed = true
	if err := appendRecordLine(f.record.path, cell); err != nil {
		f.t.Fatalf("cannot append the cell to the record: %v", err)
	}
	f.record = nil
}

// ensureRecordHeader writes the rotation's header if the file is new.
func ensureRecordHeader(path string, spec harness.Spec) error {
	if _, err := os.Lstat(path); err == nil {
		return nil
	}
	outer := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, found := cutEnvironment(entry)
		if found {
			outer[name] = value
		}
	}
	header := differential.Header{Kind: "header", OuterEnv: outer, Repo: spec.Env["DSH_TEST_REPO"],
		Home: os.Getenv("HOME"), Tmp: os.Getenv("TMPDIR")}
	return appendRecordLine(path, header)
}

// appendRecordLine appends one JSON line to a record file.
func appendRecordLine(path string, value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	_, err = handle.Write(append(line, '\n'))
	return err
}

// recordTrailer writes each rotation's trailer once the package has run: the
// record says how many rotations it holds, so a truncated file is refused rather
// than compared.
func recordTrailer() error {
	prefix := os.Getenv(recordVariable)
	if prefix == "" {
		return nil
	}
	rotations := suite.census.rotationCount()
	for rotation := 1; rotation <= rotations; rotation++ {
		path := fmt.Sprintf("%s-%d.jsonl", prefix, rotation)
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		if err := appendRecordLine(path, differential.Trailer{Kind: "trailer", Rotations: rotations}); err != nil {
			return err
		}
	}
	return nil
}

// cutEnvironment splits one `NAME=value` entry.
func cutEnvironment(entry string) (string, string, bool) {
	for index := 0; index < len(entry); index++ {
		if entry[index] == '=' {
			return entry[:index], entry[index+1:], true
		}
	}
	return "", "", false
}

// recordPath is where a case's record file is, for a diagnostic.
func recordPath(f *caseFixture) string {
	if f.record == nil {
		return ""
	}
	return filepath.Base(f.record.path)
}
