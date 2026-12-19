package pnpmruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// DefaultSource is the read-only checkout mount the image harness runs against.
const DefaultSource = "/source"

// Options configures one runtime matrix run.
type Options struct {
	Source string
}

type configDefault struct {
	config string
	value  string
}

var imageDefaults = []configDefault{
	{"minimum-release-age", "1440"},
	{"minimum-release-age-strict", "true"},
	{"minimum-release-age-ignore-missing-time", "false"},
	{"trust-policy", "no-downgrade"},
	{"ignore-scripts", "true"},
}

var relaxedDefaults = []struct {
	config   string
	relaxing string
}{
	{"minimum-release-age", "0"},
	{"minimum-release-age-strict", "false"},
	{"minimum-release-age-ignore-missing-time", "true"},
	{"trust-policy", "off"},
	{"ignore-scripts", "false"},
}

type runtimeHarness struct {
	source   string
	fixtures string
	work     string
	registry *Registry
	index    int
	baseEnv  map[string]string
}

// Run executes the complete pnpm runtime matrix. It is the in-image program
// mounted by script/test/pnpm-runtime.sh and must work as any numeric uid with
// /source read-only.
func Run(ctx context.Context, options Options) error {
	source := options.Source
	if source == "" {
		source = DefaultSource
	}
	if !filepath.IsAbs(source) {
		return fmt.Errorf("source must be an absolute path: %s", source)
	}
	if err := checkVersion(ctx); err != nil {
		return err
	}
	if err := checkInstalledLauncher(source); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "pnpm-runtime-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	fixtures := filepath.Join(source, "script", "test", "fixtures", "pnpm")
	registry, err := NewRegistry(fixtures)
	if err != nil {
		return err
	}
	if err := registry.CheckSeed(); err != nil {
		_ = registry.Close()
		return err
	}
	harness := &runtimeHarness{
		source:   source,
		fixtures: fixtures,
		work:     work,
		registry: registry,
		baseEnv:  baseEnvironment(),
	}
	runErr := harness.runMatrix(ctx)
	closeErr := registry.Close()
	if runErr != nil {
		return runErr
	}
	if closeErr != nil {
		return closeErr
	}
	fmt.Println("pnpm runtime matrix passed")
	return nil
}

func checkVersion(ctx context.Context) error {
	result, err := execute(ctx, []string{"pnpm", "--version"}, "", nil, 90*time.Second)
	if err != nil {
		return err
	}
	if result.status != 0 {
		return fmt.Errorf("pnpm --version: status %d\n%s", result.status, result.output)
	}
	if got := strings.TrimSpace(result.stdout); got != Version {
		return fmt.Errorf("pnpm --version printed %q, want %s", got, Version)
	}
	return nil
}

func checkInstalledLauncher(source string) error {
	launcher := "/usr/local/bin/pnpm"
	info, err := os.Lstat(launcher)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s must be a regular file and not a symlink", launcher)
	}
	installed, err := os.ReadFile(launcher)
	if err != nil {
		return err
	}
	reviewed, err := os.ReadFile(filepath.Join(source, "images", "pnpm", "launcher.sh"))
	if err != nil {
		return err
	}
	if !bytes.Equal(installed, reviewed) {
		return fmt.Errorf("installed launcher bytes differ from %s", filepath.Join(source, "images", "pnpm", "launcher.sh"))
	}
	for _, alias := range []string{"pnx", "pnpx"} {
		target, err := os.Readlink("/usr/local/bin/" + alias)
		if err != nil {
			return err
		}
		if target != "pnpm" {
			return fmt.Errorf("/usr/local/bin/%s points at %q, want pnpm", alias, target)
		}
	}
	return nil
}

func baseEnvironment() map[string]string {
	environment := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PNPM_CONFIG_") || strings.HasPrefix(name, "XDG_") {
			continue
		}
		environment[name] = value
	}
	return environment
}

func copyEnvironment(environment map[string]string) map[string]string {
	copy := make(map[string]string, len(environment))
	for name, value := range environment {
		copy[name] = value
	}
	return copy
}

func environmentSlice(environment map[string]string) []string {
	names := make([]string, 0, len(environment))
	for name := range environment {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]string, 0, len(names))
	for _, name := range names {
		entries = append(entries, name+"="+environment[name])
	}
	return entries
}

type commandResult struct {
	status int
	stdout string
	stderr string
	output string
}

