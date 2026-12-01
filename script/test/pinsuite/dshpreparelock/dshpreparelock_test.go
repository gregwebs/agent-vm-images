package dshpreparelock

// The cases, in the order the shell suite ran them. Each subtest keeps the shell case's
// name, so the pull request's disposition table maps one row to one Go case. One case can
// be run on its own, but a filtered selection is not a gate: it needs
// AGENT_VM_DSHPREPARELOCK_ALLOW_PARTIAL_RUN=1, because the case floor is only measurable
// over the whole suite.
//
// Every case stages its own prefix and drives the shipped entry point as a child process:
// no case calls a gate function, so a case can only fail because the programs are wrong.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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
		c := newCase(t, "equal")
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "")
		requireSuccess(t, result, "an equal selection must succeed without a manager")
		requireContains(t, result, "unchanged; reviewed inputs reused")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
	})

	run(t, "equal-explicit", func(t *testing.T) {
		c := newCase(t, "equal-explicit")
		before := c.prefixDigest(t)
		result := c.prepare(t, fixtureDSH, fixturePnpm)
		requireSuccess(t, result, "an explicitly equal selection must succeed")
		// The selection the driver reported is the assertion: a case that only asked for
		// status 0 and no writes would pass over a program that did nothing at all.
		requireContains(t, result, "prepare-lock.sh: dsh "+fixtureDSH+" unchanged; reviewed inputs reused")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})
}

// TestPrepareCallerConfiguration covers a caller HOME that carries its own npm/pnpm
// configuration: the manager must run with an invocation-private HOME/XDG, so the caller's
// registry setting cannot be discovered and its cache cannot be written.
func TestPrepareCallerConfiguration(t *testing.T) {
	run(t, "caller-config", func(t *testing.T) {
		c := newCase(t, "caller-config")
		c.writeResult(t, "tiny-dsh-previous", ".")
		for _, file := range []string{".npmrc", ".config/pnpm/rc"} {
			if _, err := os.Lstat(filepath.Join(c.home, file)); err != nil {
				t.Fatalf("caller config fixture is missing %s: %v", file, err)
			}
		}
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireSuccess(t, result, "a caller carrying its own manager configuration must be accepted")
		// The premise for the three assertions below: a changed selection starts a manager, so
		// an empty record would make "the manager never saw the caller HOME" true of a manager
		// that never ran.
		if blocks := c.callBlocks(t); len(blocks) == 0 {
			t.Fatalf("a changed selection must start a manager, and no call was recorded")
		}
		if recorded := c.recordedEnv(t, "HOME"); recorded == c.home {
			t.Fatalf("the manager saw the caller HOME: %s", recorded)
		}
		if recorded := c.recordedEnv(t, "XDG_CONFIG_HOME"); strings.HasPrefix(recorded, c.home) {
			t.Fatalf("the manager saw the caller XDG_CONFIG_HOME: %s", recorded)
		}
		if body := string(harness.ReadFile(t, filepath.Join(c.home, ".npm", "sentinel"))); body != "caller npm cache bytes\n" {
			t.Fatalf("the caller npm cache was modified: %q", body)
		}
	})
}

// TestPrepareCommittedBytes covers the committed inputs whose bytes no longer match their
// own pins: a build never re-pins them, and an equal selection still proves all four.
func TestPrepareCommittedBytes(t *testing.T) {
	run(t, "equal-broken-pin", func(t *testing.T) {
		c := newCase(t, "equal-broken-pin")
		appendFile(t, filepath.Join(c.prefix, "pnpm-workspace.yaml"), "drift\n")
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "")
		requireFailure(t, result, "an equal selection over drifted bytes must fail")
		requireContains(t, result, "bytes differ from reviewed pin")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})

	run(t, "equal-missing-pin", func(t *testing.T) {
		c := newCase(t, "equal-missing-pin")
		removeFile(t, filepath.Join(c.prefix, "pnpm-inputs.sha256"))
		result := c.prepare(t, "", "")
		requireFailure(t, result, "a missing pin must fail")
		c.requireManagerCalls(t, "")
	})

	run(t, "tampered-workspace", func(t *testing.T) {
		c := newCase(t, "tampered-workspace")
		c.writeResult(t, "tiny-dsh-previous", ".")
		appendFile(t, filepath.Join(c.prefix, "pnpm-workspace.yaml"), "\n")
		before := c.prefixDigest(t)
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireFailure(t, result, "a changed selection over drifted bytes must fail before any publication")
		requireContains(t, result, "bytes differ from reviewed pin")
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
	})
}

// TestPrepareUsage covers the argv grammar: three slots, at most one `--refresh-lock`, and
// an exact version. A caller word in a slot is a slot, not a flag.
func TestPrepareUsage(t *testing.T) {
	run(t, "usage", func(t *testing.T) {
		c := newCase(t, "usage")
		requireStatus(t, c.prepare(t), 2, "the arity guard must refuse one slot")
		requireStatus(t, c.prepare(t, "", "", "--bogus"), 2, "an unknown flag must be a usage refusal")
		requireStatus(t, c.prepare(t, "", "", "--refresh-lock", "--refresh-lock"), 2,
			"a duplicate flag must be a usage refusal")
		c.requireManagerCalls(t, "")
	})

	run(t, "argv-version-slot", func(t *testing.T) {
		c := newCase(t, "argv-version-slot")
		// A word in the version slot is a slot, not a flag: the hand parser ate this
		// `--source` with the next word as its value and reported one slot short (2).
		result := c.prepare(t, "--source", "0.1.5-rc.1")
		requireStatus(t, result, 1, "a caller word in the version slot must be the version refusal")
		requireContains(t, result, "not an exact version: '--source'")
		c.requireManagerCalls(t, "")
	})

	run(t, "bad-version", func(t *testing.T) {
		c := newCase(t, "bad-version")
		for _, bad := range []string{
			"latest", "next", "^1.2.3", "1.2", "https://x", "1.2.3 beta",
			"1.2.4\n||\n>=1.2.3", "01.2.3", "1.02.3", "1.2.03", "1.2.3-01",
		} {
			result := c.prepare(t, bad, "")
			requireFailure(t, result, "the selection "+fmt.Sprintf("%q", bad)+" must be refused")
			requireContains(t, result, "not an exact version")
		}
		c.requireManagerCalls(t, "")
	})
}

