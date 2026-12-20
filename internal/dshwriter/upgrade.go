package dshwriter

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gregwebs/agent-vm-images/internal/pnpmenv"
	"github.com/gregwebs/agent-vm-images/internal/publication"
)

// Prefix is the diagnostic prefix on the lines this package writes itself. The
// publication's own lines carry no prefix, as they did when the script exec'd
// `avm-pin publish` without `--prefix`; the suites read those lines.
const Prefix = "error: "

// supportedBase is the one reviewed base manager (#263). A pin the base does not
// carry cannot be the manager this upgrade authenticates, so it is refused before any
// child runs rather than discovered inside a resolution.
const supportedBase = "11.11.0"

// The two bounds the shell held with `timeout --kill-after=5`. A Go deadline replaces
// them one for one; `run-pnpm.sh` keeps the only bound around a resolution.
const (
	metadataBound = 60 * time.Second
	versionBound  = 20 * time.Second
)

// dshPackage is the pinned package, in one place because the manifest, the npm query
// and the derived requirement all name it.
const dshPackage = "@deepseek-ai/dsh"

// Request is one `avm-pin dsh-upgrade` invocation after parsing.
type Request struct {
	// Project is the dsh project directory the locator resolved.
	Project string
	// Arguments is the caller's grammar.
	Arguments Arguments
	Stdout    io.Writer
	Stderr    io.Writer
	// StderrFile is the same stream as a file, which the signal guard and the
	// publication need to write to after a signal.
	StderrFile *os.File
	// Publish runs the publication with the pre-publication guard. The shipped build
	// leaves it nil; a fixture build installs the suite's seams. Nothing else differs
	// between the two binaries.
	Publish func(guard *publication.Guard, request publication.Request) int
}

// upgrade is one run's state: the resolved locations, the scratch and the streams.
type upgrade struct {
	request Request
	root    string
	dir     string
	work    string
	stdout  io.Writer
	stderr  io.Writer
	guard   *publication.Guard
	runner  runner
	// fixture is the authorized fake manager's path, when this run is a fixture.
	fixture string
	// contract is the authorized composed helper directory, and managerArgv the one
	// manager every resolution and its version check run.
	contract    string
	managerArgv []string
}

// Upgrade runs the policy and returns the process status.
func Upgrade(request Request) int {
	u := &upgrade{
		request: request,
		stdout:  request.Stdout,
		stderr:  request.Stderr,
	}
	u.root, u.dir = resolveLocations(request.Project)
	return u.run()
}

// resolveLocations derives the repository root the way the wrapper did: the project
// is `<root>/images/tools/dsh`, and both were resolved by the locator with `pwd -P`.
func resolveLocations(project string) (string, string) {
	dir := filepath.Clean(project)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(filepath.Join(dir, "..", "..", "..")), dir
}

func (u *upgrade) run() int {
	if status, refused := u.refuseBeforeAnyChild(); refused {
		return status
	}
	if status, failed := u.createScratch(); failed {
		return status
	}
	u.guard = publication.StartGuard(publication.GuardOptions{
		Prefix:  "",
		Stderr:  u.request.StderrFile,
		Scratch: u.work,
	})
	u.runner = runner{guard: u.guard}
	status := u.stageAndPublish()
	if status == statusCancelled || u.guard.SignalAccepted() {
		// A signal owns the outcome; this run must not decide a status. In production
		// the guard has already exited; a test's guard returns its decision here.
		return u.guard.Await()
	}
	// The guard's tail disposes of the invocation scratch and ends the process with the
	// status this writer decided. A signal that arrives during that cleanup keeps the
	// decided status instead of reporting 143 over it (the A2 window). What it must not
	// dispose of is the directory a retained status printed as the way back.
	return u.guard.Conclude(status, u.keptScratch(status), nil)
}

// keptScratch is what survives the exit: the invocation scratch when this run retained it,
// and nothing otherwise. It is the same path resolveFinal prints, so the line and the
// surviving directory cannot name different things; the tail removes every other registered
// directory as it did before (#351).
func (u *upgrade) keptScratch(status int) []string {
	if status != retainedStatus {
		return nil
	}
	return []string{u.work}
}