func execute(ctx context.Context, argv []string, cwd string, environment map[string]string, timeout time.Duration) (commandResult, error) {
	if len(argv) == 0 {
		return commandResult{}, errors.New("cannot run an empty command")
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	command.Dir = cwd
	if environment != nil {
		command.Env = environmentSlice(environment)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return commandResult{}, fmt.Errorf("%s timed out after %s", strings.Join(argv, " "), timeout)
	}
	result := commandResult{
		stdout: stdout.String(),
		stderr: stderr.String(),
		output: stdout.String() + stderr.String(),
	}
	if err == nil {
		return result, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.status = exit.ExitCode()
		return result, nil
	}
	return result, fmt.Errorf("cannot run %s: %w", strings.Join(argv, " "), err)
}

// scenario creates one isolated project, HOME and environment. Environment
// overrides from the image's own policy are removed before the harness applies
// the five defaults through the launcher.
func (h *runtimeHarness) scenario() (string, map[string]string, error) {
	h.index++
	cwd := filepath.Join(h.work, strconv.Itoa(h.index))
	if err := os.Mkdir(cwd, 0o755); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(cwd, "package.json"),
		[]byte(`{"name":"test-project","version":"1.0.0"}`), 0o644); err != nil {
		return "", nil, err
	}
	var home string
	if os.Getenv("PNPM_TEST_OVERMOUNT") != "" {
		home = filepath.Join(os.Getenv("HOME"), strconv.Itoa(h.index))
	} else {
		home = filepath.Join(cwd, "home")
	}
	if err := os.Mkdir(home, 0o755); err != nil {
		return "", nil, err
	}
	environment := copyEnvironment(h.baseEnv)
	environment["HOME"] = home
	environment["PNPM_CONFIG_REGISTRY"] = h.registry.URL
	environment["MARKERS"] = filepath.Join(cwd, "markers")
	environment["CI"] = "true"
	environment["PNPM_CONFIG_FETCH_RETRIES"] = "0"
	return cwd, environment, nil
}

func (h *runtimeHarness) command(ctx context.Context, args []string, cwd string, environment map[string]string,
	expectedError, command string) (string, error) {
	argv := append([]string{command}, args...)
	result, err := execute(ctx, argv, cwd, environment, 90*time.Second)
	if err != nil {
		return "", err
	}
	output := result.stdout + result.stderr
	if expectedError != "" {
		if result.status == 0 || !strings.Contains(output, expectedError) {
			return "", fmt.Errorf("%v: status=%d, want failure carrying %s\n%s",
				args, result.status, expectedError, output)
		}
		fmt.Printf("rejected %v: status=%d, evidence=%s\n%s\n", args, result.status, expectedError, output)
		return output, nil
	}
	if result.status != 0 {
		return "", fmt.Errorf("%v: status=%d\n%s", args, result.status, output)
	}
	return output, nil
}

func (h *runtimeHarness) effective(ctx context.Context, cwd string, environment map[string]string) error {
	for _, entry := range imageDefaults {
		output, err := h.command(ctx, []string{"config", "get", entry.config}, cwd, environment, "", "pnpm")
		if err != nil {
			return err
		}
		if got := strings.TrimSpace(output); got != entry.value {
			return fmt.Errorf("config get %s printed %q, want %s", entry.config, got, entry.value)
		}
	}
	return nil
}

func expectContains(output, needle, label string) error {
	if !strings.Contains(output, needle) {
		return fmt.Errorf("%s: output does not contain %q\n%s", label, needle, output)
	}
	return nil
}

func requireAbsent(path, label string) error {
	exists, err := pathExists(path)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%s: %s exists", label, path)
	}
	return nil
}

func (h *runtimeHarness) runMatrix(ctx context.Context) error {
	if err := h.checkDefaults(ctx); err != nil {
		return err
	}
	if err := h.checkRefusalsAndDlx(ctx); err != nil {
		return err
	}
	if err := h.checkGlobalBin(ctx); err != nil {
		return err
	}
	if err := h.checkColdPolicy(ctx); err != nil {
		return err
	}
	if err := h.checkExclusions(ctx); err != nil {
		return err
	}
	if err := h.checkPrivateMissing(ctx); err != nil {
		return err
	}
	if err := h.checkLifecycleMatrix(ctx); err != nil {
		return err
	}
	if err := h.checkProjectHook(ctx); err != nil {
		return err
	}
	if err := h.checkXdgAndOverrides(ctx); err != nil {
		return err
	}
	if err := h.checkPrecedence(ctx); err != nil {
		return err
	}
	if err := h.checkUnwritableAndReadOnly(ctx); err != nil {
		return err
	}
	if err := h.checkNpmAndNpx(ctx); err != nil {
		return err
	}
	if err := assertOwnedByUID(h.work, os.Getuid()); err != nil {
		return err
	}
	if os.Getenv("PNPM_TEST_OVERMOUNT") != "" {
		if err := assertOwnedByUID(os.Getenv("HOME"), os.Getuid()); err != nil {
			return err
		}
	}
	if err := h.checkDsh(ctx); err != nil {
		return err
	}
	return nil
}

