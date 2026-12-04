package fixture

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// witnessStubVariable replaces the composed helper with a program that exits 0 and does
// nothing. It exists for one claim: every case whose subject is that helper can fail. A
// case that still passes under the stub has no witness, because nothing it asserted was a
// measurement of the program. The cases whose subject runs *before* the helper -- the
// entry point's own prefix, source and contract-dir refusals -- are legitimately green
// here and are witnessed by deleting their rule instead.
//
// It is a knob rather than a case because the claim is about the whole roster at once, in
// a process where every case it covers must be red; a case that made the others red would
// have to re-execute the package, and the case it produced would be a filter that the
// floor cannot grade.
const witnessStubVariable = "AGENT_VM_DSHPREPARELOCK_WITNESS_STUB"

// suite is the fixture tree every case stages inside: two fixture roots (the supported base pin
// and one this layer refuses), the fake manager they share, a copy of the composed helper in
// each, the PATH sentinels, the caller-supplied `outside` tree the escape rows need, and the
// tree the fake manager's records are written into.
//
// It is built once in Setup because it outlives a case: the shell suite authorized exactly these
// once, and a case that re-authorized them per invocation would pay a copy and a pin check for
// something no case is about.
var suite struct {
	root        string
	bin         string
	cases       string
	records     string
	tools       string
	tmp         string
	fixtureRoot string
	foreignRoot string
	outside     string
}

// Setup builds the one fixture tree every case stages inside, and writes the fake manager and its
// records into the tree this package owns. It is called once, from the suite's TestMain, because
// the tree outlives a case; the root is removed by Close.
//
// A failure is fatal through the reporter: there is no case to fail yet, and a fixture that could
// not be built must not look like a run that had nothing to check.
func Setup(reporter harness.Reporter) {
	reporter.Helper()
	root, err := os.MkdirTemp("", "dsh-prepare-lock-test.")
	if err != nil {
		reporter.Fatalf("cannot create the suite root: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		reporter.Fatalf("cannot resolve %s: %v", root, err)
	}
	// The gate audits nothing here, but a 0700 root would make the publication cases fail
	// for a reason no case is about once a payload is published a+rX.
	if err := os.Chmod(resolved, 0o755); err != nil {
		reporter.Fatalf("cannot open up %s: %v", resolved, err)
	}
	suite.root = resolved
	suite.bin = filepath.Join(resolved, "bin")
	suite.cases = filepath.Join(resolved, "cases")
	suite.records = filepath.Join(resolved, "records")
	suite.tools = filepath.Join(resolved, "tools")
	suite.tmp = filepath.Join(resolved, "tmp")
	suite.fixtureRoot = filepath.Join(resolved, "root")
	suite.foreignRoot = filepath.Join(resolved, "foreign-root")
	suite.outside = filepath.Join(resolved, "outside")
	for _, directory := range []string{
		suite.bin, suite.cases, suite.records, suite.tools, suite.tmp, suite.fixtureRoot, suite.foreignRoot, suite.outside,
		filepath.Join(suite.fixtureRoot, "pnpm"),
		filepath.Join(suite.foreignRoot, "pnpm"),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			reporter.Fatalf("cannot create %s: %v", directory, err)
		}
	}
	// Only the tools a real run needs, under this run's own names: nothing else the host
	// happens to have installed may satisfy a lookup.
	for _, name := range []string{"jq", "sha256sum", "node", "python3", "timeout"} {
		path, err := exec.LookPath(name)
		if err != nil {
			reporter.Fatalf("%s is required by this suite", name)
		}
		if err := os.Symlink(path, filepath.Join(suite.tools, name)); err != nil {
			reporter.Fatalf("cannot expose %s: %v", name, err)
		}
	}
	// A PATH-selected manager is a defect: the reviewed capability is the absolute path
	// the fixture authorizes, and a fallback to npm must never satisfy it.
	for _, name := range []string{"npm", "pnpm", "npx"} {
		writeExecutable(reporter, filepath.Join(suite.bin, name), sentinel)
	}
	writeFile(reporter, filepath.Join(suite.fixtureRoot, "pnpm", "pin.json"), fmt.Sprintf("{\"version\":\"%s\"}\n", Pnpm))
	writeFile(reporter, filepath.Join(suite.foreignRoot, "pnpm", "pin.json"), fmt.Sprintf("{\"version\":\"%s\"}\n", ForeignPnpm))
	// A file the payload must never reach through a symlink the fake manager planted.
	writeFile(reporter, filepath.Join(suite.outside, "sentinel"), "outside the payload\n")

	helper := contractHelper(reporter)
	for _, fixtureRoot := range []string{suite.fixtureRoot, suite.foreignRoot} {
		harness.CopyTree(reporter, filepath.Join(helper, "out"), filepath.Join(fixtureRoot, "recipe-contract"))
	}
}

// Close removes the fixture tree. It is the suite's last act, after the census has been reported:
// a tree removed first would make a failing cleanup message name a directory that is gone.
func Close() {
	if suite.root == "" {
		return
	}
	_ = os.RemoveAll(suite.root)
}

// contractHelper is the composed helper every case executes. It is built once by the
// shipped recipe and copied into both fixture roots by Setup.
//
// The witness stub replaces it, and only it: a program that exits 0 without doing
// anything is the strongest statement a case can be asked to pass through, so a case that
// still passes under the stub has no witness at all. Every production path a case measures
// -- the driver, the publication, the manager envelope -- is behind this program.
func contractHelper(reporter harness.Reporter) string {
	reporter.Helper()
	if os.Getenv(witnessStubVariable) == "" {
		var path string
		err := harness.Command(func(build harness.Reporter) {
			var buildErr error
			path, buildErr = buildHelper(build)
			if buildErr != nil {
				build.Fatalf("%v", buildErr)
			}
		})
		if err != nil {
			reporter.Fatalf("%v", err)
		}
		return path
	}
	stub := filepath.Join(suite.root, "witness-stub")
	if err := os.MkdirAll(filepath.Join(stub, "out"), 0o755); err != nil {
		reporter.Fatalf("cannot create the witness stub: %v", err)
	}
	writeExecutable(reporter, filepath.Join(stub, "out", "recipe-contract"), "#!/bin/sh\nexit 0\n")
	return stub
}

// writeFile writes one fixture file.
func writeFile(reporter harness.Reporter, path, body string) {
	reporter.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		reporter.Fatalf("cannot write %s: %v", path, err)
	}
}

// writeExecutable writes one fixture program.
func writeExecutable(reporter harness.Reporter, path, body string) {
	reporter.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		reporter.Fatalf("cannot write %s: %v", path, err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		reporter.Fatalf("cannot make %s executable: %v", path, err)
	}
}

// sentinel is what a PATH manager lookup finds: it fails loudly, so a case that expects the
// authorized fake sees the defect in the product's own status and streams. It writes no record,
// because the record destinations are baked into the fake manager and nothing else may name them;
// a sentinel that wrote into the argv log through an environment variable would be a second
// channel a row could redirect (#284 review).
const sentinel = `#!/usr/bin/env bash
echo "sentinel: PATH manager invoked: ${0##*/}" >&2
exit 9
`
