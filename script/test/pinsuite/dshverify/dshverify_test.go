package dshverify

// The cases, in the order the shell suite ran them. Each subtest keeps the shell case's
// name, so the pull request's disposition table maps one row to one Go case. One case can
// be run on its own, but a filtered selection is not a gate: it needs
// AGENT_VM_DSH_VERIFY_ALLOW_PARTIAL_RUN=1, because the case floor is only measurable over
// the whole suite.
//
// Every case stages its own payload and drives the shipped entry point as a child: no
// case calls a gate function, so a case can only fail because the programs are wrong.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// TestGateIdentityAudit covers the exact version reports and the same-file PATH identity
// the gate proves before it measures anything else.
func TestGateIdentityAudit(t *testing.T) {
	// A same-version raw pnpm is not the reviewed launcher: the identity is the file.
	run(t, "raw-same-version-shadow", func(t *testing.T) {
		c := newCase(t, "raw-same-version-shadow")
		c.stage(t, "healthy")
		pnpm := filepath.Join(c.root, "bin", "pnpm")
		remove(t, pnpm)
		writePayloadFile(t, pnpm, "#!/bin/sh\necho "+fixturePnpm+"\n", 0o755)
		result := c.gate(t)
		requireNonZero(t, result, "a same-version raw pnpm must fail the identity audit")
		requireContains(t, result, "unexpected first PATH candidate")
		c.requireRecord(t, "pending")
	})

	// A same-version different file for dsh is not the installed command.
	run(t, "dsh-shadow", func(t *testing.T) {
		c := newCase(t, "dsh-shadow")
		c.stage(t, "healthy")
		shadow := filepath.Join(c.root, "shadow")
		mkdir(t, shadow)
		writePayloadFile(t, filepath.Join(shadow, "dsh"), "#!/bin/sh\necho "+fixtureDSH+"\n", 0o755)
		c.run.pathPrefix = shadow
		result := c.gate(t)
		requireNonZero(t, result, "a same-version dsh shadow must fail the identity audit")
		requireContains(t, result, "first PATH candidate")
		c.requireRecord(t, "pending")
	})

	// A symlink to the same file from another directory is the normal image layout.
	run(t, "samefile-symlink", func(t *testing.T) {
		c := newCase(t, "samefile-symlink")
		c.stage(t, "healthy")
		shadow := filepath.Join(c.root, "shadow")
		mkdir(t, shadow)
		target := filepath.Join(c.root, "prefix", "node_modules", "@deepseek-ai", "dsh", "lib", "bin.js")
		if err := os.Symlink(target, filepath.Join(shadow, "dsh")); err != nil {
			t.Fatalf("cannot link the shadow command: %v", err)
		}
		c.run.pathPrefix = shadow
		result := c.gate(t)
		if result.Status != 0 {
			t.Fatalf("a symlink chain to the same dsh file must pass\n%s", result.Report())
		}
		c.requireRecord(t, "installed")
	})
}

// TestGateRefusesMissingCommands covers hard sanity failures: soft mode cannot make a
// missing agent acceptable.
func TestGateRefusesMissingCommands(t *testing.T) {
	run(t, "missing-dsh", func(t *testing.T) {
		c := newCase(t, "missing-dsh")
		c.stagePrefix(t, "healthy")
		remove(t, filepath.Join(c.root, "bin", "dsh"))
		c.stagePnpm(t)
		c.stageCheckout(t)
		result := c.gate(t)
		requireNonZero(t, result, "a missing dsh must be a hard failure")
		requireContains(t, result, "dsh: MISSING")
		c.requireRecord(t, "pending")
	})

	run(t, "missing-dsh-soft", func(t *testing.T) {
		c := newCase(t, "missing-dsh-soft")
		c.stagePrefix(t, "healthy")
		remove(t, filepath.Join(c.root, "bin", "dsh"))
		c.stagePnpm(t)
		c.stageCheckout(t)
		c.run.env = map[string]string{"AGENT_INSTALL_SOFT_FAIL": "1"}
		result := c.gate(t)
		requireNonZero(t, result, "dsh is never soft-failable")
		requireContains(t, result, "dsh: MISSING")
		c.requireRecord(t, "pending")
	})

	run(t, "missing-pnpm", func(t *testing.T) {
		c := newCase(t, "missing-pnpm")
		c.stagePrefix(t, "healthy")
		c.stagePnpm(t)
		c.stageCheckout(t)
		for _, name := range []string{"pnpm", "pnx", "pnpx"} {
			remove(t, filepath.Join(c.root, "bin", name))
		}
		result := c.gate(t)
		requireNonZero(t, result, "a missing pnpm must be a hard failure")
		requireContains(t, result, "pnpm: MISSING")
		c.requireRecord(t, "pending")
	})
}