func (h *runtimeHarness) checkDefaults(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	defaultByConfig := map[string]string{}
	for _, entry := range imageDefaults {
		defaultByConfig[entry.config] = entry.value
		output, err := h.command(ctx, []string{"config", "get", entry.config}, cwd, environment, "", "pnpm")
		if err != nil {
			return err
		}
		if got := strings.TrimSpace(output); got != entry.value {
			return fmt.Errorf("config get %s printed %q, want %s", entry.config, got, entry.value)
		}
	}
	for _, entry := range relaxedDefaults {
		upper := "NPM_CONFIG_" + strings.ToUpper(strings.ReplaceAll(entry.config, "-", "_"))
		lower := "npm_config_" + strings.ReplaceAll(entry.config, "-", "_")
		overridden := copyEnvironment(environment)
		overridden[upper] = entry.relaxing
		overridden[lower] = entry.relaxing
		output, err := h.command(ctx, []string{"config", "get", entry.config}, cwd, overridden, "", "pnpm")
		if err != nil {
			return err
		}
		if got := strings.TrimSpace(output); got != defaultByConfig[entry.config] {
			return fmt.Errorf("npm-style env relaxed %s to %q, want %s", entry.config, got, defaultByConfig[entry.config])
		}
	}
	fmt.Println("npm-style env keys cannot relax the five image defaults")
	return nil
}

func (h *runtimeHarness) checkRefusalsAndDlx(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	if _, err := h.command(ctx, []string{"add", "fixture-package@*"}, cwd, environment, "", "pnpm"); err != nil {
		return err
	}
	version, err := installedVersion(cwd)
	if err != nil {
		return err
	}
	if version != "1.0.0" {
		return fmt.Errorf("fixture-package@* installed version %q, want 1.0.0", version)
	}
	if err := requireAbsent(filepath.Join(cwd, "markers"), "fixture-package@*"); err != nil {
		return err
	}
	for _, row := range []struct{ name, version, code string }{
		{"fixture-package", "1.1.0", "ERR_PNPM_NO_MATURE_MATCHING_VERSION"},
		{"fixture-missing", "1.0.0", "ERR_PNPM_MISSING_TIME"},
		{"fixture-trust", "1.1.0", "ERR_PNPM_TRUST_DOWNGRADE"},
		{"fixture-corrupt", "1.0.0", "ERR_PNPM_TARBALL_INTEGRITY"},
	} {
		cwd, environment, err := h.scenario()
		if err != nil {
			return err
		}
		if _, err := h.command(ctx, []string{"add", row.name + "@" + row.version}, cwd, environment, row.code, "pnpm"); err != nil {
			return err
		}
		if err := requireAbsent(filepath.Join(cwd, "markers"), row.name); err != nil {
			return err
		}
	}
	for _, row := range []struct {
		command string
		args    []string
	}{
		{"pnpm", []string{"dlx", "fixture-hooks@1.0.0"}},
		{"pnx", []string{"fixture-hooks@1.0.0"}},
		{"pnpx", []string{"fixture-hooks@1.0.0"}},
	} {
		cwd, environment, err := h.scenario()
		if err != nil {
			return err
		}
		args := append(append([]string{}, row.args...), "", "space value", "--bin-flag")
		output, err := h.command(ctx, args, cwd, environment, "", row.command)
		if err != nil {
			return err
		}
		if err := expectContains(output, "BIN:fixture-hooks:1.0.0", row.command); err != nil {
			return err
		}
		if err := expectContains(output, `"ignoreScripts":"true"`, row.command); err != nil {
			return err
		}
		var observation struct {
			Argv   []string          `json:"argv"`
			Policy map[string]string `json:"policy"`
		}
		found := false
		for _, line := range strings.Split(output, "\n") {
			if !strings.HasPrefix(line, "{") {
				continue
			}
			if err := json.Unmarshal([]byte(line), &observation); err != nil {
				return fmt.Errorf("%s: cannot decode observation %q: %v", row.command, line, err)
			}
			found = true
			break
		}
		if !found {
			return fmt.Errorf("%s: no observation line in output\n%s", row.command, output)
		}
		if len(observation.Argv) != 3 || observation.Argv[0] != "" ||
			observation.Argv[1] != "space value" || observation.Argv[2] != "--bin-flag" {
			return fmt.Errorf("%s: observed argv %v", row.command, observation.Argv)
		}
		for _, policy := range []struct{ key, value string }{
			{"MINIMUM_RELEASE_AGE", "1440"},
			{"MINIMUM_RELEASE_AGE_STRICT", "true"},
			{"MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME", "false"},
			{"TRUST_POLICY", "no-downgrade"},
			{"IGNORE_SCRIPTS", "true"},
		} {
			if got := observation.Policy["PNPM_CONFIG_"+policy.key]; got != policy.value {
				return fmt.Errorf("%s: policy PNPM_CONFIG_%s=%q, want %s", row.command, policy.key, got, policy.value)
			}
		}
		if err := requireAbsent(filepath.Join(cwd, "markers"), row.command); err != nil {
			return err
		}
		fmt.Printf("%s: bin executed, cold entry/dependency hooks absent\n", row.command)
	}
	return nil
}

