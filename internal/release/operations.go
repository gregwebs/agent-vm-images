package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var Root = detectRoot()

func detectRoot() string {
	if executable, err := os.Executable(); err == nil {
		resolved, err := filepath.EvalSymlinks(executable)
		if err != nil {
			resolved = executable
		}
		binDir := filepath.Dir(resolved)
		if filepath.Base(binDir) == "avm-release-bin" && filepath.Base(filepath.Dir(binDir)) == "target" {
			return filepath.Dir(filepath.Dir(binDir))
		}
		directory := filepath.Dir(resolved)
		for {
			if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
				return directory
			}
			parent := filepath.Dir(directory)
			if parent == directory {
				break
			}
			directory = parent
		}
	}
	if working, err := os.Getwd(); err == nil {
		directory := working
		for {
			if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
				return directory
			}
			parent := filepath.Dir(directory)
			if parent == directory {
				break
			}
			directory = parent
		}
		return working
	}
	return "."
}

const (
	StandardImage      = "ghcr.io/gregwebs/agent-vm-standard"
	RehearsalRefPrefix = "refs/heads/test/release-standard/"
	BuildCALabel       = "org.agent-vm.build-ca.sha256"
)

var BuildTrustArguments = []string{"BUILD_CA_SHA256", "CA_SHIM_CACHEBUST"}

type RunOptions struct {
	Output  string
	Timeout time.Duration
	Env     map[string]string
	Stdin   []byte
}

var runCommand = defaultRun

func defaultRun(ctx context.Context, argv []string, options RunOptions) ([]byte, error) {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 1800 * time.Second
	}
	childCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	var env []string
	if options.Env != nil {
		env = envSlice(options.Env)
	}
	if options.Output == "" {
		command := exec.CommandContext(childCtx, argv[0], argv[1:]...)
		command.Env = env
		if options.Stdin != nil {
			command.Stdin = bytes.NewReader(options.Stdin)
		}
		stdout := &limitedWriter{}
		stderr := &limitedWriter{}
		command.Stdout = stdout
		command.Stderr = stderr
		err := command.Run()
		status := 0
		if err != nil {
			var exitError *exec.ExitError
			if errors.As(err, &exitError) {
				status = exitError.ExitCode()
			} else if childCtx.Err() != nil {
				status = 124
			} else {
				return nil, err
			}
		}
		emitTrace(ctx, argv, status, stdout.Bytes(), stderr.Bytes())
		if status != 0 {
			return nil, &CommandError{Argv: argv, Code: status, Stderr: stderr.Bytes()}
		}
		return stdout.Bytes(), nil
	}
	handle, err := os.Create(options.Output)
	if err != nil {
		return nil, err
	}
	writeLine := func(value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		_, err = handle.Write(append(encoded, '\n'))
		return err
	}
	if err := writeLine(map[string]any{"argv": argv, "started_at": time.Now().Unix()}); err != nil {
		_ = handle.Close()
		return nil, err
	}
	command := exec.CommandContext(childCtx, argv[0], argv[1:]...)
	command.Env = env
	command.Stdout = handle
	command.Stderr = handle
	if options.Stdin != nil {
		command.Stdin = bytes.NewReader(options.Stdin)
	}
	err = command.Run()
	status := 0
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			status = exitError.ExitCode()
		} else if childCtx.Err() != nil {
			status = 124
		} else {
			_ = handle.Close()
			return nil, err
		}
	}
	seconds := time.Since(started).Seconds()
	if err := writeLine(map[string]any{"status": status, "seconds": seconds}); err != nil {
		_ = handle.Close()
		return nil, err
	}
	if err := handle.Close(); err != nil {
		return nil, err
	}
	if status != 0 {
		return nil, &CommandError{Argv: argv, Code: status}
	}
	return nil, nil
}

func Run(ctx context.Context, argv []string, options RunOptions) ([]byte, error) {
	return runCommand(ctx, argv, options)
}

func DockerEndpoint(value any) (string, error) {
	contexts, err := sequence(value, "Docker context inspection")
	if err != nil {
		return "", err
	}
	if len(contexts) != 1 {
		return "", errors.New("Docker context inspection: exactly one context required") //nolint:staticcheck // diagnostic names Docker
	}
	contextObject, err := mapping(contexts[0], "Docker context")
	if err != nil {
		return "", err
	}
	endpoints, err := mapping(contextObject["Endpoints"], "Docker context endpoints")
	if err != nil {
		return "", err
	}
	docker, err := mapping(endpoints["docker"], "Docker context docker endpoint")
	if err != nil {
		return "", err
	}
	host, ok := docker["Host"].(string)
	if !ok || !strings.HasPrefix(host, "unix://") {
		return "", errors.New("Docker context: explicit local Unix endpoint required") //nolint:staticcheck // diagnostic names Docker
	}
	return host, nil
}

func BuildxPlugin(value any) (string, error) {
	rawPlugins, err := sequence(value, "Docker CLI plugins")
	if err != nil {
		return "", err
	}
	matches := make([]map[string]any, 0)
	for _, raw := range rawPlugins {
		plugin, err := mapping(raw, "Docker CLI plugin")
		if err != nil {
			return "", err
		}
		if plugin["Name"] == "buildx" {
			matches = append(matches, plugin)
		}
	}
	if len(matches) != 1 {
		return "", errors.New("Docker CLI plugins: exactly one named buildx plugin required") //nolint:staticcheck // diagnostic names Docker
	}
	path, ok := matches[0]["Path"].(string)
	if !ok || path == "" {
		return "", errors.New("Docker buildx plugin: nonempty executable path required") //nolint:staticcheck // frozen release diagnostic
	}
	resolved, err := filepathEvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("Docker buildx plugin: regular executable required") //nolint:staticcheck // frozen release diagnostic
	}
	return resolved, nil
}

func dockerOperation(argv []string) ([]string, error) {
	for index, token := range argv {
		if token == "docker" {
			return argv[index+1:], nil
		}
	}
	return nil, errors.New("public build: no docker command in argv")
}

func flagValue(tokens []string, position int, flag string) (string, bool) {
	token := tokens[position]
	if strings.HasPrefix(token, flag+"=") {
		return token[len(flag)+1:], true
	}
	if token == flag && position+1 < len(tokens) {
		return tokens[position+1], true
	}
	return "", false
}

