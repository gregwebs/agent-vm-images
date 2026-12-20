package layerbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerURLDiagnostics(t *testing.T) {
	section(t, "installer URL diagnostics", func(t *testing.T) {
		if _, err := exec.LookPath("sha256sum"); err != nil {
			t.Fatal("sha256sum is required for the installer URL diagnostics")
		}
		ws := newWorkspace(t)
		shims := filepath.Join(ws.root, "installer-shims")
		trace := filepath.Join(ws.root, "installer-trace")
		root := filepath.Join(ws.root, "installers")
		if err := os.MkdirAll(shims, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"dpkg", "curl", "tar", "unzip"} {
			if err := os.Symlink(suite.testtools, filepath.Join(shims, tool)); err != nil {
				t.Fatal(err)
			}
		}
		controlVersion := "0.0.0-control"
		zeros := strings.Repeat("0", 64)
		kacheVersion := "9.9.9"
		rocVersion := "9.9.8"
		kacheData := filepath.Join(root, "kache-pin")
		if err := os.MkdirAll(kacheData, 0o755); err != nil {
			t.Fatal(err)
		}
		keySource := filepath.Join(suite.repoRoot, "examples/layers/rust-dev/data/kache/release-key.asc")
		keyDestination := filepath.Join(kacheData, "release-key.asc")
		writeTestFile(t, keyDestination, readTestFile(t, keySource), 0o644)
		keySHA := sha256Of(t, keyDestination)
		for _, host := range []string{"x86_64", "aarch64"} {
			writeTestFile(t, filepath.Join(kacheData, fmtKacheSidecar(host)),
				fmtSidecar(zeros, host), 0o644)
		}
		runInstaller := func(script, mode, logPath string) int {
			writeTestFile(t, trace, "", 0o644)
			env := map[string]string{
				"PATH":                       shims + ":" + os.Getenv("PATH"),
				"INSTALLER_TRACE":            trace,
				"FAKE_CURL_MODE":             mode,
				"VERUS_RELEASE":              controlVersion,
				"VERUS_SHA256":               zeros,
				"VERUS_DIR":                  filepath.Join(root, "verus"),
				"GO_VERSION":                 controlVersion,
				"GO_AMD64_SHA256":            zeros,
				"GO_ARM64_SHA256":            zeros,
				"GO_PREFIX":                  filepath.Join(root, "go"),
				"GOLANGCI_LINT_VERSION":      controlVersion,
				"GOLANGCI_LINT_AMD64_SHA256": zeros,
				"GOLANGCI_LINT_ARM64_SHA256": zeros,
				"GO_TOOLS_BIN":               filepath.Join(root, "go-tools"),
				"KACHE_VERSION":              kacheVersion,
				"KACHE_AMD64_SHA256":         zeros,
				"KACHE_ARM64_SHA256":         zeros,
				"KACHE_RELEASE_CERT_SHA256":  keySHA,
				"KACHE_DIR":                  filepath.Join(root, "kache"),
				"KACHE_DATA":                 kacheData,
				"ROC_VERSION":                rocVersion,
				"ROC_AMD64_SHA256":           zeros,
				"ROC_ARM64_SHA256":           zeros,
				"ROC_PREFIX":                 filepath.Join(root, "roc"),
			}
			status, _ := runChild(t, []string{"bash", script}, suite.repoRoot, env, logPath)
			return status
		}
		expectedURL := func(name string) string {
			switch name {
			case "verus":
				return "https://github.com/verus-lang/verus/releases/download/release/" + controlVersion + "/verus-" + controlVersion + "-x86-linux.zip"
			case "go":
				return "https://go.dev/dl/go" + controlVersion + ".linux-amd64.tar.gz"
			case "golangci-lint":
				return "https://github.com/golangci/golangci-lint/releases/download/v" + controlVersion + "/golangci-lint-" + controlVersion + "-linux-amd64.tar.gz"
			case "kache":
				return "https://github.com/kunobi-ninja/kache/releases/download/v" + kacheVersion + "/kache-x86_64-unknown-linux-musl.tar.gz"
			case "roc":
				return "https://github.com/roc-lang/roc/releases/download/" + rocVersion + "/roc-linux_x86_64-" + rocVersion + ".tar.gz"
			}
			return ""
		}
		scriptFor := map[string]string{
			"verus":         "examples/layers/rust-dev/install-verus.sh",
			"go":            "examples/layers/go-dev/install-go.sh",
			"golangci-lint": "examples/layers/go-dev/install-golangci-lint.sh",
			"kache":         "examples/layers/rust-dev/install-kache.sh",
			"roc":           "examples/layers/roc-dev/install-roc.sh",
		}
		for _, name := range []string{"verus", "go", "golangci-lint", "kache", "roc"} {
			script := filepath.Join(suite.repoRoot, scriptFor[name])
			if name == "verus" {
				body := readTestFile(t, script)
				repointed := strings.Replace(body, `archive="/tmp/`, `archive="`+root+`/`, 1)
				scratchScript := filepath.Join(root, "install-verus.sh")
				writeTestFile(t, scratchScript, repointed, 0o644)
				script = scratchScript
				check(t, "the "+name+" control writes inside the scratch tree",
					strings.Contains(readTestFile(t, script), `archive="`+root+`/`), readTestFile(t, script))
			}
			url := expectedURL(name)
			for _, mode := range []string{"404", "wrong-bytes"} {
				logPath := filepath.Join(root, name+"-"+mode+".log")
				status := runInstaller(script, mode, logPath)
				log := readTestFile(t, logPath)
				traceBody := readTestFile(t, trace)
				check(t, name+" "+mode+": the installer refuses", status != 0, fmt.Sprintf("status %d\n%s", status, log))
				check(t, name+" "+mode+": the log names the exact URL",
					strings.Contains(log, "fetch "+url), log)
				check(t, name+" "+mode+": curl was given that exact URL",
					strings.Contains(traceBody, url), traceBody)
				check(t, name+" "+mode+": nothing was extracted",
					countLinesWithPrefix(traceBody, "tar ")+countLinesWithPrefix(traceBody, "unzip ") == 0,
					traceBody)
				if mode == "404" {
					check(t, name+" 404: the HTTP error is visible", strings.Contains(log, "404"), log)
				} else {
					check(t, name+" wrong-bytes: the digest check refused the bytes",
						strings.Contains(log, "FAILED"), log)
				}
			}
			if name == "kache" || name == "roc" {
				state := "absent"
				if _, err := os.Stat(filepath.Join(root, name)); err == nil {
					state = "present"
				}
				check(t, name+": a refused download installs nothing", state == "absent", state)
			}
		}
		rocRefusal := func(label, version, digest, message string) {
			writeTestFile(t, trace, "", 0o644)
			env := map[string]string{
				"PATH":             shims + ":" + os.Getenv("PATH"),
				"INSTALLER_TRACE":  trace,
				"ROC_VERSION":      version,
				"ROC_AMD64_SHA256": digest,
				"ROC_PREFIX":       filepath.Join(root, "roc"),
			}
			logPath := filepath.Join(root, "roc-"+label+".log")
			status, _ := runChild(t, []string{"bash", filepath.Join(suite.repoRoot, "examples/layers/roc-dev/install-roc.sh")},
				suite.repoRoot, env, logPath)
			log := readTestFile(t, logPath)
			traceBody := readTestFile(t, trace)
			check(t, "roc "+label+": the installer refuses", status != 0, fmt.Sprintf("status %d\n%s", status, log))
			check(t, "roc "+label+": the refusal names the input", strings.Contains(log, message), log)
			check(t, "roc "+label+": nothing was fetched",
				countLinesWithPrefix(traceBody, "curl ") == 0, traceBody)
		}
		rocRefusal("mutable-version", "latest", zeros, "ROC_VERSION is not a release tag: latest")
		rocRefusal("smuggled-record", rocVersion, zeros+"  /dev/null\n"+zeros,
			"the amd64 digest is not one lowercase SHA-256")
	})
}

func fmtKacheSidecar(host string) string {
	return "kache-" + host + "-unknown-linux-musl.tar.gz.sha256"
}

func fmtSidecar(digest, host string) string {
	return digest + "  kache-" + host + "-unknown-linux-musl.tar.gz\n"
}

func sha256Of(t *testing.T, path string) string {
	t.Helper()
	command := exec.Command("sha256sum", path)
	output, err := command.Output()
	if err != nil {
		t.Fatalf("sha256sum %s failed: %v", path, err)
	}
	fields := strings.Fields(string(output))
	if len(fields) == 0 {
		t.Fatalf("sha256sum %s printed nothing", path)
	}
	return fields[0]
}
