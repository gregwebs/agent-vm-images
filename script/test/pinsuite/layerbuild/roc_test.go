package layerbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func TestRocEnvironmentRefusals(t *testing.T) {
	section(t, "roc refusals do not follow the caller environment", func(t *testing.T) {
		if _, err := exec.LookPath("sha256sum"); err != nil {
			t.Fatal("sha256sum is required for the roc environment refusals")
		}
		ws := newWorkspace(t)
		root := filepath.Join(ws.root, "installers")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		rocVersion := "9.9.8"
		rocTop := "roc-linux_x86_64-" + rocVersion
		archiveShims := filepath.Join(root, "roc-archive-shims")
		dataDir := filepath.Join(archiveShims, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dataDir, "archive.tar.gz"),
			"the roc installer controls never read these bytes\n", 0o644)
		rocSum := sha256Of(t, filepath.Join(dataDir, "archive.tar.gz"))
		for _, tool := range []string{"dpkg", "curl", "tar"} {
			copyExecutable(t, suite.testtools, filepath.Join(archiveShims, tool))
		}
		writeTestFile(t, filepath.Join(dataDir, "listing"), strings.Join([]string{
			"drwxr-xr-x 0/0 0 2024-01-01 00:00 " + rocTop + "/",
			"-rw-r--r-- 0/0 1 2024-01-01 00:00 " + rocTop + "/LICENSE",
			"-rw-r--r-- 0/0 1 2024-01-01 00:00 " + rocTop + "/extra",
			"-rw-r--r-- 0/0 1 2024-01-01 00:00 " + rocTop + "/legal_details",
			"-rwxr-xr-x 0/0 1 2024-01-01 00:00 " + rocTop + "/roc",
			"",
		}, "\n"), 0o644)
		rocTrace := filepath.Join(dataDir, "trace")

		rocArchiveRefusal := func(label, script, tarOptions string) {
			writeTestFile(t, rocTrace, "", 0o644)
			env := map[string]string{
				"PATH":             archiveShims + ":" + os.Getenv("PATH"),
				"ROC_VERSION":      rocVersion,
				"ROC_AMD64_SHA256": rocSum,
				"ROC_PREFIX":       filepath.Join(root, "roc-"+label),
			}
			if tarOptions != "" {
				env["TAR_OPTIONS"] = tarOptions
			}
			logPath := filepath.Join(root, "roc-"+label+".log")
			status, output := runChild(t, []string{"bash", script}, suite.repoRoot, env, logPath)
			_ = output
			log := readTestFile(t, logPath)
			traceBody := readTestFile(t, rocTrace)
			check(t, "roc "+label+": the installer refuses", status != 0, fmt.Sprintf("status %d\n%s", status, log))
			check(t, "roc "+label+": the archive's entry set is what refused it",
				strings.Contains(log, "does not hold exactly the regular files"), log)
			check(t, "roc "+label+": nothing was extracted",
				countLinesContaining(traceBody, "extract") == 0, traceBody)
			prefixState := "absent"
			if _, err := os.Stat(filepath.Join(root, "roc-"+label)); err == nil {
				prefixState = "present"
			}
			check(t, "roc "+label+": the install prefix was never created", prefixState == "absent", prefixState)
		}
		installRoc := filepath.Join(suite.repoRoot, "examples/layers/roc-dev/install-roc.sh")
		rocArchiveRefusal("extra-member", installRoc, "")
		rocArchiveRefusal("extra-member-tar-options", installRoc, "--exclude=*/extra")

		original := readTestFile(t, installRoc)
		mutant := strings.ReplaceAll(original, `env -i PATH="$PATH" LC_ALL=C `, "")
		mutantPath := filepath.Join(root, "install-roc-no-env.sh")
		writeTestFile(t, mutantPath, mutant, 0o644)
		check(t, "roc extra-member: the mutant really has no emptied environment",
			countLinesContaining(mutant, "LC_ALL=C tar") == 0, mutant)
		writeTestFile(t, rocTrace, "", 0o644)
		mutantEnv := map[string]string{
			"PATH":             archiveShims + ":" + os.Getenv("PATH"),
			"ROC_VERSION":      rocVersion,
			"ROC_AMD64_SHA256": rocSum,
			"ROC_PREFIX":       filepath.Join(root, "roc-extra-member-mutant"),
			"TAR_OPTIONS":      "--exclude=*/extra",
		}
		mutantLog := filepath.Join(root, "roc-extra-member-mutant.log")
		mutantStatus, _ := runChild(t, []string{"bash", mutantPath}, suite.repoRoot, mutantEnv, mutantLog)
		mutantOutput := readTestFile(t, mutantLog)
		mutantTrace := readTestFile(t, rocTrace)
		check(t, "roc extra-member: only the emptied environment makes the entry set refuse",
			countLinesContaining(mutantOutput, "does not hold exactly the regular files") == 0, mutantOutput)
		check(t, "roc extra-member: without it the mutated installer reaches extraction",
			countLinesContaining(mutantTrace, "extract") == 1, mutantTrace)
		check(t, "roc extra-member: the mutant is stopped at extraction",
			mutantStatus != 0, fmt.Sprintf("status %d\n%s", mutantStatus, mutantOutput))

		urlShims := filepath.Join(ws.root, "installer-shims")
		if err := os.MkdirAll(urlShims, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"dpkg", "curl", "tar", "unzip"} {
			if err := os.Symlink(suite.testtools, filepath.Join(urlShims, tool)); err != nil {
				t.Fatal(err)
			}
		}
		urlTrace := filepath.Join(ws.root, "installer-trace")
		uppercase := strings.NewReplacer("a", "A", "b", "B", "c", "C", "d", "D", "e", "E", "f", "F").Replace(rocSum)
		check(t, "roc uppercase-digest: the control supplies an uppercase SHA-256",
			countRegexLines(uppercase, `^[0-9A-F]{64}$`) == 1, uppercase)
		uppercaseRefusal := func(label, digest string) {
			writeTestFile(t, urlTrace, "", 0o644)
			env := map[string]string{
				"PATH":             urlShims + ":" + os.Getenv("PATH"),
				"INSTALLER_TRACE":  urlTrace,
				"ROC_VERSION":      rocVersion,
				"ROC_AMD64_SHA256": digest,
				"ROC_PREFIX":       filepath.Join(root, "roc-"+label),
				"BASHOPTS":         "nocasematch",
			}
			logPath := filepath.Join(root, "roc-"+label+".log")
			status, _ := runChild(t, []string{"bash", "-O", "nocasematch", installRoc}, suite.repoRoot, env, logPath)
			log := readTestFile(t, logPath)
			traceBody := readTestFile(t, urlTrace)
			check(t, "roc "+label+": the installer refuses", status != 0, fmt.Sprintf("status %d\n%s", status, log))
			check(t, "roc "+label+": the digest shape is what refused it",
				strings.Contains(log, "the amd64 digest is not one lowercase SHA-256"), log)
			check(t, "roc "+label+": nothing was fetched",
				countLinesWithPrefix(traceBody, "curl ") == 0, traceBody)
			prefixState := "absent"
			if _, err := os.Stat(filepath.Join(root, "roc-"+label)); err == nil {
				prefixState = "present"
			}
			check(t, "roc "+label+": the install prefix was never created", prefixState == "absent", prefixState)
		}
		uppercaseRefusal("uppercase-digest", uppercase)
	})
}

