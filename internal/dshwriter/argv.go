package dshwriter

// The child argv this policy builds, in one place so each is a unit of its own: the
// suites drive the results end to end, and these functions are held to their exact
// spelling where a fixture asserts it (the resolver's argv, the manager's policy, the
// label helper's argv).

import (
	"path/filepath"
)

// resolverArgv runs the shared resolver as a child, the one owner of "which version
// does this selection name". No Go reimplementation: it keeps its shell callers until
// they port (#62–#65).
func resolverArgv(root, version string) []string {
	return []string{"bash", "-c", `. "$1"; resolve_npm_version ` + dshPackage + ` "$2"`, "_",
		filepath.Join(root, "script", "build", "npm-pin.sh"), version}
}

// labelArgv runs the shared label helper on a Dockerfile copy: one owner of "rewrite
// exactly one label fallback" until its last shell caller ports.
func labelArgv(root, dockerfile, version string) []string {
	return []string{"bash", "-c",
		`. "$1"; set_version_label "$2" dsh AGENT_VERSION_DSH "$3"`, "_",
		filepath.Join(root, "script", "build", "dockerfile-label.sh"), dockerfile, version}
}

// gateArgv is the focused consumer harness over the staged four inputs, never the
// tentative graph and never the committed source.
func gateArgv(root, baseImage, version, inputs string) []string {
	return []string{"bash", filepath.Join(root, "script", "test", "standard-node-consumers.sh"),
		baseImage, "--consumer", "dsh", "--version", version, "--inputs", inputs}
}

// stageArgv is one recipe-contract staging verb. It runs from the caller's directory
// with absolute paths, and it is a child because the guard authorized that directory
// rather than this binary.
func stageArgv(helper, action, project, stage, version string) []string {
	return []string{helper, "dsh-upgrade-stage", action, project, stage, version}
}

// stageProofArgv is a staging verb whose graph decision names the proof file.
func stageProofArgv(helper, action, project, stage, proof string, approved CallerPath) []string {
	argv := []string{helper, "dsh-upgrade-stage", action, project, stage, proof}
	if approved != "" {
		argv = append(argv, string(approved))
	}
	return argv
}