// TestPrepareCallerWords covers the entry point's `--`: every caller word is a driver slot,
// so a caller cannot name the source or the authorized contract directory, `--help` is
// nobody's flag, and the driver's own `--refresh-lock` still arrives.
func TestPrepareCallerWords(t *testing.T) {
	run(t, "argv-contract", func(t *testing.T) {
		c := newCase(t, "argv-contract")
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "", "--contract", suite.outside)
		requireStatus(t, result, 2, "a caller --contract must be the driver's usage refusal")
		requireContains(t, result, "usage: prepare-lock.sh PREFIX DSH_VERSION PNPM_VERSION [--refresh-lock]")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})

	run(t, "argv-source", func(t *testing.T) {
		c := newCase(t, "argv-source")
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "", "--source", filepath.Join(c.dir, "absent-source"))
		requireStatus(t, result, 2, "a caller --source must be the driver's usage refusal")
		requireContains(t, result, "usage: prepare-lock.sh PREFIX DSH_VERSION PNPM_VERSION [--refresh-lock]")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})

	// Without the entry point's `--`, go-arg answers a caller's `--help` with help text and
	// status 0 and the driver never runs.
	run(t, "argv-help", func(t *testing.T) {
		c := newCase(t, "argv-help")
		result := c.prepare(t, "", "", "--help")
		requireStatus(t, result, 2, "a caller --help must stay the driver's usage refusal")
		requireContains(t, result, "usage: prepare-lock.sh PREFIX DSH_VERSION PNPM_VERSION [--refresh-lock]")
		requireNoOutputContains(t, result, "Usage: recipe-contract dsh-prepare-lock", "go-arg help answered a caller word")
		c.requireManagerCalls(t, "")
	})

	// The driver's own option is the other half of that boundary: `--` makes the word
	// positional, so the driver's grammar accepts it and its reviewed resolution runs.
	run(t, "argv-refresh-lock", func(t *testing.T) {
		c := newCase(t, "argv-refresh-lock")
		c.writeResult(t, "tiny-dsh", leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		result := c.prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "the driver's own --refresh-lock must reach the grammar")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.2")
		c.requireSeed(t, "seed=none")
		c.requireResolutionFlags(t)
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
		c := newCase(t, "option-looking-prefix")
		result := c.prepareWithPrefix(t, "--help")
		requireFailure(t, result, "an option-looking prefix must fail today (#226)")
		if result.Status == 2 {
			t.Fatalf("#226 is fixed: the entry point refused an option-looking prefix with its own usage;"+
				" remove this case's defect assertion and assert the usage refusal instead\n%s", result.Report())
		}
		requireContains(t, result, "usage: pnpm-project.py contract-dir [-h] [prefixes ...]")
		requireContains(t, result, "/recipe-contract")
		c.requireManagerCalls(t, "")
	})
}

// TestPrepareBaseOwnership covers the two authorities the layer does not own: the base
// image owns the manager, and the committed manifest must agree with it.
func TestPrepareBaseOwnership(t *testing.T) {
	run(t, "pnpm-mismatch", func(t *testing.T) {
		c := newCase(t, "pnpm-mismatch")
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "11.12.0")
		requireFailure(t, result, "a compatibility slot disagreeing with the base pin must fail")
		requireContains(t, result, "disagrees with base pin")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})

	// The unsupported pin lives in its own fixture root, because the pin belongs to the
	// root the invocation is authorized against: the prefix moves with it.
	run(t, "manager12", func(t *testing.T) {
		c := newCase(t, "manager12")
		c.stageForeignRoot(t, "p-manager12")
		result := c.prepare(t, "", "")
		requireFailure(t, result, "an unsupported base manager must be refused")
		requireContains(t, result, "unsupported base manager selection: "+foreignPnpm)
		c.requireManagerCalls(t, "")
	})

	run(t, "base-pin-missing", func(t *testing.T) {
		c := newCase(t, "base-pin-missing")
		pin := filepath.Join(suite.fixtureRoot, "pnpm", "pin.json")
		hold := pin + ".hold"
		renameFile(t, pin, hold)
		t.Cleanup(func() { _ = os.Rename(hold, pin) })
		result := c.prepare(t, "", "")
		requireFailure(t, result, "a missing base pin must fail")
		c.requireManagerCalls(t, "")
	})

	run(t, "manifest-manager", func(t *testing.T) {
		c := newCase(t, "manifest-manager")
		c.jqFilter(t, `.packageManager = "pnpm@`+foreignPnpm+`"`,
			filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh", "package.json"),
			filepath.Join(c.prefix, "package.json"))
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "")
		requireFailure(t, result, "a manifest packageManager disagreeing with the base pin must fail")
		requireContains(t, result, "disagrees with base pin "+fixturePnpm)
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})
}

