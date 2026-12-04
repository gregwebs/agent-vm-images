// Package bypasses is the compile control's subject: the two expressions the issue reproduced,
// written the way a row wrote them while the fixture and the rows were one package. Neither
// compiles now, and TestCompileControl requires exactly that.
//
// It is a package rather than a pair of strings in the test so that the compiler is the judge:
// a comment that says "this cannot be written" is a claim, and a build that fails to fail is a
// boundary that has quietly become a rename.
package bypasses

import (
	"os"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshpreparelock/fixture"
)

// readRecord is the record read straight off the fixture's own field.
func readRecord(c *fixture.Case) []byte {
	raw, _ := os.ReadFile(c.envLog) // c.envLog: undefined
	return raw
}

// waitBesideTheCheck waits on the entry point's process without the validator.
func waitBesideTheCheck(t *testing.T, p *fixture.Entry) {
	st, _ := p.process.Wait(t) // p.process: undefined
	_ = st
}
