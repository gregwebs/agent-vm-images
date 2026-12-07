package dshpreparelock

// The cases, in the order the shell suite ran them. Each subtest keeps the shell case's
// name, so the pull request's disposition table maps one row to one Go case. One case can
// be run on its own, but a filtered selection is not a gate: it needs
// AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN=1, because the case floor is only measurable
// over the whole suite.
//
// Every case stages its own prefix through the fixture package and drives the shipped entry
// point as a child process: no case calls a gate function, so a case can only fail because the
// programs are wrong.

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshpreparelock/fixture"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

// retainedIntegrity is the archive hash the fixture's retained leaf carries. It is a
// full-length sha512 so the graph's own structure check accepts the record and the case
// speaks about the rule it is about.
const retainedIntegrity = "sha512-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="

// leafRecord is one retained leaf archive plus the snapshot that holds it.
func leafRecord(version string) string {
	return fmt.Sprintf(`.packages["leaf@%s"] = {"resolution":{"integrity":"%s"}}
    | .snapshots["leaf@%s"] = {}`, version, retainedIntegrity, version)
}

// dshLeafEdge adds the retained leaf to the dsh snapshot, so the record is reachable.
func dshLeafEdge(snapshot, version string) string {
	return fmt.Sprintf(`.snapshots["%s"].dependencies.leaf = "%s"`, snapshot, version)
}

const (
	cordisLoader = "@deepseek-ai/cordis-plugin-loader@1.0.3(@deepseek-ai/cordis@4.0.2)"
	cordis       = "@deepseek-ai/cordis@4.0.2"
)

// TestPrepareReuse covers the immutable selections: an empty or equal selection starts no
// package manager and reuses the reviewed bytes.
func TestPrepareReuse(t *testing.T) {
	run(t, "equal", func(t *testing.T) {
		c := fixture.New(t, "equal")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "")
		requireSuccess(t, result, "an equal selection must succeed without a manager")
		requireContains(t, result, "unchanged; reviewed inputs reused")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
	})

	run(t, "equal-explicit", func(t *testing.T) {
		c := fixture.New(t, "equal-explicit")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, fixture.DSH, fixture.Pnpm)
		requireSuccess(t, result, "an explicitly equal selection must succeed")
		// The selection the driver reported is the assertion: a case that only asked for
		// status 0 and no writes would pass over a program that did nothing at all.
		requireContains(t, result, "prepare-lock.sh: dsh "+fixture.DSH+" unchanged; reviewed inputs reused")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})
}

// TestPrepareCallerConfiguration covers a caller HOME that carries its own npm/pnpm
// configuration: the manager must run with an invocation-private HOME/XDG, so the caller's
// registry setting cannot be discovered and its cache cannot be written.
func TestPrepareCallerConfiguration(t *testing.T) {
	run(t, "caller-config", func(t *testing.T) {
		c := fixture.New(t, "caller-config")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		for _, file := range []string{"home/.npmrc", "home/.config/pnpm/rc"} {
			if c.Absent(t, file) {
				t.Fatalf("caller config fixture is missing %s", file)
			}
		}
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireSuccess(t, result, "a caller carrying its own manager configuration must be accepted")
		// The premise for the three assertions below: a changed selection starts a manager, so
		// an empty record would make "the manager never saw the caller HOME" true of a manager
		// that never ran.
		if calls := c.Calls(t); len(calls) == 0 {
			t.Fatalf("a changed selection must start a manager, and no call was recorded")
		}
		if recorded := c.Env(t, "HOME"); c.InCallerHome(recorded) {
			t.Fatalf("the manager saw the caller HOME: %s", recorded)
		}
		if recorded := c.Env(t, "XDG_CONFIG_HOME"); c.InCallerHome(recorded) {
			t.Fatalf("the manager saw the caller XDG_CONFIG_HOME: %s", recorded)
		}
		if body := string(c.Read(t, "home/.npm/sentinel")); body != "caller npm cache bytes\n" {
			t.Fatalf("the caller npm cache was modified: %q", body)
		}
	})
}

// TestPrepareCommittedBytes covers the committed inputs whose bytes no longer match their
// own pins: a build never re-pins them, and an equal selection still proves all four.
func TestPrepareCommittedBytes(t *testing.T) {
	run(t, "equal-broken-pin", func(t *testing.T) {
		c := fixture.New(t, "equal-broken-pin")
		c.Append(t, "prefix/pnpm-workspace.yaml", "drift\n")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "")
		requireFailure(t, result, "an equal selection over drifted bytes must fail")
		requireContains(t, result, "bytes differ from reviewed pin")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})

	run(t, "equal-missing-pin", func(t *testing.T) {
		c := fixture.New(t, "equal-missing-pin")
		c.Remove(t, "prefix/pnpm-inputs.sha256")
		result := c.Prepare(t, "", "")
		requireFailure(t, result, "a missing pin must fail")
		c.RequireCalls(t, "")
	})

	run(t, "tampered-workspace", func(t *testing.T) {
		c := fixture.New(t, "tampered-workspace")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		c.Append(t, "prefix/pnpm-workspace.yaml", "\n")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireFailure(t, result, "a changed selection over drifted bytes must fail before any publication")
		requireContains(t, result, "bytes differ from reviewed pin")
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
	})
}

// TestPrepareUsage covers the argv grammar: three slots, at most one `--refresh-lock`, and
// an exact version. A caller word in a slot is a slot, not a flag.
func TestPrepareUsage(t *testing.T) {
	run(t, "usage", func(t *testing.T) {
		c := fixture.New(t, "usage")
		requireStatus(t, c.Prepare(t), 2, "the arity guard must refuse one slot")
		requireStatus(t, c.Prepare(t, "", "", "--bogus"), 2, "an unknown flag must be a usage refusal")
		requireStatus(t, c.Prepare(t, "", "", "--refresh-lock", "--refresh-lock"), 2,
			"a duplicate flag must be a usage refusal")
		c.RequireCalls(t, "")
	})

	run(t, "argv-version-slot", func(t *testing.T) {
		c := fixture.New(t, "argv-version-slot")
		// A word in the version slot is a slot, not a flag: the hand parser ate this
		// `--source` with the next word as its value and reported one slot short (2).
		result := c.Prepare(t, "--source", "0.1.5-rc.1")
		requireStatus(t, result, 1, "a caller word in the version slot must be the version refusal")
		requireContains(t, result, "not an exact version: '--source'")
		c.RequireCalls(t, "")
	})

	run(t, "bad-version", func(t *testing.T) {
		c := fixture.New(t, "bad-version")
		for _, bad := range []string{
			"latest", "next", "^1.2.3", "1.2", "https://x", "1.2.3 beta",
			"1.2.4\n||\n>=1.2.3", "01.2.3", "1.02.3", "1.2.03", "1.2.3-01",
		} {
			result := c.Prepare(t, bad, "")
			requireFailure(t, result, "the selection "+fmt.Sprintf("%q", bad)+" must be refused")
			requireContains(t, result, "not an exact version")
		}
		c.RequireCalls(t, "")
	})
}