// TestGateVersionReports covers the old-Node trap and the exact report mapping: the
// version string is the assertion, never the exit status alone.
func TestGateVersionReports(t *testing.T) {
	// Exit 0 with no output. dsh dispatches on import.meta.main, which Node only
	// defines from 22.19, so an older Node makes its CLI a silent zero.
	run(t, "empty-version", func(t *testing.T) {
		c := newCase(t, "empty-version")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"DSH_FIXTURE_BEHAVIOUR": "empty"}
		result := c.gate(t)
		requireNonZero(t, result, "an empty --version must be a hard failure")
		requireContains(t, result, "empty --version output")
		c.requireRecord(t, "pending")
	})

	run(t, "empty-version-soft", func(t *testing.T) {
		c := newCase(t, "empty-version-soft")
		c.stage(t, "healthy")
		c.run.env = map[string]string{
			"DSH_FIXTURE_BEHAVIOUR":   "empty",
			"AGENT_INSTALL_SOFT_FAIL": "1",
		}
		result := c.gate(t)
		requireNonZero(t, result, "an empty --version must fail even under soft-fail")
		c.requireRecord(t, "pending")
	})

	run(t, "wrong-dsh", func(t *testing.T) {
		c := newCase(t, "wrong-dsh")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"DSH_FIXTURE_VERSION": "9.9.9"}
		result := c.gate(t)
		requireNonZero(t, result, "a dsh version differing from the pin must fail")
		requireContains(t, result, "installed 9.9.9 but the manifest pins "+fixtureDSH)
		c.requireRecord(t, "pending")
	})

	run(t, "wrong-pnpm", func(t *testing.T) {
		c := newCase(t, "wrong-pnpm")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"PNPM_FIXTURE_VERSION": "9.9.9"}
		result := c.gate(t)
		requireNonZero(t, result, "a pnpm version differing from the base pin must fail")
		requireContains(t, result, "installed 9.9.9 but the base pin is "+fixturePnpm)
		c.requireRecord(t, "pending")
	})

	// The status is checked before the report is parsed.
	run(t, "nonzero-after-print", func(t *testing.T) {
		c := newCase(t, "nonzero-after-print")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"DSH_FIXTURE_BEHAVIOUR": "print-then-fail"}
		result := c.gate(t)
		requireNonZero(t, result, "printing the pin then exiting nonzero must fail")
		requireContains(t, result, "--version exited 1")
		c.requireRecord(t, "pending")
	})

	run(t, "extra-line", func(t *testing.T) {
		c := newCase(t, "extra-line")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"DSH_FIXTURE_BEHAVIOUR": "extra-line"}
		result := c.gate(t)
		requireNonZero(t, result, "extra --version output must fail")
		requireContains(t, result, "unexpected --version output")
		c.requireRecord(t, "pending")
	})
}

// TestGateSuppliedSlots covers the layer's requested versions: a slot that disagrees
// with the effective selection would verify the wrong thing.
func TestGateSuppliedSlots(t *testing.T) {
	run(t, "supplied-mismatch", func(t *testing.T) {
		c := newCase(t, "supplied-mismatch")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"AGENT_VM_VERSION_DSH": "9.9.9"}
		result := c.gate(t)
		requireNonZero(t, result, "a supplied dsh slot disagreeing with the manifest must fail")
		requireContains(t, result, "layer asked for 9.9.9 but the manifest pins "+fixtureDSH)
		c.requireNoStatusRecord(t, "a supplied dsh slot mismatch")
	})

	run(t, "supplied-pnpm-mismatch", func(t *testing.T) {
		c := newCase(t, "supplied-pnpm-mismatch")
		c.stage(t, "healthy")
		c.run.env = map[string]string{"AGENT_VM_VERSION_PNPM": "11.6.0"}
		result := c.gate(t)
		requireNonZero(t, result, "a supplied pnpm slot disagreeing with the base pin must fail")
		requireContains(t, result, "layer asked for 11.6.0 but the base pin is "+fixturePnpm)
		c.requireNoStatusRecord(t, "a supplied pnpm slot mismatch")
	})

	run(t, "package-manager-mismatch", func(t *testing.T) {
		c := newCase(t, "package-manager-mismatch")
		c.stagePrefix(t, "healthy")
		mutatePackageManager(t, filepath.Join(c.root, "prefix", "package.json"))
		c.stagePnpm(t)
		c.stageCheckout(t)
		result := c.gate(t)
		requireNonZero(t, result, "a manifest packageManager disagreeing with the base pin must fail")
		requireContains(t, result, "disagrees with base pin")
		c.requireNoStatusRecord(t, "a manifest packageManager disagreement")
	})
}

// TestGateRuntimeOverridePrecedence covers the gate's first statement: a Node preload or an
// injected module path is refused before the build-helper checks, the project module's guard and
// the payload checks, because a preloaded module could patch what every later check reports. The
// premise is the same source directory's answer without the injection -- the missing helper the
// gate would otherwise name -- so the row cannot pass on a gate that refused the environment after
// doing something else. That matters here because the project module's guard behind this boundary
// refuses the same three names with the same message, and no status record may be published either
// way.
func TestGateRuntimeOverridePrecedence(t *testing.T) {
	run(t, "runtime-override-precedence", func(t *testing.T) {
		c := newCase(t, "runtime-override-precedence")
		c.stage(t, "healthy")
		remove(t, filepath.Join(c.sourceDir, "check-runtime.mjs"))
		result := c.gate(t)
		requireNonZero(t, result, "the premise: this source directory has no layout checker")
		requireContains(t, result, "dsh: build helper is missing at "+filepath.Join(c.sourceDir, "check-runtime.mjs"))
		c.requireNoStatusRecord(t, "a failed premise")

		c.run.env = map[string]string{"NODE_OPTIONS": "--require=/tmp/inject.js"}
		result = c.gate(t)
		result.RequireStatus(t, 1)
		requireContains(t, result, "dsh: unsupported manager runtime override: NODE_OPTIONS")
		if strings.Contains(result.Stdout+result.Stderr, "build helper is missing") {
			t.Fatalf("the helper check must not answer a hostile environment\n%s", result.Report())
		}
		c.requireNoStatusRecord(t, "a refused environment")
	})
}

