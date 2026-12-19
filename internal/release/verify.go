package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type VerifyRequest struct {
	Version   string
	Arch      Arch
	AssetsDir string
	MsbBin    string
	Boot      bool
}

type CheckRecord struct {
	Status          int      `json:"status"`
	DurationSeconds float64  `json:"duration_seconds"`
	Logs            []string `json:"logs"`
}

func (c CheckRecord) JSON() any {
	logs := make([]any, 0, len(c.Logs))
	for _, name := range c.Logs {
		logs = append(logs, name)
	}
	return map[string]any{"status": c.Status, "duration_seconds": c.DurationSeconds, "logs": logs}
}

type Verification struct {
	Root     string
	Arch     Arch
	Msb      string
	Firmware string
	Logs     []string
	Checks   map[string]CheckRecord
	Sequence int
	Sampler  *Sampler
	Env      map[string]string
}

func NewVerification(ctx context.Context, root string, arch Arch, msb, firmware string) (*Verification, error) {
	sampler := NewSampler(filepath.Join(root, string(arch)+"-peak-samples.json"), []string{root}, nil)
	env := environMap()
	for key := range env {
		if strings.HasPrefix(key, "MSB_") || strings.HasPrefix(key, "DOCKER_") || strings.HasPrefix(key, "XDG_") ||
			key == "GITHUB_TOKEN" || key == "GH_TOKEN" || key == "PUBLISH_TOKEN" ||
			key == "GHCR_PACKAGE_INVENTORY_TOKEN" || key == "REGISTRY_AUTH_FILE" {
			delete(env, key)
		}
	}
	contextRaw, err := Run(ctx, []string{"docker", "context", "inspect"}, RunOptions{})
	if err != nil {
		return nil, err
	}
	contextValue, err := decodeJSON(contextRaw)
	if err != nil {
		return nil, err
	}
	endpoint, err := DockerEndpoint(contextValue)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(endpoint, "unix://") {
		return nil, errors.New("explicit local Unix Docker endpoint required")
	}
	pluginsRaw, err := Run(ctx, []string{"docker", "info", "--format", "{{json .ClientInfo.Plugins}}"}, RunOptions{})
	if err != nil {
		return nil, err
	}
	pluginsValue, err := decodeJSON(pluginsRaw)
	if err != nil {
		return nil, err
	}
	buildx, err := BuildxPlugin(pluginsValue)
	if err != nil {
		return nil, err
	}
	config := filepath.Join(root, "docker-auth")
	if err := os.Mkdir(config, 0o777); err != nil {
		return nil, err
	}
	configPayload := encodeJSONCompact(map[string]any{
		"auths":               map[string]any{},
		"cliPluginsExtraDirs": []any{filepath.Dir(buildx)},
	})
	if err := os.WriteFile(filepath.Join(config, "config.json"), configPayload, 0o666); err != nil {
		return nil, err
	}
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o777); err != nil {
		return nil, err
	}
	env["HOME"] = home
	env["XDG_CONFIG_HOME"] = filepath.Join(home, ".config")
	env["XDG_CACHE_HOME"] = filepath.Join(home, ".cache")
	env["DOCKER_HOST"] = endpoint
	env["DOCKER_CONFIG"] = config
	env["REGISTRY_AUTH_FILE"] = filepath.Join(config, "config.json")
	return &Verification{
		Root: root, Arch: arch, Msb: msb, Firmware: firmware,
		Checks: make(map[string]CheckRecord), Sampler: sampler, Env: env,
	}, nil
}

func (v *Verification) Command(ctx context.Context, argv []string, env map[string]string, rejection bool, timeout time.Duration) ([]byte, error) {
	v.Sequence++
	path := filepath.Join(v.Root, fmt.Sprintf("%s-command-%03d.log", v.Arch, v.Sequence))
	v.Logs = append(v.Logs, path)
	if env == nil {
		env = v.Env
	}
	if timeout <= 0 {
		timeout = 1800 * time.Second
	}
	return CaptureCommand(ctx, argv, path, envSlice(env), timeout, rejection, false)
}