// TestPrepareCallerWords covers the entry point's `--`: every caller word is a driver slot,
// so a caller cannot name the source or the authorized contract directory, `--help` is
// nobody's flag, and the driver's own `--refresh-lock` still arrives.
func TestPrepareCallerWords(t *testing.T) {
	run(t, "argv-contract", func(t *testing.T) {
		c := fixture.New(t, "argv-contract")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "", "--contract", fixture.OutsideToken)
		requireStatus(t, result, 2, "a caller --contract must be the driver's usage refusal")
		requireContains(t, result, "usage: prepare-lock.sh PREFIX DSH_VERSION PNPM_VERSION [--refresh-lock]")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})

	run(t, "argv-source", func(t *testing.T) {
		c := fixture.New(t, "argv-source")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "", "--source", fixture.CaseToken+"/absent-source")
		requireStatus(t, result, 2, "a caller --source must be the driver's usage refusal")
		requireContains(t, result, "usage: prepare-lock.sh PREFIX DSH_VERSION PNPM_VERSION [--refresh-lock]")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})

	// Without the entry point's `--`, go-arg answers a caller's `--help` with help text and
	// status 0 and the driver never runs.
	run(t, "argv-help", func(t *testing.T) {
		c := fixture.New(t, "argv-help")
		result := c.Prepare(t, "", "", "--help")
		requireStatus(t, result, 2, "a caller --help must stay the driver's usage refusal")
		requireContains(t, result, "usage: prepare-lock.sh PREFIX DSH_VERSION PNPM_VERSION [--refresh-lock]")
		requireNoOutputContains(t, result, "Usage: recipe-contract dsh-prepare-lock", "go-arg help answered a caller word")
		c.RequireCalls(t, "")
	})

	// The driver's own option is the other half of that boundary: `--` makes the word
	// positional, so the driver's grammar accepts it and its reviewed resolution runs.
	run(t, "argv-refresh-lock", func(t *testing.T) {
		c := fixture.New(t, "argv-refresh-lock")
		c.WriteResult(t, "tiny-dsh", leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		result := c.Prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "the driver's own --refresh-lock must reach the grammar")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.2")
		c.RequireSeed(t, "seed=none")
		c.RequireResolutionFlags(t)
	})

	// #226, asserted as it behaves today and deliberately not fixed here. The entry point
	// takes `$1` as the prefix and asks the shared module for the contract directory before
	// the driver sees any word, so `--help` reaches `contract-dir` as a prefix. That program
	// answers help instead of refusing, `$CONTRACT` becomes the help page, and the exec fails
	// with a diagnostic naming a contract directory that is a page of usage text.
	//
	// #226 asks for the entry point's usage at 2 and nothing run. This case freezes the
	// defect so the fix is a visible edit here, and it asserts the interpreter-independent
	// facts only: the status is not a usage refusal, and the diagnostic names a path under
	// the help text. The exact status is the shell's (`exec` failure is 1 under bash, 127
	// under dash), and a case that froze it would fail on the other host for a reason no
	// case is about.
	run(t, "option-looking-prefix", func(t *testing.T) {
		c := fixture.New(t, "option-looking-prefix")
		result := c.PrepareWithPrefix(t, "--help")
		requireFailure(t, result, "an option-looking prefix must fail today (#226)")
		if result.Status() == 2 {
			t.Fatalf("#226 is fixed: the entry point refused an option-looking prefix with its own usage;"+
				" remove this case's defect assertion and assert the usage refusal instead\n%s", result.Report())
		}
		requireContains(t, result, "usage: pnpm-project.py contract-dir [-h] [prefixes ...]")
		requireContains(t, result, "/recipe-contract")
		c.RequireCalls(t, "")
	})
}

// TestPrepareBaseOwnership covers the two authorities the layer does not own: the base
// image owns the manager, and the committed manifest must agree with it.
func TestPrepareBaseOwnership(t *testing.T) {
	run(t, "pnpm-mismatch", func(t *testing.T) {
		c := fixture.New(t, "pnpm-mismatch")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "11.12.0")
		requireFailure(t, result, "a compatibility slot disagreeing with the base pin must fail")
		requireContains(t, result, "disagrees with base pin")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})

	// The unsupported pin lives in its own fixture root, because the pin belongs to the
	// root the invocation is authorized against: the prefix moves with it.
	run(t, "manager12", func(t *testing.T) {
		c := fixture.New(t, "manager12")
		c.StageForeignRoot(t)
		result := c.Prepare(t, "", "")
		requireFailure(t, result, "an unsupported base manager must be refused")
		requireContains(t, result, "unsupported base manager selection: "+fixture.ForeignPnpm)
		c.RequireCalls(t, "")
	})

	run(t, "base-pin-missing", func(t *testing.T) {
		c := fixture.New(t, "base-pin-missing")
		c.HoldBasePin(t)
		result := c.Prepare(t, "", "")
		requireFailure(t, result, "a missing base pin must fail")
		c.RequireCalls(t, "")
	})

	run(t, "manifest-manager", func(t *testing.T) {
		c := fixture.New(t, "manifest-manager")
		c.RewriteManifest(t, "tiny-dsh", `.packageManager = "pnpm@`+fixture.ForeignPnpm+`"`)
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "")
		requireFailure(t, result, "a manifest packageManager disagreeing with the base pin must fail")
		requireContains(t, result, "disagrees with base pin "+fixture.Pnpm)
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})
}

// TestPrepareAuthorization covers the fixture-root requirement and the prefix escape: the
// prefix is authorized by the scratch root, and a symlink waypoint inside it is refused
// rather than written through.
func TestPrepareAuthorization(t *testing.T) {
	run(t, "no-fixture-root", func(t *testing.T) {
		c := fixture.New(t, "no-fixture-root")
		c.NoFixtureRoot()
		result := c.Prepare(t, "", "")
		requireFailure(t, result, "a fixture-root-less invocation must be refused")
		requireContains(t, result, "AGENT_VM_FIXTURE_ROOT or AGENT_VM_SCRATCH_ROOT required")
		c.RequireCalls(t, "")
	})

	run(t, "prefix-escape", func(t *testing.T) {
		c := fixture.New(t, "prefix-escape")
		escape := c.StageEscape(t)
		before := escape.Digest(t)
		result := escape.Prepare(t, "", "")
		requireFailure(t, result, "a symlinked prefix must be refused")
		requireContains(t, result, "symlink waypoint")
		c.RequireCalls(t, "")
		if now := escape.Digest(t); now != before {
			t.Fatalf("a symlinked prefix was written through:\n--- before\n%s\n--- after\n%s", before, now)
		}
	})
}

