// Command tools is the Chrome MCP fixture's multi-call fake for docker, curl
// and gh. Every interface assertion it enforces is recorded as a violation
// event on failure so the suite fails on a fixture mismatch whatever the
// product's exit status.
package main

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const nextVersion = "9.9.9"

const lockTemplate = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: false
  excludeLinksFromLockfile: false

importers:

  .:
    dependencies:
      chrome-devtools-mcp:
        specifier: %s
        version: %s

packages:

  chrome-devtools-mcp@%s:
    resolution: {integrity: sha512-%s}
    engines: {node: ^20.19.0 || ^22.12.0 || >=23}
    hasBin: true

snapshots:

  chrome-devtools-mcp@%s: {}
`

const bundleText = `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"fixture":"chrome-mcp-upgrade"},"dsseEnvelope":{"payload":"fixture"}}` + "\n"

var tokenVars = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GH_HOST"}

func tarball(version, mode string) []byte {
	if mode == "bad" {
		return []byte("fixture tarball chrome-devtools-mcp@" + version + " (not the published bytes)\n")
	}
	return []byte("fixture tarball chrome-devtools-mcp@" + version + "\n")
}

func integrity(version string) string {
	sum := sha512.Sum512(tarball(version, "ok"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func lockText(version, integrityValue, extra string) string {
	if integrityValue == "" {
		integrityValue = integrity(version)
	}
	text := fmt.Sprintf(lockTemplate, version, version, version, integrityValue, version)
	if extra != "" {
		text = strings.Replace(text, "packages:\n\n", "packages:\n\n  "+extra+"@1.0.0:\n    resolution: {integrity: sha512-Zml4dHVyZQ==}\n", 1)
		text = strings.Replace(text, "snapshots:\n\n", "snapshots:\n\n  "+extra+"@1.0.0: {}\n", 1)
	}
	return text
}

func attestationsDocument(mode string) (string, bool) {
	slsa := map[string]any{"predicateType": "https://slsa.dev/provenance/v1", "bundle": json.RawMessage(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","verificationMaterial":{"fixture":"chrome-mcp-upgrade"},"dsseEnvelope":{"payload":"fixture"}}`)}
	var entries []any
	switch mode {
	case "none":
		return "", false
	case "one":
		entries = []any{slsa}
	case "two":
		entries = []any{slsa, slsa}
	case "zero":
		entries = []any{map[string]any{"predicateType": "https://spdx.dev/Document", "bundle": slsa["bundle"]}}
	default:
		entries = []any{slsa}
	}
	body, err := json.Marshal(map[string]any{"attestations": entries})
	if err != nil {
		fail(err.Error())
	}
	return string(body), true
}

type provenance struct {
	Repo, Workflow, Issuer, SLSA, Registry string
}

func identity() (provenance, error) {
	root := os.Getenv("AVM_CHROME_ROOT")
	raw, err := os.ReadFile(filepath.Join(root, "script", "build", "chrome-mcp-provenance.sh"))
	if err != nil {
		return provenance{}, err
	}
	values := map[string]string{}
	pattern := regexp.MustCompile(`(?m)^(CHROME_MCP_[A-Z_]+)=(.*)$`)
	for _, match := range pattern.FindAllStringSubmatch(string(raw), -1) {
		values[match[1]] = match[2]
	}
	return provenance{
		Repo: values["CHROME_MCP_TRUSTED_REPO"], Workflow: values["CHROME_MCP_TRUSTED_WORKFLOW"],
		Issuer: values["CHROME_MCP_TRUSTED_ISSUER"], SLSA: values["CHROME_MCP_SLSA"],
		Registry: values["CHROME_MCP_REGISTRY"],
	}, nil
}

type containerState struct {
	Live bool   `json:"live"`
	Exit *int   `json:"exit"`
	Root string `json:"root"`
}

type dockerDocument struct {
	Containers map[string]containerState `json:"containers"`
}

func logPath() string { return os.Getenv("AVM_CHROME_LOG") }

func appendLine(path string, data []byte) error {
	handle, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	_, err = handle.Write(data)
	return err
}

func logEvent(kind string, value any) {
	line, err := json.Marshal(map[string]any{"kind": kind, "value": value})
	if err != nil {
		fail(err.Error())
	}
	if err := appendLine(logPath(), append(line, '\n')); err != nil {
		fail(err.Error())
	}
}