// refuseBeforeAnyChild is the ordering contract: runtime injection, the CI refusal,
// the base pin and --pnpm all decide before the native recipe-contract build and
// before any npm, pnpm, node, docker, git or python3 child. It reads the committed
// files in-process rather than through jq, so the refusals run no child at all.
//
// packageManager is not restated here: its canonical owner is the dsh project reader
// the composed helper runs (`pnpmlock.ReadDshProject`, and `dsh-prepare-lock` for the
// image path), and a second copy in this writer could only change the message. The
// developer upgrade therefore reports that refusal from `pnpm-lock check`, after the
// contract build and the guard, which #263's ordering requirement does not cover.
func (u *upgrade) refuseBeforeAnyChild() (int, bool) {
	// The names are pnpmenv.RuntimeOverrideKey's; this message is the one
	// script/test/pinsuite/dshupgrade's TestRules/runtime-injection and
	// script/test/pinsuite/upgradescripts parses, so it is not pnpmenv's.
	if _, overridden := pnpmenv.RuntimeOverrideKey(os.Getenv); overridden {
		return u.fail(1, "runtime injection is unsupported"), true
	}
	u.fixture = os.Getenv("AGENT_VM_FIXTURE_PNPM")
	// A developer upgrade contacts the real registry and must never run in CI. The
	// fixture harness proves the same code path against a fake manager, so the
	// refusal is scoped to the real manager rather than to every invocation.
	if os.Getenv("GITHUB_ACTIONS") == "true" && u.fixture == "" {
		return u.fail(1, "developer upgrade cannot run in GitHub Actions"), true
	}
	base, err := u.basePin()
	if err != nil {
		return u.fail(1, err.Error()), true
	}
	if base != supportedBase {
		return u.fail(1, "unsupported base manager"), true
	}
	if pnpm := u.request.Arguments.Pnpm; pnpm != "" && pnpm != base {
		return u.fail(1, "--pnpm must equal the reviewed base pin"), true
	}
	return 0, false
}

// basePin is `jq -er .version images/pnpm/pin.json`.
func (u *upgrade) basePin() (string, error) {
	var pin struct {
		Version string `json:"version"`
	}
	if err := decodeFile(filepath.Join(u.root, "images", "pnpm", "pin.json"), &pin); err != nil {
		return "", err
	}
	if pin.Version == "" {
		return "", fmt.Errorf("the base pin carries no version")
	}
	return pin.Version, nil
}

// manifest is the committed project manifest: its packageManager assertion and the
// selection this upgrade moves.
type manifest struct {
	PackageManager string            `json:"packageManager"`
	Dependencies   map[string]string `json:"dependencies"`
}

func (u *upgrade) packageJSON() string { return filepath.Join(u.dir, "package.json") }

func (u *upgrade) manifest() (manifest, error) {
	var parsed manifest
	if err := decodeFile(u.packageJSON(), &parsed); err != nil {
		return manifest{}, err
	}
	return parsed, nil
}

// decodeFile reads one committed JSON document. One helper, so every rule that reads a
// manifest fails the same way.
func decodeFile(path string, into any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s (%s)", path, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("cannot parse %s (%s)", path, err)
	}
	return nil
}

// prepareScratch is the shell's authorization and redirect block, in its order: the
// fixture branch or the scratch pin first, then the private HOME and XDG tree with the
// caller's Docker client configuration carried across, then the manager policy.
func (u *upgrade) prepareScratch() int {
	if u.fixture != "" {
		// The fixture harness exported AGENT_VM_FIXTURE_ROOT with its fake manager;
		// authorize() re-checks that this source repo really lives below it.
		if _, status := u.runChild(command{
			argv:      []string{"python3", filepath.Join(u.dir, "project.py"), "authorize", u.dir},
			directory: u.cwd(),
			stderr:    u.stderr,
		}); status != 0 {
			return status
		}
	} else {
		if err := os.Mkdir(filepath.Join(u.work, "pnpm"), 0o700); err != nil {
			return u.fail(1, fmt.Sprintf("cannot create the scratch pin directory (%s)", err))
		}
		if err := copyFile(filepath.Join(u.root, "images", "pnpm", "pin.json"),
			filepath.Join(u.work, "pnpm", "pin.json")); err != nil {
			return u.fail(1, err.Error())
		}
		if err := environment("AGENT_VM_SCRATCH_ROOT", u.work); err != nil {
			return u.fail(1, err.Error())
		}
	}
	// The Docker client is the one tool whose configuration is not manager state: its
	// config file carries `currentContext` and `cliPluginsExtraDirs`, and both it and
	// the TLS defaults are discovered through $DOCKER_CONFIG, else $HOME/.docker. The
	// private HOME below is for the manager only, so capture the client directory
	// first. A caller with neither has nothing to preserve: no path is invented.
	docker := dockerClientConfig()
	redirects := map[string]string{
		"HOME":            filepath.Join(u.work, "home"),
		"XDG_CONFIG_HOME": filepath.Join(u.work, "config"),
		"XDG_CACHE_HOME":  filepath.Join(u.work, "cache"),
		"XDG_DATA_HOME":   filepath.Join(u.work, "data"),
		"XDG_STATE_HOME":  filepath.Join(u.work, "state"),
		"TMPDIR":          filepath.Join(u.work, "tmp"),
	}
	for key, value := range redirects {
		if err := environment(key, value); err != nil {
			return u.fail(1, err.Error())
		}
	}
	if docker != "" {
		if err := environment("DOCKER_CONFIG", docker); err != nil {
			return u.fail(1, err.Error())
		}
	}
	for _, directory := range redirects {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return u.fail(1, fmt.Sprintf("cannot create %s (%s)", directory, err))
		}
	}
	for key, value := range map[string]string{
		"PNPM_CONFIG_MINIMUM_RELEASE_AGE":                     "1440",
		"PNPM_CONFIG_MINIMUM_RELEASE_AGE_STRICT":              "true",
		"PNPM_CONFIG_MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME": "false",
		"PNPM_CONFIG_TRUST_POLICY":                            "no-downgrade",
		"PNPM_CONFIG_IGNORE_SCRIPTS":                          "true",
	} {
		if err := environment(key, value); err != nil {
			return u.fail(1, err.Error())
		}
	}
	return 0
}