// TestPrepareHostileEnvironment covers the guard that runs before the argv grammar: an
// injected runtime, certificate or manager setting is a refusal, and an unreviewed
// package-manager input in the prefix is too.
func TestPrepareHostileEnvironment(t *testing.T) {
	// The environment guard is the driver's first statement, so it outranks the grammar. The
	// premise is the same invocation's answer without it -- a usage refusal at 2 -- because a row
	// that accepted either would be green over a guard moved below ParsePrepareArguments, and
	// the shared module and the checker refuse the same three names behind this boundary with
	// the same message.
	run(t, "env-before-argv", func(t *testing.T) {
		c := fixture.New(t, "env-before-argv")
		requireStatus(t, c.Prepare(t), 2, "the premise: one slot alone is a usage refusal")
		c.SetEnv(map[string]string{"NODE_OPTIONS": "--require=" + fixture.CaseToken + "/preload.js"})
		result := c.Prepare(t)
		requireStatus(t, result, 1, "the environment guard must outrank the argv grammar")
		requireContains(t, result, "prepare-lock.sh: unsupported manager runtime override: NODE_OPTIONS")
		requireNoOutputContains(t, result, "usage: prepare-lock.sh",
			"the grammar must not answer a hostile environment")
		c.RequireCalls(t, "")
	})

	run(t, "hostile-env", func(t *testing.T) {
		c := fixture.New(t, "hostile-env")
		c.Write(t, "preload.js", []byte("#!/bin/sh\ntouch "+fixture.CaseToken+"/preload-sentinel\n"))
		for _, injection := range []string{
			"NODE_OPTIONS=--require=" + fixture.CaseToken + "/preload.js",
			"NODE_PATH=" + fixture.CaseToken,
			"BUN_OPTIONS=--x",
			"NODE_EXTRA_CA_CERTS=" + fixture.CaseToken + "/ca.pem",
			"SSL_CERT_FILE=" + fixture.CaseToken + "/ca.pem",
			"SSL_CERT_DIR=" + fixture.CaseToken,
			"NODE_TLS_REJECT_UNAUTHORIZED=0",
			"npm_config_registry=https://evil.invalid",
			"PNPM_HOME=" + fixture.CaseToken + "/pnpm-home",
			"corepack_home=" + fixture.CaseToken + "/cache",
		} {
			name, value, _ := strings.Cut(injection, "=")
			c.SetEnv(map[string]string{name: value})
			result := c.Prepare(t, "", "")
			requireFailure(t, result, "the injected environment "+injection+" must be refused")
			c.RequireCalls(t, "")
		}
		c.SetEnv(nil)
		c.RequireAbsent(t, "preload-sentinel", "a Node preload executed")
		for _, hook := range []string{".npmrc", "pnpmfile.cjs", ".pnpmfile.mjs"} {
			c.Write(t, "prefix/"+hook, []byte("registry=https://evil.invalid\n"))
			before := c.PrefixDigest(t)
			result := c.Prepare(t, "", "")
			requireFailure(t, result, "the unreviewed input "+hook+" must be refused")
			requireContains(t, result, "unreviewed package-manager input")
			c.RequireCalls(t, "")
			c.RequirePrefixUnchanged(t, before)
			c.Remove(t, "prefix/"+hook)
		}
	})
}

// TestPrepareChangedSelection covers the changed selection: it stages the changed manifest
// and nothing else, so the resolution cannot keep a retained version or its current
// upstream metadata, and the comparison is a refresh.
func TestPrepareChangedSelection(t *testing.T) {
	run(t, "changed", func(t *testing.T) {
		c := fixture.New(t, "changed")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireSuccess(t, result, "a changed selection must publish")
		requireContains(t, result, "published four dsh inputs for 0.1.5-rc.1")
		c.RequireResolutionFlags(t)
		if selection := c.ManifestSelection(t); selection != "0.1.5-rc.1" {
			t.Fatalf("manifest selection did not change: %s", selection)
		}
		c.RequireSeed(t, "seed=none")
		// The comparison mode must match how the graph was produced: a changed selection is
		// a refresh, because it re-resolved unseeded.
		requireContains(t, result, "dsh lock update: refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		if published, expected := c.PublishedPins(t), c.ReviewedDigest(t); published != expected {
			t.Fatalf("published pins do not describe the published bytes:\n%s\n%s", published, expected)
		}
		if now := c.PrefixDigest(t); now == before {
			t.Fatalf("the resolved lock was not published")
		}
		resolved, published := c.CommittedLockDigest(t, "tiny-dsh-previous"), c.LockDigest(t)
		if published.Sum() != resolved.Sum() {
			t.Fatalf("the resolved lock was not published: %s != %s", published, resolved)
		}
		if recorded := c.Env(t, "PNPM_CONFIG_MINIMUM_RELEASE_AGE"); recorded != "1440" {
			t.Fatalf("policy default missing in the manager environment: %q", recorded)
		}
		if recorded := c.Env(t, "PNPM_CONFIG_TRUST_POLICY"); recorded != "no-downgrade" {
			t.Fatalf("trust policy missing: %q", recorded)
		}
		c.RequireAbsent(t, "prefix/node_modules", "lock-only preparation created node_modules")
		c.RequireNoScratch(t)
	})

	// A changed selection may move a non-root edge inside a retained snapshot: the resolver
	// re-resolved without the lock, so that move is the resolution's own result. The same
	// resolution must still be refused when it moves a retained *archive*, which
	// refresh-retains-changed-metadata covers.
	run(t, "changed-moves-retained-snapshot", func(t *testing.T) {
		c := fixture.New(t, "changed-moves-retained-snapshot")
		c.RewritePrefixLock(t, leafRecord("1.0.0")+"\n    | "+dshLeafEdge(cordisLoader, "1.0.0"))
		c.WriteResult(t, "tiny-dsh-previous", leafRecord("1.0.1")+"\n    | "+dshLeafEdge(cordisLoader, "1.0.1"))
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireSuccess(t, result, "a moved edge inside a retained snapshot must publish")
		c.RequireSeed(t, "seed=none")
		requireContains(t, result, "dsh lock update: refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		if edge := c.LockValue(t, `.snapshots["`+cordisLoader+`"].dependencies.leaf`); edge != "1.0.1" {
			t.Fatalf("the moved retained-snapshot edge was not published: %s", edge)
		}
		c.RequireNoScratch(t)
	})
}