// TestPrepareAuthorization covers the fixture-root requirement and the prefix escape: the
// prefix is authorized by the scratch root, and a symlink waypoint inside it is refused
// rather than written through.
func TestPrepareAuthorization(t *testing.T) {
	run(t, "no-fixture-root", func(t *testing.T) {
		c := newCase(t, "no-fixture-root")
		c.run.fixtureRoot = ""
		result := c.prepare(t, "", "")
		requireFailure(t, result, "a fixture-root-less invocation must be refused")
		requireContains(t, result, "AGENT_VM_FIXTURE_ROOT or AGENT_VM_SCRATCH_ROOT required")
		c.requireManagerCalls(t, "")
	})

	run(t, "prefix-escape", func(t *testing.T) {
		c := newCase(t, "prefix-escape")
		escape := filepath.Join(suite.outside, "escape")
		mkdir(t, escape)
		harness.CopyFiles(t, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh"), escape)
		before := c.digest(t, escape, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"})
		link := filepath.Join(suite.fixtureRoot, "p-prefix-escape-link")
		if err := os.Symlink(escape, link); err != nil {
			t.Fatalf("cannot link the escaping prefix: %v", err)
		}
		t.Cleanup(func() { _ = os.Remove(link) })
		result := c.prepareWithPrefix(t, link, "", "")
		requireFailure(t, result, "a symlinked prefix must be refused")
		requireContains(t, result, "symlink waypoint")
		c.requireManagerCalls(t, "")
		if now := c.digest(t, escape, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"}); now != before {
			t.Fatalf("a symlinked prefix was written through:\n--- before\n%s\n--- after\n%s", before, now)
		}
	})
}

// TestPrepareHostileEnvironment covers the guard that runs before the argv grammar: an
// injected runtime, certificate or manager setting is a refusal, and an unreviewed
// package-manager input in the prefix is too.
func TestPrepareHostileEnvironment(t *testing.T) {
	run(t, "hostile-env", func(t *testing.T) {
		c := newCase(t, "hostile-env")
		preloadSentinel := filepath.Join(c.dir, "preload-sentinel")
		harness.WriteFile(t, filepath.Join(c.dir, "preload.js"), []byte("#!/bin/sh\ntouch "+preloadSentinel+"\n"))
		for _, injection := range []string{
			"NODE_OPTIONS=--require=" + filepath.Join(c.dir, "preload.js"),
			"NODE_PATH=" + c.dir,
			"BUN_OPTIONS=--x",
			"NODE_EXTRA_CA_CERTS=" + filepath.Join(c.dir, "ca.pem"),
			"SSL_CERT_FILE=" + filepath.Join(c.dir, "ca.pem"),
			"SSL_CERT_DIR=" + c.dir,
			"NODE_TLS_REJECT_UNAUTHORIZED=0",
			"npm_config_registry=https://evil.invalid",
			"PNPM_HOME=" + filepath.Join(c.dir, "pnpm-home"),
			"corepack_home=" + filepath.Join(c.dir, "cache"),
		} {
			name, value, _ := strings.Cut(injection, "=")
			c.run.env = map[string]string{name: value}
			result := c.prepare(t, "", "")
			requireFailure(t, result, "the injected environment "+injection+" must be refused")
			c.requireManagerCalls(t, "")
		}
		c.run.env = nil
		requireAbsent(t, preloadSentinel, "a Node preload executed")
		for _, hook := range []string{".npmrc", "pnpmfile.cjs", ".pnpmfile.mjs"} {
			harness.WriteFile(t, filepath.Join(c.prefix, hook), []byte("registry=https://evil.invalid\n"))
			before := c.prefixDigest(t)
			result := c.prepare(t, "", "")
			requireFailure(t, result, "the unreviewed input "+hook+" must be refused")
			requireContains(t, result, "unreviewed package-manager input")
			c.requireManagerCalls(t, "")
			c.requirePrefixUnchanged(t, before)
			removeFile(t, filepath.Join(c.prefix, hook))
		}
	})
}

// TestPrepareChangedSelection covers the changed selection: it stages the changed manifest
// and nothing else, so the resolution cannot keep a retained version or its current
// upstream metadata, and the comparison is a refresh.
func TestPrepareChangedSelection(t *testing.T) {
	run(t, "changed", func(t *testing.T) {
		c := newCase(t, "changed")
		c.writeResult(t, "tiny-dsh-previous", ".")
		before := c.prefixDigest(t)
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireSuccess(t, result, "a changed selection must publish")
		requireContains(t, result, "published four dsh inputs for 0.1.5-rc.1")
		c.requireResolutionFlags(t)
		if selection := manifestSelection(t, c.prefix); selection != "0.1.5-rc.1" {
			t.Fatalf("manifest selection did not change: %s", selection)
		}
		c.requireSeed(t, "seed=none")
		// The comparison mode must match how the graph was produced: a changed selection is
		// a refresh, because it re-resolved unseeded.
		requireContains(t, result, "dsh lock update: refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		if published, expected := string(harness.ReadFile(t, filepath.Join(c.prefix, "pnpm-inputs.sha256"))),
			c.digest(t, c.prefix, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"}); published != expected {
			t.Fatalf("published pins do not describe the published bytes:\n%s\n%s", published, expected)
		}
		if now := c.prefixDigest(t); now == before {
			t.Fatalf("the resolved lock was not published")
		}
		resolved := c.digest(t, filepath.Join(c.repo, "script", "test", "fixtures", "pnpm-lock", "tiny-dsh-previous"), []string{"pnpm-lock.yaml"})
		published := c.digest(t, c.prefix, []string{"pnpm-lock.yaml"})
		if selected := strings.Fields(published)[0]; selected != strings.Fields(resolved)[0] {
			t.Fatalf("the resolved lock was not published: %s != %s", published, resolved)
		}
		if recorded := c.recordedEnv(t, "PNPM_CONFIG_MINIMUM_RELEASE_AGE"); recorded != "1440" {
			t.Fatalf("policy default missing in the manager environment: %q", recorded)
		}
		if recorded := c.recordedEnv(t, "PNPM_CONFIG_TRUST_POLICY"); recorded != "no-downgrade" {
			t.Fatalf("trust policy missing: %q", recorded)
		}
		requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "lock-only preparation created node_modules")
		c.requireNoScratch(t)
	})

	// A changed selection may move a non-root edge inside a retained snapshot: the resolver
	// re-resolved without the lock, so that move is the resolution's own result. The same
	// resolution must still be refused when it moves a retained *archive*, which
	// refresh-retains-changed-metadata covers.
	run(t, "changed-moves-retained-snapshot", func(t *testing.T) {
		c := newCase(t, "changed-moves-retained-snapshot")
		c.rewritePrefixLock(t, leafRecord("1.0.0")+"\n    | "+dshLeafEdge(cordisLoader, "1.0.0"))
		c.writeResult(t, "tiny-dsh-previous", leafRecord("1.0.1")+"\n    | "+dshLeafEdge(cordisLoader, "1.0.1"))
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireSuccess(t, result, "a moved edge inside a retained snapshot must publish")
		c.requireSeed(t, "seed=none")
		requireContains(t, result, "dsh lock update: refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		if edge := lockValue(t, c.prefix, `.snapshots["`+cordisLoader+`"].dependencies.leaf`); edge != "1.0.1" {
			t.Fatalf("the moved retained-snapshot edge was not published: %s", edge)
		}
		c.requireNoScratch(t)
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
			c := newCase(t, row.name)
			c.writeResult(t, "tiny-dsh-previous", row.filter)
			before := c.prefixDigest(t)
			result := c.prepare(t, "0.1.5-rc.1", "")
			requireFailure(t, result, "the rejected result must not publish")
			requireContains(t, result, row.diagnostic)
			c.requirePrefixUnchanged(t, before)
			c.requireNoScratch(t)
		})
	}
}

// TestPrepareManagerFailures covers the manager's own failures: neither publishes, and the
// envelope's diagnostics are what a reader acts on.
func TestPrepareManagerFailures(t *testing.T) {
	run(t, "manager-failure", func(t *testing.T) {
		c := newCase(t, "manager-failure")
		c.writeResult(t, "tiny-dsh-previous", ".")
		c.run.failLock = true
		before := c.prefixDigest(t)
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireFailure(t, result, "a failed resolution must not publish")
		requireContains(t, result, "staged resolution failed")
		// The manager's own line and the envelope's hard-failure line are the evidence; a
		// port that swallowed them left the build log with only the verdict.
		requireContains(t, result, "stub pnpm: resolution failed")
		requireContains(t, result, "run-pnpm.sh: hard failure (status 7); no transport classification")
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
	})

	run(t, "manager-version-mismatch", func(t *testing.T) {
		c := newCase(t, "manager-version-mismatch")
		c.writeResult(t, "tiny-dsh-previous", ".")
		c.run.managerVersion = foreignPnpm
		before := c.prefixDigest(t)
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireFailure(t, result, "a manager that is not the base pin must be refused")
		requireContains(t, result, "manager is not the base pin "+fixturePnpm)
		c.requirePrefixUnchanged(t, before)
	})
}

// TestPrepareRefresh covers the developer refresh: an explicit re-resolution at the same
// or a changed selection, and the retained-metadata rule that a seed could only carry
// forward.
func TestPrepareRefresh(t *testing.T) {
	run(t, "refresh", func(t *testing.T) {
		c := newCase(t, "refresh")
		c.writeResult(t, "tiny-dsh", leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		result := c.prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "an explicit refresh at the same selection must publish")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.2")
		c.requireSeed(t, "seed=none")
		if recorded := lockValue(t, c.prefix, `.packages["leaf@1.0.0"]`); recorded == "" {
			t.Fatalf("refresh did not publish the re-resolved graph")
		}
	})

	run(t, "refresh-changed-selection", func(t *testing.T) {
		c := newCase(t, "refresh-changed-selection")
		c.writeResult(t, "tiny-dsh-previous", ".")
		result := c.prepare(t, "0.1.5-rc.1", "", "--refresh-lock")
		requireSuccess(t, result, "a refresh with a changed selection must publish")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		c.requireSeed(t, "seed=none")
		if selection := manifestSelection(t, c.prefix); selection != "0.1.5-rc.1" {
			t.Fatalf("manifest selection did not change: %s", selection)
		}
	})

	// A retained package whose upstream metadata moved leaves the graph only by being
	// replaced.
	run(t, "refresh-drops-changed-metadata", func(t *testing.T) {
		c := newCase(t, "refresh-drops-changed-metadata")
		c.rewritePrefixLock(t, leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		c.writeResult(t, "tiny-dsh", leafRecord("1.0.1")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.1"))
		result := c.prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "a replacement must be adopted")
		c.requireSeed(t, "seed=none")
		if recorded := lockValue(t, c.prefix, `.packages["leaf@1.0.1"]`); recorded == "" {
			t.Fatalf("the refresh did not adopt the replacement")
		}
		if recorded := lockValue(t, c.prefix, `.packages["leaf@1.0.0"]`); recorded != "" {
			t.Fatalf("the deprecated record survived the refresh")
		}
		if count := strings.TrimSpace(lockValue(t, c.prefix, `[.. | objects | select(has("deprecated"))] | length`)); count != "0" {
			t.Fatalf("the refresh published deprecated metadata: %s", count)
		}
	})

	// The same resolution that retains the record is refused: a seed can only carry the
	// moved metadata forward, and the rule does not absorb it.
	run(t, "refresh-retains-changed-metadata", func(t *testing.T) {
		c := newCase(t, "refresh-retains-changed-metadata")
		c.rewritePrefixLock(t, leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		before := c.prefixDigest(t)
		c.writeResultFromPrefix(t, `.packages["leaf@1.0.0"].deprecated = "upstream notice"`)
		result := c.prepare(t, "", "", "--refresh-lock")
		requireFailure(t, result, "a retained archive whose metadata moved must be refused")
		requireContains(t, result, "retained archive changed: leaf@1.0.0")
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
	})

	run(t, "refresh-orphan", func(t *testing.T) {
		c := newCase(t, "refresh-orphan")
		c.writeResult(t, "tiny-dsh", `.packages["orphan@1.0.0"] = {"resolution":{"integrity":"`+retainedIntegrity+`"}}`)
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "", "--refresh-lock")
		requireFailure(t, result, "a refresh result holding an orphan archive must be refused")
		requireContains(t, result, "orphan archive")
		c.requireSeed(t, "seed=none")
		c.requirePrefixUnchanged(t, before)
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
		c := newCase(t, "host-checkout")
		c.writeResult(t, "tiny-dsh", leafRecord("1.0.0")+"\n    | "+dshLeafEdge("@deepseek-ai/dsh@0.1.5-rc.2", "1.0.0"))
		c.run.hostCheckout = true
		if _, exported := c.prepareEnv()["AGENT_VM_FIXTURE_ROOT"]; exported {
			t.Fatalf("the host-checkout case must not export a fixture root")
		}
		before := c.prefixDigest(t)
		result := c.prepare(t, "", "", "--refresh-lock")
		requireSuccess(t, result, "an unchanged map must reach publication from a host checkout")
		requireContains(t, result, "refresh 0.1.5-rc.2 -> 0.1.5-rc.2")
		c.requireSeed(t, "seed=none")
		if c.managerCalls(t) == "" {
			t.Fatalf("the host-checkout refresh started no manager")
		}
		// The resolution's own change is what publication must have written: the committed
		// lock has no leaf archive, so its presence is the transaction's result and nothing
		// else's.
		if recorded := lockValue(t, c.prefix, `.packages["leaf@1.0.0"]`); recorded == "" {
			t.Fatalf("the host-checkout refresh did not publish the resolved graph")
		}
		if now := c.prefixDigest(t); now == before {
			t.Fatalf("the host-checkout refresh published no bytes")
		}
		if published, expected := string(harness.ReadFile(t, filepath.Join(c.prefix, "pnpm-inputs.sha256"))),
			c.digest(t, c.prefix, []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"}); published != expected {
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
		c := newCase(t, "publication-rollback")
		c.writeResult(t, "tiny-dsh-previous", ".")
		before := c.prefixDigest(t)
		modes := c.prefixModes(t)
		chmod(t, c.prefix, 0o555)
		result := c.prepare(t, "0.1.5-rc.1", "")
		chmod(t, c.prefix, 0o755)
		requireStatus(t, result, 3, "an incomplete rollback must exit 3")
		requireContains(t, result, "rollback is incomplete")
		c.requirePrefixUnchanged(t, before)
		// The retained material is the whole point of status 3, so it is read as a
		// recovery: one inventory, one entry per input, each naming this prefix's
		// destination, the committed bytes and mode it kept and the bytes it was writing.
		c.requireRecovery(t, modes)
		c.removeScratch(t)
	})

	// Status 1: the prefix is mutated after authorization, so publication refuses and
	// restores; the staged graph is discarded and the committed bytes stay.
	run(t, "publication-restored", func(t *testing.T) {
		c := newCase(t, "publication-restored")
		c.writeResult(t, "tiny-dsh-previous", ".")
		c.run.mutatePrefix = true
		before := c.prefixDigest(t)
		result := c.prepare(t, "0.1.5-rc.1", "")
		requireStatus(t, result, 1, "a restored publication failure must exit 1")
		requireContains(t, result, "publication failed")
		if err := os.Remove(filepath.Join(c.prefix, "node_modules")); err != nil {
			t.Fatalf("cannot remove the planted node_modules link: %v", err)
		}
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
	})
}

// TestPrepareSignals covers a signal during the resolution: the hook reports 143, the
// committed bytes stay, nothing is left behind and the resolver does not survive.
func TestPrepareSignals(t *testing.T) {
	run(t, "prepare-signal", func(t *testing.T) {
		c := newCase(t, "prepare-signal")
		c.writeResult(t, "tiny-dsh-previous", ".")
		// The envelope buffers the manager's stderr until it exits, so the manager's pid
		// file is the only live evidence that the resolution is running and the scratch
		// exists -- and this case has to prove it interrupted a running resolution, not a
		// startup that reported the same status.
		c.run.sleepLock = "5"
		c.run.pidFile = filepath.Join(c.dir, "manager.pid")
		before := c.prefixDigest(t)
		process := c.startPrepare(t, "0.1.5-rc.1", "")
		waitForFile(t, process, c.run.pidFile, 10*time.Second)
		process.Signal(syscall.SIGTERM)
		result := process.Wait(t)
		requireStatus(t, result, 143, "a signal during the resolution must exit 143")
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
		c.requireManagerGone(t)
	})
}

// TestInstallHappyPath covers the owning install hook's success: the exact report, the
// reviewed bytes, the direct bin target, the retained runtime payload and a caller HOME
// that was never written.
func TestInstallHappyPath(t *testing.T) {
	run(t, "install", func(t *testing.T) {
		c := newCase(t, "install")
		beforeHome := homeDigest(t, c.home)
		before := c.prefixDigest(t)
		result := c.install(t)
		requireSuccess(t, result, "the install hook must succeed")
		requireContains(t, result, "installed dsh "+fixtureDSH)
		c.requireFrozenInstallFlags(t)
		bin := filepath.Join(c.prefix, "node_modules", "@deepseek-ai", "dsh", "lib", "bin.js")
		info, err := os.Lstat(bin)
		if err != nil {
			t.Fatalf("the direct bin target is missing: %v", err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("the direct bin target is not executable: %s", info.Mode())
		}
		if info, err := os.Lstat(filepath.Join(c.prefix, "node_modules", ".pnpm")); err != nil || !info.IsDir() {
			t.Fatalf("runtime payload .pnpm was removed")
		}
		c.requirePrefixUnchanged(t, before)
		if now := homeDigest(t, c.home); now != beforeHome {
			t.Fatalf("the caller HOME was modified:\n--- before\n%s\n--- after\n%s", beforeHome, now)
		}
		c.requireNoScratch(t)
	})

	run(t, "install-changed", func(t *testing.T) {
		c := newCase(t, "install-changed")
		c.writeResult(t, "tiny-dsh-previous", ".")
		c.run.dshSlot = "0.1.5-rc.1"
		result := c.install(t)
		requireSuccess(t, result, "a changed selection must be prepared and installed")
		if selection := manifestSelection(t, c.prefix); selection != "0.1.5-rc.1" {
			t.Fatalf("changed selection was not prepared: %s", selection)
		}
		if version := jsonField(t, filepath.Join(c.prefix, "node_modules", "@deepseek-ai", "dsh", "package.json"), ".version"); version != "0.1.5-rc.1" {
			t.Fatalf("changed selection was not installed: %s", version)
		}
	})
}

// TestInstallSlots covers the slots the layer hands the hook and the helpers it needs: a
// compatibility slot that disagrees is refused, and a missing source or contract
// directory is named rather than reported as an interpreter error.
func TestInstallSlots(t *testing.T) {
	run(t, "install-pnpm-mismatch", func(t *testing.T) {
		c := newCase(t, "install-pnpm-mismatch")
		c.run.pnpmSlot = "11.12.0"
		before := c.prefixDigest(t)
		result := c.install(t)
		requireFailure(t, result, "a compatibility slot disagreeing with the base pin must fail")
		requireContains(t, result, "compatibility slot must equal base pin")
		c.requireManagerCalls(t, "")
		c.requirePrefixUnchanged(t, before)
	})

	run(t, "install-missing-contract", func(t *testing.T) {
		c := newCase(t, "install-missing-contract")
		c.run.contractDir = filepath.Join(suite.fixtureRoot, "absent-contract")
		result := c.install(t)
		requireFailure(t, result, "a missing contract directory must fail")
		requireContains(t, result, "no executable recipe-contract")
	})

	run(t, "install-no-source", func(t *testing.T) {
		c := newCase(t, "install-no-source")
		c.run.env = map[string]string{"AGENT_VM_DSH_SOURCE_DIR": filepath.Join(c.dir, "absent-source")}
		result := c.install(t)
		requireFailure(t, result, "a missing source directory must fail")
		requireContains(t, result, "dsh project helper is missing")
		c.requireManagerCalls(t, "")
	})
}

// layoutRows are the installed-layout defects the native checker owns. Each names what the
// manager actually wrote -- `manifest` must carry the mapping, `bins` the files, `symlink` the
// escape, `private` the private manager it planted -- and the checker's own diagnostic, so a row
// cannot be satisfied by an unrelated failure earlier in the hook.
//
// `install-missing` names the missing *bin target* and `install-no-package` names a missing
// package directory: the two shapes produce different ENOENTs, and a row that accepted either
// could pass on the wrong one (review, round 5). `install-private` witnesses the private *package*
// shape (`node_modules/pnpm`); the `node_modules/.bin/pnpm` file shape is a different defect the
// fake does not plant, and this suite does not claim it.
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
}

// TestInstallLayouts covers every installed-layout defect: the partial tree is removed and the
// hook reports hard, whether the payload maps its bin wrong, is missing its target, is missing
// its package at all, escapes the prefix through a symlink, or carries a second package manager.
func TestInstallLayouts(t *testing.T) {
	for _, row := range layoutRows {
		run(t, "install-"+row.layout, func(t *testing.T) {
			c := newCase(t, "install-"+row.layout)
			c.run.layout = row.layout
			before := c.prefixDigest(t)
			result := c.install(t)
			requireFailure(t, result, "the layout "+row.layout+" must fail the hook")
			// The row's premise: the manager really installed the malformed payload this row
			// is about, before the checker ran. Without it a failure from anywhere upstream
			// would satisfy the row.
			manifest := c.callFacts(t, c.installCall(t), "payload-manifest")
			if !strings.Contains(manifest, row.manifest) {
				t.Fatalf("the manager recorded the installed manifest %q, and the %s defect is %s",
					manifest, row.layout, row.manifest)
			}
			if bins := c.callFacts(t, c.installCall(t), "payload-bin-entries"); bins != row.bins {
				t.Fatalf("the manager recorded the installed bin entries %q, and the %s defect is %q",
					bins, row.layout, row.bins)
			}
			// A bin target that is a link is absolute, so the row names the suffix it must
			// carry; every other layout has a real file there.
			symlink := c.callFacts(t, c.installCall(t), "payload-bin-symlink")
			if row.symlink == "" && symlink != "" {
				t.Fatalf("the manager recorded a linked bin target %q, and the %s defect has none", symlink, row.layout)
			}
			if row.symlink != "" && !strings.HasSuffix(symlink, row.symlink) {
				t.Fatalf("the manager recorded the bin target as %q, and the %s defect links to something ending %q",
					symlink, row.layout, row.symlink)
			}
			// The private manager is recorded *after* it is planted, so the row names the one
			// this invocation actually put there.
			planted := c.callFacts(t, c.installCall(t), "private-manager")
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
				payload := c.callFacts(t, c.installCall(t), "payload-dir")
				named := strings.NewReplacer("{payload}", payload, "{prefix}", c.prefix).Replace(row.names)
				if !strings.Contains(result.Stdout+result.Stderr, named) {
					t.Fatalf("the %s diagnostic does not name %s\n%s", row.layout, named, result.Report())
				}
			case row.private != "":
				if !strings.Contains(result.Stdout+result.Stderr, planted) {
					t.Fatalf("the %s diagnostic does not name the private manager it planted at %s\n%s",
						row.layout, planted, result.Report())
				}
			}
			requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "layout "+row.layout+" left a partial node_modules")
			c.requirePrefixUnchanged(t, before)
			c.requireNoScratch(t)
		})
	}
}

// TestInstallFailures covers the install outcomes that must not be soft: a wrong installed
// version, a failed frozen install under either soft-fail setting, and a preparation whose
// rollback was incomplete collapsing to the hook's own 1.
func TestInstallFailures(t *testing.T) {
	run(t, "install-version-mismatch", func(t *testing.T) {
		c := newCase(t, "install-version-mismatch")
		c.run.installedVersion = "0.1.5-rc.3"
		result := c.install(t)
		requireFailure(t, result, "an installed version differing from the selection must fail")
		requireContains(t, result, "installed dsh version differs")
		requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "a version mismatch left a partial node_modules")
	})

	run(t, "install-failure", func(t *testing.T) {
		c := newCase(t, "install-failure")
		c.run.failInstall = true
		beforeHome := homeDigest(t, c.home)
		before := c.prefixDigest(t)
		result := c.install(t)
		requireFailure(t, result, "a failed frozen install must fail the hook")
		requireContains(t, result, "frozen install failed")
		// The envelope's own diagnostics are what a reader acts on: run-pnpm.sh publishes the
		// manager's line and its hard-failure line, so the hook's verdict must not be all
		// that is left of a failed production install.
		requireContains(t, result, "stub pnpm: install failed")
		requireContains(t, result, "run-pnpm.sh: hard failure (status 7); no transport classification")
		requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "a failed install left a partial node_modules")
		c.requirePrefixUnchanged(t, before)
		c.requireNoScratch(t)
		if now := homeDigest(t, c.home); now != beforeHome {
			t.Fatalf("the caller HOME was modified")
		}
	})

	for _, soft := range []string{"1", "0"} {
		run(t, "install-soft-"+soft, func(t *testing.T) {
			c := newCase(t, "install-soft-"+soft)
			c.run.failInstall = true
			c.run.softFail = soft
			result := c.install(t)
			requireFailure(t, result, "soft-fail "+soft+" must not change a hard install failure")
			requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "soft-fail "+soft+" left a partial node_modules")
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
		c := newCase(t, "install-preparation-rollback")
		c.writeResult(t, "tiny-dsh-previous", ".")
		c.run.dshSlot = "0.1.5-rc.1"
		before := c.prefixDigest(t)
		modes := c.prefixModes(t)
		chmod(t, c.prefix, 0o555)
		result := c.install(t)
		chmod(t, c.prefix, 0o755)
		requireFailure(t, result, "an incomplete preparation rollback must fail the hook")
		requireStatus(t, result, 1, "an incomplete preparation rollback must collapse to 1 in the install hook")
		// The hook's status 1 is the collapse, so the preparation's own evidence is what
		// says the failure was an incomplete publication and not a refusal before one:
		// the refresh line proves it resolved and reached the comparison, the rollback
		// line proves the transaction ran, and the retained recovery proves status 3.
		// A hook that returned 1 before preparing leaves none of the three.
		requireContains(t, result, "dsh lock update: refresh 0.1.5-rc.2 -> 0.1.5-rc.1")
		requireContains(t, result, "prepare-lock.sh: publication rollback is incomplete; staged inputs and recovery retained")
		c.requireRecovery(t, modes)
		requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "a failed preparation created node_modules")
		c.requirePrefixUnchanged(t, before)
		// The preparation's status-3 material is retained by design; removing it here is
		// what keeps the shared fixture root clean for the next case.
		c.removeScratch(t)
	})
}