// dockerClientConfig is the client directory the caller relies on, or empty.
func dockerClientConfig() string {
	if explicit := os.Getenv("DOCKER_CONFIG"); explicit != "" {
		return explicit
	}
	home := os.Getenv("HOME")
	if home == "" {
		return ""
	}
	candidate := filepath.Join(home, ".docker")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}
	return ""
}

// createScratch is the invocation directory: this program creates it, so it owns it
// outright and no handover marker is involved. It is resolved once because a macOS
// TMPDIR is a symlink and every printed path must name the directory that is removed.
func (u *upgrade) createScratch() (int, bool) {
	work, err := os.MkdirTemp(os.Getenv("TMPDIR"), "dsh-upgrade.")
	if err != nil {
		return u.fail(1, fmt.Sprintf("cannot create the invocation scratch (%s)", err)), true
	}
	if resolved, err := filepath.EvalSymlinks(work); err == nil {
		work = resolved
	}
	u.work = work
	return 0, false
}

// abandon reports a failure before publication. This writer removes nothing of its own:
// the guard's tail removes the invocation scratch on the writer goroutine, after the
// ownership word has moved to this writer's decision, so #253 step 2's ordering holds
// here too -- that removal is the guard's own, made with its notification still
// installed, and a signal during it loses the word and keeps the status decided here.
//
// Restoring a removal in this function (`u.discard()`, deleted in 8222d12, which called
// `removeVerified(u.work)` before returning the status) is the inversion #347 witnesses:
// pinsuite/dshupgrade TestAbandonRemovesNothing then fails with two cleanup-failure
// lines, because the writer's removal runs before Conclude and the tail repeats it.
//
// What that case covers, and what it does not. It witnesses that no removal of this
// writer's reports, and that the tail's removal reached a scratch this writer had not
// touched: one cleanup-failure line, naming the owner scratch with the directory the
// writer could not empty still inside it. It cannot witness the notification state inside
// a writer-side removal window, because this writer has no such window; a silent,
// successful removal here would leave that count at one. That half -- a signal during the
// decided cleanup cannot undo the decided status -- is internal/publication's
// TestASignalDuringDecidedCleanupKeepsTheDecidedStatus, over the tail both callers share.
// No publication case distinguishes a caller that removed before its own decision -- the
// tail removes after the decision on either order -- so only a caller-side case can, and
// this one does it through the count of the lines the run printed.
func (u *upgrade) abandon(status int) int {
	return status
}

// fail writes one contract line and returns the status. Once the guard owns the
// outcome, a failure line of ours would be a second answer: the call reports the
// cancellation instead, and the run waits for the owner's decision.
func (u *upgrade) fail(status int, message string) int {
	if u.guard != nil && u.guard.SignalAccepted() {
		return statusCancelled
	}
	_, _ = fmt.Fprintf(u.stderr, Prefix+"%s\n", strings.TrimSuffix(message, "\n"))
	return status
}