func (h *runtimeHarness) checkGlobalBin(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	globalHome := filepath.Join(cwd, "global")
	environment["PNPM_HOME"] = globalHome
	if err := os.MkdirAll(filepath.Join(globalHome, "bin"), 0o755); err != nil {
		return err
	}
	environment["PATH"] = filepath.Join(globalHome, "bin") + ":" + environment["PATH"]
	output, err := h.command(ctx, []string{"bin", "-g"}, cwd, environment, "", "pnpm")
	if err != nil {
		return err
	}
	globalBin := strings.TrimSpace(output)
	if globalBin != filepath.Join(globalHome, "bin") {
		return fmt.Errorf("pnpm bin -g printed %q, want %s", globalBin, filepath.Join(globalHome, "bin"))
	}
	if _, err := h.command(ctx, []string{"add", "-g", "fixture-hooks@1.0.0"}, cwd, environment, "", "pnpm"); err != nil {
		return err
	}
	if err := requireAbsent(filepath.Join(cwd, "markers"), "global add"); err != nil {
		return err
	}
	result, err := execute(ctx, []string{filepath.Join(globalBin, "fixture-hooks")}, "", environment, 90*time.Second)
	if err != nil {
		return err
	}
	if result.status != 0 {
		return fmt.Errorf("global bin fixture-hooks: status %d\n%s", result.status, result.output)
	}
	if err := expectContains(result.stdout+result.stderr, "BIN:fixture-hooks:1.0.0", "global bin"); err != nil {
		return err
	}
	if err := assertOwnedByUID(h.work, os.Getuid()); err != nil {
		return err
	}
	fmt.Println("global bin executed; writable native state owned by invoking UID")
	return nil
}

func (h *runtimeHarness) checkColdPolicy(ctx context.Context) error {
	for _, row := range []struct{ name, code, bypass string }{
		{"fixture-package", "ERR_PNPM_MINIMUM_RELEASE_AGE_VIOLATION", "trustLockfile: true"},
		{"fixture-trust", "ERR_PNPM_TRUST_DOWNGRADE", "trustPolicyExclude: [fixture-trust]"},
	} {
		cwd, environment, err := h.scenario()
		if err != nil {
			return err
		}
		overrides := copyEnvironment(environment)
		overrides["PNPM_CONFIG_MINIMUM_RELEASE_AGE"] = "0"
		overrides["PNPM_CONFIG_TRUST_POLICY"] = "off"
		if _, err := h.command(ctx, []string{"add", row.name + "@1.1.0", "--lockfile-only"}, cwd, overrides, "", "pnpm"); err != nil {
			return err
		}
		lock, err := os.ReadFile(filepath.Join(cwd, "pnpm-lock.yaml"))
		if err != nil {
			return err
		}
		cold := filepath.Join(cwd, "cold-home")
		if err := os.Mkdir(cold, 0o755); err != nil {
			return err
		}
		environment["HOME"] = cold
		if _, err := h.command(ctx, []string{"install", "--frozen-lockfile"}, cwd, environment, row.code, "pnpm"); err != nil {
			return err
		}
		lockAfter, err := os.ReadFile(filepath.Join(cwd, "pnpm-lock.yaml"))
		if err != nil {
			return err
		}
		if !bytes.Equal(lockAfter, lock) {
			return fmt.Errorf("%s: frozen install changed pnpm-lock.yaml", row.name)
		}
		if err := requireAbsent(filepath.Join(cwd, "markers"), row.name); err != nil {
			return err
		}
		if exists, err := pathExists(filepath.Join(cwd, "node_modules")); err != nil {
			return err
		} else if exists {
			if err := os.RemoveAll(filepath.Join(cwd, "node_modules")); err != nil {
				return err
			}
		}
		bypassHome := filepath.Join(cwd, "bypass-home")
		if err := os.Mkdir(bypassHome, 0o755); err != nil {
			return err
		}
		environment["HOME"] = bypassHome
		if err := os.WriteFile(filepath.Join(cwd, "pnpm-workspace.yaml"), []byte(row.bypass+"\n"), 0o644); err != nil {
			return err
		}
		if err := h.effective(ctx, cwd, environment); err != nil {
			return err
		}
		if _, err := h.command(ctx, []string{"install", "--frozen-lockfile"}, cwd, environment, "", "pnpm"); err != nil {
			return err
		}
	}
	return nil
}