// PublicBuild runs a product build, refusing any interface that could add build
// trust: --secret in any spelling, a bare or valued trust --build-arg, and an
// explicit CA label that would overwrite the one the release reads back.
func PublicBuild(ctx context.Context, argv []string, options RunOptions) ([]byte, error) {
	operation, err := dockerOperation(argv)
	if err != nil {
		return nil, err
	}
	var build []string
	if len(operation) >= 1 && operation[0] == "build" {
		build = operation[1:]
	} else if len(operation) >= 2 && operation[0] == "buildx" && operation[1] == "build" {
		build = operation[2:]
	} else {
		return nil, errors.New("public build: only docker build/buildx build may build a release image")
	}
	for position, token := range build {
		if token == "--secret" || strings.HasPrefix(token, "--secret=") {
			return nil, errors.New("public release build must not supply build trust material: --secret")
		}
		if argument, present := flagValue(build, position, "--build-arg"); present {
			name := strings.SplitN(argument, "=", 2)[0]
			for _, trusted := range BuildTrustArguments {
				if name == trusted {
					return nil, errors.New("public release build must not supply " + name)
				}
			}
		}
		if label, present := flagValue(build, position, "--label"); present {
			if strings.SplitN(label, "=", 2)[0] == BuildCALabel {
				return nil, errors.New("public release build must not set " + BuildCALabel)
			}
		}
	}
	return Run(ctx, argv, options)
}

func PublicTrust(labels any) error {
	object, ok := labels.(map[string]any)
	if !ok {
		return errors.New("base build labels: JSON object required")
	}
	for _, value := range object {
		if _, ok := value.(string); !ok {
			return errors.New("base build labels: string keys and values required")
		}
	}
	value, present := object[BuildCALabel]
	if !present {
		return errors.New("base build labels: the build-CA label is required")
	}
	text, _ := value.(string)
	if text != "" {
		return errors.New("public release base carries build trust material")
	}
	return nil
}

func Native(arch Arch) error {
	actual := Arch(runtime.GOARCH)
	if actual != arch {
		return errors.New("requested platform is not the native host architecture")
	}
	return nil
}

func SourceSHA(ctx context.Context) (string, error) {
	shaBytes, err := Run(ctx, []string{"git", "-C", Root, "rev-parse", "HEAD"}, RunOptions{})
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(shaBytes))
	status, err := Run(ctx, []string{"git", "-C", Root, "status", "--porcelain"}, RunOptions{})
	if err != nil {
		return "", err
	}
	if len(sha) != 40 || len(strings.TrimSpace(string(status))) != 0 {
		return "", errors.New("release requires clean committed sources")
	}
	return sha, nil
}

func CommittedVersion(version string) (ImageVersion, error) {
	value, err := ParseVersion(version)
	if err != nil {
		return "", err
	}
	committed, err := os.ReadFile(filepath.Join(Root, "images", "standard", "version"))
	if err != nil {
		return "", err
	}
	if !bytes.Equal(committed, []byte(version+"\n")) {
		return "", errors.New("version must equal committed image version file")
	}
	return value, nil
}

func Selections() (map[string]string, error) {
	dockerfileData, err := os.ReadFile(filepath.Join(Root, "images", "standard", "Dockerfile"))
	if err != nil {
		return nil, err
	}
	dockerfile := string(dockerfileData)
	selected := make(map[string]string)
	for _, name := range []string{"codex", "opencode", "claude", "copilot", "agy"} {
		pattern := regexp.MustCompile(`(?m)^ARG AGENT_VERSION_` + strings.ToUpper(name) + `=(.+)$`)
		matches := pattern.FindAllStringSubmatch(dockerfile, -1)
		if len(matches) != 1 {
			return nil, errors.New("invalid committed single-slot selection")
		}
		selected[name] = matches[0][1]
	}
	for _, item := range [][3]string{
		{"dsh", "dsh", "@deepseek-ai/dsh"},
		{"pi", "pi", "@earendil-works/pi-coding-agent"},
		{"pi-claude-bridge", "pi/bridge", "pi-claude-bridge"},
		{"opencode-claude", "opencode/plugins", "@openchamber/opencode-claude"},
	} {
		packageJSON, err := readJSON(filepath.Join(Root, "images", "tools", item[1], "package.json"))
		if err != nil {
			return nil, err
		}
		dependencies, ok := packageJSON["dependencies"].(map[string]any)
		if !ok {
			return nil, errors.New("invalid committed selection package dependencies")
		}
		value, ok := dependencies[item[2]].(string)
		if !ok {
			return nil, errors.New("invalid committed selection value")
		}
		selected[item[0]] = value
	}
	pin, err := readJSON(filepath.Join(Root, "images", "pnpm", "pin.json"))
	if err != nil {
		return nil, err
	}
	pnpm, ok := pin["version"].(string)
	if !ok || !versionPattern.MatchString(pnpm) {
		return nil, errors.New("invalid committed base pnpm selection")
	}
	selected["pnpm"] = pnpm
	return selected, nil
}

func parsePositiveDecimalEnv(name string) (string, bool) {
	value, present := os.LookupEnv(name)
	if !present || value == "" {
		return "", false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return "", false
		}
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < 1 {
		return "", false
	}
	return value, true
}

func TrustedRun(sha string) (string, string, string, error) {
	runID, okRun := parsePositiveDecimalEnv("GITHUB_RUN_ID")
	attempt, okAttempt := parsePositiveDecimalEnv("GITHUB_RUN_ATTEMPT")
	if os.Getenv("GITHUB_REPOSITORY") != PackageRepo || os.Getenv("GITHUB_REF") != "refs/heads/main" ||
		os.Getenv("GITHUB_SHA") != sha || !okRun || !okAttempt {
		return "", "", "", errors.New("exact trusted main workflow run required")
	}
	return runID, attempt, fmt.Sprintf("%s/actions/runs/%s/attempts/%s", SourceURL, runID, attempt), nil
}

func RehearsalRun(sha string) (string, string, string, error) {
	ref := os.Getenv("GITHUB_REF")
	runID, okRun := parsePositiveDecimalEnv("GITHUB_RUN_ID")
	attempt, okAttempt := parsePositiveDecimalEnv("GITHUB_RUN_ATTEMPT")
	if os.Getenv("GITHUB_REPOSITORY") != PackageRepo || !strings.HasPrefix(ref, RehearsalRefPrefix) ||
		len(ref) == len(RehearsalRefPrefix) || os.Getenv("GITHUB_SHA") != sha || !okRun || !okAttempt {
		return "", "", "", errors.New("exact trusted rehearsal workflow run required")
	}
	return runID, attempt, fmt.Sprintf("%s/actions/runs/%s/attempts/%s", SourceURL, runID, attempt), nil
}