func TestRocVerifierControls(t *testing.T) {
	section(t, "the roc verifier refuses what it was built to refuse", func(t *testing.T) {
		if err := exec.Command("stat", "-c", "%u:%g %a", "/").Run(); err != nil {
			t.Fatal("GNU stat (stat -c) required for the roc verifier controls")
		}
		if _, err := exec.LookPath("timeout"); err != nil {
			t.Fatal("GNU timeout required for the roc verifier controls")
		}
		ws := newWorkspace(t)
		_ = ws
		vroot, err := os.MkdirTemp("/tmp", "roc-verifier.")
		if err != nil {
			t.Fatalf("cannot create the verifier scratch: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(vroot) })
		rocVersion := "9.9.8"
		vprefix := filepath.Join(vroot, "roc")
		vbundle := filepath.Join(vroot, "bundle")
		vtrace := filepath.Join(vroot, "trace")
		vfixture := filepath.Join(vbundle, "data", "smoke", "Smoke.roc")
		for _, directory := range []string{filepath.Join(vprefix, "bin"), filepath.Join(vbundle, "data")} {
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		harness.CopyTree(t, filepath.Join(suite.repoRoot, "examples/layers/roc-dev/data/smoke"),
			filepath.Join(vbundle, "data", "smoke"))
		writeTestFile(t, filepath.Join(vprefix, "LICENSE"), "the verifier controls never read these bytes\n", 0o644)
		writeTestFile(t, filepath.Join(vprefix, "legal_details"), "the verifier controls never read these bytes\n", 0o644)
		if err := os.Chmod(vprefix, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(vprefix, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		treeOwner := strings.TrimSpace(commandOutput(t, "stat", "-c", "%u:%g", vprefix))
		wrongOwner := "0:0"
		if treeOwner == "0:0" {
			wrongOwner = "1:1"
		}
		rocVerifySource := func(destination, owner string) {
			body := readTestFile(t, filepath.Join(suite.repoRoot, "examples/layers/roc-dev/verify-toolchain.sh"))
			body = strings.ReplaceAll(body, "/opt/roc", vprefix)
			body = strings.ReplaceAll(body, " 0:0 ", " "+owner+" ")
			writeTestFile(t, destination, body, 0o644)
		}
		verifyScript := filepath.Join(vbundle, "verify-toolchain.sh")
		rocVerifySource(verifyScript, treeOwner)
		check(t, "roc verifier: the scratch copy carries no /opt/roc",
			countLinesContaining(readTestFile(t, verifyScript), "/opt/roc") == 0, verifyScript)
		copyExecutable(t, suite.testtools, filepath.Join(vprefix, "bin", "roc"))
		rocVerify := func(label, candidate, mode string) (int, string) {
			writeTestFile(t, vtrace, "", 0o644)
			if mode == "" {
				mode = "healthy"
			}
			env := map[string]string{
				"PATH":          filepath.Join(vprefix, "bin") + ":" + os.Getenv("PATH"),
				"FAKE_ROC_MODE": mode,
				"ROC_VERSION":   rocVersion,
			}
			logPath := filepath.Join(vroot, label+".log")
			status, _ := runChild(t, []string{"bash", candidate}, suite.repoRoot, env, logPath)
			return status, readTestFile(t, logPath)
		}
		status, healthyLog := rocVerify("healthy", verifyScript, "healthy")
		check(t, "roc verifier: the shimmed healthy toolchain passes", status == 0, fmt.Sprintf("status %d\n%s", status, healthyLog))
		check(t, "roc verifier: the completion banner is reached",
			strings.Contains(healthyLog, "== roc-dev layer sanity OK =="), healthyLog)
		traceHealthy := readTestFile(t, vtrace)
		for _, invocation := range []string{
			"roc version",
			"roc fmt --check " + vfixture,
			"roc check " + vfixture,
			"roc test " + vfixture,
			"roc experimental-lsp",
		} {
			check(t, fmt.Sprintf("roc verifier: it ran `%s`", invocation),
				countLinesContaining(traceHealthy, invocation) == 1, traceHealthy)
		}
		vexpects := countLinesWithPrefix(readTestFile(t, vfixture), "expect ")
		check(t, "roc verifier: the fixture carries exactly one expect", vexpects == 1, fmt.Sprintf("%d", vexpects))

		status, output := rocVerify("test-count", verifyScript, "test-count")
		check(t, "roc verifier test-count: a run that found no expect is refused", status != 0, fmt.Sprintf("status %d\n%s", status, output))
		check(t, "roc verifier test-count: the failing check is named",
			strings.Contains(output, fmt.Sprintf("roc test did not report %d passing expect(s)", vexpects)), output)

		status, output = rocVerify("lsp-short", verifyScript, "lsp-short")
		check(t, "roc verifier lsp-short: a truncated reply is refused", status != 0, fmt.Sprintf("status %d\n%s", status, output))
		check(t, "roc verifier lsp-short: the failing check is named",
			strings.Contains(output, "the language server did not send exactly the reviewed initialize and shutdown responses"), output)

		status, output = rocVerify("version", verifyScript, "version")
		check(t, "roc verifier version: a different build is refused", status != 0, fmt.Sprintf("status %d\n%s", status, output))
		check(t, "roc verifier version: the failing check names both strings",
			strings.Contains(output, fmt.Sprintf("roc version printed 'Roc compiler version 0.0.0-impostor', not the pinned %s", rocVersion)), output)

		if err := os.Chmod(filepath.Join(vprefix, "legal_details"), 0o700); err != nil {
			t.Fatal(err)
		}
		status, output = rocVerify("mode", verifyScript, "healthy")
		if err := os.Chmod(filepath.Join(vprefix, "legal_details"), 0o644); err != nil {
			t.Fatal(err)
		}
		check(t, "roc verifier mode: a writable installed file is refused", status != 0, fmt.Sprintf("status %d\n%s", status, output))
		check(t, "roc verifier mode: the failing check names the path and both modes",
			strings.Contains(output, fmt.Sprintf("legal_details is %s 700, not %s 644", treeOwner, treeOwner)), output)
		check(t, "roc verifier mode: the refusal comes before roc is invoked",
			readTestFile(t, vtrace) == "", readTestFile(t, vtrace))

		rootOwned := filepath.Join(vroot, "verify-toolchain-root-owned.sh")
		rocVerifySource(rootOwned, wrongOwner)
		status, output = rocVerify("root-owner", rootOwned, "healthy")
		check(t, "roc verifier root-owner: a tree it did not install is refused", status != 0, fmt.Sprintf("status %d\n%s", status, output))
		check(t, "roc verifier root-owner: the owner expectation is what refused it",
			strings.Contains(output, fmt.Sprintf("is %s 755, not %s 755", treeOwner, wrongOwner)), output)
		check(t, "roc verifier root-owner: nothing was invoked",
			readTestFile(t, vtrace) == "", readTestFile(t, vtrace))

		original := readTestFile(t, verifyScript)
		lines := strings.Split(original, "\n")
		var mutantLines []string
		inserted := false
		for _, line := range lines {
			mutantLines = append(mutantLines, line)
			if !inserted && line == "set -euo pipefail" {
				mutantLines = append(mutantLines, `if [ "${ROC_VERSION:-}" != 1 ]; then exit 0; fi`)
				inserted = true
			}
		}
		mutant := strings.Join(mutantLines, "\n")
		mutantPath := filepath.Join(vroot, "verify-toolchain-early-exit.sh")
		writeTestFile(t, mutantPath, mutant, 0o644)
		check(t, "roc verifier early-exit: the mutant carries the guard clause",
			countLinesContaining(mutant, "then exit 0; fi") == 1, mutant)
		diffOutput := commandOutputAllowFailure(t, "diff", mutantPath, verifyScript)
		check(t, "roc verifier early-exit: the mutant drops no line",
			countLinesWithPrefix(diffOutput, ">") == 0, diffOutput)
		check(t, "roc verifier early-exit: the mutant adds exactly the one line",
			countLinesWithPrefix(diffOutput, "<") == 1, diffOutput)

		status, output = rocVerify("early-exit", mutantPath, "test-count")
		check(t, "roc verifier early-exit: the issue regression passes what the committed script refused",
			status == 0, fmt.Sprintf("status %d\n%s", status, output))
		check(t, "roc verifier early-exit: it never reached the expect-count check",
			countLinesContaining(output, "did not report") == 0, output)
		check(t, "roc verifier early-exit: it printed no completion banner",
			countLinesContaining(output, "sanity OK") == 0, output)
	})
}

func commandOutput(t *testing.T, argv ...string) string {
	t.Helper()
	output, err := exec.Command(argv[0], argv[1:]...).Output()
	if err != nil {
		t.Fatalf("%v failed: %v", argv, err)
	}
	return string(output)
}

func commandOutputAllowFailure(t *testing.T, argv ...string) string {
	t.Helper()
	output, err := exec.Command(argv[0], argv[1:]...).Output()
	if err != nil {
		var exit *exec.ExitError
		if !errorAsExit(err, &exit) {
			t.Fatalf("%v failed: %v", argv, err)
		}
	}
	return string(output)
}

func errorAsExit(err error, target **exec.ExitError) bool {
	exit, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	*target = exit
	return true
}