// TestPrepareRejections covers a changed selection whose result violates structure, peers,
// integrity or the closure rules: it must never publish.
func TestPrepareRejections(t *testing.T) {
	for _, row := range []struct{ name, filter, diagnostic string }{
		{"reject-bad-sri", `.packages["` + cordis + `"].resolution.integrity = "sha512-SHORT"`, "full sha512 required"},
		{"reject-orphan", `.packages["orphan@1.0.0"] = {"resolution":{"integrity":"` + retainedIntegrity + `"}}`, "orphan archive"},
		{"reject-no-sandbox", `del(.packages["@deepseek-ai/dsh-sandbox-local@1.0.0"])` +
			` | del(.snapshots["@deepseek-ai/dsh-sandbox-local@1.0.0"])` +
			` | del(.snapshots["@deepseek-ai/dsh@0.1.5-rc.1"].dependencies["@deepseek-ai/dsh-sandbox-local"])`, "sandbox"},
		{"reject-peer-wrong", `.snapshots["` + cordisLoader + `"].dependencies["@deepseek-ai/cordis"] = "9.9.9"`,
			"dangling snapshot edge"},
		{"reject-private-pnpm", `.packages["pnpm@11.11.0"] = {"resolution":{"integrity":"` + retainedIntegrity + `"}}` +
			` | .snapshots["pnpm@11.11.0"] = {}` +
			` | .snapshots["@deepseek-ai/dsh@0.1.5-rc.1"].dependencies.pnpm = "11.11.0"`, "cannot own pnpm"},
	} {
		run(t, row.name, func(t *testing.T) {
			c := fixture.New(t, row.name)
			c.WriteResult(t, "tiny-dsh-previous", row.filter)
			before := c.PrefixDigest(t)
			result := c.Prepare(t, "0.1.5-rc.1", "")
			requireFailure(t, result, "the rejected result must not publish")
			requireContains(t, result, row.diagnostic)
			c.RequirePrefixUnchanged(t, before)
			c.RequireNoScratch(t)
		})
	}
}

// TestPrepareManagerFailures covers the manager's own failures: neither publishes, and the
// envelope's diagnostics are what a reader acts on.
func TestPrepareManagerFailures(t *testing.T) {
	run(t, "manager-failure", func(t *testing.T) {
		c := fixture.New(t, "manager-failure")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		c.FailLock()
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireFailure(t, result, "a failed resolution must not publish")
		requireContains(t, result, "staged resolution failed")
		// The manager's own line and the envelope's hard-failure line are the evidence; a
		// port that swallowed them left the build log with only the verdict.
		requireContains(t, result, "stub pnpm: resolution failed")
		requireContains(t, result, "run-pnpm.sh: hard failure (status 7); no transport classification")
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
	})

	run(t, "manager-version-mismatch", func(t *testing.T) {
		c := fixture.New(t, "manager-version-mismatch")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		c.ManagerReports(fixture.ForeignPnpm)
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireFailure(t, result, "a manager that is not the base pin must be refused")
		requireContains(t, result, "manager is not the base pin "+fixture.Pnpm)
		c.RequirePrefixUnchanged(t, before)
	})
}