func (h *runtimeHarness) checkExclusions(ctx context.Context) error {
	for _, row := range []struct{ name, setting string }{
		{"fixture-package@1.1.0", "minimumReleaseAgeExclude: [fixture-package]"},
		{"fixture-trust@1.1.0", "trustPolicyExclude: [fixture-trust]"},
	} {
		cwd, environment, err := h.scenario()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(cwd, "pnpm-workspace.yaml"), []byte(row.setting+"\n"), 0o644); err != nil {
			return err
		}
		if err := h.effective(ctx, cwd, environment); err != nil {
			return err
		}
		if _, err := h.command(ctx, []string{"add", row.name}, cwd, environment, "", "pnpm"); err != nil {
			return err
		}
		dlxCwd, dlxEnvironment, err := h.scenario()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dlxCwd, "pnpm-workspace.yaml"), []byte(row.setting+"\n"), 0o644); err != nil {
			return err
		}
		if err := h.effective(ctx, dlxCwd, dlxEnvironment); err != nil {
			return err
		}
		output, err := h.command(ctx, []string{"dlx", row.name}, dlxCwd, dlxEnvironment, "", "pnpm")
		if err != nil {
			return err
		}
		if err := expectContains(output, "BIN:", "dlx "+row.name); err != nil {
			return err
		}
	}
	return nil
}

func (h *runtimeHarness) checkPrivateMissing(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	if _, err := h.command(ctx, []string{"add", "fixture-partial-time@1.1.0"}, cwd, environment, "ERR_PNPM_TRUST_CHECK_FAIL", "pnpm"); err != nil {
		return err
	}
	cwd, environment, err = h.scenario()
	if err != nil {
		return err
	}
	if _, err := h.command(ctx, []string{"add", "@private/missing@1.0.0"}, cwd, environment, "ERR_PNPM_MISSING_TIME", "pnpm"); err != nil {
		return err
	}
	cwd, environment, err = h.scenario()
	if err != nil {
		return err
	}
	overridden := copyEnvironment(environment)
	overridden["PNPM_CONFIG_MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME"] = "true"
	if _, err := h.command(ctx, []string{"add", "@private/missing@1.0.0"}, cwd, overridden, "ERR_PNPM_MISSING_TIME", "pnpm"); err != nil {
		return err
	}
	for _, overrides := range []map[string]string{
		{
			"PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE": `["@private/*"]`,
			"PNPM_CONFIG_TRUST_POLICY_EXCLUDE":        `["@private/*"]`,
		},
		{
			"PNPM_CONFIG_MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME": "true",
			"PNPM_CONFIG_TRUST_POLICY":                            "off",
		},
	} {
		cwd, environment, err := h.scenario()
		if err != nil {
			return err
		}
		merged := copyEnvironment(environment)
		for name, value := range overrides {
			merged[name] = value
		}
		if _, err := h.command(ctx, []string{"add", "@private/missing@1.0.0"}, cwd, merged, "", "pnpm"); err != nil {
			return err
		}
	}
	return nil
}