func (v *Verification) Captured(argv []string, status int, stdout, stderr []byte) {
	v.Sequence++
	path := filepath.Join(v.Root, fmt.Sprintf("%s-captured-%03d.log", v.Arch, v.Sequence))
	line, _ := jsonMarshalCompactNoError(map[string]any{"argv": argv, "status": status})
	content := append(append(line, '\n'), stdout...)
	content = append(content, stderr...)
	if err := os.WriteFile(path, content, 0o600); err == nil {
		v.Logs = append(v.Logs, path)
	}
}

func jsonMarshalCompactNoError(value any) ([]byte, error) {
	return []byte(jsonCanonical(value)), nil
}

func (v *Verification) Check(ctx context.Context, name string, function func(context.Context) error) error {
	started := time.Now()
	previous := len(v.Logs)
	childCtx := WithTraceSink(ctx, func(argv []string, status int, stdout, stderr []byte) {
		v.Captured(argv, status, stdout, stderr)
	})
	if err := function(childCtx); err != nil {
		return err
	}
	if len(v.Logs) == previous {
		return errors.New("check produced no command or validated-content evidence: " + name)
	}
	names := make([]string, 0, len(v.Logs)-previous)
	for _, path := range v.Logs[previous:] {
		names = append(names, filepath.Base(path))
	}
	v.Checks[name] = CheckRecord{Status: 0, DurationSeconds: time.Since(started).Seconds(), Logs: names}
	return nil
}

func (v *Verification) MissingAsset(ctx context.Context, version, name string) error {
	status, err := v.Command(ctx, []string{"curl", "-q", "--netrc-file", "/dev/null", "--silent",
		"--show-error", "--location", "--proto", "=https", "--proto-redir", "=https",
		"--connect-timeout", "15", "--max-time", "60", "--max-filesize", strconv.FormatInt(JSONCap, 10),
		"--output", "/dev/null", "--write-out", "%{http_code}",
		SourceURL + "/releases/download/v" + version + "/" + name + ".missing-control"},
		PublicEnv(), false, 1800*time.Second)
	if err != nil {
		return err
	}
	if string(status) != "404" {
		return errors.New("missing-asset requires a successfully received HTTP 404")
	}
	return nil
}

func (v *Verification) MsbEnvironment(route string, allocation int64) (map[string]string, error) {
	if allocation == 0 {
		allocation = 2*UncompressedCap + CompressedCap
	}
	if err := CheckSpace("/tmp", allocation); err != nil {
		return nil, err
	}
	state, err := os.MkdirTemp("/tmp", "av264-")
	if err != nil {
		return nil, err
	}
	v.Sampler.AddPath(state)
	for _, directory := range []string{"home", "state", "xdg", "bin"} {
		if err := os.Mkdir(filepath.Join(state, directory), 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}\n"), 0o666); err != nil {
		return nil, err
	}
	for _, tool := range []string{"sh", "ps", "kill", "uname", "codesign", "sw_vers", "diskutil", "hdiutil", "lsof"} {
		executable, err := exec.LookPath(tool)
		if err != nil {
			continue
		}
		resolved, err := resolveStrict(executable)
		if err != nil {
			continue
		}
		if err := os.Symlink(resolved, filepath.Join(state, "bin", tool)); err != nil {
			return nil, err
		}
	}
	env := copyEnv(v.Env)
	env["HOME"] = filepath.Join(state, "home")
	env["XDG_CONFIG_HOME"] = filepath.Join(state, "xdg")
	env["XDG_CACHE_HOME"] = filepath.Join(state, "xdg", "cache")
	env["MSB_HOME"] = filepath.Join(state, "state")
	env["MSB_CONFIG_PATH"] = filepath.Join(state, "config.json")
	env["MSB_PATH"] = v.Msb
	env["MSB_LIBKRUNFW_PATH"] = v.Firmware
	env["PATH"] = filepath.Join(state, "bin")
	delete(env, "DOCKER_HOST")
	delete(env, "DOCKER_CONFIG")
	delete(env, "REGISTRY_AUTH_FILE")
	if agentd := os.Getenv("MSB_AGENTD_PATH"); agentd != "" {
		resolved, err := resolveStrict(agentd)
		if err != nil {
			return nil, err
		}
		env["MSB_AGENTD_PATH"] = resolved
	}
	path := filepath.Join(v.Root, string(v.Arch)+"-"+route+"-state.log")
	content, _ := jsonMarshalIndentNewline(map[string]any{
		"MSB_HOME":              filepath.Join(state, "state"),
		"MSB_CONFIG_PATH":       filepath.Join(state, "config.json"),
		"initial_cache_entries": []any{},
		"docker_on_path":        false,
	})
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return nil, err
	}
	v.Logs = append(v.Logs, path)
	return env, nil
}