// TestGatePackagingInvariants covers the reviewed payload's own shape: the bin mapping, the
// absence of a second package manager, and the sandbox link layout.
// TestGatePackagingInvariants covers the packaging facts the native layout check owns.
func TestGatePackagingInvariants(t *testing.T) {
	run(t, "wrong-bin-mapping", func(t *testing.T) {
		c := newCase(t, "wrong-bin-mapping")
		c.stage(t, "bin-wrong")
		result := c.gate(t)
		requireNonZero(t, result, "a wrong bin mapping must fail the layout check")
		requireContains(t, result, "bin layout")
		c.requireRecord(t, "pending")
	})

	run(t, "private-pnpm", func(t *testing.T) {
		c := newCase(t, "private-pnpm")
		c.stage(t, "private-pnpm")
		result := c.gate(t)
		requireNonZero(t, result, "a private pnpm payload must fail")
		requireContains(t, result, "second package manager")
		c.requireRecord(t, "pending")
	})

	run(t, "escaping-sandbox", func(t *testing.T) {
		c := newCase(t, "escaping-sandbox")
		c.stage(t, "escaping-sandbox")
		result := c.gate(t)
		requireNonZero(t, result, "a sandbox resolving outside the prefix must fail")
		requireContains(t, result, "escapes the installed prefix")
		c.requireRecord(t, "pending")
	})
}

// TestGateHappyPath is the success shape: the record, the report and the caller's HOME.
func TestGateHappyPath(t *testing.T) {
	run(t, "happy", func(t *testing.T) {
		c := newCase(t, "happy")
		c.stage(t, "healthy")
		result := c.gate(t)
		if result.Status != 0 {
			t.Fatalf("the happy path must succeed\n%s", result.Report())
		}
		requireContains(t, result, "dsh: "+fixtureDSH+" (pnpm "+fixturePnpm+")")
		requireContains(t, result, "tool-access: ok")
		c.requireRecord(t, "installed")
		marker := string(harness.ReadFile(t, filepath.Join(c.root, "caller-home", "marker")))
		if strings.TrimSpace(marker) != "caller marker" {
			t.Fatalf("the caller HOME marker changed: %q", marker)
		}
	})

	// The happy path leaves no scratch, listener or process behind, and a rerun says the
	// same thing.
	run(t, "idempotent", func(t *testing.T) {
		c := newCase(t, "idempotent")
		c.stage(t, "healthy")
		first := c.gate(t)
		if first.Status != 0 {
			t.Fatalf("the first run must succeed\n%s", first.Report())
		}
		second := c.gate(t)
		if second.Status != 0 {
			t.Fatalf("the second run must succeed\n%s", second.Report())
		}
		c.requireRecord(t, "installed")
		entries, err := os.ReadDir(c.root)
		if err != nil {
			t.Fatalf("cannot read the case root: %v", err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "dsh-") {
				t.Fatalf("a scratch directory leaked: %s", entry.Name())
			}
		}
		requireEmpty(t, filepath.Join(c.root, "home", "scratch"), "a runtime scratch directory leaked")
	})
}