func (h *runtimeHarness) checkLifecycleMatrix(ctx context.Context) error {
	for _, kind := range []string{"local", "global", "dlx", "pnx", "pnpx"} {
		for _, control := range []string{"default", "allow-only", "false-only", "approved", "cli"} {
			cwd, environment, err := h.scenario()
			if err != nil {
				return err
			}
			approved := control == "allow-only" || control == "approved" || control == "cli"
			if control == "false-only" || control == "approved" {
				environment["PNPM_CONFIG_IGNORE_SCRIPTS"] = "false"
			}
			flags := []string{}
			if control == "cli" {
				flags = append(flags, "--config.ignore-scripts=false")
			}
			var args []string
			command := "pnpm"
			switch kind {
			case "local":
				if approved {
					if err := os.WriteFile(filepath.Join(cwd, "pnpm-workspace.yaml"),
						[]byte("allowBuilds:\n  fixture-hooks: true\n  fixture-dependency: true\n"), 0o644); err != nil {
						return err
					}
				}
				args = []string{"add", "fixture-hooks@1.0.0"}
			case "global":
				environment["PNPM_HOME"] = filepath.Join(cwd, "global")
				if err := os.MkdirAll(filepath.Join(cwd, "global", "bin"), 0o755); err != nil {
					return err
				}
				environment["PATH"] = filepath.Join(cwd, "global", "bin") + ":" + environment["PATH"]
				args = []string{"add", "-g", "fixture-hooks@1.0.0"}
				if approved {
					flags = append(flags, "--allow-build=fixture-hooks", "--allow-build=fixture-dependency")
				}
			default:
				if kind == "dlx" {
					args = append(args, "dlx")
				}
				if approved {
					args = append(args, "--allow-build=fixture-dependency")
				}
				args = append(args, "fixture-hooks@1.0.0")
				if kind != "dlx" {
					command = kind
				}
			}
			if control == "cli" && (kind == "dlx" || kind == "pnx" || kind == "pnpx") {
				environment["PNPM_TEST_NESTED"] = "1"
			}
			expectedError := ""
			if control == "false-only" && kind == "local" {
				expectedError = "ERR_PNPM_IGNORED_BUILDS"
			}
			runArgs := append(append([]string{}, flags...), args...)
			output, err := h.command(ctx, runArgs, cwd, environment, expectedError, command)
			if err != nil {
				return fmt.Errorf("%s lifecycle %s: %w", kind, control, err)
			}
			markers, err := markerLines(cwd)
			if err != nil {
				return err
			}
			set := map[string]bool{}
			for _, line := range markers {
				if line != "" {
					set[line] = true
				}
			}
			switch control {
			case "approved", "cli":
				if !equalSet(set, "fixture-hooks", "fixture-dependency") {
					return fmt.Errorf("%s lifecycle %s: markers %v, want both hooks\n%s",
						kind, control, markers, output)
				}
			case "default", "allow-only":
				if len(set) != 0 {
					return fmt.Errorf("%s lifecycle %s: markers %v, want none", kind, control, markers)
				}
			default:
				if set["fixture-dependency"] {
					return fmt.Errorf("%s lifecycle %s: markers %v contain fixture-dependency", kind, control, markers)
				}
			}
			if (kind == "dlx" || kind == "pnx" || kind == "pnpx") && control != "false-only" {
				if err := expectContains(output, "BIN:fixture-hooks:1.0.0", kind+" "+control); err != nil {
					return err
				}
				if control == "cli" {
					if err := expectContains(output, `"ignoreScripts":"true"`, kind+" cli"); err != nil {
						return err
					}
					if err := expectContains(output, "NESTED:true", kind+" cli"); err != nil {
						return err
					}
				}
			}
			fmt.Printf("%s lifecycle %s: %v\n", kind, control, markers)
		}
	}
	return nil
}

func (h *runtimeHarness) checkProjectHook(ctx context.Context) error {
	hook, err := os.ReadFile(filepath.Join(h.fixtures, "project-hook.js"))
	if err != nil {
		return err
	}
	for _, optin := range []bool{false, true} {
		cwd, environment, err := h.scenario()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(cwd, "hook.js"), hook, 0o644); err != nil {
			return err
		}
		packageJSON := `{"name": "project", "version": "1.0.0", "scripts": {"postinstall": "node hook.js"}}`
		if err := os.WriteFile(filepath.Join(cwd, "package.json"), []byte(packageJSON), 0o644); err != nil {
			return err
		}
		runEnvironment := copyEnvironment(environment)
		if optin {
			runEnvironment["PNPM_CONFIG_IGNORE_SCRIPTS"] = "false"
		}
		if _, err := h.command(ctx, []string{"install"}, cwd, runEnvironment, "", "pnpm"); err != nil {
			return err
		}
		exists, err := pathExists(filepath.Join(cwd, "markers"))
		if err != nil {
			return err
		}
		if exists != optin {
			return fmt.Errorf("project hook opt-in %v: markers exists=%v", optin, exists)
		}
	}
	return nil
}