func (v *Verification) Inspect(ctx context.Context, ref string, graph ImageGraph, env map[string]string) error {
	raw, err := v.Command(ctx, []string{v.Msb, "image", "inspect", "--format", "json", ref}, env, false, 1800*time.Second)
	if err != nil {
		return err
	}
	value, err := decodeJSON(raw)
	if err != nil {
		return err
	}
	return CheckMsbGraph(value, graph)
}

func (v *Verification) Boot(ctx context.Context, ref string, env map[string]string, pairs []string, probe string, fixture bool) (returnErr error) {
	for number, pair := range pairs {
		home := filepath.Join(v.Root, fmt.Sprintf("guest-home-%d-%d", v.Sequence, number))
		if err := os.Mkdir(home, 0o777); err != nil {
			return err
		}
		if err := os.Chmod(home, 0o777); err != nil {
			return err
		}
		allocation := 2*UncompressedCap + CompressedCap
		if fixture {
			allocation = 2 * 1024 * 1024 * 1024
		}
		if err := CheckSpace(env["MSB_HOME"], allocation); err != nil {
			return err
		}
		name := "av264-" + string(v.Arch) + "-" + strconv.Itoa(v.Sequence) + "-" + strconv.Itoa(number)
		created := false
		cleanup := func() {
			if created {
				_, _ = v.Command(ctx, []string{v.Msb, "stop", "--timeout", "15", name}, env, false, 1800*time.Second)
				_, _ = v.Command(ctx, []string{v.Msb, "remove", name}, env, false, 1800*time.Second)
			}
		}
		if _, err := v.Command(ctx, []string{v.Msb, "create", "--name", name, "--pull", "never",
			"--user", pair, "--env", "HOME=/home/probe", "--mount-dir", home + ":/home/probe",
			"--no-net", "-m", "2G", ref}, env, false, 1800*time.Second); err != nil {
			return err
		}
		created = true
		pinged := false
		for attempt := 0; attempt < 30; attempt++ {
			pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			ping := exec.CommandContext(pingCtx, v.Msb, "ping", name)
			ping.Env = envSlice(env)
			pingErr := ping.Run()
			cancel()
			if pingErr == nil {
				if _, err := v.Command(ctx, []string{v.Msb, "ping", name}, env, false, 1800*time.Second); err != nil {
					cleanup()
					return err
				}
				pinged = true
				break
			}
			time.Sleep(time.Second)
		}
		if !pinged {
			cleanup()
			return errors.New("native msb ping timed out")
		}
		shell := "bash"
		if fixture {
			shell = "sh"
		}
		argv := []string{v.Msb, "exec", "--no-tty", "--timeout", "10m", name, "--", shell, "-c", probe}
		if !fixture {
			selected, err := Selections()
			if err != nil {
				cleanup()
				return err
			}
			argv = append(argv, "released-agent-probe")
			argv = append(argv, strings.Split(pair, ":")...)
			for _, name := range []string{"codex", "opencode", "claude", "copilot", "dsh", "pnpm", "pi",
				"pi-claude-bridge", "opencode-claude", "agy"} {
				argv = append(argv, selected[name])
			}
		}
		if _, err := v.Command(ctx, argv, env, false, 660*time.Second); err != nil {
			cleanup()
			return err
		}
		cleanup()
	}
	return nil
}