// TestInstallSignals covers a signal during the frozen install: 143, no partial payload,
// and a manager that does not recreate the tree after the hook is gone.
func TestInstallSignals(t *testing.T) {
	run(t, "install-signal", func(t *testing.T) {
		c := newCase(t, "install-signal")
		// The fake manager creates the tree and then blocks, so the case can prove it
		// interrupted a running install rather than a startup.
		c.run.sleep = "3"
		before := c.prefixDigest(t)
		process := c.startInstall(t)
		waitForFile(t, process, filepath.Join(c.prefix, "node_modules"), 10*time.Second)
		process.Signal(syscall.SIGTERM)
		result := process.Wait(t)
		requireStatus(t, result, 143, "a signal during the install must exit 143")
		requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "a signal left a partial node_modules")
		c.requirePrefixUnchanged(t, before)
		// The interrupted manager must not rebuild the payload once the hook is gone: the
		// envelope runs it in its own session and is killed as a group.
		time.Sleep(3500 * time.Millisecond)
		requireAbsent(t, filepath.Join(c.prefix, "node_modules"), "the interrupted manager recreated node_modules")
		c.requireNoScratch(t)
	})
}

// TestStoreRecording is the control for the store assertion every manager-driven row makes.
//
// Each row stages a real scratch layout under the suite's fixture root, drives the fake manager
// with one argv and one HOME, and asserts both what the manager recorded and the checker's
// verdict on it, including the reason for a refusal: a row refused for the wrong reason proves
// nothing. The identity in every row is a directory the fixture created, never a value the
// driver chose, and the two link shapes are here because a spelling alone cannot tell a private
// scratch from a symlink to someone else's.
func TestStoreRecording(t *testing.T) {
	runCase(t, func(t *testing.T) {
		c := newCase(t, "store-recording")
		root := c.run.fixtureRoot
		scratch := func(name string) string {
			directory := filepath.Join(root, "dsh-control-"+name)
			for _, child := range []string{"home", "store", "state", "cache"} {
				mkdir(t, filepath.Join(directory, child))
			}
			t.Cleanup(func() { removeTree(t, directory) })
			return directory
		}
		first := scratch("first")
		shared := filepath.Join(root, "shared-cache")
		mkdir(t, shared)
		t.Cleanup(func() { removeTree(t, shared) })
		elsewhere := filepath.Join(suite.outside, "dsh-other", "store")
		run := func(name string, argv []string, home string) (string, storeFacts) {
			record := filepath.Join(t.TempDir(), "env.log")
			c.runFixture(t, harness.Spec{
				Argv:  append([]string{filepath.Join(root, "pnpm-fake")}, argv...),
				Dir:   t.TempDir(),
				Clean: true,
				Env: map[string]string{
					"PATH":                  suite.tools + ":/usr/bin:/bin",
					"STUB_ENV_LOG":          record,
					"AGENT_VM_FIXTURE_ROOT": root,
					"HOME":                  home,
				},
			})
			read := func(key string) string {
				for _, line := range strings.Split(string(harness.ReadFile(t, record)), "\n") {
					if value, found := strings.CutPrefix(line, key+"="); found {
						return value
					}
				}
				t.Fatalf("%s recorded no %s", name, key)
				return ""
			}
			scratches := strings.Fields(read("scratches"))
			resolved := strings.Fields(read("scratch-reals"))
			if len(resolved) != len(scratches) {
				t.Fatalf("%s: %d scratches and %d resolved forms", name, len(scratches), len(resolved))
			}
			return read("effective-store"), storeFacts{
				scratches: scratches, resolved: resolved,
				home: read("HOME"), homeReal: read("home-real"), homeLink: read("home-link"),
				store: read("effective-store"), storeLink: read("store-link"),
				storeParentReal: read("store-parent-real"), root: root,
			}
		}
		for _, row := range []struct {
			name       string
			argv       []string
			home       string
			want       string
			refused    bool
			diagnostic string
		}{
			{"two-token", []string{"--store-dir", filepath.Join(first, "store")}, filepath.Join(first, "home"),
				filepath.Join(first, "store"), false, ""},
			{"equals", []string{"--store-dir=" + filepath.Join(first, "store")}, filepath.Join(first, "home"),
				filepath.Join(first, "store"), false, ""},
			{"last-wins", []string{"--store-dir", elsewhere, "--store-dir", filepath.Join(first, "store")},
				filepath.Join(first, "home"), filepath.Join(first, "store"), false, ""},
			{"store-wrong-sibling", []string{"--store-dir", filepath.Join(first, "cache")},
				filepath.Join(first, "home"), filepath.Join(first, "cache"), true, "store is spelled"},
			{"duplicate-outside", []string{"--store-dir", filepath.Join(first, "store"), "--store-dir", elsewhere},
				filepath.Join(first, "home"), elsewhere, true, "store is spelled"},
			{"after-separator", []string{"--", "--store-dir", filepath.Join(first, "store")},
				filepath.Join(first, "home"), "", true, "saw no --store-dir"},
			{"traversal", []string{"--store-dir", filepath.Join(first, "store") + "/../../outside/store"},
				filepath.Join(first, "home"), filepath.Join(first, "store") + "/../../outside/store", true,
				"store is spelled"},
			{"missing-value", []string{"--store-dir", filepath.Join(first, "store"), "--store-dir"},
				filepath.Join(first, "home"), missingStoreValue, true, "with no value"},
			// The wrong sibling: right scratch, wrong leaf. Only the spelling rule can see it,
			// because the parent resolves to the scratch either way -- which is why these rows
			// exist and why each spelling rule has its own message.
			{"home-normalised", []string{"--store-dir", filepath.Join(first, "store")},
				first + "/./home", filepath.Join(first, "store"), true, "HOME is spelled"},
			{"home-wrong-sibling", []string{"--store-dir", filepath.Join(first, "store")},
				filepath.Join(first, "state"), filepath.Join(first, "store"), true, "HOME is spelled"},
			{"home-elsewhere", []string{"--store-dir", filepath.Join(first, "store")},
				filepath.Join(suite.outside, "home"), filepath.Join(first, "store"), true,
				"HOME is spelled"},
		} {
			recorded, facts := run(row.name, row.argv, row.home)
			if recorded != row.want {
				t.Fatalf("%s: the manager recorded %q, want %q: %v", row.name, recorded, row.want, row.argv)
			}
			err := storeProblem(facts)
			switch {
			case row.refused && err == nil:
				t.Fatalf("%s: the store %q must be refused (%s), and the checker accepted it",
					row.name, recorded, row.diagnostic)
			case row.refused && !strings.Contains(err.Error(), row.diagnostic):
				t.Fatalf("%s: refused for the wrong reason: %v", row.name, err)
			case !row.refused && err != nil:
				t.Fatalf("%s: the store %q must be accepted, and the checker refused it: %v", row.name, recorded, err)
			}
		}

		// Two scratches: HOME and the store both moved to the second one, which still leaves
		// this invocation's own scratch beside it. The refusal must be the ambiguity, not a
		// later check that would have fired anyway.
		second := scratch("second")
		recorded, facts := run("moved-both", []string{"--store-dir", filepath.Join(second, "store")},
			filepath.Join(second, "home"))
		if recorded != filepath.Join(second, "store") {
			t.Fatalf("moved-both: the manager recorded %q", recorded)
		}
		if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("moved-both: two scratches must be refused as ambiguous, and the check said: %v", err)
		}
		removeTree(t, second)
		removeTree(t, first)

		// A store that is a symlink inside a real invocation: the spelling is this
		// invocation's own and the bytes are not.
		linked := scratch("linked")
		removeTree(t, filepath.Join(linked, "store"))
		if err := os.Symlink(shared, filepath.Join(linked, "store")); err != nil {
			t.Fatalf("cannot link the store: %v", err)
		}
		recorded, facts = run("symlinked-store", []string{"--store-dir", filepath.Join(linked, "store")},
			filepath.Join(linked, "home"))
		if recorded != filepath.Join(linked, "store") {
			t.Fatalf("symlinked-store: the manager recorded %q", recorded)
		}
		if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "store is a symlink") {
			t.Fatalf("symlinked-store: a store that is a symlink must be refused by name, and the check said: %v", err)
		}
		removeTree(t, linked)

		// A decoy: the only dsh-* entry is a symlink to a suite-owned directory, and the
		// manager's HOME and store are inside the target. Both halves of the enumeration see
		// the link, and it is refused by name rather than certified.
		decoy := filepath.Join(root, "dsh-decoy")
		if err := os.Symlink(shared, decoy); err != nil {
			t.Fatalf("cannot link the decoy: %v", err)
		}
		t.Cleanup(func() { _ = os.Remove(decoy) })
		recorded, facts = run("decoy", []string{"--store-dir", filepath.Join(shared, "store")},
			filepath.Join(shared, "home"))
		if recorded != filepath.Join(shared, "store") {
			t.Fatalf("decoy: the manager recorded %q", recorded)
		}
		if err := storeProblem(facts); err == nil || !strings.Contains(err.Error(), "scratch is a symlink") {
			t.Fatalf("decoy: a symlinked scratch must be refused by name, and the check said: %v", err)
		}
		removeFile(t, decoy)
	})
}

