// Package fixturenames is the one authority for the names the dsh upgrade fixture
// answers under.
//
// It exists because two lists drifted apart: the fixture installed a set of names in
// a case's bin directory, and the suite's boundary control enumerated the same names
// by hand. Deleting a name from the suite's copy made the name unchecked and the
// control still passed, which is the defect this package removes. The fixture binary
// selects its persona from this registry, and the suite installs and checks what the
// registry declares.
package fixturenames

// Personas are the names whose calls the fixture answers: the manager seam's own
// name, npm, go, git, cp, rm, docker, python3, the two recorders, and the host shell.
var Personas = []string{
	"pnpm-fixture",
	"npm",
	"go",
	"git",
	"cp",
	"rm",
	"docker",
	"python3",
	"avm-pin",
	"recipe-build",
	// The host shell is answered as a persona so a call to it by name is an event: the
	// allowance cannot deny that name on a host where it is the interpreter (#333).
	"bash",
}

// Sentinels are the names that must never be the reviewed program: a PATH manager is
// never the reviewed one, so these record a violation and exit 9.
var Sentinels = []string{"pnpm", "npx"}

// All is every name a case's bin directory must answer with the fixture.
func All() []string {
	names := make([]string, 0, len(Personas)+len(Sentinels))
	names = append(names, Personas...)
	names = append(names, Sentinels...)
	return names
}
