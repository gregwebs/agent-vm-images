// Package eventlog is the one grammar of the dsh upgrade fixture's event log:
// the kinds a call can be, the roles a kind may carry, how a line is appended and
// how the log is read back.
//
// The fake binary appends; the suite reads. Nothing else writes the log, and
// there is no second table of kinds or roles anywhere -- a suite that searched an
// argv for a word instead of reading the role the fake recorded would be a second
// reading of the same grammar, which is the defect this package exists to remove.
//
// A line is written with one O_APPEND write, before the persona behaves, so a
// call that is killed mid-flight still has its line: a signal row must be able to
// see that the child it killed started.
package eventlog

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Kind is what answered a call.
type Kind string

// The kinds. Each names one persona of the fixture binary, plus the violation a
// persona reports when the call it was given is not one the fixture can answer.
const (
	KindPNPM        Kind = "pnpm"
	KindNPM         Kind = "npm"
	KindGo          Kind = "go"
	KindGit         Kind = "git"
	KindCP          Kind = "cp"
	KindRM          Kind = "rm"
	KindDocker      Kind = "docker"
	KindPython3     Kind = "python3"
	KindAVMPin      Kind = "avm-pin"
	KindRecipeBuild Kind = "recipe-build"
	KindBash        Kind = "bash"
	KindViolation   Kind = "violation"
)

// Role is the classification the persona acted on. A suite compares roles and
// whole argv slices; it never infers a role the fake did not record.
type Role string

// The roles. A manager (`pnpm`) call is a version check, a resolution, or one of
// the four seams the signal rows pause in; npm is asked for dist-tags or for one
// version's metadata; go is only ever asked its version; git is one of four
// shapes.
const (
	RoleVersion    Role = "version"
	RoleResolve    Role = "resolve"
	RolePause      Role = "pause"
	RoleOrphan     Role = "orphan"
	RoleNestedHold Role = "nested-hold"
	RoleTermError  Role = "term-error"
	RoleDistTags   Role = "dist-tags"
	RoleMetadata   Role = "metadata"
	RoleLSFiles    Role = "ls-files"
	RoleStatus     Role = "status"
	RoleRevParse   Role = "rev-parse"
	RoleUnhandled  Role = "unhandled"
)

// roles is which roles each kind may carry. A persona with no classification
// carries the empty role, and the empty role is not allowed for a kind that has
// classifications: that is what makes a manager line without a role a failure
// rather than an unclassified call.
var roles = map[Kind]map[Role]bool{
	KindPNPM:        {RoleVersion: true, RoleResolve: true, RolePause: true, RoleOrphan: true, RoleNestedHold: true, RoleTermError: true},
	KindNPM:         {RoleDistTags: true, RoleMetadata: true},
	KindGo:          {RoleVersion: true},
	KindGit:         {RoleLSFiles: true, RoleStatus: true, RoleRevParse: true, RoleUnhandled: true},
	KindCP:          {"": true},
	KindRM:          {"": true},
	KindDocker:      {"": true},
	KindPython3:     {"": true},
	KindAVMPin:      {"": true},
	KindRecipeBuild: {"": true},
	KindBash:        {"": true},
	KindViolation:   {"": true},
}

// Known reports whether kind is a kind this grammar defines.
func Known(kind Kind) bool {
	_, known := roles[kind]
	return known
}

// Allowed reports whether kind may carry role.
func Allowed(kind Kind, role Role) bool {
	permitted, known := roles[kind]
	return known && permitted[role]
}

// Event is one line of the log.
type Event struct {
	Kind  Kind            `json:"kind"`
	Role  Role            `json:"role,omitempty"`
	Value json.RawMessage `json:"value"`
}

// Append writes one line: one O_APPEND write of one JSON object, so two personas
// never interleave half a line.
func Append(path string, kind Kind, role Role, value any) error {
	if !Allowed(kind, role) {
		return fmt.Errorf("refusing to append a %q event with role %q: that role is not one this kind carries", kind, role)
	}
	body, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("cannot encode the %q event's value: %v", kind, err)
	}
	line, err := json.Marshal(Event{Kind: kind, Role: role, Value: body})
	if err != nil {
		return fmt.Errorf("cannot encode the %q event: %v", kind, err)
	}
	handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("cannot open the event log: %v", err)
	}
	defer func() { _ = handle.Close() }()
	if _, err := handle.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("cannot append to the event log: %v", err)
	}
	return nil
}

// Violate records a call the fixture refuses to answer. The call is written as
// the log's own record of the defect and the persona exits non-zero: a violation
// is never quietly absorbed by a row that expected a non-zero status.
func Violate(path string, kind Kind, message string) error {
	return Append(path, KindViolation, "", message)
}

// Log is a decoded event log: the events, and the violations among them.
type Log struct {
	Events     []Event
	Violations []string
}

// Read decodes every line, refusing a line that is not JSON, a kind this grammar
// does not define, a role its kind does not carry, and a line without a value. A
// log that cannot be read is a fixture defect, not a run to assert on.
func Read(path string) (Log, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Log{}, fmt.Errorf("cannot read the event log: %v", err)
	}
	var log Log
	for index, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return Log{}, fmt.Errorf("event line %d is not JSON: %v", index+1, err)
		}
		if !Known(event.Kind) {
			return Log{}, fmt.Errorf("event line %d has the unknown kind %q", index+1, event.Kind)
		}
		if !Allowed(event.Kind, event.Role) {
			return Log{}, fmt.Errorf("event line %d is a %q event carrying the role %q, which that kind does not have",
				index+1, event.Kind, event.Role)
		}
		if len(event.Value) == 0 {
			return Log{}, fmt.Errorf("event line %d is a %q event without a value", index+1, event.Kind)
		}
		if event.Kind == KindViolation {
			var message string
			if err := json.Unmarshal(event.Value, &message); err != nil {
				return Log{}, fmt.Errorf("event line %d is a violation whose value is not a message: %v", index+1, err)
			}
			log.Violations = append(log.Violations, message)
		}
		log.Events = append(log.Events, event)
	}
	return log, nil
}