// runChild runs one child that must succeed, returning the status the shell's
// `set -e` would have exited with.
func (u *upgrade) runChild(spec command) (result, int) {
	outcome, err := u.runner.run(spec)
	if u.guard.SignalAccepted() {
		// The owner has the outcome. A child that failed because of the cancellation
		// must not print a status line of its own, let alone choose one.
		return result{}, statusCancelled
	}
	if errors.Is(err, errCancelled) {
		// The run is over; a status chosen here would race the owner's.
		return result{}, statusCancelled
	}
	if err != nil {
		return result{}, u.fail(1, err.Error())
	}
	return outcome, outcome.status
}

// stageAndPublish is the policy after the scratch exists.
func (u *upgrade) stageAndPublish() int {
	if status := u.prepareScratch(); status != 0 {
		return u.abandon(status)
	}
	if status := u.composeContract(); status != 0 {
		return u.abandon(status)
	}
	base, err := u.basePin()
	if err != nil {
		return u.abandon(u.fail(1, err.Error()))
	}
	contract, status := u.contractDirectory()
	if status != 0 {
		return u.abandon(status)
	}
	u.contract = contract
	version, status := u.metadata()
	if status != 0 {
		return u.abandon(status)
	}
	return u.stage(version, base)
}

// abandon disposes of a scratch for a failure before publication.
// composeContract builds the native helper when the caller named none. The contract
// directory executes policy, so project.py authorizes it before the first graph check;
// the build therefore has to precede the guard, which authorizes the directory before
// executing anything in it.
func (u *upgrade) composeContract() int {
	if os.Getenv("AGENT_VM_CONTRACT_DIR") != "" {
		return 0
	}
	outcome, status := u.runChild(command{
		argv:      []string{"bash", filepath.Join(u.root, "script", "build", "recipe-contract.sh"), "--native"},
		directory: u.cwd(),
		stderr:    u.stderr,
	})
	if status != 0 {
		return u.fail(1, "cannot build the native recipe-contract helper")
	}
	context := strings.TrimSpace(outcome.stdout)
	if context == "" {
		return u.fail(1, "cannot build the native recipe-contract helper")
	}
	if err := environment("AGENT_VM_CONTRACT_DIR", filepath.Join(context, "out")); err != nil {
		return u.fail(1, err.Error())
	}
	return 0
}

// contractDirectory runs the guard, asks the project module which directory is
// authorized, and has that directory's helper check the committed lock.
func (u *upgrade) contractDirectory() (string, int) {
	project := filepath.Join(u.dir, "project.py")
	_, status := u.runChild(command{
		argv:      []string{"python3", project, "guard", u.dir},
		directory: u.cwd(),
		stderr:    u.stderr,
	})
	if status != 0 {
		return "", status
	}
	outcome, status := u.runChild(command{
		argv:      []string{"python3", project, "contract-dir", u.dir},
		directory: u.cwd(),
		stderr:    u.stderr,
	})
	if status != 0 {
		return "", u.fail(1, "contract directory rejected")
	}
	contract := strings.TrimSpace(outcome.stdout)
	if contract == "" {
		return "", u.fail(1, "contract directory rejected")
	}
	_, status = u.runChild(command{
		argv:      []string{filepath.Join(contract, "recipe-contract"), "pnpm-lock", "check", "dsh", u.dir},
		directory: u.cwd(),
		stderr:    u.stderr,
	})
	return contract, status
}

// cwd is the directory the caller stood in; every relative caller path was resolved
// against it, and a child that reads one keeps that meaning.
func (u *upgrade) cwd() string {
	directory, err := os.Getwd()
	if err != nil {
		return ""
	}
	return directory
}