// TestRecoveryValidation is the control for the recovery check the two status-3 rows make. It
// stages the recovery those rows read, byte for byte, and then asserts that the two corruptions
// a reader can name are refused: entries whose staged halves are swapped wholesale, and a mode
// that was never the destination's. A check that only proved presence would accept both.
func TestRecoveryValidation(t *testing.T) {
	runCase(t, func(t *testing.T) {
		c := newCase(t, "recovery-validation")
		// The validator finds the recovery by the inventory at the top of one retained
		// scratch, and the staged project by the `prefix` directory of another, so the
		// control stages them where a status-3 publication would leave them.
		recovery := filepath.Join(suite.fixtureRoot, "dsh-validation-recovery")
		staged := filepath.Join(suite.fixtureRoot, "dsh-validation-staged", "prefix")
		modes := make(map[string]os.FileMode, len(reviewedInputs))
		for index, name := range reviewedInputs {
			destination := filepath.Join(c.prefix, name)
			modes[name] = fileMode(t, destination)
			harness.WriteFile(t, filepath.Join(staged, name), []byte("staged "+name+"\n"))
			harness.WriteFile(t, filepath.Join(recovery, "backup-"+fmt.Sprint(index)),
				harness.ReadFile(t, destination))
			harness.WriteFile(t, filepath.Join(recovery, "staged-"+fmt.Sprint(index)),
				[]byte("staged "+name+"\n"))
		}
		honest := make([]recoveryInventory, 0, len(reviewedInputs))
		for index, name := range reviewedInputs {
			destination := filepath.Join(c.prefix, name)
			digest := harness.SHA256Hex(harness.ReadFile(t, destination))
			mode := int(modes[name].Perm())
			honest = append(honest, recoveryInventory{
				Destination: destination,
				Source:      filepath.Join(staged, name),
				Backup:      filepath.Join(recovery, "backup-"+fmt.Sprint(index)),
				Staged:      filepath.Join(recovery, "staged-"+fmt.Sprint(index)),
				Existed:     true,
				Mode:        &mode,
				SHA256:      &digest,
			})
		}
		writeInventory(t, filepath.Join(recovery, "inventory.json"), honest)
		if err := c.recoveryProblem(t, modes); err != nil {
			t.Fatalf("the honest recovery must be accepted: %v", err)
		}

		// Entries 0 and 1 with their staged halves swapped wholesale: each entry still
		// agrees with itself, and only a check that matches an entry to its input sees it.
		swapped := append([]recoveryInventory{}, honest...)
		swapped[0].Source, swapped[1].Source = swapped[1].Source, swapped[0].Source
		swapped[0].Staged, swapped[1].Staged = swapped[1].Staged, swapped[0].Staged
		writeInventory(t, filepath.Join(recovery, "inventory.json"), swapped)
		if err := c.recoveryProblem(t, modes); err == nil {
			t.Fatalf("a recovery whose entries are swapped between inputs must be refused")
		}

		// A mode that was never the destination's: restoring it would publish the wrong
		// permissions, which is the failure the retained recovery exists to prevent.
		invented := append([]recoveryInventory{}, honest...)
		zero := 0
		invented[0].Mode = &zero
		writeInventory(t, filepath.Join(recovery, "inventory.json"), invented)
		if err := c.recoveryProblem(t, modes); err == nil {
			t.Fatalf("a recovery that records a mode the destination never had must be refused")
		}
		writeInventory(t, filepath.Join(recovery, "inventory.json"), honest)

		// A staged source that is a symlink to an outside file holding the same bytes: a
		// digest comparison alone blesses it, and the recovery would then depend on bytes
		// that are not in the retained project.
		outside := filepath.Join(suite.outside, "recovery-source")
		harness.WriteFile(t, outside, harness.ReadFile(t, filepath.Join(staged, reviewedInputs[0])))
		removeFile(t, filepath.Join(staged, reviewedInputs[0]))
		if err := os.Symlink(outside, filepath.Join(staged, reviewedInputs[0])); err != nil {
			t.Fatalf("cannot link the staged source: %v", err)
		}
		if err := c.recoveryProblem(t, modes); err == nil {
			t.Fatalf("a staged source that is a symlink to outside bytes must be refused")
		}
		removeFile(t, filepath.Join(staged, reviewedInputs[0]))
		harness.WriteFile(t, filepath.Join(staged, reviewedInputs[0]), []byte("staged "+reviewedInputs[0]+"\n"))
		if err := c.recoveryProblem(t, modes); err != nil {
			t.Fatalf("the honest recovery must be accepted again: %v", err)
		}
	})
}