// TestGateContractDirectory covers the executed helpers: they come from the authorized
// directory, never from a fixed build mount.
func TestGateContractDirectory(t *testing.T) {
	// With AGENT_VM_CONTRACT_DIR unset the gate resolves the directory the guard
	// authorized -- this case's own copy -- instead of a fixed mount.
	run(t, "contract-unset", func(t *testing.T) {
		c := newCase(t, "contract-unset")
		c.stage(t, "healthy")
		c.run.contractUnset = true
		result := c.gate(t)
		if result.Status != 0 {
			t.Fatalf("an unset contract directory must resolve to the authorized copy\n%s", result.Report())
		}
		requireContains(t, result, "tool-access: ok")
		c.requireRecord(t, "installed")
	})

	// A host checkout authorizes a source-only contract directory, which holds no
	// binary: exec would fail with 127 and no reason, so the gate must name the missing
	// helper and keep its own status.
	run(t, "contract-source-only", func(t *testing.T) {
		c := newCase(t, "contract-source-only")
		c.stage(t, "healthy")
		remove(t, filepath.Join(c.contract, "recipe-contract"))
		c.run.contractUnset = true
		result := c.gate(t)
		result.RequireStatus(t, 1)
		requireContains(t, result, "no executable recipe-contract")
		requireContains(t, result, c.contract)
		c.requireNoStatusRecord(t, "a source-only contract directory")
	})

	// /tmp/recipe-contract is a build mount, not a directory this gate may execute from:
	// the shared project module names it as the production contract directory and no flag
	// moves it, so this case occupies the real path and runs unconditionally. An occupied
	// path -- a real mount, a concurrent build -- is red rather than skipped, because a
	// decoy that quietly stops running is a gate that stops proving it never executes a
	// helper from there.
	run(t, "contract-decoy", func(t *testing.T) {
		const decoy = "/tmp/recipe-contract"
		if _, err := os.Lstat(decoy); err == nil {
			t.Fatalf("%s is occupied (a build mount, image build or concurrent suite is using it), so this case cannot create its decoy; free the path and rerun", decoy)
		}
		c := newCase(t, "contract-decoy")
		c.stage(t, "healthy")
		if err := os.Mkdir(decoy, 0o755); err != nil {
			t.Fatalf("cannot create the decoy: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(decoy) })
		executed := filepath.Join(c.root, "contract-decoy-executed")
		for _, helper := range []string{"run-report.sh", "recipe-contract"} {
			writePayloadFile(t, filepath.Join(decoy, helper),
				"#!/bin/sh\nprintf executed >"+executed+"\n", 0o755)
		}
		c.run.contractUnset = true
		result := c.gate(t)
		if _, err := os.Lstat(executed); err == nil {
			t.Fatalf("the gate executed a helper from the fixed build-mount path")
		}
		if result.Status != 0 {
			t.Fatalf("a decoy contract must not change the outcome\n%s", result.Report())
		}
		c.requireRecord(t, "installed")
	})
}

// TestGateStaleRecord covers the record reset: a rerun that fails must not leave the
// previous image's `installed` behind.
func TestGateStaleRecord(t *testing.T) {
	run(t, "stale-installed", func(t *testing.T) {
		c := newCase(t, "stale-installed")
		c.stage(t, "missing-sandbox")
		harness.WriteFile(t, filepath.Join(c.statusDir, "dsh"), []byte("installed\n"))
		result := c.gate(t)
		requireNonZero(t, result, "a missing sandbox must fail")
		c.requireRecord(t, "pending")
	})
}

// TestGateSoftMode covers soft-mode invariance: a partial agent is a broken image.
func TestGateSoftMode(t *testing.T) {
	for _, soft := range []struct {
		name  string
		value string
	}{
		{"soft-unset", ""},
		{"soft-1", "1"},
		{"soft-0", "0"},
	} {
		run(t, soft.name, func(t *testing.T) {
			c := newCase(t, soft.name)
			c.stage(t, "missing-sandbox")
			c.run.env = map[string]string{"AGENT_INSTALL_SOFT_FAIL": soft.value}
			result := c.gate(t)
			requireNonZero(t, result, "soft mode "+soft.value+" must not change a hard runtime failure")
			c.requireRecord(t, "pending")
		})
	}
}

// runtimeProbeModes are the payload faults the native runtime probes must reject, each
// in isolation: one broken runtime capability is enough to make the image unusable.
var runtimeProbeModes = []string{
	"missing-sandbox", "missing-node-pty", "missing-koffi", "missing-pi-ai", "genai-missing",
	"genai-wrong-export", "pty-no-marker", "pty-exit-nonzero", "koffi-wrong-pid",
	"protobuf-bad-roundtrip", "subprocess-empty-output", "subprocess-nonzero", "subprocess-wrong-cordis",
}

// TestRuntimeProbeRows covers each runtime probe failing on its own.
func TestRuntimeProbeRows(t *testing.T) {
	for _, mode := range runtimeProbeModes {
		run(t, "probe-"+mode, func(t *testing.T) {
			c := newCase(t, "probe-"+mode)
			c.stage(t, mode)
			result := c.gate(t)
			requireNonZero(t, result, "probe fixture "+mode+" must fail the gate")
			c.requireRecord(t, "pending")
		})
	}
}

// runCases is the executed web-row set, written out rather than inferred from the loop
// above it: this slice keeps the count unchanged, so losing or adding a row has to be an
// edit here too, and webRowSet is the same set spelled as the assertion compares it.
var runCases = []string{"hmr-error", "sandbox-error", "early-exit", "bare-200", "wrong-body"}

// webRowSet is runCases as one string, because the assertion is about the set and its
// order.
const webRowSet = "hmr-error sandbox-error early-exit bare-200 wrong-body"

// TestWebStartupFailures covers a web startup failure blocking `installed` even when the
// version reports are exact.
func TestWebStartupFailures(t *testing.T) {
	rows := make([]string, 0, len(runCases))
	for _, webCase := range runCases {
		run(t, "web-"+webCase, func(t *testing.T) {
			c := newCase(t, "web-"+webCase)
			c.stage(t, "healthy")
			c.run.webCase = webCase
			result := c.gate(t)
			requireNonZero(t, result, "web fixture "+webCase+" must fail the gate")
			c.requireRecord(t, "pending")
			// The row proves its own channel: the case travelled as a flag, not as an
			// inherited variable, so the child's recorded environment holds it.
			record := c.childEnvRecord(t)
			if !hasEnvEntry(record, "DSH_WEB_FIXTURE_CASE="+webCase) {
				t.Fatalf("web fixture %s must reach the probe as a flag; the child recorded:\n%s", webCase, record)
			}
			rows = append(rows, webCase)
		})
	}
	// This parent's job is only that all of its own rows ran, which is per-invocation: a
	// global set would break `-count=2` (the second iteration would see ten names), and a
	// `-run` of one row legitimately selects one. The floor is what catches a row deleted
	// from the suite.
	if !suite.partial {
		if executed := strings.Join(rows, " "); executed != webRowSet {
			t.Fatalf("web rows executed were %q; the required set is %q", executed, webRowSet)
		}
	}
}

// TestWebEnvironmentIsAFlag is the contract #264 established: the flag is the only
// channel, so the child environment is exactly what the caller named.
func TestWebEnvironmentIsAFlag(t *testing.T) {
	run(t, "web-absent-fixture-environment", func(t *testing.T) {
		c := newCase(t, "web-absent-fixture-environment")
		c.stage(t, "healthy")
		// A failing case, so a gate that forwarded the variable could not pass by accident.
		c.run.webCase = ""
		c.run.strayWebCase = "sandbox-error"
		result := c.gate(t)
		if result.Status != 0 {
			t.Fatalf("a stray fixture variable must not change the outcome\n%s", result.Report())
		}
		record := c.childEnvRecord(t)
		if !hasEnvName(record, "DSH_WEB_FIXTURE_SCRIPT") {
			t.Fatalf("the fixture recorded no child environment, so the absence check proves nothing")
		}
		if hasEnvName(record, "DSH_WEB_FIXTURE_CASE") {
			t.Fatalf("the gate forwarded a fixture variable from its own environment:\n%s", record)
		}
		c.requireRecord(t, "installed")
	})
}

// TestEntryPointPrecedence covers the entry point's own values winning over the caller's:
// its flags come last, so a caller word can add the fixture seam and can never redirect
// the payload, the command or the status record.
func TestEntryPointPrecedence(t *testing.T) {
	run(t, "entry-point-precedence", func(t *testing.T) {
		c := newCase(t, "entry-point-precedence")
		c.stage(t, "healthy")
		c.run.webCase = ""
		c.run.callerWords = []string{
			"--source", "/nonexistent", "--contract", "/nonexistent", "--prefix", "/nonexistent",
			"--command", "/nonexistent", "--status-dir", "/nonexistent",
			"--fixture-child-env", "DSH_WEB_FIXTURE_CASE=valid",
		}
		result := c.gate(t)
		if result.Status != 0 {
			t.Fatalf("the entry point's own values must win\n%s", result.Report())
		}
		c.requireRecord(t, "installed")
		if record := c.childEnvRecord(t); !hasEnvEntry(record, "DSH_WEB_FIXTURE_CASE=valid") {
			t.Fatalf("a caller's fixture entry must still reach the probe:\n%s", record)
		}
	})
}

// TestEntryPointRefusesHelp covers the rule that a gate cannot reach zero without
// verifying: help and version words are refused at 2, before the helper is resolved.
func TestEntryPointRefusesHelp(t *testing.T) {
	for _, word := range []string{"--help", "-h", "--version"} {
		run(t, "entry-point-word"+word, func(t *testing.T) {
			c := newCase(t, "entry-point-word"+word)
			c.stage(t, "healthy")
			c.run.bare = true
			c.run.callerWords = []string{word}
			result := c.gate(t)
			result.RequireStatus(t, 2)
			requireContains(t, result, "verify-dsh.sh: usage:")
			c.requireNoStatusRecord(t, word)
		})
	}

	// The combination the flag parser would answer first: a fixture seam and help in one
	// invocation. Nothing may verify here, and no zero may be reported.
	run(t, "entry-point-help-with-seam", func(t *testing.T) {
		c := newCase(t, "entry-point-help-with-seam")
		c.stage(t, "healthy")
		c.run.callerWords = []string{"--fixture-child-env", "DSH_WEB_FIXTURE_CASE=valid", "--help"}
		result := c.gate(t)
		result.RequireStatus(t, 2)
		c.requireNoStatusRecord(t, "a help word with a fixture seam")
	})

	// `-- --help` is the declared divergence: the entry point matches the word wherever
	// it appears, while the helper's parser reads it as a positional word and refuses it
	// for that reason. Both are 2, so each side is asserted by its own diagnostic, and
	// the entry point side also proves the helper was never resolved.
	run(t, "entry-point-double-dash-help", func(t *testing.T) {
		c := newCase(t, "entry-point-double-dash-help")
		source := filepath.Join(c.root, "source")
		mkdir(t, source)
		// A source that records that it ran: reaching it is visible, and a gate that ran
		// the helper anyway still closes cleanly.
		writePayloadFile(t, filepath.Join(source, "project.py"),
			"import pathlib, sys\n"+
				"pathlib.Path('"+filepath.Join(c.root, "project-ran")+"').write_text(\"ran\")\n"+
				"if sys.argv[1] == \"contract-dir\":\n"+
				"    print('"+filepath.Join(contractContext(t), "out")+"')\n"+
				"sys.exit(0)\n", 0o644)
		c.sourceDir = source
		c.run.bare = true
		c.run.callerWords = []string{"--", "--help"}
		result := c.gate(t)
		result.RequireStatus(t, 2)
		requireContains(t, result, "verify-dsh.sh: usage:")
		if _, err := os.Lstat(filepath.Join(c.root, "project-ran")); err == nil {
			t.Fatalf("the entry point resolved the helper before refusing a help word")
		}

		// The helper's own answer to the same argv: its synopsis and a positional
		// argument error, at 2, and never the entry point's line.
		helper := harness.Run(t, harness.Spec{
			Argv: []string{
				filepath.Join(contractContext(t), "out", "recipe-contract"), "dsh-verify",
				"--source", "/s", "--contract", "/c", "--prefix", "/p", "--command", "/x",
				"--status-dir", c.statusDir, "--", "--help",
			},
			Dir:   c.repo,
			Clean: true,
			Env:   map[string]string{"PATH": suite.prerequisites + ":/usr/bin:/bin"},
		})
		helper.RequireStatus(t, 2)
		requireContains(t, helper, "Usage: recipe-contract dsh-verify --source DIR")
		requireContains(t, helper, "too many positional arguments at '--help'")
		if strings.Contains(helper.Stdout+helper.Stderr, "verify-dsh.sh: usage:") {
			t.Fatalf("the helper-side refusal must be its own line, not the entry point usage\n%s", helper.Report())
		}
	})
}

// TestAdapterRefusesUnusableSeam covers the one value grammar: the parser owns presence,
// and the package owns the NAME=VALUE rule, so every unusable shape is usage (2) with
// nothing measured.
func TestAdapterRefusesUnusableSeam(t *testing.T) {
	for _, occurrence := range []string{
		"--fixture-child-env", "--fixture-child-env=", "-fixture-child-env=", "---fixture-child-env=",
	} {
		run(t, "adapter-occurrence"+occurrence, func(t *testing.T) {
			c := newCase(t, "adapter-occurrence"+occurrence)
			c.stage(t, "healthy")
			c.run.callerWords = []string{occurrence}
			result := c.gate(t)
			result.RequireStatus(t, 2)
			requireContains(t, result, "fixture-child-env")
			c.requireNoStatusRecord(t, occurrence)
		})
	}
	for _, value := range []string{"", "NOT_AN_ASSIGNMENT", "=value"} {
		run(t, "adapter-value"+sanitise(value), func(t *testing.T) {
			c := newCase(t, "adapter-value"+sanitise(value))
			c.stage(t, "healthy")
			c.run.callerWords = []string{"--fixture-child-env", value}
			result := c.gate(t)
			result.RequireStatus(t, 2)
			requireContains(t, result, "takes NAME=VALUE")
			c.requireNoStatusRecord(t, "the fixture seam value ["+value+"]")
		})
	}
}

// TestProbeRows is the bounded web driver itself, invoked directly: the shapes it must
// accept, the shapes it must refuse and the teardown it must prove.
func TestProbeRows(t *testing.T) {
	run(t, "probe-valid", func(t *testing.T) {
		c := newCase(t, "probe-valid")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "valid", readiness: "10"})
		if result.Status != 0 {
			t.Fatalf("the web driver must accept a valid server\n%s", result.Report())
		}
		requireContains(t, result, `"status": 200`)
		requireContains(t, result, `"redirects": 1`)
		requireContains(t, result, `"portReleased": true`)
		if strings.Contains(result.Stdout, "token=") {
			t.Fatalf("the driver must never print the session token\n%s", result.Report())
		}
	})

	run(t, "probe-exec-temp", func(t *testing.T) {
		c := newCase(t, "probe-exec-temp")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "exec-temp", readiness: "10"})
		if result.Status != 0 {
			t.Fatalf("private exec TMPDIR failed\n%s", result.Report())
		}
		recorded := string(harness.ReadFile(t, filepath.Join(c.root, "exec-temp-path")))
		if recorded == "" {
			t.Fatalf("the child did not inspect private temp")
		}
		if _, err := os.Lstat(recorded); err == nil {
			t.Fatalf("private exec TMPDIR leaked: %s", recorded)
		}
		requireContains(t, result, `"execTmpRemoved": true`)
	})

	run(t, "probe-early-exit", func(t *testing.T) {
		c := newCase(t, "probe-early-exit")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "early-exit", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "web exited before readiness")
	})

	run(t, "probe-hmr-error", func(t *testing.T) {
		c := newCase(t, "probe-hmr-error")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "hmr-error", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "Cordis HMR service")
	})

	run(t, "probe-sandbox-error", func(t *testing.T) {
		// #194: on a loaded Linux host this row has intermittently failed with an EPERM
		// resolving the sandbox package. It stays a named case rather than a skip: a
		// skipped readiness failure is indistinguishable from a gate that passed.
		c := newCase(t, "probe-sandbox-error")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "sandbox-error", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "dsh-sandbox-local")
	})

	run(t, "probe-delayed-valid", func(t *testing.T) {
		c := newCase(t, "probe-delayed-valid")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "delayed-valid", readiness: "10", delay: "0.4"})
		if result.Status != 0 {
			t.Fatalf("a delayed valid server must still be ready\n%s", result.Report())
		}
	})

	run(t, "probe-wrong-body", func(t *testing.T) {
		c := newCase(t, "probe-wrong-body")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "wrong-body", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "not the shipped dsh frontend")
	})

	run(t, "probe-wrong-status", func(t *testing.T) {
		c := newCase(t, "probe-wrong-status")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "wrong-status", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "HTTP 500")
	})

	run(t, "probe-bare-200", func(t *testing.T) {
		c := newCase(t, "probe-bare-200")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "bare-200", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "HTTP 404")
	})

	run(t, "probe-changed-origin", func(t *testing.T) {
		c := newCase(t, "probe-changed-origin")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "changed-origin", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "left the probed origin")
	})

	run(t, "probe-double-redirect", func(t *testing.T) {
		c := newCase(t, "probe-double-redirect")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "double-redirect", readiness: "10"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "HTTP 302")
	})

	run(t, "probe-hang", func(t *testing.T) {
		c := newCase(t, "probe-hang")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "hang", readiness: "0.5", escalation: "0.3"})
		result.RequireStatus(t, 1)
		requireContains(t, result, "readiness deadline")
	})

	run(t, "probe-ignore-term", func(t *testing.T) {
		c := newCase(t, "probe-ignore-term")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "ignore-term", readiness: "10", escalation: "0.3"})
		if result.Status != 0 {
			t.Fatalf("an ignored TERM must still be escalated and cleaned\n%s", result.Report())
		}
		requireContains(t, result, "SIGKILL")
		requireContains(t, result, `"survivors": 0`)
	})

	run(t, "probe-descendant", func(t *testing.T) {
		c := newCase(t, "probe-descendant")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "descendant", readiness: "10", escalation: "0.5"})
		if result.Status != 0 {
			t.Fatalf("a same-group descendant must be cleaned with the group\n%s", result.Report())
		}
		requireContains(t, result, `"portReleased": true`)
	})

	run(t, "probe-escaping-descendant", func(t *testing.T) {
		c := newCase(t, "probe-escaping-descendant")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "escaping-descendant", readiness: "10", escalation: "0.5", requests: true})
		result.RequireStatus(t, 1)
		// Two refusals name a survivor holding the reserved port; which one depends on
		// whether the kernel tables still show the socket (#194's intermittent EPERM).
		output := result.Stdout + result.Stderr
		// Which one fired is part of the measurement, so the log has to say it and the
		// refusal has to name this run's own port -- the one the fixture bound, recorded
		// when it served the frontend -- rather than a port from some earlier attempt.
		port := c.readyPort(t)
		t.Logf("probe diagnostic: %s", strings.TrimSpace(output))
		switch {
		case strings.Contains(output, "reserved port "+port+" still has a listener after cleanup"):
		case strings.Contains(output, "is not owned by the probed process group"):
		default:
			t.Fatalf("a survivor holding the reserved port %s must fail cleanup with a refusal naming it\n%s", port, result.Report())
		}
		// This capture is the probe's own two streams, and nothing in that tree runs git:
		// the driver starts the fixture command (startWeb), the command spawns this suite's
		// web fixture, and the fixture has no git route. So no diagnostic here can be git's
		// own stderr, and a `upload-pack`/`not our ref` line in it would be a git child that
		// escaped containment -- the opposite of what this case asserts.
		//
		// The line reported from `contracts / fast` on PR #285 (issue #286) was measured
		// to come from elsewhere in the same job log: `layer-changes`'s self-test row "an
		// unavailable comparison commit fails closed" (script/ci/layer-changes.py, the
		// `'f' * 40` commit) runs one bounded `git fetch` that must fail, and prints git's
		// stderr unreflowed under its own `layer-changes:` line 27 minutes after this case
		// passed in that run. It is that suite's fixture, not this fixture's output.
		for _, git := range []string{"upload-pack", "not our ref"} {
			if strings.Contains(output, git) {
				t.Fatalf("the probe's output carries git's own stderr (%q), which means a git client ran inside the probed tree\n%s", git, result.Report())
			}
		}
		// The other direction is measured, not argued: the fixture records every request it
		// answered, so a git client that did reach this server would be in the record as
		// `info/refs?service=git-upload-pack`.
		requests := c.requestRecordContents(t)
		if !strings.Contains(requests, "/?token=") {
			t.Fatalf("the fixture recorded no readiness request, so this record cannot say what reached it:\n%s", requests)
		}
		for _, route := range []string{"git-upload-pack", "info/refs", "/objects/"} {
			if strings.Contains(requests, route) {
				t.Fatalf("a git client reached the fixture: its request record carries %q\n%s", route, requests)
			}
		}
		// The case's own cleanup ends the survivor, so nothing outlives this run.
		killLeaked(filepath.Join(c.root, "leak.pid"))
	})

	run(t, "probe-interrupt", func(t *testing.T) {
		c := newCase(t, "probe-interrupt")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{
			webCase: "hang", readiness: "10",
			interrupt: &interruptRow{signal: syscall.SIGINT, after: 500 * time.Millisecond},
		})
		result.RequireStatus(t, 130)
		requireEmpty(t, filepath.Join(c.root, "home", "scratch"), "an interrupted probe leaked scratch")
	})

	// A signal that lands while the group is being emptied is an interruption too: the
	// child survives TERM, so the driver sits in its escalation. Without the poll it would
	// finish the escalation and report the run as a pass.
	//
	// This row must first show that teardown started, or it proves nothing: it waits for
	// the readiness response the fixture served and for teardown's own TERM to arrive, and
	// it requires the TERM-surviving child to still be running at that moment. Only then
	// does it signal the driver. A sleep would report the same 143 for a driver interrupted
	// during startup.
	run(t, "probe-interrupt-teardown", func(t *testing.T) {
		c := newCase(t, "probe-interrupt-teardown")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{
			webCase: "ignore-term", readiness: "10", escalation: "5",
			interrupt: &interruptRow{
				signal: syscall.SIGTERM,
				waitOn: []string{c.readyRecord(), c.termRecord()},
				alive:  c.pidRecord(),
			},
		})
		result.RequireStatus(t, 143)
		requireEmpty(t, filepath.Join(c.root, "home", "scratch"), "an interrupted teardown leaked scratch")
	})

	run(t, "probe-temp-escape", func(t *testing.T) {
		c := newCase(t, "probe-temp-escape")
		c.stagePrefix(t, "healthy")
		result := c.probe(t, probeRow{webCase: "valid", readiness: "10", execTmp: suite.tmp})
		result.RequireStatus(t, 1)
	})
}