func (h *runtimeHarness) checkXdgAndOverrides(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	xdg := filepath.Join(cwd, "xdg")
	environment["XDG_CONFIG_HOME"] = xdg
	if err := os.Mkdir(xdg, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(cwd, "pnpm-workspace.yaml"),
		[]byte("minimumReleaseAge: 10\nignoreScripts: false\n"), 0o644); err != nil {
		return err
	}
	if err := h.effective(ctx, cwd, environment); err != nil {
		return err
	}
	overridden := copyEnvironment(environment)
	overridden["PNPM_CONFIG_MINIMUM_RELEASE_AGE"] = "9999"
	output, err := h.command(ctx, []string{"config", "get", "minimum-release-age"}, cwd, overridden, "", "pnpm")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(output); got != "9999" {
		return fmt.Errorf("env override minimum-release-age=%q, want 9999", got)
	}
	output, err = h.command(ctx, []string{"--config.minimum-release-age=7", "config", "get", "minimum-release-age"}, cwd, environment, "", "pnpm")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(output); got != "7" {
		return fmt.Errorf("cli override minimum-release-age=%q, want 7", got)
	}
	output, err = h.command(ctx, []string{"dlx", "fixture-hooks@1.0.0"}, cwd, environment, "", "pnpm")
	if err != nil {
		return err
	}
	encodedHome, err := json.Marshal(environment["HOME"])
	if err != nil {
		return err
	}
	encodedXDG, err := json.Marshal(environment["XDG_CONFIG_HOME"])
	if err != nil {
		return err
	}
	if err := expectContains(output, `"home":`+string(encodedHome), "dlx home"); err != nil {
		return err
	}
	if err := expectContains(output, `"xdg":`+string(encodedXDG), "dlx xdg"); err != nil {
		return err
	}
	if err := requireAbsent(filepath.Join(cwd, "markers"), "dlx workspace"); err != nil {
		return err
	}
	return nil
}

func (h *runtimeHarness) checkPrecedence(ctx context.Context) error {
	runner := func(args []string, overrides map[string]string) (installOutcome, error) {
		project, environment, err := h.scenario()
		if err != nil {
			return installOutcome{}, err
		}
		if err := writeConflictingProject(project); err != nil {
			return installOutcome{}, err
		}
		merged := copyEnvironment(environment)
		for name, value := range overrides {
			merged[name] = value
		}
		result, err := execute(ctx, append([]string{"pnpm"}, args...), project, merged, 90*time.Second)
		if err != nil {
			return installOutcome{}, err
		}
		return installOutcome{project: project, status: result.status, output: result.stdout + result.stderr}, nil
	}
	if err := assertDefaultsWin(runner); err != nil {
		return err
	}
	fmt.Println("installation-time precedence: conflicting project keys lose, env/CLI win")
	return nil
}

func (h *runtimeHarness) checkUnwritableAndReadOnly(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	result, err := execute(ctx, []string{"pnpm", "add", "fixture-package@1.0.0",
		"--store-dir=/dev/null/agent-vm-unwritable"}, cwd, environment, 30*time.Second)
	if err != nil {
		return err
	}
	if result.status == 0 {
		return fmt.Errorf("unwritable store path succeeded\n%s", result.stdout)
	}
	if err := expectAny(result.stdout+result.stderr, []string{"EACCES", "ENOENT", "EROFS", "ENOTDIR"}, "unwritable store"); err != nil {
		return err
	}

	readonly := h.source
	// The read-only bind is established independently before pinning the store
	// there. pnpm's recursive mkdir reports ENOENT (not EROFS) on this daemon, so
	// assert a hard nonzero without naming the errno.
	options, found, err := mountOptions(readonly)
	if err != nil {
		return err
	}
	if !found || !containsOption(options, "ro") {
		return fmt.Errorf("%s mount options %q do not include ro", readonly, options)
	}
	probe := filepath.Join(readonly, "agent-vm-readonly-probe")
	if err := os.Mkdir(probe, 0o755); err == nil {
		_ = os.Remove(probe)
		return fmt.Errorf("expected %s to reject new entries", readonly)
	}
	store := filepath.Join(readonly, "agent-vm-readonly-store")
	result, err = execute(ctx, []string{"pnpm", "add", "fixture-package@1.0.0",
		"--store-dir=" + store}, cwd, environment, 60*time.Second)
	if err != nil {
		return err
	}
	combined := result.stdout + result.stderr
	if result.status == 0 {
		return fmt.Errorf("read-only store succeeded\n%s", combined)
	}
	if err := expectContains(combined, store, "read-only store"); err != nil {
		return err
	}
	if err := expectAny(combined, []string{"EROFS", "ENOENT", "EACCES", "ENOTDIR"}, "read-only store"); err != nil {
		return err
	}
	for _, path := range []string{store, filepath.Join(cwd, "node_modules"), filepath.Join(cwd, "markers")} {
		if err := requireAbsent(path, "read-only store"); err != nil {
			return err
		}
	}
	fmt.Println("read-only store path: hard nonzero, no fallback, no hooks")
	return nil
}