// writeInventory writes one recovery inventory.
func writeInventory(t *testing.T, path string, inventory []recoveryInventory) {
	t.Helper()
	body, err := json.MarshalIndent(inventory, "", "  ")
	if err != nil {
		t.Fatalf("cannot render the recovery inventory: %v", err)
	}
	harness.WriteFile(t, path, append(body, '\n'))
}

// fileMode is one path's mode.
func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("cannot stat %s: %v", path, err)
	}
	return info.Mode()
}

// entryPointRunners are the only functions that may call into the harness: the two that start a
// shipped entry point (and check the manager calls the run made), the one that drives the fake
// manager for the store controls, and the two that run a fixture tool.
var entryPointRunners = map[string]bool{
	"runEntry":   true,
	"startEntry": true,
	"runFixture": true,
	"digest":     true,
	"jqValue":    true,
	"jqFilter":   true,
}

// TestEntryPointIsChecked is the control over the choke point: a shipped entry point is only ever
// run through runEntry or startEntry, and both check every manager call the run made.
//
// It is a syntax scan because trusting each row to call the checker is the seam that came back
// three times: `prepareWithPrefix`, `startPrepare` and `startInstall` returned results nobody had
// checked, so a leaked private state stayed green (review, rounds 7 and 8). A row cannot reach the
// harness itself, so it cannot skip the check.
func TestEntryPointIsChecked(t *testing.T) {
	runCase(t, func(t *testing.T) {
		_, thisFile, _, ok := runtime.Caller(0)
		if !ok {
			t.Fatal("cannot locate this package's own source")
		}
		directory := filepath.Dir(thisFile)
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("cannot read this package: %v", err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(directory, entry.Name())
			calls, err := harnessCalls(path, harness.ReadFile(t, path))
			if err != nil {
				t.Fatalf("cannot parse %s: %v", path, err)
			}
			for _, call := range calls {
				if entryPointRunners[call.function] {
					continue
				}
				t.Errorf("%s: %s runs the harness from %s, and only %v may: a row that starts an entry point itself can forget the check",
					call.position, call.what, call.function, allowedRunners())
			}
		}
	})
}