func Asset(path string) (ArchivePart, error) {
	digest, size, err := hashFile(path, TARCap)
	if err != nil {
		return ArchivePart{}, err
	}
	if _, err := positiveInt64(size); err != nil {
		return ArchivePart{}, err
	}
	return ArchivePart{Name: filepath.Base(path), Sha256: digest, Size: size}, nil
}

func StageFile(source, destination string) error {
	if _, err := os.Stat(destination); err == nil {
		return errors.New("refusing existing staged asset")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Link(source, destination); err == nil {
		return nil
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	free, err := freeBytes(filepath.Dir(destination))
	if err != nil {
		return err
	}
	if info.Size() > free-5*GIB {
		return errors.New("insufficient capacity for output filesystem copy")
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.Create(destination)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

func SplitArchive(ctx context.Context, archive, out string, limit, partSize int64) ([]ArchivePart, error) {
	info, err := os.Stat(archive)
	if err != nil {
		return nil, err
	}
	if info.Size() < limit {
		if err := StageFile(archive, filepath.Join(out, filepath.Base(archive))); err != nil {
			return nil, err
		}
		return nil, nil
	}
	split := "split"
	if path, err := exec.LookPath("gsplit"); err == nil {
		split = path
	}
	versionBytes, err := Run(ctx, []string{split, "--version"}, RunOptions{})
	if err != nil || !bytes.Contains(versionBytes, []byte("GNU coreutils")) {
		return nil, errors.New("GNU split required; use gnubin PATH or gsplit on macOS") //nolint:staticcheck // frozen release diagnostic
	}
	prefix := filepath.Join(out, filepath.Base(archive)+".part-")
	if _, err := Run(ctx, []string{split, "-b", strconv.FormatInt(partSize, 10), "-d", "-a", "3",
		archive, prefix}, RunOptions{}); err != nil {
		return nil, err
	}
	count := (info.Size() + partSize - 1) / partSize
	parts := make([]ArchivePart, 0, count)
	for number := int64(0); number < count; number++ {
		partName := filepath.Join(out, fmt.Sprintf("%s.part-%03d", filepath.Base(archive), number))
		part, err := Asset(partName)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func Checksums(out string, names []string, filename string) error {
	if filename == "" {
		filename = "SHA256SUMS"
	}
	seen := make(map[string]bool)
	for _, name := range names {
		if seen[name] {
			return errors.New("duplicate/oversized checksum subject list")
		}
		seen[name] = true
	}
	if len(names) > 1024 {
		return errors.New("duplicate/oversized checksum subject list")
	}
	var builder strings.Builder
	for _, name := range names {
		digest, _, err := hashFile(filepath.Join(out, name), TARCap)
		if err != nil {
			return err
		}
		builder.WriteString(digest.Hex() + "  " + name + "\n")
	}
	return os.WriteFile(filepath.Join(out, filename), []byte(builder.String()), 0o666)
}

func DockerMatches(ctx context.Context, layout string, graph ImageGraph, ref string) (map[string]any, error) {
	raw, err := Run(ctx, []string{"docker", "image", "inspect", ref}, RunOptions{})
	if err != nil {
		return nil, err
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return nil, err
	}
	items, ok := value.([]any)
	if !ok || len(items) != 1 {
		return nil, errors.New("expected one Docker-loaded image")
	}
	image, err := mapping(items[0], "Docker image")
	if err != nil {
		return nil, err
	}
	if _, err := mapping(image["RootFS"], "Docker rootfs"); err != nil {
		return nil, err
	}
	configImage, err := mapping(image["Config"], "Docker config")
	if err != nil {
		return nil, err
	}
	if image["Os"] != "linux" || image["Architecture"] != string(graph.Arch) {
		return nil, errors.New("Docker/layout platform mismatch") //nolint:staticcheck // frozen release diagnostic
	}
	rootFS, _ := image["RootFS"].(map[string]any)
	layerValues, ok := rootFS["Layers"].([]any)
	if !ok || len(layerValues) != len(graph.DiffIDs) {
		return nil, errors.New("Docker/layout ordered diff_ids mismatch") //nolint:staticcheck // frozen release diagnostic
	}
	for index, diffID := range graph.DiffIDs {
		if layerValues[index] != diffID.String() {
			return nil, errors.New("Docker/layout ordered diff_ids mismatch") //nolint:staticcheck // frozen release diagnostic
		}
	}
	configBlob, err := readJSON(graph.Config.Blob(layout))
	if err != nil {
		return nil, err
	}
	configValue, present := configBlob["config"]
	if !present {
		configValue = map[string]any{}
	}
	ociConfig, err := mapping(configValue, "OCI config")
	if err != nil {
		return nil, err
	}
	defaults := []struct {
		key   string
		value any
	}{
		{"Env", []any{}},
		{"Entrypoint", []any{}},
		{"Cmd", []any{}},
		{"WorkingDir", ""},
		{"User", ""},
		{"Labels", map[string]any{}},
		{"ExposedPorts", map[string]any{}},
		{"Volumes", map[string]any{}},
		{"StopSignal", ""},
	}
	for _, item := range defaults {
		left := orDefault(ociConfig[item.key], item.value)
		right := orDefault(configImage[item.key], item.value)
		if !jsonEqual(left, right) {
			return nil, errors.New("Docker/layout runtime config differs: " + item.key) //nolint:staticcheck // frozen release diagnostic
		}
	}
	id, ok := image["Id"].(string)
	if !ok {
		return nil, errors.New("invalid SHA-256 identity")
	}
	if _, err := ParseSha256(id); err != nil {
		return nil, err
	}
	return image, nil
}

func orDefault(value any, fallback any) any {
	if !truthy(value) {
		return fallback
	}
	return value
}

type PackageRequest struct {
	Layout    string
	DockerRef string
	Archive   string
	Version   string
	Arch      Arch
	Out       string
}

type DownloadRequest struct {
	Version string
	Arch    Arch
	Out     string
}

type PlatformPublishRequest struct {
	Layout   string
	Metadata string
	Image    string
	Tag      string
	Arch     Arch
}

type PrepareRequest struct {
	Version     string
	SourceSha   string
	RunID       string
	RunAttempt  string
	PlatformDir []string
	Out         string
}

type PublishRequest struct {
	State string
}

func PackageStandard(ctx context.Context, args PackageRequest, rehearsal bool) error {
	arch, err := ParseArch(string(args.Arch))
	if err != nil {
		return err
	}
	if err := Native(arch); err != nil {
		return err
	}
	version, err := CommittedVersion(args.Version)
	if err != nil {
		return err
	}
	sha, err := SourceSHA(ctx)
	if err != nil {
		return err
	}
	var runID, attempt, invocation string
	if rehearsal {
		runID, attempt, invocation, err = RehearsalRun(sha)
	} else {
		runID, attempt, invocation, err = TrustedRun(sha)
	}
	if err != nil {
		return err
	}
	graph, err := InventoryLayout(args.Layout, arch, true)
	if err != nil {
		return err
	}
	if _, err := VerifyArchive(args.Archive, graph); err != nil {
		return err
	}
	image, err := dockerMatchesFn(ctx, args.Layout, graph, args.DockerRef)
	if err != nil {
		return err
	}
	imageConfig, _ := image["Config"].(map[string]any)
	labelsValue, present := imageConfig["Labels"]
	if !present {
		labelsValue = map[string]any{}
	}
	labels, err := mapping(orDefault(labelsValue, map[string]any{}), "Docker labels")
	if err != nil {
		return err
	}
	expected, err := Selections()
	if err != nil {
		return err
	}
	for name, value := range expected {
		if labels["org.agent-vm.version."+name] != value {
			return errors.New("loaded graph does not have committed standard selections")
		}
	}
	for _, pair := range [][2]string{
		{"version", version.String()},
		{"revision", sha},
		{"source", SourceURL},
	} {
		if labels["org.opencontainers.image."+pair[0]] != pair[1] {
			return errors.New("loaded graph OCI source/version label mismatch")
		}
	}
	if err := os.Mkdir(args.Out, 0o777); err != nil {
		return err
	}
	if _, err := Run(ctx, []string{"bash", filepath.Join(Root, "script", "test", "standard-image.sh"),
		"--artifact", args.DockerRef, "--platform", "linux/" + string(arch)}, RunOptions{
		Output: filepath.Join(args.Out, "package-audit.log"), Timeout: 5400 * time.Second}); err != nil {
		return err
	}
	basename := fmt.Sprintf("agent-vm-standard-v%s-linux-%s", version, arch)
	sbom := filepath.Join(args.Out, basename+".spdx.json")
	if _, err := Run(ctx, []string{"syft", "oci-dir:" + args.Layout, "-o", "spdx-json=" + sbom},
		RunOptions{Timeout: 1800 * time.Second}); err != nil {
		return err
	}
	info, err := os.Stat(sbom)
	if err != nil {
		return err
	}
	if info.Size() > JSONCap {
		return errors.New("SBOM exceeds attestation input bound") //nolint:staticcheck // frozen release diagnostic
	}
	sbomJSON, err := readJSON(sbom)
	if err != nil {
		return err
	}
	if !truthy(sbomJSON["spdxVersion"]) || !truthy(sbomJSON["packages"]) {
		return errors.New("invalid/empty SPDX SBOM")
	}
	canonicalTar := filepath.Join(filepath.Dir(args.Archive), basename+".oci.tar")
	if err := StageFile(args.Archive, canonicalTar); err != nil {
		return err
	}
	logical, err := Asset(canonicalTar)
	if err != nil {
		return err
	}
	parts, err := SplitArchive(ctx, canonicalTar, args.Out, 2_000_000_000, 1_000_000_000)
	if err != nil {
		return err
	}
	driverRaw, err := Run(ctx, []string{"docker", "info", "--format", "{{json .DriverStatus}}"}, RunOptions{})
	if err != nil {
		return err
	}
	driverValue, err := decodeJSON(driverRaw)
	if err != nil {
		return err
	}
	driverJSON := jsonCanonical(driverValue)
	dockerVersionRaw, err := Run(ctx, []string{"docker", "version", "--format", "{{.Server.Version}}"}, RunOptions{})
	if err != nil {
		return err
	}
	dockerVersion := strings.TrimSpace(string(dockerVersionRaw))
	reportedID, ok := image["Id"].(string)
	if !ok {
		return errors.New("invalid SHA-256 identity")
	}
	dockerReportedID, err := ParseSha256(reportedID)
	if err != nil {
		return err
	}
	selections := make([]SelectionEntry, 0, len(expected))
	for _, name := range SelectionNames {
		selections = append(selections, SelectionEntry{Name: name, Value: expected[name]})
	}
	sbomPart, err := Asset(sbom)
	if err != nil {
		return err
	}
	inventory := PlatformInventory{Version: version, SourceSha: sha, RunID: runID, RunAttempt: attempt,
		InvocationURL: invocation, Graph: graph, Archive: logical, Parts: parts,
		SBOM: sbomPart, Selections: selections, DockerReportedID: dockerReportedID,
		DockerDriver: driverJSON, DockerVersion: dockerVersion}
	parsed, err := ParsePlatformInventory(inventory.JSON())
	if err != nil {
		return err
	}
	if err := atomicJSON(filepath.Join(args.Out, "platform.json"), parsed.JSON()); err != nil {
		return err
	}
	names := []string{"platform.json", sbomPart.Name}
	for _, part := range parts {
		names = append(names, part.Name)
	}
	if len(parts) == 0 {
		names = append(names, logical.Name)
	}
	return Checksums(args.Out, names, "SHA256SUMS")
}

func Authfile() (string, error) {
	configRoot := os.Getenv("DOCKER_CONFIG")
	if configRoot == "" {
		return "", errors.New("owned post-audit Docker login authfile required")
	}
	resolved := resolveExistingPath(configRoot)
	path := filepath.Join(resolved, "config.json")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("owned post-audit Docker login authfile required")
	}
	lstat, err := os.Lstat(path)
	if err != nil || lstat.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("owned post-audit Docker login authfile required")
	}
	return path, nil
}

func AuthenticatedRefs(ctx context.Context, version string) (map[string]Outcome, error) {
	private, err := os.MkdirTemp("", "release-auth-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(private) }()
	client := NewCurl(private)
	workflowToken := os.Getenv("GITHUB_TOKEN")
	if err := ValidateRepository(ctx, client, workflowToken); err != nil {
		return nil, err
	}
	exists, _, err := OwnerInventory(ctx, client, os.Getenv("GHCR_PACKAGE_INVENTORY_TOKEN"))
	if err != nil {
		return nil, err
	}
	return CheckRefs(ctx, client, workflowToken, os.Getenv("GITHUB_ACTOR"), version, exists)
}

func PublishStandard(ctx context.Context, args PlatformPublishRequest) error {
	metadata, err := readJSON(args.Metadata)
	if err != nil {
		return err
	}
	inventory, err := ParsePlatformInventory(metadata)
	if err != nil {
		return err
	}
	runID, attempt, _, err := TrustedRun(inventory.SourceSha)
	if err != nil {
		return err
	}
	if inventory.RunID != runID || inventory.RunAttempt != attempt {
		return errors.New("foreign native inventory")
	}
	arch, err := ParseArch(string(args.Arch))
	if err != nil {
		return err
	}
	if args.Image != StandardImage || args.Tag != fmt.Sprintf("v%s-%s", inventory.Version, arch) ||
		arch != inventory.Graph.Arch {
		return errors.New("only exact standard platform version ref may be published")
	}
	layoutGraph, err := InventoryLayout(args.Layout, arch, true)
	if err != nil {
		return err
	}
	if err := ComparePlatforms(ctx, layoutGraph, inventory.Graph); err != nil {
		return err
	}
	refs, err := AuthenticatedRefs(ctx, inventory.Version.String())
	if err != nil {
		return err
	}
	allowed := func(outcome Outcome) bool {
		switch outcome {
		case OutcomeRefAbsent, OutcomePackageNotCreated:
			return true
		case OutcomeRefPresent, OutcomeUnauthorized, OutcomeUnknown, OutcomeTransientFailure:
			return false
		default:
			return false
		}
	}
	versionRef := "v" + inventory.Version.String()
	if !allowed(refs[args.Tag]) || !allowed(refs[versionRef]) {
		return errors.New("platform/index ref occupied or inaccessible before native push")
	}
	for _, outcome := range refs {
		if !allowed(outcome) && outcome != OutcomeRefPresent {
			return errors.New("unknown registry authority before native push")
		}
	}
	directory, err := os.MkdirTemp("", "skopeo-release-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	auth, err := Authfile()
	if err != nil {
		return err
	}
	if _, err := Run(ctx, []string{"skopeo", "--tmpdir", directory, "copy", "--authfile", auth,
		"--preserve-digests", "oci:" + args.Layout + ":standard",
		"docker://" + StandardImage + ":" + args.Tag}, RunOptions{Timeout: 1800 * time.Second}); err != nil {
		return err
	}
	raw, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--authfile", auth,
		"docker://" + StandardImage + "@" + inventory.Graph.Manifest.Digest.String()}, RunOptions{})
	if err != nil {
		return err
	}
	expectedRaw, err := os.ReadFile(inventory.Graph.Manifest.Blob(args.Layout))
	if err != nil {
		return err
	}
	if !bytes.Equal(raw, expectedRaw) {
		return errors.New("registry changed canonical platform manifest")
	}
	tagged, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--authfile", auth,
		"docker://" + StandardImage + ":" + args.Tag}, RunOptions{})
	if err != nil {
		return err
	}
	if !bytes.Equal(tagged, raw) {
		return errors.New("platform version tag does not equal just-pushed digest")
	}
	return nil
}

func VerifyPlatformHandoff(ctx context.Context, directory, sha, version, runID, attempt string) (PlatformInventory, error) {
	metadata := filepath.Join(directory, "platform.json")
	invocation := fmt.Sprintf("%s/actions/runs/%s/attempts/%s", SourceURL, runID, attempt)
	candidates := []string{
		filepath.Join(directory, "platform-amd64-files.sigstore.json"),
		filepath.Join(directory, "platform-arm64-files.sigstore.json"),
	}
	bundles := make([]string, 0)
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			bundles = append(bundles, candidate)
		}
	}
	if len(bundles) != 1 {
		return PlatformInventory{}, errors.New("exactly one named native inventory provenance bundle required")
	}
	if err := VerifyAttestation(ctx, metadata, bundles[0], AttestationOptions{SourceSHA: &sha,
		Invocation: &invocation}); err != nil {
		return PlatformInventory{}, err
	}
	metadataValue, err := readJSON(metadata)
	if err != nil {
		return PlatformInventory{}, err
	}
	inventory, err := ParsePlatformInventory(metadataValue)
	if err != nil {
		return PlatformInventory{}, err
	}
	if inventory.SourceSha != sha || inventory.Version.String() != version ||
		inventory.RunID != runID || inventory.RunAttempt != attempt {
		return PlatformInventory{}, errors.New("signed inventory belongs to another source/version/run/attempt")
	}
	arch := inventory.Graph.Arch
	expectedBundle := fmt.Sprintf("platform-%s-files.sigstore.json", arch)
	if filepath.Base(bundles[0]) != expectedBundle {
		return PlatformInventory{}, errors.New("inventory/bundle architecture disagreement")
	}
	subject := "oci://" + StandardImage + "@" + inventory.Graph.Manifest.Digest.String()
	if err := VerifyAttestation(ctx, subject, filepath.Join(directory, fmt.Sprintf("platform-%s-image.sigstore.json", arch)),
		AttestationOptions{SourceSHA: &sha, Digest: &inventory.Graph.Manifest.Digest, Invocation: &invocation}); err != nil {
		return PlatformInventory{}, err
	}
	if err := VerifyAttestation(ctx, subject, filepath.Join(directory, fmt.Sprintf("platform-%s-sbom.sigstore.json", arch)),
		AttestationOptions{SourceSHA: &sha, Digest: &inventory.Graph.Manifest.Digest,
			Invocation: &invocation, SPDXFile: filepath.Join(directory, inventory.SBOM.Name)}); err != nil {
		return PlatformInventory{}, err
	}
	files := inventory.Parts
	if len(files) == 0 {
		files = []ArchivePart{inventory.Archive}
	}
	files = append(append([]ArchivePart(nil), files...), inventory.SBOM)
	for _, payload := range files {
		if err := payload.Verify(directory); err != nil {
			return PlatformInventory{}, err
		}
		if err := VerifyAttestation(ctx, filepath.Join(directory, payload.Name), bundles[0],
			AttestationOptions{SourceSHA: &sha, Invocation: &invocation}); err != nil {
			return PlatformInventory{}, err
		}
	}
	return inventory, nil
}