func mountOptions(mountPoint string) (string, bool, error) {
	body, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", false, err
	}
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 && fields[4] == mountPoint {
			return fields[5], true, nil
		}
	}
	return "", false, nil
}

func containsOption(options, want string) bool {
	for _, option := range strings.Split(options, ",") {
		if option == want {
			return true
		}
	}
	return false
}

func expectAny(output string, needles []string, label string) error {
	for _, needle := range needles {
		if strings.Contains(output, needle) {
			return nil
		}
	}
	return fmt.Errorf("%s: output carries none of %v\n%s", label, needles, output)
}

func resolveWhich(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func isRelativeTo(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func (h *runtimeHarness) checkNpmAndNpx(ctx context.Context) error {
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	node, err := resolveWhich("node")
	if err != nil {
		return err
	}
	npm, err := resolveWhich("npm")
	if err != nil {
		return err
	}
	npx, err := resolveWhich("npx")
	if err != nil {
		return err
	}
	// npm and npx belong to the npm tree bundled in the pinned Node archive, not a
	// second copy: take the prefix from the running node instead of hardcoding a
	// layout, so a moved installation cannot silently satisfy this by shipping
	// another npm (#96).
	bundled := filepath.Join(filepath.Dir(filepath.Dir(node)), "lib", "node_modules", "npm")
	bundled, err = filepath.EvalSymlinks(bundled)
	if err != nil {
		return err
	}
	info, err := os.Stat(bundled)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not the bundled npm tree", bundled)
	}
	if !isRelativeTo(npm, bundled) || !isRelativeTo(npx, bundled) {
		return fmt.Errorf("npm %s or npx %s is outside the bundled npm tree %s", npm, npx, bundled)
	}
	beforeNpm, err := os.ReadFile(npm)
	if err != nil {
		return err
	}
	beforeNpx, err := os.ReadFile(npx)
	if err != nil {
		return err
	}
	if _, err := h.command(ctx, []string{"install", "--registry=" + h.registry.URL, "fixture-hooks@1.0.0"},
		cwd, environment, "", "npm"); err != nil {
		return err
	}
	markers, err := markerSet(cwd)
	if err != nil {
		return err
	}
	if !markers["fixture-hooks"] || !markers["fixture-dependency"] {
		return fmt.Errorf("npm install markers %v omit a fixture hook", markers)
	}
	output, err := h.command(ctx, []string{"--no-install", "fixture-hooks"}, cwd, environment, "", "npx")
	if err != nil {
		return err
	}
	if err := expectContains(output, "BIN:fixture-hooks:1.0.0", "npx"); err != nil {
		return err
	}
	afterNpm, err := os.ReadFile(npm)
	if err != nil {
		return err
	}
	afterNpx, err := os.ReadFile(npx)
	if err != nil {
		return err
	}
	if !bytes.Equal(beforeNpm, afterNpm) || !bytes.Equal(beforeNpx, afterNpx) {
		return errors.New("npm or npx bytes changed during the runtime matrix")
	}
	return nil
}

func assertOwnedByUID(root string, uid int) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s has no stat owner", path)
		}
		if int(stat.Uid) != uid {
			return fmt.Errorf("%s is owned by uid %d, want %d", path, stat.Uid, uid)
		}
		return nil
	})
}

func (h *runtimeHarness) checkDsh(ctx context.Context) error {
	exists, err := pathExists("/usr/local/bin/dsh")
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	cwd, environment, err := h.scenario()
	if err != nil {
		return err
	}
	output, err := h.command(ctx, []string{"plugin", "--profile", "pnpm-fixture", "config", "get", "ignore-scripts"},
		cwd, environment, "", "dsh")
	if err != nil {
		return err
	}
	lines := splitLines([]byte(output))
	if len(lines) == 0 || lines[0] != "true" {
		return fmt.Errorf("dsh plugin config get printed %q, want true first", output)
	}
	if _, err := h.command(ctx, []string{"plugin", "--profile", "pnpm-fixture", "add", "fixture-package@1.1.0"},
		cwd, environment, "ERR_PNPM_NO_MATURE_MATCHING_VERSION", "dsh"); err != nil {
		return err
	}
	return nil
}