func VerifyRun(ctx context.Context, args VerifyRequest, stdout, stderr io.Writer) int {
	var root string
	var sampler PeakSampler
	result := 0
	runErr := func() error {
		versionText, err := ParseVersion(args.Version)
		if err != nil {
			return err
		}
		arch, err := ParseArch(string(args.Arch))
		if err != nil {
			return err
		}
		if err := Native(arch); err != nil {
			return err
		}
		release, err := AuthenticateMetadata(ctx, args.AssetsDir, versionText.String())
		if err != nil {
			return err
		}
		selections, err := Selections()
		if err != nil {
			return err
		}
		platform, err := release.Platform(arch)
		if err != nil {
			return err
		}
		expectedSelections := platform.SelectionsMap()
		selectionsMatch := len(selections) == len(expectedSelections)
		for name, value := range selections {
			if expectedSelections[name] != value {
				selectionsMatch = false
			}
		}
		if SourceSHAValue(ctx) != release.SourceSha || !selectionsMatch {
			return errors.New("verifier must run from the exact signed committed source SHA")
		}
		msb, err := resolveStrict(args.MsbBin)
		if err != nil {
			return err
		}
		firmwarePath, err := resolveStrict(os.Getenv("MSB_LIBKRUNFW_PATH"))
		if err != nil {
			return err
		}
		libkrunVersion := os.Getenv("MSB_LIBKRUN_VERSION")
		if libkrunVersion == "" {
			return errors.New("reviewed standalone libkrun runtime version must be recorded")
		}
		created, err := os.MkdirTemp(args.AssetsDir, "verify-"+string(arch)+"-")
		if err != nil {
			return err
		}
		root = resolveExistingPath(created)
		verify, err := NewVerification(ctx, root, arch, msb, firmwarePath)
		if err != nil {
			return err
		}
		sampler = verify.Sampler
		sampler.Start()
		inventory := platform
		if err := CheckSpace(root, inventory.Archive.Size*3+CompressedCap*3+UncompressedCap*4); err != nil {
			return err
		}
		tools := make(map[string]any)
		type toolSpec struct {
			name       string
			executable string
			argv       []string
		}
		dockerPath, err := exec.LookPath("docker")
		if err != nil {
			return err
		}
		dockerExe, err := resolveStrict(dockerPath)
		if err != nil {
			return err
		}
		pluginsRaw, err := Run(ctx, []string{"docker", "info", "--format", "{{json .ClientInfo.Plugins}}"}, RunOptions{})
		if err != nil {
			return err
		}
		pluginsValue, err := decodeJSON(pluginsRaw)
		if err != nil {
			return err
		}
		buildxExecutable, err := BuildxPlugin(pluginsValue)
		if err != nil {
			return err
		}
		lookupTool := func(name string) (string, error) {
			found, err := exec.LookPath(name)
			if err != nil {
				found = "/missing-" + name
			}
			return resolvePathLenient(found), nil
		}
		skopeoExe, err := lookupTool("skopeo")
		if err != nil {
			return err
		}
		ghExe, err := lookupTool("gh")
		if err != nil {
			return err
		}
		specs := []toolSpec{
			{"docker", dockerExe, []string{"docker", "version"}},
			{"buildx", buildxExecutable, []string{"docker", "buildx", "version"}},
			{"skopeo", skopeoExe, []string{"skopeo", "--version"}},
			{"msb", msb, []string{msb, "--version"}},
			{"gh", ghExe, []string{"gh", "--version"}},
		}
		for _, spec := range specs {
			versionOut, err := verify.Command(ctx, spec.argv, nil, false, 1800*time.Second)
			if err != nil {
				return err
			}
			digest, _, err := hashFile(spec.executable, TARCap)
			if err != nil {
				return err
			}
			tools[spec.name] = map[string]any{"version": strings.TrimSpace(string(versionOut)),
				"sha256": digest.String()}
		}
		firmwareDigest, _, err := hashFile(firmwarePath, TARCap)
		if err != nil {
			return err
		}
		tools["firmware"] = map[string]any{"version": "matching reviewed standalone firmware",
			"sha256": firmwareDigest.String()}
		linkageArgv := []string{"ldd", msb}
		if runtime.GOOS == "darwin" {
			linkageArgv = []string{"otool", "-L", msb}
		}
		linkageBytes, err := verify.Command(ctx, linkageArgv, nil, false, 1800*time.Second)
		if err != nil {
			return err
		}
		linkage := string(linkageBytes)
		if os.Getenv("MSB_LIBKRUN_EMBEDDED") == "1" {
			if strings.Contains(linkage, "libkrun.") {
				return errors.New("embedded runtime declaration conflicts with dynamic linkage")
			}
			msbDigest, _, err := hashFile(msb, TARCap)
			if err != nil {
				return err
			}
			tools["libkrun"] = map[string]any{"version": libkrunVersion, "sha256": msbDigest.String(),
				"linkage": "embedded in recorded msb executable; reviewed distribution declaration"}
		} else {
			runtimePath, err := resolveStrict(os.Getenv("MSB_LIBKRUN_PATH"))
			if err != nil {
				return err
			}
			if !strings.Contains(linkage, runtimePath) {
				return errors.New("reviewed libkrun path not resolved in executable linkage")
			}
			runtimeDigest, _, err := hashFile(runtimePath, TARCap)
			if err != nil {
				return err
			}
			tools["libkrun"] = map[string]any{"version": libkrunVersion, "sha256": runtimeDigest.String(),
				"path": runtimePath, "linkage": "dynamic resolved dependency"}
		}
		if agentd := os.Getenv("MSB_AGENTD_PATH"); agentd != "" {
			resolved, err := resolveStrict(agentd)
			if err != nil {
				return err
			}
			digest, _, err := hashFile(resolved, TARCap)
			if err != nil {
				return err
			}
			tools["agentd"] = map[string]any{"version": "reviewed explicit agentd", "sha256": digest.String()}
		}
		if err := verify.Check(ctx, "runtime-doctor", func(childCtx context.Context) error {
			doctorEnv, err := verify.MsbEnvironment("doctor", 64*1024*1024)
			if err != nil {
				return err
			}
			_, err = verify.Command(childCtx, []string{msb, "doctor"}, doctorEnv, false, 1800*time.Second)
			return err
		}); err != nil {
			return err
		}
		fixtureDir := filepath.Join(root, "fixture-layout")
		pins, err := readJSON(filepath.Join(Root, "script", "release", "tool-pins.json"))
		if err != nil {
			return err
		}
		fixtureBase, _ := pins["fixture_base"].(string)
		baseParts := strings.SplitN(fixtureBase, "@", 2)
		fixtureRef := "docker.io/library/alpine@" + baseParts[len(baseParts)-1]
		authConfig := filepath.Join(root, "docker-auth", "config.json")
		if _, err := verify.Command(ctx, []string{"skopeo", "--override-os", "linux", "--override-arch",
			string(arch), "copy", "--src-no-creds", "--authfile", authConfig, "--preserve-digests",
			"docker://" + fixtureRef, "oci:" + fixtureDir + ":standard"}, nil, false, 1800*time.Second); err != nil {
			return err
		}
		fixtureGraph, err := InventoryLayout(fixtureDir, arch, false)
		if err != nil {
			return err
		}
		if err := NormalizeRoot(fixtureDir, fixtureGraph); err != nil {
			return err
		}
		fixtureArchive := filepath.Join(root, "fixture.tar")
		if _, err := verify.Command(ctx, []string{"tar", "-C", fixtureDir, "-cf", fixtureArchive,
			"oci-layout", "index.json", "blobs"},
			withEnv(verify.Env, map[string]string{"COPYFILE_DISABLE": "1"}), false, 1800*time.Second); err != nil {
			return err
		}
		controlsRoot := filepath.Join(root, "fixture-controls")
		if err := os.Mkdir(controlsRoot, 0o755); err != nil {
			return err
		}
		controls, err := NewControls(ctx, controlsRoot, arch, msb)
		if err != nil {
			return err
		}
		controls.Env["MSB_LIBKRUNFW_PATH"] = firmwarePath
		executeErr := controls.Execute(ctx, fixtureDir)
		cleanupErr := controls.Cleanup(ctx)
		if executeErr != nil {
			return executeErr
		}
		if cleanupErr != nil {
			return cleanupErr
		}
		fixtureLogs, err := filepath.Glob(filepath.Join(controlsRoot, "*.log"))
		if err != nil {
			return err
		}
		sort.Strings(fixtureLogs)
		for _, path := range fixtureLogs {
			target := filepath.Join(root, string(arch)+"-fixture-"+filepath.Base(path))
			if err := StageFile(path, target); err != nil {
				return err
			}
			verify.Logs = append(verify.Logs, target)
		}
		fixtureLogNames := make([]string, 0)
		for _, path := range verify.Logs {
			name := filepath.Base(path)
			if strings.Contains(name, "-fixture-") {
				fixtureLogNames = append(fixtureLogNames, name)
			}
		}
		for _, name := range []string{"fixture-corrupt-blob", "fixture-corrupt-archive", "fixture-wrong-architecture"} {
			verify.Checks[name] = CheckRecord{Status: 0, DurationSeconds: 0, Logs: fixtureLogNames}
		}
		if args.Boot {
			fixtureEnv, err := verify.MsbEnvironment("fixture-boot", 2*1024*1024*1024)
			if err != nil {
				return err
			}
			if _, err := verify.Command(ctx, []string{msb, "image", "load", "--input", fixtureArchive,
				"--tag", "av264:boot-fixture"}, fixtureEnv, false, 1800*time.Second); err != nil {
				return err
			}
			if err := verify.Boot(ctx, "av264:boot-fixture", fixtureEnv, []string{"12345:23456"},
				`set -eu; test "$(id -u)" = 12345; test "$(id -g)" = 23456; echo native > "$HOME/probe"`, true); err != nil {
				return err
			}
		}
		if err := verify.Check(ctx, "metadata-signature", func(childCtx context.Context) error {
			_, err := AuthenticateMetadata(childCtx, args.AssetsDir, args.Version)
			return err
		}); err != nil {
			return err
		}
		invocation := inventory.InvocationURL
		if err := verify.Check(ctx, "platform-signatures", func(childCtx context.Context) error {
			bundle := filepath.Join(args.AssetsDir, fmt.Sprintf("platform-%s-files.sigstore.json", arch))
			if err := VerifyAttestation(childCtx, filepath.Join(args.AssetsDir, fmt.Sprintf("platform-%s.json", arch)),
				bundle, AttestationOptions{SourceSHA: &release.SourceSha, Invocation: &invocation}); err != nil {
				return err
			}
			publishedInventory, err := readJSON(filepath.Join(args.AssetsDir, fmt.Sprintf("platform-%s.json", arch)))
			if err != nil {
				return err
			}
			if !jsonEqual(publishedInventory, inventory.JSON()) {
				return errors.New("published inventory differs from release metadata")
			}
			files := inventory.Parts
			if len(files) == 0 {
				files = []ArchivePart{inventory.Archive}
			}
			files = append(append([]ArchivePart(nil), files...), inventory.SBOM)
			for _, payload := range files {
				if err := VerifyAttestation(childCtx, filepath.Join(args.AssetsDir, payload.Name), bundle,
					AttestationOptions{SourceSHA: &release.SourceSha, Invocation: &invocation}); err != nil {
					return err
				}
			}
			subject := "oci://" + StandardImage + "@" + inventory.Graph.Manifest.Digest.String()
			if err := VerifyAttestation(childCtx, subject,
				filepath.Join(args.AssetsDir, fmt.Sprintf("platform-%s-image.sigstore.json", arch)),
				AttestationOptions{SourceSHA: &release.SourceSha, Digest: &inventory.Graph.Manifest.Digest,
					Invocation: &invocation}); err != nil {
				return err
			}
			if err := VerifyAttestation(childCtx, subject,
				filepath.Join(args.AssetsDir, fmt.Sprintf("platform-%s-sbom.sigstore.json", arch)),
				AttestationOptions{SourceSHA: &release.SourceSha, Digest: &inventory.Graph.Manifest.Digest,
					Invocation: &invocation, SPDXFile: filepath.Join(args.AssetsDir, inventory.SBOM.Name)}); err != nil {
				return err
			}
			return VerifyAttestation(childCtx, "oci://"+StandardImage+"@"+release.IndexDigest.String(),
				filepath.Join(args.AssetsDir, "release-index.sigstore.json"),
				AttestationOptions{SourceSHA: &release.SourceSha, Digest: &release.IndexDigest,
					Invocation: &invocation})
		}); err != nil {
			return err
		}
		public := filepath.Join(root, "public-assets")
		if err := verify.Check(ctx, "public-assets", func(childCtx context.Context) error {
			return DownloadRelease(childCtx, DownloadRequest{Version: args.Version, Arch: arch, Out: public})
		}); err != nil {
			return err
		}
		publicRelease, err := os.ReadFile(filepath.Join(public, "release.json"))
		if err != nil {
			return err
		}
		originalRelease, err := os.ReadFile(filepath.Join(args.AssetsDir, "release.json"))
		if err != nil {
			return err
		}
		if string(publicRelease) != string(originalRelease) {
			return errors.New("public release changed after local metadata review")
		}
		anon := filepath.Join(root, "anonymous")
		if err := os.Mkdir(anon, 0o777); err != nil {
			return err
		}
		if err := verify.Check(ctx, "anonymous-index", func(childCtx context.Context) error {
			return AnonymousRegistry(childCtx, release, anon)
		}); err != nil {
			return err
		}
		if err := verify.Check(ctx, "anonymous-platform", func(childCtx context.Context) error {
			layoutGraph, err := InventoryLayout(filepath.Join(anon, "registry-"+string(arch)), arch, false)
			if err != nil {
				return err
			}
			return ComparePlatforms(childCtx, layoutGraph, inventory.Graph)
		}); err != nil {
			return err
		}
		archive := filepath.Join(root, "verified.oci.tar")
		if err := verify.Check(ctx, "registry-archive-graph", func(childCtx context.Context) error {
			return AssembleArchive(childCtx, inventory, public, archive)
		}); err != nil {
			return err
		}
		stats, err := storageMeasure(ctx, root, filepath.Join(root, "daemon-storage.json"))
		if err != nil {
			return err
		}
		for _, record := range stats.DaemonFilesystems {
			if record.FreeBytes < inventory.Graph.UncompressedBytes+CompressedCap+Reserve {
				return errors.New("insufficient measured daemon capacity for artifact pull")
			}
		}
		ref := StandardImage + "@" + inventory.Graph.Manifest.Digest.String()
		if err := verify.Check(ctx, "docker-artifact", func(childCtx context.Context) error {
			if _, err := verify.Command(childCtx, []string{"docker", "pull", ref}, nil, false, 1800*time.Second); err != nil {
				return err
			}
			_, err := verify.Command(childCtx, []string{"bash", filepath.Join(Root, "script", "test", "standard-image.sh"),
				"--artifact", ref, "--platform", "linux/" + string(arch)}, nil, false, 5400*time.Second)
			return err
		}); err != nil {
			return err
		}
		pairs := make([]string, 0, 3)
		seenPairs := make(map[string]bool)
		for _, pair := range []string{fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "12345:23456", "54321:34567"} {
			if !seenPairs[pair] {
				seenPairs[pair] = true
				pairs = append(pairs, pair)
			}
		}
		type routeState struct {
			route    string
			env      map[string]string
			localRef string
		}
		routes := make([]routeState, 0, 2)
		for _, route := range []string{"registry", "archive"} {
			routeEnv, err := verify.MsbEnvironment(route, 0)
			if err != nil {
				return err
			}
			localRef := ref
			if route == "archive" {
				localRef = "av264-standard:archive"
			}
			routes = append(routes, routeState{route: route, env: routeEnv, localRef: localRef})
			current := routes[len(routes)-1]
			if err := verify.Check(ctx, "msb-"+route+"-inspect", func(childCtx context.Context) error {
				if current.route == "registry" {
					if _, err := verify.Command(childCtx, []string{msb, "image", "pull", ref}, current.env, false, 1800*time.Second); err != nil {
						return err
					}
				} else {
					if _, err := verify.Command(childCtx, []string{msb, "image", "load", "--input", archive,
						"--tag", current.localRef}, current.env, false, 1800*time.Second); err != nil {
						return err
					}
				}
				return verify.Inspect(childCtx, current.localRef, inventory.Graph, current.env)
			}); err != nil {
				return err
			}
		}
		badArchive := filepath.Join(root, "truncated-standard.tar")
		archiveBytes, err := os.ReadFile(archive)
		if err != nil {
			return err
		}
		limit := 100
		if len(archiveBytes) < limit {
			limit = len(archiveBytes)
		}
		if err := os.WriteFile(badArchive, archiveBytes[:limit], 0o666); err != nil {
			return err
		}
		if err := verify.Check(ctx, "corrupt-archive", func(childCtx context.Context) error {
			corruptEnv, err := verify.MsbEnvironment("corrupt-standard", 0)
			if err != nil {
				return err
			}
			if _, err := verify.Command(childCtx, []string{msb, "image", "load", "--input", badArchive,
				"--tag", "av264:corrupt"}, corruptEnv, true, 1800*time.Second); err != nil {
				return err
			}
			_, err = verify.Command(childCtx, []string{msb, "image", "inspect", "--format", "json",
				"av264:corrupt"}, corruptEnv, true, 1800*time.Second)
			return err
		}); err != nil {
			return err
		}
		if err := verify.Check(ctx, "missing-asset", func(childCtx context.Context) error {
			return verify.MissingAsset(childCtx, args.Version, inventory.Archive.Name)
		}); err != nil {
			return err
		}
		opposite := ArchArm64
		if arch == ArchArm64 {
			opposite = ArchAmd64
		}
		oppositePlatform, err := release.Platform(opposite)
		if err != nil {
			return err
		}
		otherAssets := filepath.Join(root, "opposite-assets")
		if err := verify.Check(ctx, "wrong-architecture", func(childCtx context.Context) error {
			if err := DownloadRelease(childCtx, DownloadRequest{Version: args.Version, Arch: opposite, Out: otherAssets}); err != nil {
				return err
			}
			otherTar := filepath.Join(root, "opposite.tar")
			if err := AssembleArchive(childCtx, oppositePlatform, otherAssets, otherTar); err != nil {
				return err
			}
			wrongEnv, err := verify.MsbEnvironment("wrong-architecture", 0)
			if err != nil {
				return err
			}
			if _, err := verify.Command(childCtx, []string{msb, "image", "load", "--input", otherTar,
				"--tag", "av264:wrong"}, wrongEnv, true, 1800*time.Second); err != nil {
				return err
			}
			_, err = verify.Command(childCtx, []string{msb, "image", "inspect", "--format", "json",
				"av264:wrong"}, wrongEnv, true, 1800*time.Second)
			return err
		}); err != nil {
			return err
		}
		if args.Boot {
			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			probeCommand := exec.CommandContext(probeCtx, "python3",
				filepath.Join(Root, "script", "test", "render-released-agent-probe.py"))
			probeBytes, err := probeCommand.Output()
			cancel()
			if err != nil {
				return err
			}
			probe := string(probeBytes)
			for _, state := range routes {
				current := state
				if err := verify.Check(ctx, "msb-"+current.route+"-boot", func(childCtx context.Context) error {
					return verify.Boot(childCtx, current.localRef, current.env, pairs, probe, false)
				}); err != nil {
					return err
				}
			}
			if len(verify.Checks) != len(MandatoryChecks) {
				return errors.New("native verification mandatory check set incomplete")
			}
			for name := range MandatoryChecks {
				if _, present := verify.Checks[name]; !present {
					return errors.New("native verification mandatory check set incomplete")
				}
			}
		}
		if err := sampler.Stop(); err != nil {
			return err
		}
		sampler = nil
		verify.Logs = append(verify.Logs, verify.Sampler.Output())
		releaseSubject, _, err := hashFile(filepath.Join(public, "release.json"), TARCap)
		if err != nil {
			return err
		}
		checks := make(map[string]any, len(verify.Checks))
		for name, record := range verify.Checks {
			checks[name] = record.JSON()
		}
		logs := make([]any, 0, len(verify.Logs))
		for _, path := range verify.Logs {
			part, err := Asset(path)
			if err != nil {
				return err
			}
			logs = append(logs, part.JSON())
		}
		record := map[string]any{
			"schema_version":  1,
			"architecture":    string(arch),
			"release_subject": releaseSubject.String(),
			"platform":        inventory.JSON(),
			"index_digest":    release.IndexDigest.String(),
			"host":            runtime.GOOS + "-" + runtime.GOARCH,
			"tools":           tools,
			"uid_gid_pairs":   toAnyStrings(pairs),
			"cold_cache":      true,
			"checks":          checks,
			"logs":            logs,
		}
		filename := "inspection-" + string(arch) + ".json"
		if args.Boot {
			filename = "verification-" + string(arch) + ".json"
		}
		if err := atomicJSON(filepath.Join(root, filename), record); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "completed %s; retained evidence: %s\n", filename, root)
		return nil
	}()
	rootDisplay := root
	if rootDisplay == "" {
		rootDisplay = "None"
	}
	if runErr != nil {
		_, _ = fmt.Fprintf(stderr, "verify-release: %v; retained evidence: %s\n", runErr, rootDisplay)
		result = 1
	}
	if sampler != nil {
		if stopErr := sampler.Stop(); stopErr != nil {
			_, _ = fmt.Fprintf(stderr, "verification peak sampling: %v\n", stopErr)
			result = 1
		}
	}
	return result
}

func SourceSHAValue(ctx context.Context) string {
	sha, _ := SourceSHA(ctx)
	return sha
}

var _ = regexp.MustCompile
