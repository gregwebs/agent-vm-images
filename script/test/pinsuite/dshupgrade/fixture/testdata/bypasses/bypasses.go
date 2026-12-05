// Package bypasses is the compile control's subject: the three expressions #284 reproduced,
// written the way a row wrote them while the fixture and the rows were one package.
//
// It is not a package that builds on its own, and that is the point: TestCompileControl
// compiles this file *into the row package* (with `go build -overlay`), because that is the
// namespace the three expressions must fail in. Compiled anywhere else it would prove
// nothing -- a package of its own cannot see whether the row package still holds the types.
//
// It is a file rather than three strings in the test so that the compiler is the judge: a
// comment that says "this cannot be written" is a claim, and a build that fails to fail is a
// boundary that has quietly become a rename.
package dshupgrade

// forgedCaseFixture is the round-5 expression: a literal seeding a case root outside the
// suite. There is no such type here, and no such field.
func forgedCaseFixture() {
	_ = caseFixture{root: "/tmp/anywhere"}
}

// forgedCasePath is round 4's: a case path built by literal, carrying a climbing name.
func forgedCasePath() {
	_ = casePath{relative: "../outside"}
}

// forgedSuiteRoot is round 5's last: the suite root as a settable field.
func forgedSuiteRoot() {
	suite.root = "/"
}