// metadata resolves the selection and fetches the registry's metadata. npm is
// metadata-only: it cannot install, execute, or generate a lock here.
func (u *upgrade) metadata() (string, int) {
	manifest, err := u.manifest()
	if err != nil {
		return "", u.abandon(u.fail(1, err.Error()))
	}
	current := manifest.Dependencies[dshPackage]
	for _, content := range []struct{ path, text string }{
		{filepath.Join(u.work, "package.json"), "{\"private\":true}\n"},
		{filepath.Join(u.work, "npmrc-user"), ""},
		{filepath.Join(u.work, "npmrc-global"), ""},
	} {
		if err := os.WriteFile(content.path, []byte(content.text), 0o644); err != nil {
			return "", u.abandon(u.fail(1, fmt.Sprintf("cannot write the npm scratch (%s)", err)))
		}
	}
	restore, err := u.privateNpmEnvironment()
	if err != nil {
		return "", u.abandon(u.fail(1, err.Error()))
	}
	version := u.request.Arguments.Version
	outcome, status := u.runChild(command{
		argv:      resolverArgv(u.root, version),
		directory: u.work,
		stderr:    u.stderr,
		timeout:   metadataBound,
	})
	if status != 0 {
		restore()
		return "", u.abandon(u.fail(1, "could not query the registry for "+dshPackage))
	}
	version = strings.TrimSpace(outcome.stdout)
	metadata, status := u.runChild(command{
		argv:      []string{"npm", "view", dshPackage + "@" + version, "version", "dist", "peerDependencies", "--json"},
		directory: u.work,
		stderr:    u.stderr,
		timeout:   metadataBound,
	})
	restore()
	if status != 0 {
		return "", u.abandon(u.fail(1, "could not query "+dshPackage+"@"+version))
	}
	if err := os.WriteFile(filepath.Join(u.work, "metadata.json"), []byte(metadata.stdout), 0o644); err != nil {
		return "", u.abandon(u.fail(1, fmt.Sprintf("cannot write the metadata (%s)", err)))
	}
	_, _ = fmt.Fprintf(u.stdout, "==> pinning %s: %s -> %s\n", dshPackage, current, version)
	return version, 0
}

// privateNpmEnvironment gives npm a private, empty configuration for the query and
// returns the undo, so the manager that follows sees none of it.
func (u *upgrade) privateNpmEnvironment() (func(), error) {
	settings := map[string]string{
		"npm_config_registry":       "https://registry.npmjs.org/",
		"npm_config_userconfig":     filepath.Join(u.work, "npmrc-user"),
		"npm_config_globalconfig":   filepath.Join(u.work, "npmrc-global"),
		"npm_config_ignore_scripts": "true",
	}
	for key, value := range settings {
		if err := environment(key, value); err != nil {
			return func() {}, err
		}
	}
	return func() {
		for key := range settings {
			_ = unsetEnvironment(key)
		}
	}, nil
}

// managerWork is the manifest copy the host manager is acquired against. The shell
// exported the acquisition variables only for a real host, so a fixture never invents
// them.
func (u *upgrade) managerWork(managerPrefix string) int {
	if u.fixture != "" {
		return 0
	}
	acquisition := filepath.Join(u.work, "manager.json")
	acquiredFile, err := os.Create(acquisition)
	if err != nil {
		return u.fail(1, fmt.Sprintf("cannot create %s (%s)", acquisition, err))
	}
	_, status := u.runChild(command{
		argv:      []string{"python3", filepath.Join(u.dir, "host-manager.py"), managerPrefix},
		directory: u.cwd(),
		stderr:    u.stderr,
		stdout:    acquiredFile,
	})
	closeErr := acquiredFile.Close()
	if status != 0 {
		return status
	}
	if closeErr != nil {
		return u.fail(1, fmt.Sprintf("cannot write %s (%s)", acquisition, closeErr))
	}
	var acquired struct {
		Package string `json:"package"`
		Archive string `json:"archive"`
	}
	if err := decodeFile(acquisition, &acquired); err != nil {
		return u.fail(1, err.Error())
	}
	node, err := publication.LookPath("node")
	if err != nil {
		return u.fail(1, err.Error())
	}
	for key, value := range map[string]string{
		"AGENT_VM_DSH_PNPM_PACKAGE": acquired.Package,
		"AGENT_VM_DSH_PNPM_ARCHIVE": acquired.Archive,
		"AGENT_VM_DSH_NODE":         node,
	} {
		if err := environment(key, value); err != nil {
			return u.fail(1, err.Error())
		}
	}
	return 0
}

// manager asks the authorized project module for the manager argv. It is one word per
// line, never a PATH lookup: the module owns which executable may run.
func (u *upgrade) manager(managerPrefix string) ([]string, int) {
	outcome, status := u.runChild(command{
		argv:      []string{"python3", filepath.Join(u.dir, "project.py"), "manager", managerPrefix},
		directory: u.cwd(),
		stderr:    u.stderr,
	})
	if status != 0 {
		return nil, status
	}
	argv := []string{}
	for _, word := range strings.Split(strings.TrimSpace(outcome.stdout), "\n") {
		if word != "" {
			argv = append(argv, word)
		}
	}
	if len(argv) == 0 {
		return nil, u.fail(1, "the authorized manager is empty")
	}
	return argv, 0
}