// TestPrepareRefresh covers the developer refresh: an explicit re-resolution at the same
// or a changed selection, and the retained-metadata rule that a seed could only carry
// forward.
func TestPrepareRefresh(t *testing.T) {
	run(t, "refresh", func(t *testing.T) {
		c := fixture.New(t, "refresh")
		c.WriteResult(t, "tiny-dsh", leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		result := c.Prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "an explicit refresh at the same selection must publish")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.2")
		c.RequireSeed(t, "seed=none")
		if recorded := c.LockValue(t, `.packages["leaf@1.0.0"]`); recorded == "" {
			t.Fatalf("refresh did not publish the re-resolved graph")
		}
	})

	run(t, "refresh-changed-selection", func(t *testing.T) {
		c := fixture.New(t, "refresh-changed-selection")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		result := c.Prepare(t, "0.1.5-rc.1", "", "--refresh-lock")
		requireSuccess(t, result, "a refresh with a changed selection must publish")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		c.RequireSeed(t, "seed=none")
		if selection := c.ManifestSelection(t); selection != "0.1.5-rc.1" {
			t.Fatalf("manifest selection did not change: %s", selection)
		}
	})

	// A retained package whose upstream metadata moved leaves the graph only by being
	// replaced.
	run(t, "refresh-drops-changed-metadata", func(t *testing.T) {
		c := fixture.New(t, "refresh-drops-changed-metadata")
		c.RewritePrefixLock(t, leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		c.WriteResult(t, "tiny-dsh", leafRecord("1.0.1")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.1"))
		result := c.Prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "a replacement must be adopted")
		c.RequireSeed(t, "seed=none")
		if recorded := c.LockValue(t, `.packages["leaf@1.0.1"]`); recorded == "" {
			t.Fatalf("the refresh did not adopt the replacement")
		}
		if recorded := c.LockValue(t, `.packages["leaf@1.0.0"]`); recorded != "" {
			t.Fatalf("the deprecated record survived the refresh")
		}
		if count := strings.TrimSpace(c.LockValue(t, `[.. | objects | select(has("deprecated"))] | length`)); count != "0" {
			t.Fatalf("the refresh published deprecated metadata: %s", count)
		}
	})

	// The same resolution that retains the record is refused: a seed can only carry the
	// moved metadata forward, and the rule does not absorb it.
	run(t, "refresh-retains-changed-metadata", func(t *testing.T) {
		c := fixture.New(t, "refresh-retains-changed-metadata")
		c.RewritePrefixLock(t, leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		before := c.PrefixDigest(t)
		c.WriteResultFromPrefix(t, `.packages["leaf@1.0.0"].deprecated = "upstream notice"`)
		result := c.Prepare(t, "", "", "--refresh-lock")
		requireFailure(t, result, "a retained archive whose metadata moved must be refused")
		requireContains(t, result, "retained archive changed: leaf@1.0.0")
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
	})

	run(t, "refresh-orphan", func(t *testing.T) {
		c := fixture.New(t, "refresh-orphan")
		c.WriteResult(t, "tiny-dsh", `.packages["orphan@1.0.0"] = {"resolution":{"integrity":"`+retainedIntegrity+`"}}`)
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "", "--refresh-lock")
		requireFailure(t, result, "a refresh result holding an orphan archive must be refused")
		requireContains(t, result, "orphan archive")
		c.RequireSeed(t, "seed=none")
		c.RequirePrefixUnchanged(t, before)
	})
}

// TestPrepareHostCheckout covers a developer upgrade of a host checkout: a checkout is not a
// fixture. The caller names only the scratch root that authorizes its staged prefix and no
// fixture root is exported.
//
// The row's subject is that this ordinary path still *publishes*, so the fixture's resolution
// moves the graph -- a retained leaf archive the committed lock does not have -- and the case
// reads the published bytes, the published pins and the disposed manifest. A run that
// compared and printed but never reached the transaction leaves the committed lock in place
// and has nothing to match.
func TestPrepareHostCheckout(t *testing.T) {
	run(t, "host-checkout", func(t *testing.T) {
		c := fixture.New(t, "host-checkout")
		c.WriteResult(t, "tiny-dsh", leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		c.HostCheckout()
		if c.PreparesWithEnv(t, "AGENT_VM_FIXTURE_ROOT") {
			t.Fatalf("the host-checkout case must not export a fixture root")
		}
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "an unchanged map must reach publication from a host checkout")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.2")
		c.RequireSeed(t, "seed=none")
		if len(c.Calls(t)) == 0 {
			t.Fatalf("the host-checkout refresh started no manager")
		}
		// The resolution's own change is what publication must have written: the committed
		// lock has no leaf archive, so its presence is the transaction's result and nothing
		// else's.
		if recorded := c.LockValue(t, `.packages["leaf@1.0.0"]`); recorded == "" {
			t.Fatalf("the host-checkout refresh did not publish the resolved graph")
		}
		if now := c.PrefixDigest(t); now == before {
			t.Fatalf("the host-checkout refresh published no bytes")
		}
		if published, expected := c.PublishedPins(t), c.ReviewedDigest(t); published != expected {
			t.Fatalf("the published pins do not describe the published bytes:\n%s\n%s", published, expected)
		}
	})
}

// TestPreparePublication covers the two publication outcomes the real code path can
// produce: a restored failure (1) and an incomplete rollback (3).
func TestPreparePublication(t *testing.T) {
	// Status 3 through the real code path: a read-only prefix makes the forward write fail
	// and then the restore fail too, so the scratch and recovery must survive.
	run(t, "publication-rollback", func(t *testing.T) {
		c := fixture.New(t, "publication-rollback")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		before := c.PrefixDigest(t)
		modes := c.PrefixModes(t)
		c.Chmod(t, "prefix", 0o555)
		result := c.Prepare(t, "0.1.5-rc.1", "")
		c.Chmod(t, "prefix", 0o755)
		requireStatus(t, result, 3, "an incomplete rollback must exit 3")
		requireContains(t, result, "rollback is incomplete")
		c.RequirePrefixUnchanged(t, before)
		// The retained material is the whole point of status 3, so it is read as a
		// recovery: one inventory, one entry per input, each naming this prefix's
		// destination, the committed bytes and mode it kept and the bytes it was writing.
		c.RequireRecovery(t, modes)
		c.RemoveScratch(t)
	})

	// Status 1: the prefix is mutated after authorization, so publication refuses and
	// restores; the staged graph is discarded and the committed bytes stay.
	run(t, "publication-restored", func(t *testing.T) {
		c := fixture.New(t, "publication-restored")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		c.MutatePrefix()
		before := c.PrefixDigest(t)
		result := c.Prepare(t, "0.1.5-rc.1", "")
		requireStatus(t, result, 1, "a restored publication failure must exit 1")
		requireContains(t, result, "publication failed")
		// The manager's planted node_modules link is left where it is: it points outside the case, so
		// no case-relative name may reach it, and the case's own cleanup removes the prefix tree
		// (links included) when this row is done.
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
	})
}

// TestPrepareSignals covers a signal during the resolution: the hook reports 143, the
// committed bytes stay, nothing is left behind and the resolver does not survive.
func TestPrepareSignals(t *testing.T) {
	run(t, "prepare-signal", func(t *testing.T) {
		c := fixture.New(t, "prepare-signal")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		// The envelope buffers the manager's stderr until it exits, so the manager's pid
		// file is the only live evidence that the resolution is running and the scratch
		// exists -- and this case has to prove it interrupted a running resolution, not a
		// startup that reported the same status.
		c.SleepResolution("5")
		before := c.PrefixDigest(t)
		process := c.StartPrepare(t, "0.1.5-rc.1", "")
		c.WaitForManagerPID(t, process, 10*time.Second)
		process.Signal(syscall.SIGTERM)
		result := process.Wait(t)
		requireStatus(t, result, 143, "a signal during the resolution must exit 143")
		// The stable evidence that the signal reached a *running resolution*: the second call's
		// record names the staged project as its working directory, which a call that never got
		// that far could not. The manager writes that record before the work, so a killed call
		// still carries it; what it cannot carry is anything it would have learned afterwards.
		if cwd := c.Call(t, 1).Value(t, "cwd"); !strings.HasSuffix(cwd, "/prefix") {
			t.Fatalf("the interrupted resolution must be the call working in the staged project, and it recorded %q", cwd)
		}
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
		c.RequireManagerGone(t)
	})
}

// TestInstallHappyPath covers the owning install hook's success: the exact report, the
// reviewed bytes, the direct bin target, the retained runtime payload and a caller HOME
// that was never written.
func TestInstallHappyPath(t *testing.T) {
	run(t, "install", func(t *testing.T) {
		c := fixture.New(t, "install")
		beforeHome := c.CallerHomeDigest(t)
		before := c.PrefixDigest(t)
		result := c.Install(t)
		requireSuccess(t, result, "the install hook must succeed")
		requireContains(t, result, "installed dsh "+fixture.DSH)
		c.RequireFrozenInstallFlags(t)
		bin := c.Mode(t, "prefix/node_modules/@deepseek-ai/dsh/lib/bin.js")
		if bin.Perm()&0o111 == 0 {
			t.Fatalf("the direct bin target is not executable: %s", bin)
		}
		c.RequireDir(t, "prefix/node_modules/.pnpm", "runtime payload .pnpm was removed")
		c.RequirePrefixUnchanged(t, before)
		if now := c.CallerHomeDigest(t); now != beforeHome {
			t.Fatalf("the caller HOME was modified:\n--- before\n%s\n--- after\n%s", beforeHome, now)
		}
		c.RequireNoScratch(t)
	})

	run(t, "install-changed", func(t *testing.T) {
		c := fixture.New(t, "install-changed")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		c.Slots("0.1.5-rc.1", "")
		result := c.Install(t)
		requireSuccess(t, result, "a changed selection must be prepared and installed")
		if selection := c.ManifestSelection(t); selection != "0.1.5-rc.1" {
			t.Fatalf("changed selection was not prepared: %s", selection)
		}
		if version := c.JSON(t, "prefix/node_modules/@deepseek-ai/dsh/package.json", ".version"); version != "0.1.5-rc.1" {
			t.Fatalf("changed selection was not installed: %s", version)
		}
	})
}

// TestInstallSlots covers the slots the layer hands the hook and the helpers it needs: a
// compatibility slot that disagrees is refused, and a missing source or contract
// directory is named rather than reported as an interpreter error.
func TestInstallSlots(t *testing.T) {
	run(t, "install-pnpm-mismatch", func(t *testing.T) {
		c := fixture.New(t, "install-pnpm-mismatch")
		c.Slots("", "11.12.0")
		before := c.PrefixDigest(t)
		result := c.Install(t)
		requireFailure(t, result, "a compatibility slot disagreeing with the base pin must fail")
		requireContains(t, result, "compatibility slot must equal base pin")
		c.RequireCalls(t, "")
		c.RequirePrefixUnchanged(t, before)
	})

	run(t, "install-missing-contract", func(t *testing.T) {
		c := fixture.New(t, "install-missing-contract")
		c.MissingContract()
		result := c.Install(t)
		requireFailure(t, result, "a missing contract directory must fail")
		requireContains(t, result, "no executable recipe-contract")
	})

	run(t, "install-no-source", func(t *testing.T) {
		c := fixture.New(t, "install-no-source")
		c.SetEnv(map[string]string{"AGENT_VM_DSH_SOURCE_DIR": fixture.CaseToken + "/absent-source"})
		result := c.Install(t)
		requireFailure(t, result, "a missing source directory must fail")
		requireContains(t, result, "dsh project helper is missing")
		c.RequireCalls(t, "")
	})

	// The hook's environment guard is its first statement, ahead of the helper checks that
	// follow it, and those two boundaries of the same rule behind it answer with the same
	// message. The premise is this source directory's answer without the injection: the stub
	// carries only the shared module's adapter, so the hook's own next check names the missing
	// prepare-lock.sh.
	run(t, "install-env-before-helper", func(t *testing.T) {
		c := fixture.New(t, "install-env-before-helper")
		c.Write(t, "stub-source/project.py",
			[]byte("import os\nprint(os.environ['AGENT_VM_CONTRACT_DIR'])\n"))
		stubSource := map[string]string{"AGENT_VM_DSH_SOURCE_DIR": fixture.CaseToken + "/stub-source"}
		c.SetEnv(stubSource)
		result := c.Install(t)
		requireFailure(t, result, "the premise: this source carries no prepare-lock.sh")
		requireContains(t, result, "prepare-lock.sh is missing at")
		c.SetEnv(map[string]string{
			"AGENT_VM_DSH_SOURCE_DIR": fixture.CaseToken + "/stub-source",
			"NODE_OPTIONS":            "--require=" + fixture.CaseToken + "/preload.js",
		})
		result = c.Install(t)
		requireStatus(t, result, 1, "the environment guard must outrank the helper checks")
		requireContains(t, result, "unsupported manager runtime override: NODE_OPTIONS")
		requireNoOutputContains(t, result, "is missing at",
			"a helper check must not answer a hostile environment")
		c.RequireCalls(t, "")
	})
}

// layoutRows are the installed-layout defects the native checker owns. Each names what the
// manager actually wrote -- `manifest` must carry the mapping, `bins` the files, `symlink` the
// escape, `private` the private manager it planted -- and the checker's own diagnostic, so a row
// cannot be satisfied by an unrelated failure earlier in the hook.
//
// `install-missing` names the missing *bin target* and `install-no-package` names a missing
// package directory: the two shapes produce different ENOENTs, and a row that accepted either
// could pass on the wrong one (review, round 5). The private manager has two shapes, and both are
// rows: `install-private` is the private *package* (`node_modules/pnpm`) and `install-bin-private`
// is the `.bin` entry with no package behind it (#283). The checker's walk reports the second as
// both `kind: bin` and `kind: package` for the same path, so the row names the path it planted and
// leaves the kinds to the diagnostic.
var layoutRows = []struct {
	layout     string
	manifest   string
	bins       string
	symlink    string
	private    string
	diagnostic string
	names      string
}{
	{"badmap", `"dsh":"lib/other.js"`, "other.js ", "", "",
		"installed bin layout is not the reviewed direct mapping", ""},
	{"missing", `"dsh":"lib/bin.js"`, "", "", "",
		"no such file or directory", "{payload}/lib/bin.js"},
	{"no-package", `"dsh":"lib/bin.js"`, "", "", "",
		"no such file or directory", "{prefix}/node_modules/@deepseek-ai/dsh"},
	{"escape", `"dsh":"lib/bin.js"`, "bin.js ", "/outside/sentinel", "",
		"escapes the installed prefix", ""},
	{"private", `"dsh":"lib/bin.js"`, "bin.js ", "", "node_modules/pnpm",
		"second package manager installed", ""},
	{"bin-private", `"dsh":"lib/bin.js"`, "bin.js ", "", "node_modules/.bin/pnpm",
		"second package manager installed", ""},
}

// TestInstallLayouts covers every installed-layout defect: the partial tree is removed and the
// hook reports hard, whether the payload maps its bin wrong, is missing its target, is missing
// its package at all, escapes the prefix through a symlink, or carries a second package manager
// -- as a package or as a `.bin` entry with no package behind it.
func TestInstallLayouts(t *testing.T) {
	for _, row := range layoutRows {
		run(t, "install-"+row.layout, func(t *testing.T) {
			c := fixture.New(t, "install-"+row.layout)
			c.Layout(row.layout)
			before := c.PrefixDigest(t)
			result := c.Install(t)
			requireFailure(t, result, "the layout "+row.layout+" must fail the hook")
			// The row's premise: the manager really installed the malformed payload this row
			// is about, before the checker ran. Without it a failure from anywhere upstream
			// would satisfy the row.
			manifest := c.InstallCall(t).Facts().Require(t, "payload-manifest")
			if !strings.Contains(manifest, row.manifest) {
				t.Fatalf("the manager recorded the installed manifest %q, and the %s defect is %s",
					manifest, row.layout, row.manifest)
			}
			if bins := c.InstallCall(t).Facts().Require(t, "payload-bin-entries"); bins != row.bins {
				t.Fatalf("the manager recorded the installed bin entries %q, and the %s defect is %q",
					bins, row.layout, row.bins)
			}
			// A bin target that is a link is absolute, so the row names the suffix it must
			// carry; every other layout has a real file there.
			symlink := c.InstallCall(t).Facts().Require(t, "payload-bin-symlink")
			if row.symlink == "" && symlink != "" {
				t.Fatalf("the manager recorded a linked bin target %q, and the %s defect has none", symlink, row.layout)
			}
			if row.symlink != "" && !strings.HasSuffix(symlink, row.symlink) {
				t.Fatalf("the manager recorded the bin target as %q, and the %s defect links to something ending %q",
					symlink, row.layout, row.symlink)
			}
			// The private manager is recorded *after* it is planted, so the row names the one
			// this invocation actually put there.
			planted := c.InstallCall(t).Facts().Require(t, "private-manager")
			switch {
			case row.private == "" && planted != "":
				t.Fatalf("the manager planted a private manager %q, and the %s defect has none", planted, row.layout)
			case row.private != "" && !strings.HasSuffix(planted, row.private):
				t.Fatalf("the manager recorded the private manager %q, and the %s defect is %q",
					planted, row.layout, row.private)
			}
			// The verdict: this row's own layout diagnostic, from the committed checker, naming
			// the payload it is about -- the recorded package's bin target, its package.json, or
			// the private manager this invocation planted.
			requireContains(t, result, row.diagnostic)
			switch {
			case row.names != "":
				c.RequireNames(t, result, row.names, "the "+row.layout+" diagnostic does not name")
			case row.private != "":
				if !strings.Contains(result.Output(), planted) {
					t.Fatalf("the %s diagnostic does not name the private manager it planted at %s\n%s",
						row.layout, planted, result.Report())
				}
			}
			c.RequireAbsent(t, "prefix/node_modules", "layout "+row.layout+" left a partial node_modules")
			c.RequirePrefixUnchanged(t, before)
			c.RequireNoScratch(t)
		})
	}
}

// TestInstallFailures covers the install outcomes that must not be soft: a wrong installed
// version, a failed frozen install under either soft-fail setting, and a preparation whose
// rollback was incomplete collapsing to the hook's own 1.
func TestInstallFailures(t *testing.T) {
	run(t, "install-version-mismatch", func(t *testing.T) {
		c := fixture.New(t, "install-version-mismatch")
		c.InstallsVersion("0.1.5-rc.3")
		result := c.Install(t)
		requireFailure(t, result, "an installed version differing from the selection must fail")
		requireContains(t, result, "installed dsh version differs")
		c.RequireAbsent(t, "prefix/node_modules", "a version mismatch left a partial node_modules")
	})

	run(t, "install-failure", func(t *testing.T) {
		c := fixture.New(t, "install-failure")
		c.FailInstall()
		beforeHome := c.CallerHomeDigest(t)
		before := c.PrefixDigest(t)
		result := c.Install(t)
		requireFailure(t, result, "a failed frozen install must fail the hook")
		requireContains(t, result, "frozen install failed")
		// The envelope's own diagnostics are what a reader acts on: run-pnpm.sh publishes the
		// manager's line and its hard-failure line, so the hook's verdict must not be all
		// that is left of a failed production install.
		requireContains(t, result, "stub pnpm: install failed")
		requireContains(t, result, "run-pnpm.sh: hard failure (status 7); no transport classification")
		c.RequireAbsent(t, "prefix/node_modules", "a failed install left a partial node_modules")
		c.RequirePrefixUnchanged(t, before)
		c.RequireNoScratch(t)
		if now := c.CallerHomeDigest(t); now != beforeHome {
			t.Fatalf("the caller HOME was modified")
		}
	})

	for _, soft := range []string{"1", "0"} {
		run(t, "install-soft-"+soft, func(t *testing.T) {
			c := fixture.New(t, "install-soft-"+soft)
			c.FailInstall()
			c.SoftFail(soft)
			result := c.Install(t)
			requireFailure(t, result, "soft-fail "+soft+" must not change a hard install failure")
			c.RequireAbsent(t, "prefix/node_modules", "soft-fail "+soft+" left a partial node_modules")
		})
	}

	// A preparation refusal is the install hook's failure and it collapses to 1: the
	// predecessor's `*) exit 1` meant an install hook reported one status, so a preparation
	// status (2, or 3 with material retained) cannot escape as its own.
	//
	// The case makes publication fail by making the prefix unwritable, so it needs a runner
	// that is not root: as root the write succeeds and the case fails loudly, which is the
	// intended signal rather than a silent pass.
	run(t, "install-preparation-rollback", func(t *testing.T) {
		c := fixture.New(t, "install-preparation-rollback")
		c.WriteResult(t, "tiny-dsh-previous", ".")
		c.Slots("0.1.5-rc.1", "")
		before := c.PrefixDigest(t)
		modes := c.PrefixModes(t)
		c.Chmod(t, "prefix", 0o555)
		result := c.Install(t)
		c.Chmod(t, "prefix", 0o755)
		requireFailure(t, result, "an incomplete preparation rollback must fail the hook")
		requireStatus(t, result, 1, "an incomplete preparation rollback must collapse to 1 in the install hook")
		// The hook's status 1 is the collapse, so the preparation's own evidence is what
		// says the failure was an incomplete publication and not a refusal before one:
		// the refresh line proves it resolved and reached the comparison, the rollback
		// line proves the transaction ran, and the retained recovery proves status 3.
		// A hook that returned 1 before preparing leaves none of the three.
		requireContains(t, result, "dsh lock update: refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		requireContains(t, result, "prepare-lock.sh: publication rollback is incomplete; staged inputs and recovery retained")
		c.RequireRecovery(t, modes)
		c.RequireAbsent(t, "prefix/node_modules", "a failed preparation created node_modules")
		c.RequirePrefixUnchanged(t, before)
		// The preparation's status-3 material is retained by design; removing it here is
		// what keeps the shared fixture root clean for the next case.
		c.RemoveScratch(t)
	})
}

// TestInstallSignals covers a signal during the frozen install: 143, no partial payload,
// and a manager that does not recreate the tree after the hook is gone.
func TestInstallSignals(t *testing.T) {
	run(t, "install-signal", func(t *testing.T) {
		c := fixture.New(t, "install-signal")
		// The fake manager creates the tree and then blocks, so the case can prove it
		// interrupted a running install rather than a startup.
		c.Sleep("3")
		before := c.PrefixDigest(t)
		process := c.StartInstall(t)
		c.WaitFor(t, process, "prefix/node_modules", 10*time.Second)
		process.Signal(syscall.SIGTERM)
		result := process.Wait(t)
		requireStatus(t, result, 143, "a signal during the install must exit 143")
		// The stable evidence that the signal reached a *running install*: the call's record
		// names the payload as its working directory, which a call that never got that far
		// could not. The record a manager writes before its work survives a kill; anything it
		// learns later may not, which is why this row does not assert the planted facts.
		if cwd := c.InstallCall(t).Value(t, "cwd"); !c.InPrefix(cwd) {
			t.Fatalf("the interrupted install must be the call working in the payload, and it recorded %q", cwd)
		}
		c.RequireAbsent(t, "prefix/node_modules", "a signal left a partial node_modules")
		c.RequirePrefixUnchanged(t, before)
		// The interrupted manager must not rebuild the payload once the hook is gone: the
		// envelope runs it in its own session and is killed as a group.
		time.Sleep(3500 * time.Millisecond)
		c.RequireAbsent(t, "prefix/node_modules", "the interrupted manager recreated node_modules")
		c.RequireNoScratch(t)
	})
}

// TestStoreRecording is the control for the store assertion every manager-driven row makes.
//
// The body is the fixture's (StoreControl), because staging the record, the scratch names and the
// spellings it is about is exactly what the boundary keeps out of a row: a control that could not
// reach storeProblem could not control it.
func TestStoreRecording(t *testing.T) {
	runCase(t, func(t *testing.T) {
		fixture.StoreControl(t, fixture.New(t, "store-recording"))
	})
}

// TestFixtureContainment is the control for the containment rule every case-relative operation
// depends on: empty, absolute and climbing names are refused, and so is a link at any component,
// including the last -- the shape that returned the manager's record through Read in review. It
// is also the case for the constructor's name rule: New joins the caller's name to two suite
// directories and removes them, so a climbing name deleted an outside directory before it was
// refused (review of #308).
//
// The body is the fixture's (ContainmentControl and NameControl), because planting a link at a
// name inside the case needs the case's own paths.
func TestFixtureContainment(t *testing.T) {
	runCase(t, func(t *testing.T) {
		fixture.NameControl(t)
		fixture.ContainmentControl(t, fixture.New(t, "fixture-containment"))
	})
}

// TestRecoveryValidation is the control for the recovery check the two status-3 rows make: the
// recovery those rows read is staged byte for byte, and the two corruptions a reader can name --
// entries whose staged halves are swapped wholesale, and a mode that was never the destination's
// -- must be refused. A check that only proved presence would accept both.
//
// The body is the fixture's (RecoveryControl): the inventory, the retained scratch and the
// recovery rule all live there now.
func TestRecoveryValidation(t *testing.T) {
	runCase(t, func(t *testing.T) {
		fixture.RecoveryControl(t, fixture.New(t, "recovery-validation"))
	})
}

// TestFactBinding is the control over manager-record binding: a fact block belongs to the call
// whose window it is in, a fact outside any block is refused, a second fact block for one call is
// refused, and the shortfall diagnostic is a whole sentence rather than a fragment.
//
// The body is the fixture's (FactControl): writing the record is the capability a row must not
// have, so the control lives on the side of the boundary that owns the record.
func TestFactBinding(t *testing.T) {
	runCase(t, func(t *testing.T) {
		fixture.FactControl(t, fixture.New(t, "fact-binding"))
	})
}

// skipSelectors are the testing.T methods that stop a case without failing it. The scan looks
// for the selector, not for a call: `skip := t.Skip; skip("probe")` skips the case while a scan
// that looks for `.Skip(` sees nothing, because the selector is in the assignment.
var skipSelectors = map[string]bool{"Skip": true, "Skipf": true, "SkipNow": true}

// TestNoSkipCalls is the package-wide prohibition: this suite has no case that may skip, so a
// skip at any depth is red, whether it is written as a call, as a method value, or reached
// through reflection (which is refused as an import).
//
// It is a syntax scan because a nested skip is invisible to the case above it -- Go reports SKIP
// on the subtest and PASS on its parent, and the outer case then counts itself as having run --
// and because a skip inside a helper would be invisible to every case but the one that called
// it. Reading the AST rather than the text is what makes a method value, a raw-string import and
// a selector spanning two lines visible; the scan's own table holds the names as strings, so it
// cannot match itself. TestSkipScan is the control over the scan itself.
func TestNoSkipCalls(t *testing.T) {
	runCase(t, func(t *testing.T) {
		_, thisFile, _, ok := runtime.Caller(0)
		if !ok {
			t.Fatal("cannot locate this package's own source")
		}
		directory := filepath.Dir(thisFile)
		// The fixture package is scanned too: a case stops failing because it skipped by moving
		// its code across the boundary, and the prohibition is the suite's, not one package's.
		for _, scanned := range []string{directory, filepath.Join(directory, "fixture")} {
			entries, err := os.ReadDir(scanned)
			if err != nil {
				t.Fatalf("cannot read %s: %v", scanned, err)
			}
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
					continue
				}
				path := filepath.Join(scanned, entry.Name())
				problems, err := skipProblems(path, harness.ReadFile(t, path))
				if err != nil {
					t.Fatalf("cannot parse %s: %v", path, err)
				}
				for _, problem := range problems {
					t.Errorf("%s", problem)
				}
			}
		}
	})
}