func violate(message string) {
	line, err := json.Marshal(map[string]any{"kind": "violation", "value": message})
	if err != nil {
		fmt.Fprintln(os.Stderr, message)
		os.Exit(1)
	}
	_ = appendLine(logPath(), append(line, '\n'))
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func fail(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func statePath() string { return os.Getenv("AVM_CHROME_STATE") }

func state() dockerDocument {
	raw, err := os.ReadFile(statePath())
	if err == nil && strings.TrimSpace(string(raw)) != "" {
		var document dockerDocument
		if err := json.Unmarshal(raw, &document); err != nil {
			violate(err.Error())
		}
		if document.Containers == nil {
			document.Containers = map[string]containerState{}
		}
		return document
	}
	return dockerDocument{Containers: map[string]containerState{}}
}

func save(document dockerDocument) {
	body, err := json.Marshal(document)
	if err != nil {
		violate(err.Error())
	}
	if err := os.WriteFile(statePath(), body, 0o644); err != nil {
		violate(err.Error())
	}
}

func firstContainer(document dockerDocument) string {
	keys := make([]string, 0, len(document.Containers))
	for key := range document.Containers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}

func blockPoint(point string) {
	if os.Getenv("AVM_CHROME_BLOCK") != point {
		return
	}
	witness := os.Getenv("AVM_CHROME_BLOCK_WITNESS")
	release := os.Getenv("AVM_CHROME_BLOCK_GO")
	if err := os.WriteFile(witness, []byte(point), 0o644); err != nil {
		violate(err.Error())
	}
	deadline := time.Now().Add(120 * time.Second)
	for {
		if _, err := os.Stat(release); err == nil {
			return
		}
		if time.Now().After(deadline) {
			violate("the harness never released fixture block " + point)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func expectArgs(condition bool, args []string, detail string) {
	if !condition {
		violate("unexpected fake docker argv " + detail + ": " + fmt.Sprint(args))
	}
}

func docker(args []string) int {
	logEvent("docker", args)
	document := state()
	containers := document.Containers
	if len(args) > 0 && args[0] == "version" {
		expectArgs(len(args) == 3 && args[1] == "-f" && args[2] == "{{.Server.Arch}}", args, "version")
		fmt.Println("arm64")
		return 0
	}
	if len(args) > 0 && args[0] == "create" {
		ok := len(args) >= 5 &&
			args[1] == "--platform" && (args[2] == "linux/arm64" || args[2] == "linux/amd64") &&
			regexp.MustCompile(`^ghcr\.io/gregwebs/agent-vm-standard@sha256:[0-9a-f]{64}$`).MatchString(args[3]) &&
			strings.Join(args[4:], "\x00") == strings.Join([]string{"sh", "/work/chrome-devtools-mcp.sh", "resolve", "/work/project"}, "\x00")
		expectArgs(ok, args, "create")
		cid := fmt.Sprintf("fixture%02d", len(containers)+1)
		root := filepath.Join(os.Getenv("AVM_CHROME_CONTAINERS"), cid)
		if err := os.MkdirAll(root, 0o755); err != nil {
			violate(err.Error())
		}
		containers[cid] = containerState{Live: true, Exit: nil, Root: root}
		save(document)
		fmt.Println(cid)
		return 0
	}
	cid := firstContainer(document)
	if cid == "" {
		violate("no container was created before " + fmt.Sprint(args))
	}
	entry := containers[cid]
	if len(args) > 0 && args[0] == "cp" {
		expectArgs(len(args) == 3, args, "cp")
		source, destination := args[1], args[2]
		root := entry.Root
		if strings.Contains(source, ":") {
			expectArgs(source == cid+":/work/project/pnpm-lock.yaml", args, "cp out")
			inner := filepath.Join(root, strings.TrimPrefix(strings.SplitN(source, ":", 2)[1], "/"))
			body, err := os.ReadFile(inner)
			if err != nil {
				violate("the container never resolved a lock: " + inner)
			}
			if err := os.WriteFile(destination, body, 0o644); err != nil {
				violate(err.Error())
			}
			return 0
		}
		expectArgs(strings.HasPrefix(destination, cid+":"), args, "cp in")
		if _, err := os.Stat(filepath.Join(root, "work")); err == nil {
			violate("the container context is not fresh: " + destination)
		}
		target := filepath.Join(root, strings.TrimPrefix(strings.SplitN(destination, ":", 2)[1], "/"))
		if err := copyTree(source, target); err != nil {
			violate(err.Error())
		}
		staged := filepath.Join(root, "work", "project")
		entries, err := os.ReadDir(staged)
		if err != nil {
			violate(err.Error())
		}
		var names []string
		for _, item := range entries {
			names = append(names, item.Name())
		}
		sort.Strings(names)
		if strings.Join(names, "\x00") != strings.Join([]string{"package.json", "pnpm-workspace.yaml"}, "\x00") {
			violate("the container must resolve a lock-free proposal")
		}
		return 0
	}
	if len(args) >= 2 && args[0] == "start" && args[1] == "-a" {
		mode := os.Getenv("AVM_CHROME_START")
		if mode == "" {
			mode = "ok"
		}
		staged := filepath.Join(entry.Root, "work", "project")
		switch mode {
		case "sleep":
			fmt.Println("fixture resolve is blocked")
			blockPoint("resolve")
		case "exit1", "exit124":
			fmt.Println("fixture resolve failed")
			code := 0
			if mode == "exit1" {
				code = 1
			} else {
				code = 124
			}
			entry.Exit = &code
			containers[cid] = entry
			save(document)
			return code
		default:
			raw, err := os.ReadFile(filepath.Join(staged, "package.json"))
			if err != nil {
				violate(err.Error())
			}
			var manifest map[string]any
			if err := json.Unmarshal(raw, &manifest); err != nil {
				violate(err.Error())
			}
			dependencies, _ := manifest["dependencies"].(map[string]any)
			selection, _ := dependencies["chrome-devtools-mcp"].(string)
			lockMode := os.Getenv("AVM_CHROME_LOCK")
			if lockMode == "" {
				lockMode = "next"
			}
			var text string
			switch lockMode {
			case "same":
				text = lockText(selection, "", "")
			case "two-packages":
				text = lockText(nextVersion, "", "left-pad")
			default:
				text = lockText(nextVersion, "", "")
			}
			if err := os.WriteFile(filepath.Join(staged, "pnpm-lock.yaml"), []byte(text), 0o644); err != nil {
				violate(err.Error())
			}
			fmt.Printf("chrome-devtools-mcp@%s: lock resolved\n", selection)
		}
		zero := 0
		entry.Exit = &zero
		containers[cid] = entry
		save(document)
		return 0
	}
	if len(args) > 0 && args[0] == "inspect" {
		expectArgs(len(args) == 4 && args[1] == "-f" && args[2] == "{{.State.ExitCode}}" && args[3] == cid, args, "inspect")
		recorded := 0
		if entry.Exit != nil {
			recorded = *entry.Exit
		}
		fmt.Println(recorded)
		return 0
	}
	if len(args) >= 2 && args[0] == "rm" && args[1] == "-f" {
		entry.Live = false
		containers[cid] = entry
		save(document)
		return 0
	}
	violate("unexpected fake docker argv: " + fmt.Sprint(args))
	return 1
}

func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, body, info.Mode().Perm())
	})
}

func curl(args []string) int {
	logEvent("curl", args)
	expected, err := identity()
	if err != nil {
		violate(err.Error())
	}
	if len(args) < 2 || args[0] != "-fsS" || args[1] != "--max-time" {
		violate("unexpected fake curl argv: " + fmt.Sprint(args))
	}
	output := ""
	for index, argument := range args {
		if argument == "-o" && index+1 < len(args) {
			output = args[index+1]
		}
	}
	url := args[len(args)-1]
	if url == expected.Registry+"/chrome-devtools-mcp" {
		fmt.Println(`{"name": "chrome-devtools-mcp", "dist-tags": {"latest": "9.9.9", "beta": "1.0.1"}}`)
		return 0
	}
	tarballPattern := regexp.MustCompile(`^` + regexp.QuoteMeta(expected.Registry) + `/chrome-devtools-mcp/-/chrome-devtools-mcp-(.+)\.tgz$`)
	if match := tarballPattern.FindStringSubmatch(url); match != nil {
		if output == "" {
			violate("tarball download has no output path: " + fmt.Sprint(args))
		}
		mode := os.Getenv("AVM_CHROME_TARBALL")
		if mode == "" {
			mode = "ok"
		}
		if err := os.WriteFile(output, tarball(match[1], mode), 0o644); err != nil {
			violate(err.Error())
		}
		return 0
	}
	attestationPattern := regexp.MustCompile(`^` + regexp.QuoteMeta(expected.Registry) + `/-/npm/v1/attestations/chrome-devtools-mcp@(.+)$`)
	if !attestationPattern.MatchString(url) {
		violate("unexpected fake curl url: " + url)
	}
	mode := os.Getenv("AVM_CHROME_ATTESTATIONS")
	if mode == "" {
		mode = "one"
	}
	document, present := attestationsDocument(mode)
	if !present {
		fmt.Fprintln(os.Stderr, "404 Not Found")
		return 22
	}
	fmt.Println(document)
	return 0
}

func gh(args []string) int {
	logEvent("gh", args)
	expected, err := identity()
	if err != nil {
		violate(err.Error())
	}
	if len(args) < 2 || args[0] != "attestation" || args[1] != "verify" {
		violate("unexpected fake gh argv: " + fmt.Sprint(args))
	}
	if len(args) < 3 {
		violate("unexpected fake gh argv: " + fmt.Sprint(args))
	}
	tarballPath := args[2]
	rest := args[3:]
	bundlePath := ""
	for index, argument := range rest {
		if argument == "--bundle" && index+1 < len(rest) {
			bundlePath = rest[index+1]
		}
	}
	version := os.Getenv("AVM_CHROME_VERSION")
	wantRest := []string{
		"--bundle", bundlePath, "--digest-alg", "sha512",
		"--repo", expected.Repo,
		"--signer-workflow", expected.Workflow,
		"--source-ref", "refs/tags/chrome-devtools-mcp-v" + version,
		"--cert-oidc-issuer", expected.Issuer,
		"--deny-self-hosted-runners", "--format", "json",
	}
	if bundlePath == "" || strings.Join(rest, "\x00") != strings.Join(wantRest, "\x00") {
		violate("unexpected fake gh argv: " + fmt.Sprint(args))
	}
	config := os.Getenv("GH_CONFIG_DIR")
	info, err := os.Stat(config)
	if err != nil || !info.IsDir() {
		violate("GH_CONFIG_DIR must be a directory")
	}
	entries, err := os.ReadDir(config)
	if err != nil || len(entries) != 0 {
		violate("GH_CONFIG_DIR must be empty: " + config)
	}
	workRoot, err := filepath.EvalSymlinks(os.Getenv("AVM_CHROME_WORK_ROOT"))
	if err != nil {
		violate(err.Error())
	}
	configResolved, err := filepath.EvalSymlinks(config)
	if err != nil {
		violate(err.Error())
	}
	if !strings.HasPrefix(configResolved, workRoot+string(os.PathSeparator)) {
		violate("GH_CONFIG_DIR is not under the work root: " + configResolved)
	}
	for _, name := range tokenVars {
		if _, present := os.LookupEnv(name); present {
			violate("a credential leaked into the verification: " + name)
		}
	}
	if os.Getenv("GH_PROMPT_DISABLED") != "1" {
		violate("GH_PROMPT_DISABLED must be 1")
	}
	if os.Getenv("GH_NO_UPDATE_NOTIFIER") != "1" {
		violate("GH_NO_UPDATE_NOTIFIER must be 1")
	}
	bundleBytes, err := os.ReadFile(bundlePath)
	if err != nil || string(bundleBytes) != bundleText {
		violate("the verified bundle is not the fetched one")
	}
	tarballBytes, err := os.ReadFile(tarballPath)
	if err != nil {
		violate(err.Error())
	}
	sum := sha512.Sum512(tarballBytes)
	digest := hex.EncodeToString(sum[:])
	logEvent("gh-verified", map[string]any{"subject": digest})
	mode := os.Getenv("AVM_CHROME_GH")
	if mode == "" {
		mode = "ok"
	}
	if mode == "fail" {
		fmt.Fprintln(os.Stderr, "Error: verifying bundle: tlog entry has no matching log entry")
		return 1
	}
	if mode == "wrong-subject" {
		other := sha512.Sum512([]byte("not the artifact"))
		digest = hex.EncodeToString(other[:])
	}
	statement := []any{map[string]any{"verificationResult": map[string]any{
		"statement": map[string]any{
			"predicateType": expected.SLSA,
			"subject": []any{map[string]any{
				"name": "pkg:npm/chrome-devtools-mcp@" + version, "digest": map[string]any{"sha512": digest},
			}},
		},
	}}}
	body, err := json.Marshal(statement)
	if err != nil {
		violate(err.Error())
	}
	fmt.Println(string(body))
	return 0
}

func main() {
	name := filepath.Base(os.Args[0])
	args := os.Args[1:]
	switch name {
	case "docker":
		os.Exit(docker(args))
	case "curl":
		os.Exit(curl(args))
	case "gh":
		os.Exit(gh(args))
	default:
		violate("unexpected fake tool: " + name)
	}
}