func ReleaseAbsence(ctx context.Context, version string) error {
	private, err := os.MkdirTemp("", "release-authority-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(private) }()
	client := NewCurl(private)
	return RequireReleaseAbsent(ctx, client, os.Getenv("GITHUB_TOKEN"), version)
}

func PrepareRelease(ctx context.Context, args PrepareRequest) error {
	if _, err := CommittedVersion(args.Version); err != nil {
		return err
	}
	sha, err := SourceSHA(ctx)
	if err != nil {
		return err
	}
	runID, attempt, _, err := TrustedRun(sha)
	if err != nil {
		return err
	}
	if args.SourceSha != sha || args.RunID != runID || args.RunAttempt != attempt || len(args.PlatformDir) != 2 {
		return errors.New("assembly source/run/platform handoff mismatch")
	}
	inventories := make([]PlatformInventory, 0, 2)
	for _, directory := range args.PlatformDir {
		inventory, err := VerifyPlatformHandoff(ctx, directory, sha, args.Version, runID, attempt)
		if err != nil {
			return err
		}
		inventories = append(inventories, inventory)
	}
	archs := map[Arch]bool{}
	for _, inventory := range inventories {
		archs[inventory.Graph.Arch] = true
	}
	if !archs[ArchAmd64] || !archs[ArchArm64] {
		return errors.New("assembly requires both native standard platforms")
	}
	if err := os.Mkdir(args.Out, 0o777); err != nil {
		return err
	}
	var needed int64
	for _, inventory := range inventories {
		descriptors := []Descriptor{inventory.Graph.Manifest, inventory.Graph.Config}
		descriptors = append(descriptors, inventory.Graph.Layers...)
		unique := make(map[Descriptor]bool)
		var compressed int64
		for _, descriptor := range descriptors {
			if !unique[descriptor] {
				unique[descriptor] = true
				compressed += descriptor.Size
			}
		}
		needed += inventory.Archive.Size*2 + compressed*2
	}
	if err := CheckSpace(args.Out, needed); err != nil {
		return err
	}
	auth, err := Authfile()
	if err != nil {
		return err
	}
	for index, directory := range args.PlatformDir {
		inventory := inventories[index]
		temp, err := os.MkdirTemp(args.Out, "assembly-content-")
		if err != nil {
			return err
		}
		assembleErr := AssembleArchive(ctx, inventory, directory, filepath.Join(temp, "verified.tar"))
		_ = os.RemoveAll(temp)
		if assembleErr != nil {
			return assembleErr
		}
		files := inventory.Parts
		if len(files) == 0 {
			files = []ArchivePart{inventory.Archive}
		}
		files = append(append([]ArchivePart(nil), files...), inventory.SBOM)
		for _, payload := range files {
			if err := StageFile(filepath.Join(directory, payload.Name), filepath.Join(args.Out, payload.Name)); err != nil {
				return err
			}
		}
		arch := inventory.Graph.Arch
		if err := StageFile(filepath.Join(directory, "platform.json"),
			filepath.Join(args.Out, fmt.Sprintf("platform-%s.json", arch))); err != nil {
			return err
		}
		for _, kind := range []string{"files", "image", "sbom"} {
			name := fmt.Sprintf("platform-%s-%s.sigstore.json", arch, kind)
			if err := StageFile(filepath.Join(directory, name), filepath.Join(args.Out, name)); err != nil {
				return err
			}
		}
		raw, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--authfile", auth,
			"docker://" + StandardImage + ":v" + args.Version + "-" + string(arch)}, RunOptions{})
		if err != nil {
			return err
		}
		if sha256Bytes(raw) != inventory.Graph.Manifest.Digest {
			return errors.New("remote child ref does not match this verified native inventory")
		}
	}
	refs, err := AuthenticatedRefs(ctx, args.Version)
	if err != nil {
		return err
	}
	if refs["v"+args.Version] != OutcomeRefAbsent {
		return errors.New("assembly version index occupied/inaccessible")
	}
	for _, inventory := range inventories {
		key := "v" + args.Version + "-" + string(inventory.Graph.Arch)
		if refs[key] != OutcomeRefPresent {
			return errors.New("assembly current-run platform ref missing")
		}
	}
	if err := ReleaseAbsence(ctx, args.Version); err != nil {
		return err
	}
	createArgs := []string{"docker", "buildx", "imagetools", "create", "--tag", StandardImage + ":v" + args.Version}
	for _, inventory := range inventories {
		createArgs = append(createArgs, StandardImage+"@"+inventory.Graph.Manifest.Digest.String())
	}
	if _, err := Run(ctx, createArgs, RunOptions{}); err != nil {
		return err
	}
	rawIndex := filepath.Join(args.Out, "index-raw.json")
	indexBytes, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--authfile", auth,
		"docker://" + StandardImage + ":v" + args.Version}, RunOptions{})
	if err != nil {
		return err
	}
	if err := os.WriteFile(rawIndex, indexBytes, 0o666); err != nil {
		return err
	}
	digest, err := CheckIndex(rawIndex, inventories)
	if err != nil {
		return err
	}
	version, err := ParseVersion(args.Version)
	if err != nil {
		return err
	}
	metadata := ReleaseMetadata{Version: version, SourceSha: sha, RunID: runID, RunAttempt: attempt,
		IndexDigest: digest, Platforms: inventories}
	parsedMetadata, err := ParseReleaseMetadata(metadata.JSON())
	if err != nil {
		return err
	}
	if err := atomicJSON(filepath.Join(args.Out, "release.json"), parsedMetadata.JSON()); err != nil {
		return err
	}
	payloads := []string{"release.json"}
	for _, inventory := range inventories {
		files := inventory.Parts
		if len(files) == 0 {
			files = []ArchivePart{inventory.Archive}
		}
		for _, payload := range files {
			payloads = append(payloads, payload.Name)
		}
		payloads = append(payloads, inventory.SBOM.Name)
		payloads = append(payloads, fmt.Sprintf("platform-%s.json", inventory.Graph.Arch))
	}
	if err := Checksums(args.Out, payloads, "SHA256SUMS"); err != nil {
		return err
	}
	if err := ReleaseAbsence(ctx, args.Version); err != nil {
		return err
	}
	draftPayload := map[string]any{
		"tag_name":         "v" + args.Version,
		"target_commitish": sha,
		"name":             "Standard image v" + args.Version,
		"draft":            true,
		"prerelease":       true,
		"make_latest":      "false",
		"body":             "NOT validated/default-ready. Native acceptance and maintainer promotion pending.",
	}
	draftRaw, err := Run(ctx, []string{"gh", "api", "--method", "POST",
		"repos/" + PackageRepo + "/releases", "--input", "-"}, RunOptions{
		Stdin: encodeJSONCompact(draftPayload)})
	if err != nil {
		return err
	}
	draftValue, err := decodeJSON(draftRaw)
	if err != nil {
		return err
	}
	draft, err := mapping(draftValue, "draft release")
	if err != nil {
		return err
	}
	releaseID, err := positive(draft["id"])
	if err != nil {
		return err
	}
	bundles := make([]string, 0)
	for _, arch := range []Arch{ArchAmd64, ArchArm64} {
		for _, kind := range []string{"files", "image", "sbom"} {
			bundles = append(bundles, fmt.Sprintf("platform-%s-%s.sigstore.json", arch, kind))
		}
	}
	stateFiles := append([]string(nil), payloads...)
	stateFiles = append(stateFiles, "SHA256SUMS")
	stateFiles = append(stateFiles, bundles...)
	stateFiles = append(stateFiles, "release-index.sigstore.json", "release-metadata.sigstore.json")
	releaseSubject, _, err := hashFile(filepath.Join(args.Out, "release.json"), TARCap)
	if err != nil {
		return err
	}
	stateJSON := map[string]any{
		"release_id":      releaseID,
		"version":         args.Version,
		"source_sha":      sha,
		"release_subject": releaseSubject.String(),
		"index_digest":    digest.String(),
		"files":           toAnyStrings(stateFiles),
	}
	if err := atomicJSON(filepath.Join(args.Out, "state.json"), stateJSON); err != nil {
		return err
	}
	if err := Checksums(args.Out, []string{"release.json", "SHA256SUMS"}, "metadata-subjects.sha256"); err != nil {
		return err
	}
	outAbsolute := resolvePathLenient(args.Out)
	if err := atomicJSON(filepath.Join(args.Out, "result.json"), map[string]any{
		"index_digest": digest.String(), "out": outAbsolute}); err != nil {
		return err
	}
	return nil
}

