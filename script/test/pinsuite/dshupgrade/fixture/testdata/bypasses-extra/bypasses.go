// Package bypasses is the compile control's negative control: the same three expressions with one
// unrelated missing identifier. TestCompileControl builds it and requires the exact-diagnostics
// rule to reject it, so a future widening of the checker -- three substrings present, anything
// else ignored -- reddens instead of quietly accepting a fourth error.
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

// unrelatedMissingIdentifier is the fourth error: it must make the control fail.
var _ = unrelatedMissingIdentifier