// managerVersion is the authenticated base's own answer, bounded like the shell's
// `timeout --kill-after=5 20`.
func (u *upgrade) managerVersion(argv []string, base string) int {
	versionFile := filepath.Join(u.work, "version")
	versionOut, err := os.Create(versionFile)
	if err != nil {
		return u.fail(1, fmt.Sprintf("cannot create %s (%s)", versionFile, err))
	}
	args := managerVersionArgv(argv)
	_, status := u.runChild(command{
		argv:      args,
		directory: u.cwd(),
		stderr:    u.stderr,
		stdout:    versionOut,
		timeout:   versionBound,
	})
	closeErr := versionOut.Close()
	if status != 0 {
		return u.fail(1, "manager is not authenticated pnpm "+base)
	}
	if closeErr != nil {
		return u.fail(1, "manager is not authenticated pnpm "+base)
	}
	raw, err := os.ReadFile(versionFile)
	if err != nil || strings.TrimSpace(string(raw)) != base {
		return u.fail(1, "manager is not authenticated pnpm "+base)
	}
	return 0
}

// installWithProof runs one resolution under the shared envelope: `run-pnpm.sh` is the
// confinement and is not replaced by a bare exec.
func (u *upgrade) installWithProof(prefix, ndjson string) int {
	argv := installArgv(u.contract, u.managerArgv, ndjson, filepath.Join(u.work, "store"))
	_, status := u.runChild(command{argv: argv, directory: prefix, stderr: u.stderr})
	return status
}

// installArgv is one resolution under the shared envelope. The policy flags are part of
// the argv, not of the child environment, so the manager cannot be run without them by
// inheriting a variable.
func installArgv(contract string, manager []string, ndjson, store string) []string {
	policy := []string{
		"--config.minimum-release-age=1440",
		"--config.minimum-release-age-strict=true",
		"--config.minimum-release-age-ignore-missing-time=false",
		"--config.trust-policy=no-downgrade",
		"--ignore-scripts",
		"--ignore-pnpmfile",
		"--pm-on-fail=error",
		"--config.update-notifier=false",
		"--registry=https://registry.npmjs.org/",
		"--package-import-method=copy",
		"--store-dir", store,
	}
	return append([]string{"sh", filepath.Join(contract, "run-pnpm.sh"), ndjson, "--"},
		append(append([]string{}, manager...),
			append([]string{"install", "--lockfile-only", "--no-frozen-lockfile"}, policy...)...)...)
}

// managerVersionArgv is the authenticated base's own answer.
func managerVersionArgv(manager []string) []string {
	return append(append([]string{}, manager...), "--version", "--pm-on-fail=error",
		"--config.update-notifier=false", "--ignore-pnpmfile",
		"--registry=https://registry.npmjs.org/")
}

// stage runs the tentative graph, the manager, the derivation, both resolutions and the
// publication.
func (u *upgrade) stage(version, base string) int {
	inputs := []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "pnpm-inputs.sha256"}
	managerPrefix := filepath.Join(u.work, "manager-prefix")
	if err := os.Mkdir(managerPrefix, 0o700); err != nil {
		return u.abandon(u.fail(1, fmt.Sprintf("cannot create the manager prefix (%s)", err)))
	}
	for _, input := range inputs {
		if err := copyFile(filepath.Join(u.dir, input), filepath.Join(managerPrefix, input)); err != nil {
			return u.abandon(u.fail(1, err.Error()))
		}
	}
	helper := filepath.Join(u.contract, "recipe-contract")
	if _, status := u.runChild(command{
		argv:      stageArgv(helper, "tentative", u.dir, filepath.Join(u.work, "tentative"), version),
		directory: u.cwd(),
		stderr:    u.stderr,
	}); status != 0 {
		return u.abandon(status)
	}
	if status := u.managerWork(managerPrefix); status != 0 {
		return u.abandon(status)
	}
	manager, status := u.manager(managerPrefix)
	if status != 0 {
		return u.abandon(status)
	}
	u.managerArgv = manager
	if status := u.managerVersion(manager, base); status != 0 {
		return u.abandon(status)
	}
	if status := u.installWithProof(filepath.Join(u.work, "tentative"),
		filepath.Join(u.work, "tentative.ndjson")); status != 0 {
		return u.abandon(status)
	}
	proposal, err := resolveCallerPath(u.request.Arguments.Proposal)
	if err != nil {
		return u.abandon(u.fail(1, err.Error()))
	}
	approved, err := resolveCallerPath(u.request.Arguments.Approved)
	if err != nil {
		return u.abandon(u.fail(1, err.Error()))
	}
	derive := []string{helper, "dsh-cordis-overrides", filepath.Join(u.work, "tentative"), "--before", u.dir}
	if proposal != "" {
		// Existing/tracked files are never proposal destinations, even if unchanged.
		// The check and the write use one absolute spelling, so a relative path from
		// another directory is the caller's file in both.
		if _, status := u.runChild(command{
			argv:      []string{"git", "-C", u.root, "ls-files", "--error-unmatch", string(proposal)},
			directory: u.cwd(),
		}); status == 0 {
			return u.abandon(u.fail(1, "proposal collides with tracked source"))
		}
		if _, status := u.runChild(command{
			argv:      append(append([]string{}, derive...), "--propose", string(proposal)),
			directory: u.cwd(),
			stderr:    u.stderr,
		}); status != 0 {
			return u.abandon(status)
		}
		return 0
	}
	if approved != "" {
		derive = append(derive, "--cordis-overrides", string(approved))
	}
	outcome, status := u.runChild(command{argv: derive, directory: u.cwd(), stderr: u.stderr})
	if status != 0 {
		return u.abandon(status)
	}
	proof := filepath.Join(u.work, "proof.json")
	if err := os.WriteFile(proof, []byte(outcome.stdout), 0o644); err != nil {
		return u.abandon(u.fail(1, fmt.Sprintf("cannot write %s (%s)", proof, err)))
	}
	_, _ = io.WriteString(u.stdout, outcome.stdout)
	final := stageProofArgv(helper, "final", u.dir, filepath.Join(u.work, "final"), proof, approved)
	if _, status := u.runChild(command{argv: final, directory: u.cwd(), stderr: u.stderr}); status != 0 {
		return u.abandon(status)
	}
	if status := u.resolveFinal(version, base, proof, approved); status != 0 {
		if status == retainedStatus {
			return retainedStatus
		}
		return u.abandon(status)
	}
	return u.verifyAndPublish(version, base)
}