func toAnyStrings(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

func AnonymousRegistry(ctx context.Context, release ReleaseMetadata, scratch string) error {
	isolated := PublicEnv()
	for _, key := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GHCR_PACKAGE_INVENTORY_TOKEN", "PUBLISH_TOKEN", "REGISTRY_AUTH_FILE"} {
		delete(isolated, key)
	}
	auth := filepath.Join(scratch, "anonymous-auth")
	if err := os.Mkdir(auth, 0o777); err != nil {
		return err
	}
	authConfig := filepath.Join(auth, "config.json")
	if err := os.WriteFile(authConfig, []byte("{\"auths\":{}}\n"), 0o666); err != nil {
		return err
	}
	isolated["DOCKER_CONFIG"] = auth
	isolated["REGISTRY_AUTH_FILE"] = authConfig
	temporary := filepath.Join(scratch, "skopeo-tmp")
	if err := os.Mkdir(temporary, 0o777); err != nil {
		return err
	}
	tagRaw, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--no-creds", "--authfile", authConfig,
		"docker://" + StandardImage + ":v" + release.Version.String()}, RunOptions{Env: isolated})
	if err != nil {
		return err
	}
	indexPath := filepath.Join(scratch, "public-index.json")
	if err := os.WriteFile(indexPath, tagRaw, 0o666); err != nil {
		return err
	}
	indexDigest, err := CheckIndex(indexPath, release.Platforms)
	if err != nil {
		return err
	}
	if indexDigest != release.IndexDigest {
		return errors.New("anonymous version index changed")
	}
	digestRaw, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--no-creds", "--authfile", authConfig,
		"docker://" + StandardImage + "@" + release.IndexDigest.String()}, RunOptions{Env: isolated})
	if err != nil {
		return err
	}
	if !bytes.Equal(digestRaw, tagRaw) {
		return errors.New("anonymous tag/index digest disagreement")
	}
	for _, inventory := range release.Platforms {
		arch := inventory.Graph.Arch
		platformTag, err := Run(ctx, []string{"skopeo", "inspect", "--raw", "--no-creds", "--authfile", authConfig,
			"docker://" + StandardImage + ":v" + release.Version.String() + "-" + string(arch)}, RunOptions{Env: isolated})
		if err != nil {
			return err
		}
		if sha256Bytes(platformTag) != inventory.Graph.Manifest.Digest {
			return errors.New("anonymous platform version tag changed: " + string(arch))
		}
		layout := filepath.Join(scratch, "registry-"+string(arch))
		if _, err := Run(ctx, []string{"skopeo", "--tmpdir", temporary, "--override-os", "linux",
			"--override-arch", string(arch), "copy", "--src-no-creds", "--authfile", authConfig,
			"--preserve-digests", "docker://" + StandardImage + "@" + inventory.Graph.Manifest.Digest.String(),
			"oci:" + layout + ":standard"}, RunOptions{Env: isolated, Timeout: 1800 * time.Second}); err != nil {
			return err
		}
		layoutGraph, err := InventoryLayout(layout, arch, false)
		if err != nil {
			return err
		}
		if err := ComparePlatforms(ctx, layoutGraph, inventory.Graph); err != nil {
			return err
		}
	}
	return nil
}