// harnessCall is one call into the harness, with the function it lives in.
type harnessCall struct {
	function string
	what     string
	position string
}

// harnessCalls lists every harness.Run and harness.Start in one source file.
func harnessCalls(path string, source []byte) ([]harnessCall, error) {
	files := token.NewFileSet()
	parsed, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var calls []harnessCall
	for _, declaration := range parsed.Decls {
		function, isFunction := declaration.(*ast.FuncDecl)
		if !isFunction || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			selector, isSelector := node.(*ast.SelectorExpr)
			if !isSelector {
				return true
			}
			receiver, isName := selector.X.(*ast.Ident)
			if !isName || receiver.Name != "harness" || (selector.Sel.Name != "Run" && selector.Sel.Name != "Start") {
				return true
			}
			calls = append(calls, harnessCall{
				function: function.Name.Name,
				what:     "harness." + selector.Sel.Name,
				position: files.Position(selector.Sel.Pos()).String(),
			})
			return true
		})
	}
	return calls, nil
}

// allowedRunners names the allowlist in a diagnostic.
func allowedRunners() []string {
	names := make([]string, 0, len(entryPointRunners))
	for name := range entryPointRunners {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestFactBinding is the control over payload-fact ownership: a fact belongs to the call that
// produced it, and a fact block that names another call is refused.
//
// Binding a fact to "whatever block closed last" is what let an install's payload facts land on the
// identity call while the install call had none (review, round 8). The three records below are that
// shape, its inverse, and a fact that names a call nobody ran.
func TestFactBinding(t *testing.T) {
	runCase(t, func(t *testing.T) {
		c := newCase(t, "fact-binding")
		block := func(index int, extra string) string {
			return fmt.Sprintf("call=%d\nscratches=%s\nscratch-reals=%s\ncall-end=%d\n%s",
				index, c.prefix, c.prefix, index, extra)
		}
		fact := func(call int, key, value string) string {
			return fmt.Sprintf("fact-call=%d\n%s=%s\nfact-end=%d\n", call, key, value, call)
		}
		// The call that produced the fact owns it.
		harness.WriteFile(t, c.envLog, []byte(block(1, "")+block(2, fact(2, "payload-manifest", "own"))))
		blocks, err := parseCallBlocks(c.envLog)
		if err != nil {
			t.Fatalf("the honest record must parse: %v", err)
		}
		if len(blocks) != 2 || blocks[1].facts["payload-manifest"] != "own" || blocks[0].facts["payload-manifest"] != "" {
			t.Fatalf("a fact must belong to its own call: %+v", blocks)
		}
		// The same fact on the identity call: the install call has none, and the reader must not
		// borrow it.
		harness.WriteFile(t, c.envLog, []byte(block(1, fact(1, "payload-manifest", "borrowed"))+block(2, "")))
		blocks, err = parseCallBlocks(c.envLog)
		if err != nil {
			t.Fatalf("the record must parse: %v", err)
		}
		if blocks[1].facts["payload-manifest"] != "" {
			t.Fatalf("a fact on call 1 must not be readable as call 2's: %+v", blocks[1])
		}
		// A fact that names a call nobody ran is a record defect, not a fact.
		harness.WriteFile(t, c.envLog, []byte(block(1, fact(9, "payload-manifest", "x"))))
		if _, err := parseCallBlocks(c.envLog); err == nil {
			t.Fatalf("a fact block naming a call that was never recorded must be refused")
		}
		// The shortfall diagnostic counts in words, never as a negative number.
		if short := blockShortfall(2, 1); !strings.Contains(short, "1 call(s) were never checked") {
			t.Fatalf("a missing block must be reported as a shortfall, and it read %q", short)
		}
		if surplus := blockShortfall(1, 2); !strings.Contains(surplus, "surplus") || strings.Contains(surplus, "-") {
			t.Fatalf("a surplus block must be reported as a surplus and never as a negative count: %q", surplus)
		}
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
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatalf("cannot read this package: %v", err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(directory, entry.Name())
			problems, err := skipProblems(path, harness.ReadFile(t, path))
			if err != nil {
				t.Fatalf("cannot parse %s: %v", path, err)
			}
			for _, problem := range problems {
				t.Errorf("%s", problem)
			}
		}
	})
}

// TestSkipScan is the control for the package scan. It feeds the scanner sources with the three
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