// retainedStatus is prepare-lock.sh's "recovery material retained" status: the scratch
// is the way back, so it is printed and kept rather than removed.
const retainedStatus = 3

// resolveFinal finishes the staged graph. Both branches end in the same check-final
// comparison: the unchanged map goes through the ordinary refresh path, and a reviewed
// changed map names its own explicit developer boundary.
func (u *upgrade) resolveFinal(version, base, proof string, approved CallerPath) int {
	delta, err := proofDelta(proof)
	if err != nil {
		return u.fail(1, err.Error())
	}
	if delta == 0 {
		// prepare-lock.sh treats its prefix as the committed side of the comparison,
		// so the prefix is rebuilt as the committed inputs — the staged workspace is
		// already their bytes, because this map did not change — and its refresh then
		// resolves without that lock as a seed.
		for _, input := range []string{"package.json", "pnpm-lock.yaml", "pnpm-inputs.sha256"} {
			if err := copyFile(filepath.Join(u.dir, input), filepath.Join(u.work, "final", input)); err != nil {
				return u.fail(1, err.Error())
			}
		}
		argv := []string{"sh", filepath.Join(u.dir, "prepare-lock.sh"), filepath.Join(u.work, "final"),
			version, base, "--refresh-lock"}
		_, status := u.runChild(command{argv: argv, directory: u.cwd(), stderr: u.stderr})
		if status == retainedStatus {
			_, _ = fmt.Fprintf(u.stderr, Prefix+"recovery material retained at %s\n", u.work)
			return retainedStatus
		}
		if status != 0 {
			return status
		}
	} else if status := u.installWithProof(filepath.Join(u.work, "final"), filepath.Join(u.work, "final.ndjson")); status != 0 {
		return status
	}
	check := stageProofArgv(filepath.Join(u.contract, "recipe-contract"), "check-final",
		u.dir, filepath.Join(u.work, "final"), proof, approved)
	_, status := u.runChild(command{argv: check, directory: u.cwd(), stderr: u.stderr})
	return status
}

// proofDelta is `jq '.delta | length'`.
func proofDelta(path string) (int, error) {
	var proof struct {
		Delta []any `json:"delta"`
	}
	if err := decodeFile(path, &proof); err != nil {
		return 0, err
	}
	return len(proof.Delta), nil
}