// TestEntryPointSourceShape holds the entry point to the two things no behaviour can
// show from outside: the production defaults, and the authorized contract directory it
// executes from. The shell suite asserted these as bare greps at the end of its run.
func TestEntryPointSourceShape(t *testing.T) {
	runCase(t, func(t *testing.T) {
		source := string(harness.ReadFile(t, filepath.Join(harness.Repository(t), "images", "tools", "dsh", "verify-dsh.sh")))
		for _, required := range []string{
			"AGENT_VM_DSH_PREFIX:-/opt/agent-vm/dsh}",
			"AGENT_VM_INSTALL_STATUS_DIR:-/opt/agent-vm/install-status}",
			"AGENT_VM_DSH_COMMAND:-/usr/local/bin/dsh}",
			`contract-dir "$PREFIX"`,
		} {
			if !strings.Contains(source, required) {
				t.Fatalf("the gate no longer carries %q", required)
			}
		}
		if strings.Contains(source, "/tmp/recipe-contract") {
			t.Fatalf("the gate names the build-mount contract path")
		}
	})
}

// failureControl marks the process this control re-executes the package as.
const failureControl = "DSHVERIFY_FAILURE_CONTROL"

// TestMarkerWaitLeavesNoDriver is the harness's own control for the interruption rows: a
// marker wait that fails must fail for its own reason and leave neither the driver it was
// watching nor the child that driver started.
//
// The failure has to happen in another process -- a case that failed here would end this
// one -- so this test re-executes the package with the control variable set. That child
// starts a driver whose readiness never completes, waits for a marker that never appears
// and fails there; this process then asserts the child failed for that reason and that
// nothing the child started is still running.
func TestMarkerWaitLeavesNoDriver(t *testing.T) {
	runCase(t, func(t *testing.T) {
		if os.Getenv(failureControl) == "1" {
			controlFailsForItsOwnReason(t)
			return
		}
		work := harness.TempDir(t, "dsh-verify-control.")
		command := exec.Command(os.Args[0], "-test.run=^TestMarkerWaitLeavesNoDriver$", "-test.v")
		command.Env = append(os.Environ(),
			failureControl+"=1",
			partialRunAcknowledgement+"=1",
			"TMPDIR="+work,
		)
		output, err := command.CombinedOutput()
		if err == nil {
			t.Fatalf("the control's own case must fail, and it passed\n%s", output)
		}
		// The child prints a line only after it has watched a driver and the fixture that
		// driver starts: without that, a child that failed before starting either would give a
		// green scan of an empty stage, which is the hole this control exists to close.
		if !strings.Contains(string(output), "control: driver ") {
			t.Fatalf("the control failed before it started a driver, so it proves nothing about orphans\n%s", output)
		}
		if !strings.Contains(string(output), "never appeared") {
			t.Fatalf("the control must fail on the marker it waits for, not on something else\n%s", output)
		}
		// Two things a stopped case could leave behind: the driver, whose argv names the
		// scratch root under this temp tree, and the web fixture, which is a binary this
		// repository compiled and whose argv cannot name the tree.
		requireNoProcess(t, work, "the driver outlived the case that failed while it ran")
		requireNoProcess(t, webFixtureBinary(t), "the web fixture outlived the driver that started it")
	})
}