// TestSkipScan is the control for the suite's source scan. It feeds the scanner sources with the three
// ways a skip can be written and one clean source, and requires the first three to be reported
// and the last to pass. Without it, "no skip calls" would be a claim about a scanner nobody had
// tested with a skip in it.
func TestSkipScan(t *testing.T) {
	runCase(t, func(t *testing.T) {
		rows := []struct {
			name    string
			source  string
			problem string
		}{
			{"call", "package p\nfunc f(t *testing.T) { t.Skip(\"why\") }\n", "Skip on t"},
			{"method-value", "package p\nfunc f(t *testing.T) { skip := t.Skip; skip(\"why\") }\n", "Skip on t"},
			{"raw-string-import", "package p\nimport `reflect`\nvar _ = reflect.ValueOf\n", "imports reflect"},
			{"quoted-import", "package p\nimport \"reflect\"\nvar _ = reflect.ValueOf\n", "imports reflect"},
			{"clean", "package p\nimport \"testing\"\nfunc f(t *testing.T) { t.Log(\"fine\") }\n", ""},
		}
		for _, row := range rows {
			problems, err := skipProblems(row.name+".go", []byte(row.source))
			if err != nil {
				t.Fatalf("%s: cannot parse the control source: %v", row.name, err)
			}
			switch {
			case row.problem == "" && len(problems) != 0:
				t.Fatalf("%s: the clean source must pass the scan, and it reported %v", row.name, problems)
			case row.problem != "" && len(problems) != 1:
				t.Fatalf("%s: the scan must report the skip or the import and nothing else, and it reported %v",
					row.name, problems)
			case row.problem != "" && !strings.Contains(problems[0], row.problem):
				t.Fatalf("%s: the scan reported %q, and the finding is %q", row.name, problems[0], row.problem)
			}
		}
	})
}