func PublishRelease(ctx context.Context, args PublishRequest) error {
	state, err := readJSON(args.State)
	if err != nil {
		return err
	}
	out := filepath.Dir(args.State)
	release, err := ParseRelease(filepath.Join(out, "release.json"))
	if err != nil {
		return err
	}
	runID, attempt, _, err := TrustedRun(release.SourceSha)
	if err != nil {
		return err
	}
	if release.RunID != runID || release.RunAttempt != attempt {
		return errors.New("publication continuation belongs to another run/attempt")
	}
	releaseDigest, _, err := hashFile(filepath.Join(out, "release.json"), TARCap)
	if err != nil {
		return err
	}
	if state["version"] != release.Version.String() || state["source_sha"] != release.SourceSha ||
		state["release_subject"] != releaseDigest.String() ||
		state["index_digest"] != release.IndexDigest.String() {
		return errors.New("owned continuation state/metadata mismatch")
	}
	releaseID, err := positive(state["release_id"])
	if err != nil {
		return err
	}
	draftRaw, err := Run(ctx, []string{"gh", "api",
		fmt.Sprintf("repos/%s/releases/%d", PackageRepo, releaseID)}, RunOptions{})
	if err != nil {
		return err
	}
	draftValue, err := decodeJSON(draftRaw)
	if err != nil {
		return err
	}
	draft, err := mapping(draftValue, "draft release")
	if err != nil {
		return err
	}
	draftFlag, okDraft := draft["draft"].(bool)
	if !okDraft || !draftFlag || draft["tag_name"] != "v"+release.Version.String() ||
		draft["target_commitish"] != release.SourceSha || truthy(draft["assets"]) {
		return errors.New("recorded draft changed or already contains assets")
	}
	invocation := release.Platforms[0].InvocationURL
	for _, name := range []string{"release.json", "SHA256SUMS"} {
		if err := VerifyAttestation(ctx, filepath.Join(out, name),
			filepath.Join(out, "release-metadata.sigstore.json"), AttestationOptions{
				SourceSHA: &release.SourceSha, Invocation: &invocation}); err != nil {
			return err
		}
	}
	if err := VerifyAttestation(ctx, "oci://"+StandardImage+"@"+release.IndexDigest.String(),
		filepath.Join(out, "release-index.sigstore.json"), AttestationOptions{
			SourceSHA: &release.SourceSha, Digest: &release.IndexDigest, Invocation: &invocation}); err != nil {
		return err
	}
	rawFiles, err := sequence(state["files"], "state files")
	if err != nil {
		return err
	}
	for _, rawName := range rawFiles {
		name, ok := rawName.(string)
		if !ok {
			return errors.New("state files must be strings")
		}
		path := filepath.Join(out, name)
		asset, err := Asset(path)
		if err != nil {
			return err
		}
		if _, err := ParseArchivePart(asset.JSON()); err != nil {
			return err
		}
		if _, err := Run(ctx, []string{"gh", "release", "upload", "v" + release.Version.String(), path,
			"--repo", PackageRepo}, RunOptions{Timeout: 1800 * time.Second}); err != nil {
			return err
		}
	}
	temp, err := os.MkdirTemp(out, "anonymous-publication-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	var allocation int64
	for _, platform := range release.Platforms {
		allocation += platform.Archive.Size + CompressedCap
	}
	if err := CheckSpace(temp, allocation); err != nil {
		return err
	}
	if err := AnonymousRegistry(ctx, release, temp); err != nil {
		return err
	}
	if _, err := Run(ctx, []string{"gh", "release", "edit", "v" + release.Version.String(),
		"--draft=false", "--prerelease", "--latest=false", "--repo", PackageRepo}, RunOptions{}); err != nil {
		return err
	}
	return nil
}

func PublicDownload(ctx context.Context, name, version, out string, limit int64) error {
	if limit <= 0 {
		limit = JSONCap
	}
	if _, err := ParseArchivePart(map[string]any{"name": name, "sha256": "sha256:" + strings.Repeat("0", 64),
		"size": 1}); err != nil {
		return err
	}
	return Transfer(ctx, []string{"--fail", "--silent", "--show-error", "--location", "--proto", "=https",
		"--proto-redir", "=https", "--connect-timeout", "15", "--max-time", "1800",
		SourceURL + "/releases/download/v" + version + "/" + name}, filepath.Join(out, name), limit)
}

func AuthenticateMetadata(ctx context.Context, out, version string) (ReleaseMetadata, error) {
	releasePath := filepath.Join(out, "release.json")
	bundle := filepath.Join(out, "release-metadata.sigstore.json")
	if err := VerifyAttestation(ctx, releasePath, bundle, AttestationOptions{}); err != nil {
		return ReleaseMetadata{}, err
	}
	release, err := ParseRelease(releasePath)
	if err != nil {
		return ReleaseMetadata{}, err
	}
	if release.Version.String() != version {
		return ReleaseMetadata{}, errors.New("downloaded release is not requested version")
	}
	invocation := release.Platforms[0].InvocationURL
	if err := VerifyAttestation(ctx, releasePath, bundle, AttestationOptions{
		SourceSHA: &release.SourceSha, Invocation: &invocation}); err != nil {
		return ReleaseMetadata{}, err
	}
	return release, nil
}

func DownloadRelease(ctx context.Context, args DownloadRequest) error {
	version, err := ParseVersion(args.Version)
	if err != nil {
		return err
	}
	arch, err := ParseArch(string(args.Arch))
	if err != nil {
		return err
	}
	if err := os.Mkdir(args.Out, 0o777); err != nil {
		return err
	}
	for _, name := range []string{"release.json", "release-metadata.sigstore.json"} {
		if err := PublicDownload(ctx, name, version.String(), args.Out, JSONCap); err != nil {
			return err
		}
	}
	release, err := AuthenticateMetadata(ctx, args.Out, version.String())
	if err != nil {
		return err
	}
	inventory, err := release.Platform(arch)
	if err != nil {
		return err
	}
	if err := CheckSpace(args.Out, inventory.Archive.Size*3+CompressedCap*2); err != nil {
		return err
	}
	files := inventory.Parts
	if len(files) == 0 {
		files = []ArchivePart{inventory.Archive}
	}
	files = append(append([]ArchivePart(nil), files...), inventory.SBOM)
	names := make([]string, 0)
	sizes := make(map[string]int64)
	for _, payload := range files {
		names = append(names, payload.Name)
		sizes[payload.Name] = payload.Size
	}
	names = append(names, "SHA256SUMS", fmt.Sprintf("platform-%s.json", arch), "release-index.sigstore.json")
	for _, kind := range []string{"files", "image", "sbom"} {
		names = append(names, fmt.Sprintf("platform-%s-%s.sigstore.json", arch, kind))
	}
	for _, name := range names {
		limit := JSONCap
		if size, present := sizes[name]; present {
			limit = size
		}
		if err := PublicDownload(ctx, name, version.String(), args.Out, limit); err != nil {
			return err
		}
	}
	invocation := inventory.InvocationURL
	if err := VerifyAttestation(ctx, filepath.Join(args.Out, "SHA256SUMS"),
		filepath.Join(args.Out, "release-metadata.sigstore.json"), AttestationOptions{
			SourceSHA: &release.SourceSha, Invocation: &invocation}); err != nil {
		return err
	}
	for _, payload := range files {
		if err := payload.Verify(args.Out); err != nil {
			return err
		}
	}
	return nil
}

// Test hooks mirror the functions the Python suite patched, keeping the build
// and packaging tests deterministic without a daemon.
var (
	dockerMatchesFn = DockerMatches
	publicBuildFn   = PublicBuild
	capabilityGate  = CheckCapability
	storageMeasure  = MeasureStorage
	newPeakSampler  = func(output string, paths []string, daemon func() (any, error)) PeakSampler {
		return NewSampler(output, paths, daemon)
	}
)

func setUmask() { syscall.Umask(0o077) }

// SetUmask exposes the process umask policy to the CLI commands.
func SetUmask() { setUmask() }