// verifyAndPublish is check order after the graph is final: the node_modules check, the
// focused gate, the label and the report. No publication can precede the cold gate.
func (u *upgrade) verifyAndPublish(version, base string) int {
	for _, prefix := range []string{"tentative", "final"} {
		if _, err := os.Stat(filepath.Join(u.work, prefix, "node_modules")); err == nil {
			return u.abandon(u.fail(1, "lock generation installed a tree"))
		}
	}
	baseImage := os.Getenv("AGENT_VM_DSH_BASE_IMAGE")
	if baseImage == "" {
		baseImage = "agent-vm-base:local"
	}
	if _, status := u.runChild(command{
		argv:      gateArgv(u.root, baseImage, version, filepath.Join(u.work, "final")),
		directory: u.cwd(),
		stdout:    u.stdout,
		stderr:    u.stderr,
	}); status != 0 {
		return u.abandon(status)
	}
	dockerfile := filepath.Join(u.work, "Dockerfile")
	if err := copyFile(filepath.Join(u.root, "images", "standard", "Dockerfile"), dockerfile); err != nil {
		return u.abandon(u.fail(1, err.Error()))
	}
	if _, status := u.runChild(command{
		argv:      labelArgv(u.root, dockerfile, version),
		directory: u.cwd(),
		stderr:    u.stderr,
	}); status != 0 {
		return u.abandon(status)
	}
	report := filepath.Join(u.work, "report.txt")
	lines := fmt.Sprintf("==> pinned %s@%s (base pnpm %s); four inputs and Dockerfile updated\n"+
		"Next: bash script/test/contracts.sh; review graph/override delta and run both native architecture gates.\n",
		dshPackage, version, base)
	if err := os.WriteFile(report, []byte(lines), 0o644); err != nil {
		return u.abandon(u.fail(1, fmt.Sprintf("cannot write %s (%s)", report, err)))
	}
	return u.publish(report)
}

// publish hands the scratch and the five staged files to the publication in-process.
// The success lines travel in the request, so the publication prints them after a
// decided 0 and never after a signal decided otherwise.
func (u *upgrade) publish(report string) int {
	pairs := []struct{ source, destination string }{
		{filepath.Join(u.work, "final", "package.json"), filepath.Join(u.dir, "package.json")},
		{filepath.Join(u.work, "final", "pnpm-lock.yaml"), filepath.Join(u.dir, "pnpm-lock.yaml")},
		{filepath.Join(u.work, "final", "pnpm-workspace.yaml"), filepath.Join(u.dir, "pnpm-workspace.yaml")},
		{filepath.Join(u.work, "final", "pnpm-inputs.sha256"), filepath.Join(u.dir, "pnpm-inputs.sha256")},
		{filepath.Join(u.work, "Dockerfile"), filepath.Join(u.root, "images", "standard", "Dockerfile")},
	}
	files := make([]publication.Staged, 0, len(pairs))
	for _, pair := range pairs {
		raw, err := os.ReadFile(pair.source)
		if err != nil {
			return u.abandon(u.fail(1, fmt.Sprintf("cannot read %s (%s); sources unchanged", pair.source, err)))
		}
		relative, ok := localRelative(u.root, pair.destination)
		if !ok {
			return u.abandon(u.fail(1, "destination is outside the repository: "+pair.destination))
		}
		files = append(files, publication.Staged{Path: relative, Raw: raw})
	}
	lines, err := readLines(report)
	if err != nil {
		return u.abandon(u.fail(1, err.Error()))
	}
	request := publication.Request{
		Prefix:     "",
		Root:       u.root,
		TempRoot:   os.Getenv("TMPDIR"),
		TempPrefix: "pin-publish.",
		Stderr:     u.request.StderrFile,
		Report:     publication.Report{To: u.stdout, Lines: lines},
		Owner:      u.work,
		Files:      files,
	}
	if u.request.Publish != nil {
		return u.request.Publish(u.guard, request)
	}
	return u.guard.Publish(request)
}

// readLines is the report the publication prints: one line per entry, no trailing
// empty line.
func readLines(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s (%s); sources unchanged", path, err)
	}
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return nil, nil
	}
	return strings.Split(text, "\n"), nil
}

// localRelative is the same containment rule the publication applies, so a destination
// is refused here with the adapter's status rather than inside the transaction.
func localRelative(root, path string) (string, bool) {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", false
	}
	return relative, true
}

// copyFile is the shell's `cp` for the staging copies: bytes and the source's mode.
func copyFile(source, destination string) error {
	raw, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("cannot copy %s (%s)", source, err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("cannot copy %s (%s)", source, err)
	}
	if err := os.WriteFile(destination, raw, info.Mode().Perm()); err != nil {
		return fmt.Errorf("cannot copy %s to %s (%s)", source, destination, err)
	}
	return os.Chmod(destination, info.Mode().Perm())
}