// skipProblems is the scan: every selector in `skipSelectors` wherever it is written, and any
// import whose decoded path is `reflect`, which is the one ordinary way to reach `Skip` without
// naming it. A case deliberately built to hide its own content is out of scope for a source
// scan; this is the limit, stated where the scan lives.
func skipProblems(path string, source []byte) ([]string, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, imported := range parsed.Imports {
		// The decoded path, not the literal: a raw-string import (`reflect`) is the same
		// package and would otherwise walk around this scan.
		decoded, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s has an unreadable import path %s: %v",
				files.Position(imported.Pos()), imported.Path.Value, err))
			continue
		}
		if decoded == "reflect" {
			problems = append(problems, fmt.Sprintf(
				"%s imports reflect, which is the one way to call Skip without naming it, and no case in this suite may skip",
				files.Position(imported.Pos())))
		}
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		selector, isSelector := node.(*ast.SelectorExpr)
		if !isSelector || !skipSelectors[selector.Sel.Name] {
			return true
		}
		problems = append(problems, fmt.Sprintf("%s: %s on %s stops a case without failing it, and no case in this suite may skip",
			files.Position(selector.Sel.Pos()), selector.Sel.Name, renderExpression(selector.X)))
		return true
	})
	return problems, nil
}

// renderExpression prints the receiver of a skip selector, so the diagnostic names the
// value being skipped rather than only the method.
func renderExpression(expression ast.Expr) string {
	var printed bytes.Buffer
	if err := printer.Fprint(&printed, token.NewFileSet(), expression); err != nil {
		return "an unprintable expression"
	}
	return printed.String()
}