// controlFailsForItsOwnReason is the child half of the control. It starts a driver that
// never becomes ready, waits for the web fixture that driver starts to record its own pid,
// and only then fails a marker wait -- so the failure happens with a driver and a child of
// that driver alive.
//
// It also starts one child that does not exit on its own: the cleanup's escalation is the
// only thing that ends it, so a case that stops without one leaves it running for the
// parent's scan every time, not once in six.
func controlFailsForItsOwnReason(t *testing.T) {
	c := newCase(t, "marker-wait-control")
	c.stagePrefix(t, "healthy")
	stub := harness.Start(t, harness.Spec{Argv: []string{webFixtureBinary(t), "--sleep"}})
	process := c.startProbe(t, probeRow{webCase: "hang", readiness: "10"})
	waitForMarkerWithin(t, process, c.pidRecord(), 5*time.Second)
	fixture := strings.TrimSpace(string(harness.ReadFile(t, c.pidRecord())))
	fmt.Printf("control: driver %d, fixture %s, stub %d started; failing the marker wait now\n",
		process.Pid(), fixture, stub.Pid())
	waitForMarkerWithin(t, process, c.readyRecord(), 500*time.Millisecond)
}

// requireNoProcess asserts no command line mentions marker, at this instant and without
// waiting. Waiting would be the wrong test: a child the harness failed to end can die a
// moment later because its case's directories are gone, so a poll would report clean for
// exactly the leak this control exists to catch. The harness's cleanup ends the child
// before the case's own cleanup removes anything, so with the cleanup in place there is
// nothing to wait for.
func requireNoProcess(t *testing.T, marker, why string) {
	t.Helper()
	leftovers, err := processesMentioning(marker)
	if err != nil {
		t.Fatalf("cannot read the process table: %v", err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("%s: %s", why, strings.Join(leftovers, " | "))
	}
}

// processesMentioning lists the command lines that mention marker.
func processesMentioning(marker string) ([]string, error) {
	output, err := exec.Command("ps", "-Ao", "pid=,command=").Output()
	if err != nil {
		return nil, err
	}
	var found []string
	for _, line := range strings.Split(string(output), "\n") {
		if strings.Contains(line, marker) {
			found = append(found, strings.TrimSpace(line))
		}
	}
	return found, nil
}

// TestNoSkipCalls is the package-wide prohibition: this suite has no case that may skip, so
// a skip nested at any depth is red.
//
// It is a source scan because a nested skip is invisible to the case above it -- Go reports
// SKIP on the subtest and PASS on its parent, and the outer case then counts itself as
// having run -- and because `t.Skip` inside a helper would be invisible to every case but
// the one that called it. The token is assembled from parts so this file cannot match
// itself; that is the only exemption, and it is why the pattern appears nowhere here in one
// piece.
func TestNoSkipCalls(t *testing.T) {
	runCase(t, func(t *testing.T) {
		_, thisFile, _, ok := runtime.Caller(0)
		if !ok {
			t.Fatal("cannot locate this package's own source")
		}
		pattern := regexp.MustCompile(`\.` + "Skip" + `(f|Now)?\(`)
		entries, err := os.ReadDir(filepath.Dir(thisFile))
		if err != nil {
			t.Fatalf("cannot read this package: %v", err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(filepath.Dir(thisFile), entry.Name())
			for number, line := range strings.Split(string(harness.ReadFile(t, path)), "\n") {
				if pattern.MatchString(line) {
					t.Errorf("%s:%d calls Skip, and no case in this suite may skip: %s", path, number+1, strings.TrimSpace(line))
				}
			}
		}
	})
}
