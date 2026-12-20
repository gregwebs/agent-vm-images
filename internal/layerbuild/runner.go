package layerbuild

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// runner holds one supervised run's state, evidence and signal decision.
type runner struct {
	ctx    context.Context
	root   string
	stdout io.Writer
	stderr io.Writer

	bounds    Bounds
	discovery EgressMode
	fixture   fixtureOptions
	opts      options

	layer    string
	platform string
	arch     string
	context  string
	parent   string
	builder  string

	runID string
	tag   string
	evid  string

	phases          []string
	current         string
	active          string
	activeStart     time.Time
	phaseDeadline   time.Time
	cleanupDeadline time.Time

	docker       string
	watchdog     string
	egressRunner string

	signalCh   chan os.Signal
	signalStop chan struct{}
	signalDone chan struct{}
	pendingMu  sync.Mutex
	pending    int
	ioFailed   bool
}

// Run is the avm-ci layer-build entry point. It changes to the checkout root
// before parsing, discovering or re-execing, matching the shell runner.
func Run(ctx context.Context, root string, argv []string, stdout, stderr io.Writer) int {
	if err := os.Chdir(root); err != nil {
		_, _ = fmt.Fprintf(stderr, "layer-build: cannot enter %s: %v\n", root, err)
		return 1
	}
	originalArgs := append([]string(nil), argv...)
	fixture, remaining, err := consumeFixtureArgs(argv)
	if err != nil {
		return usageError(stderr, err)
	}
	parsed, err := parseOptions(remaining)
	if err != nil {
		return usageError(stderr, err)
	}
	bounds := DefaultBounds()
	if fixture.HasBounds {
		bounds = fixture.Bounds
	}
	discovery := discoverEgress(root, parsed.Layer)
	bounds = bounds.ForEgress(discovery)
	if os.Getenv("LAYER_BUILD_SUPERVISED") != "1" {
		python, err := exec.LookPath("python3")
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "layer-build: python3 not found")
			return 127
		}
		executable, err := os.Executable()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "layer-build: cannot resolve executable: %v\n", err)
			return 1
		}
		supervisorArgs := []string{
			python,
			filepath.Join(root, "script/test/host-watchdog.py"),
			"--grace-seconds", formatGrace(bounds.SupervisorGraceSeconds),
			fmt.Sprintf("%d", bounds.SupervisorSeconds),
			executable, "layer-build",
		}
		supervisorArgs = append(supervisorArgs, originalArgs...)
		if err := syscall.Exec(python, supervisorArgs, supervisedEnv()); err != nil {
			_, _ = fmt.Fprintf(stderr, "layer-build: cannot start supervisor: %v\n", err)
			return 127
		}
	}
	r := &runner{
		ctx:       ctx,
		root:      root,
		stdout:    stdout,
		stderr:    stderr,
		bounds:    bounds,
		discovery: discovery,
		fixture:   fixture,
		opts:      parsed,
		layer:     parsed.Layer,
		platform:  parsed.Platform,
		// The base phases exist before evidence clearing so a clearing failure
		// still records every unrun phase as NOT-RUN (matching the shell).
		phases:   []string{"PREFLIGHT", "PULL", "BUILD", "INSPECT"},
		current:  "PREFLIGHT",
		docker:   getenvDefault("DOCKER", "docker"),
		watchdog: defaultWatchdogPath(root),
	}
	r.egressRunner = os.Getenv("LAYER_BUILD_EGRESS_RUNNER")
	if r.egressRunner == "" {
		r.egressRunner = filepath.Join(root, "script/test/network-requests-egress.sh")
	}
	return r.execute()
}

func defaultWatchdogPath(root string) string {
	return filepath.Join(root, "script/test/host-watchdog.py")
}

func supervisedEnv() []string {
	environment := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "LAYER_BUILD_SUPERVISED" || name == "LAYER_BUILD_EGRESS" {
			continue
		}
		environment = append(environment, entry)
	}
	return append(environment, "LAYER_BUILD_SUPERVISED=1")
}

var egressLayerName = func(value string) bool {
	if value == "" {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '-' {
			continue
		}
		return false
	}
	first := value[0]
	return (first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')
}

func discoverEgress(root, layer string) EgressMode {
	if !egressLayerName(layer) {
		return EgressNone
	}
	path := filepath.Join(root, "script/test/fixtures/network-requests", layer)
	info, err := os.Lstat(path)
	if err != nil {
		return EgressNone
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return EgressSymlink
	}
	if info.IsDir() {
		return EgressYes
	}
	return EgressNone
}

func (r *runner) streamWatchdog(graceful bool) string {
	if graceful && r.fixture.EgressWatchdog != "" {
		return r.fixture.EgressWatchdog
	}
	return r.watchdog
}

func (r *runner) setPending(status int) {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	if r.pending == 0 {
		r.pending = status
	}
}

func (r *runner) pendingStatus() int {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return r.pending
}

func (r *runner) noteIOError(err error) {
	if r.ioFailed {
		return
	}
	r.ioFailed = true
	_, _ = fmt.Fprintf(r.stderr, "layer-build: evidence write failed: %v\n", err)
}

func (r *runner) record(key, value string) {
	if err := appendFile(filepath.Join(r.evid, "evidence.txt"), fmt.Sprintf("%s=%s\n", key, value)); err != nil {
		r.noteIOError(err)
	}
}

func (r *runner) recordCommand(label string, argv []string) {
	if err := appendFile(filepath.Join(r.evid, "evidence.txt"), recordCommandLine(label, argv)); err != nil {
		r.noteIOError(err)
	}
}

func (r *runner) appendDurations(line string) {
	if err := appendFile(filepath.Join(r.evid, "durations.txt"), line); err != nil {
		r.noteIOError(err)
	}
}

func (r *runner) pass() {
	current := r.current
	if err := appendFile(filepath.Join(r.evid, "verdicts.txt"), current+" PASS\n"); err != nil {
		r.noteIOError(err)
	}
}

func (r *runner) fail(message string) int {
	_, _ = fmt.Fprintf(r.stderr, "layer-build: %s\n", message)
	return 1
}

func (r *runner) preflightRefuse(message string, status int) int {
	r.record("preflight_failure", message)
	_, _ = fmt.Fprintf(r.stderr, "layer-build: %s\n", message)
	return status
}

func (r *runner) startSignals() {
	r.signalCh = make(chan os.Signal, 8)
	r.signalStop = make(chan struct{})
	r.signalDone = make(chan struct{})
	// Bash cannot trap a signal that was ignored when it started. Preserve that
	// inherited ignore state instead of letting Notify re-enable it.
	signals := make([]os.Signal, 0, 3)
	for _, candidate := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(candidate) {
			signals = append(signals, candidate)
		}
	}
	if len(signals) > 0 {
		signal.Notify(r.signalCh, signals...)
	}
	go func() {
		defer close(r.signalDone)
		for {
			select {
			case received := <-r.signalCh:
				r.noteSignal(received)
			case <-r.ctx.Done():
				r.setPending(1)
				return
			case <-r.signalStop:
				// Stop guarantees no further deliveries; drain signals already
				// buffered so a delivered signal cannot be lost when this receiver
				// exits. Cleanup joins signalDone before deciding the final status.
				for {
					select {
					case received := <-r.signalCh:
						r.noteSignal(received)
					default:
						return
					}
				}
			}
		}
	}()
}

func (r *runner) noteSignal(received os.Signal) {
	if value, ok := received.(syscall.Signal); ok {
		r.setPending(128 + int(value))
	}
}

func (r *runner) stopSignals() {
	signal.Stop(r.signalCh)
	close(r.signalStop)
	<-r.signalDone
}

func (r *runner) execute() int {
	r.runID = makeRunID(r.opts.Layer, r.opts.Platform, os.Getpid(), time.Now())
	r.tag = "agent-vm-layer-build:" + r.runID
	evid := r.opts.EvidenceDir
	if evid == "" {
		evid = filepath.Join(r.root, "target/layer-build", r.runID)
	}
	absolute, err := filepath.Abs(evid)
	if err != nil {
		_, _ = fmt.Fprintf(r.stderr, "layer-build: cannot resolve evidence directory %s: %v\n", evid, err)
		return 1
	}
	r.evid = filepath.Clean(absolute)
	if err := os.MkdirAll(r.evid, 0o755); err != nil {
		_, _ = fmt.Fprintf(r.stderr, "layer-build: cannot create %s: %v\n", r.evid, err)
		return 1
	}
	r.startSignals()
	if err := r.clearEvidence(); err != nil {
		_, _ = fmt.Fprintf(r.stderr, "layer-build: %v\n", err)
		return r.cleanup(1)
	}
	return r.cleanup(r.runPhases())
}

func (r *runner) clearEvidence() error {
	for _, name := range []string{"verdicts.txt", "durations.txt", "evidence.txt"} {
		if err := replaceFile(filepath.Join(r.evid, name), ""); err != nil {
			return err
		}
	}
	for _, name := range []string{"cleanup.txt", "owned-tag.txt"} {
		if err := os.Remove(filepath.Join(r.evid, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	logs, err := filepath.Glob(filepath.Join(r.evid, "*.log"))
	if err != nil {
		return err
	}
	for _, log := range logs {
		if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	lister := exec.Command(r.egressRunner, "--print-owned-files")
	lister.Stderr = r.stderr
	output, err := lister.Output()
	if err != nil {
		return fmt.Errorf("cannot list the egress evidence files")
	}
	for _, name := range strings.Fields(string(output)) {
		path := filepath.Join(r.evid, "egress", name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("cannot clear %s", path)
		}
	}
	if r.discovery == EgressYes {
		egressDir := filepath.Join(r.evid, "egress")
		if err := os.MkdirAll(egressDir, 0o755); err != nil {
			return fmt.Errorf("cannot create %s", egressDir)
		}
	}
	return nil
}

func (r *runner) runPhases() int {
	r.current = "PREFLIGHT"
	if status := r.pendingStatus(); status != 0 {
		return status
	}
	switch r.opts.Platform {
	case "linux/amd64":
		r.arch = "amd64"
	case "linux/arm64":
		r.arch = "arm64"
	default:
		return r.preflightRefuse("--platform must be linux/amd64 or linux/arm64", 2)
	}
	if r.opts.Layer == "" || strings.HasPrefix(r.opts.Layer, "-") {
		return r.preflightRefuse("--layer must name an example context", 2)
	}
	for index := 0; index < len(r.opts.Layer); index++ {
		character := r.opts.Layer[index]
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '-' {
			continue
		}
		return r.preflightRefuse("--layer must be lowercase alphanumeric or hyphen", 2)
	}
	r.layer = r.opts.Layer
	r.context = "examples/layers/" + r.layer
	contextInfo, err := os.Lstat(r.context)
	if err != nil || contextInfo.Mode()&os.ModeSymlink != 0 || !contextInfo.IsDir() {
		return r.preflightRefuse(r.context+" is not a real example context", 1)
	}
	dockerfile := filepath.Join(r.context, "Dockerfile")
	dockerfileInfo, err := os.Lstat(dockerfile)
	if err != nil || dockerfileInfo.Mode()&os.ModeSymlink != 0 || !dockerfileInfo.Mode().IsRegular() {
		return r.preflightRefuse(r.context+"/Dockerfile is not a regular file", 1)
	}
	switch r.discovery {
	case EgressYes:
		r.phases = append(r.phases, "EGRESS")
		r.record("egress_fixture", "yes")
	case EgressSymlink:
		return r.preflightRefuse(fmt.Sprintf("script/test/fixtures/network-requests/%s is a symlink, not a real fixture directory", r.layer), 1)
	case EgressNone:
		r.record("egress_fixture", "none")
	}

	// PREFLIGHT
	r.phaseDeadline = time.Now().Add(time.Duration(r.bounds.PreflightSeconds) * time.Second)
	if _, err := exec.LookPath("python3"); err != nil {
		return r.fail("python3 required")
	}
	sourceSha := "unknown"
	sourceStatus, interrupted := r.timed("source-sha", r.bounds.DiscoverySeconds, "git", "rev-parse", "HEAD")
	if interrupted {
		return sourceStatus
	}
	if sourceStatus == 0 {
		sourceSha = firstLine(r.logPath("source-sha"))
	}
	dirty := "unknown"
	worktreeStatus, interrupted := r.timed("worktree-status", r.bounds.DiscoverySeconds, "git", "status", "--porcelain")
	if interrupted {
		return worktreeStatus
	}
	if worktreeStatus == 0 {
		if info, err := os.Stat(r.logPath("worktree-status")); err == nil && info.Size() > 0 {
			dirty = "yes"
		} else {
			dirty = "no"
		}
	}
	r.record("source_sha", sourceSha)
	r.record("dirty", dirty)
	r.record("layer", r.layer)
	r.record("arch", r.arch)
	r.record("platform", r.platform)
	r.record("context", r.context)
	r.record("run_id", r.runID)
	r.record("owned_tag", r.tag)
	r.record("supervisor", fmt.Sprintf("%d/%s", r.bounds.SupervisorSeconds, formatGrace(r.bounds.SupervisorGraceSeconds)))
	machine := unameMachine()
	r.record("host_arch", machine)
	if nativePlatformFor(machine) != r.platform {
		return r.fail(fmt.Sprintf("the host is %s, not %s; a native host is required, QEMU is not acceptance", machine, r.platform))
	}
	daemonStatus, interrupted := r.timed("daemon", r.bounds.DiscoverySeconds, r.docker, "version", "-f", "{{.Server.Os}}/{{.Server.Arch}}")
	if interrupted || daemonStatus != 0 {
		return daemonStatus
	}
	daemonPlatform := firstLine(r.logPath("daemon"))
	r.record("daemon_platform", daemonPlatform)
	if daemonPlatform != r.platform {
		got := daemonPlatform
		if got == "" {
			got = "unknown"
		}
		return r.fail(fmt.Sprintf("native daemon required: requested %s, daemon %s; emulation refused", r.platform, got))
	}
	clientStatus, interrupted := r.timed("client-version", r.bounds.DiscoverySeconds, r.docker, "--version")
	if interrupted || clientStatus != 0 {
		return clientStatus
	}
	r.record("docker_client", firstLine(r.logPath("client-version")))
	contextStatus, interrupted := r.timed("context", r.bounds.DiscoverySeconds, r.docker, "context", "show")
	if interrupted || contextStatus != 0 {
		return contextStatus
	}
	r.builder = firstLine(r.logPath("context"))
	if r.builder == "" {
		return r.fail("no docker builder context")
	}
	r.record("builder", r.builder)
	guardStatus, interrupted := r.timed("builder-guard", r.bounds.BuilderGuardSeconds,
		"bash", filepath.Join(r.root, "script/test/require-daemon-builder.sh"))
	if interrupted {
		return guardStatus
	}
	if guardStatus != 0 {
		return r.fail(fmt.Sprintf("the '%s' builder is not the daemon-backed docker driver", r.builder))
	}
	builderStatus, interrupted := r.timed("builder", r.bounds.DiscoverySeconds, r.docker, "buildx", "inspect", r.builder)
	if interrupted || builderStatus != 0 {
		return builderStatus
	}
	r.record("buildkit_version", buildkitVersions(r.logPath("builder")))
	parent, err := readParent(r.root, r.context)
	if err != nil {
		return r.fail(err.Error())
	}
	r.parent = parent
	r.record("parent_ref", r.parent)
	r.pass()

	// PULL
	r.phaseDeadline = time.Now().Add(time.Duration(r.bounds.PullPhaseSeconds) * time.Second)
	r.current = "PULL"
	pullStatus, interrupted := r.timed("pull", r.bounds.PullSeconds, r.docker, "pull", "--platform", r.platform, r.parent)
	if interrupted || pullStatus != 0 {
		return pullStatus
	}
	parentInspectStatus, interrupted := r.timed("parent-inspect", r.bounds.ParentInspectSeconds, r.docker, "image", "inspect", r.parent)
	if interrupted || parentInspectStatus != 0 {
		return parentInspectStatus
	}
	parentInspectLog := r.logPath("parent-inspect")
	parentID, ok := inspectID(parentInspectLog)
	if !ok {
		return r.fail("parent inspection has no image ID")
	}
	parentPlatform, ok := inspectPlatform(parentInspectLog)
	if !ok {
		return r.fail("parent inspection has no platform")
	}
	if !validImageID(parentID) {
		return r.fail("bad parent ID: " + parentID)
	}
	if parentPlatform != r.platform {
		return r.fail(fmt.Sprintf("parent platform mismatch: requested %s, inspected %s", r.platform, parentPlatform))
	}
	r.record("parent_id", parentID)
	r.record("parent_platform", parentPlatform)
	r.pass()

	// BUILD
	r.phaseDeadline = time.Now().Add(time.Duration(r.bounds.BuildPhaseSeconds) * time.Second)
	r.current = "BUILD"
	if err := replaceFile(filepath.Join(r.evid, "owned-tag.txt"), r.tag+"\n"); err != nil {
		r.noteIOError(err)
		return 1
	}
	buildStatus, interrupted := r.timed("build", r.bounds.BuildSeconds,
		r.docker, "build", "--builder", r.builder, "--platform", r.platform,
		"--progress=plain", "--no-cache", "--build-arg", "BASE_IMAGE="+r.parent,
		"-t", r.tag, r.context)
	if interrupted || buildStatus != 0 {
		return buildStatus
	}
	r.pass()

	// INSPECT
	r.phaseDeadline = time.Now().Add(time.Duration(r.bounds.InspectPhaseSeconds) * time.Second)
	r.current = "INSPECT"
	inspectStatus, interrupted := r.timed("image-inspect", r.bounds.DiscoverySeconds, r.docker, "image", "inspect", r.tag)
	if interrupted || inspectStatus != 0 {
		return inspectStatus
	}
	imageInspectLog := r.logPath("image-inspect")
	imageID, ok := inspectID(imageInspectLog)
	if !ok {
		return r.fail("built image inspection has no ID")
	}
	imagePlatform, ok := inspectPlatform(imageInspectLog)
	if !ok {
		return r.fail("built image inspection has no platform")
	}
	imageBytes, ok := inspectSize(imageInspectLog)
	if !ok {
		return r.fail("built image inspection has no size")
	}
	if !validImageID(imageID) {
		return r.fail("bad image ID: " + imageID)
	}
	if imagePlatform != r.platform {
		return r.fail(fmt.Sprintf("built image platform mismatch: requested %s, inspected %s", r.platform, imagePlatform))
	}
	if !digitsOnly(imageBytes) {
		return r.fail("bad image size: " + imageBytes)
	}
	r.record("image_id", imageID)
	r.record("image_platform", imagePlatform)
	r.record("image_bytes", imageBytes)
	networkStatus, interrupted := r.timed("network-requests", r.bounds.DiscoverySeconds,
		"python3", filepath.Join(r.root, "script/test/network_requests.py"), "check-image",
		"--inspect", filepath.Join(r.evid, "image-inspect.log"),
		"--dockerfile", filepath.Join(r.context, "Dockerfile"),
		"--inherits", filepath.Join(r.evid, "parent-inspect.log"))
	if interrupted {
		return networkStatus
	}
	if networkStatus != 0 {
		return r.fail("built image network-request labels do not match the layer and its parent (ADR 0014)")
	}
	r.record("network_requests", "checked")
	r.pass()

	// EGRESS
	if r.discovery == EgressYes {
		r.phaseDeadline = time.Now().Add(time.Duration(r.bounds.EgressPhaseSeconds) * time.Second)
		r.current = "EGRESS"
		egressStatus, interrupted := r.runTimed("egress", r.bounds.EgressSeconds,
			float64(r.bounds.EgressKillGraceSeconds), r.streamWatchdog(true),
			[]string{"bash", r.egressRunner, "--image", r.tag, "--layer", r.layer,
				"--platform", r.platform, "--evidence-dir", filepath.Join(r.evid, "egress")})
		if interrupted || egressStatus != 0 {
			return egressStatus
		}
		r.pass()
	}
	for _, phase := range r.phases {
		if !r.hasExactVerdict(phase + " PASS") {
			return r.fail("missing passing phase " + phase)
		}
	}
	return 0
}

func (r *runner) verdicts() ([]string, error) {
	body, err := os.ReadFile(filepath.Join(r.evid, "verdicts.txt"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return strings.Split(string(body), "\n"), nil
}

func (r *runner) hasVerdictPrefix(prefix string) bool {
	lines, err := r.verdicts()
	if err != nil {
		return false
	}
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func (r *runner) hasExactVerdict(target string) bool {
	lines, err := r.verdicts()
	if err != nil {
		return false
	}
	for _, line := range lines {
		if line == target {
			return true
		}
	}
	return false
}

func (r *runner) cleanup(status int) int {
	r.cleanupDeadline = time.Now().Add(time.Duration(r.bounds.CleanupSeconds) * time.Second)
	// Bash ignores signals as cleanup begins; install the ignore before stopping
	// relaying so a signal in this window cannot take the default action.
	signal.Ignore(syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	r.stopSignals()
	if status == 0 {
		if pending := r.pendingStatus(); pending != 0 {
			status = pending
		}
	}
	if status != 0 && !r.hasVerdictPrefix(r.current+" ") {
		if err := appendFile(filepath.Join(r.evid, "verdicts.txt"), r.current+" FAIL\n"); err != nil {
			r.noteIOError(err)
		}
	}
	for _, phase := range r.phases {
		if !r.hasVerdictPrefix(phase + " ") {
			if err := appendFile(filepath.Join(r.evid, "verdicts.txt"), phase+" NOT-RUN\n"); err != nil {
				r.noteIOError(err)
			}
		}
	}
	if r.active != "" {
		elapsed := int(time.Since(r.activeStart) / time.Second)
		r.appendDurations(fmt.Sprintf("%s seconds=%d status=interrupted\n", r.active, elapsed))
		r.active = ""
	}
	cleanupStatus := 0
	ownedTagPath := filepath.Join(r.evid, "owned-tag.txt")
	if info, err := os.Stat(ownedTagPath); err == nil && info.Size() > 0 {
		body, readErr := os.ReadFile(ownedTagPath)
		if readErr != nil {
			cleanupStatus = 1
		} else {
			tag := strings.TrimRight(string(body), "\n")
			if !r.cleanupRemove(tag) {
				cleanupStatus = 1
			}
		}
	}
	if err := replaceFile(filepath.Join(r.evid, "cleanup.txt"), fmt.Sprintf("completed status=%d\n", cleanupStatus)); err != nil {
		r.noteIOError(err)
	}
	if cleanupStatus != 0 {
		_, _ = fmt.Fprintln(r.stderr, "layer-build: owned-tag cleanup failed")
		if status == 0 {
			status = 1
		}
	}
	// Any evidence write failure, including the final cleanup record, makes a
	// zero status a failure and must never print PASS.
	if r.ioFailed && status == 0 {
		status = 1
	}
	if status == 0 {
		_, _ = fmt.Fprintf(r.stdout, "layer-build: PASS layer=%s platform=%s parent=%s evidence=%s\n",
			r.layer, r.platform, r.parent, r.evid)
	}
	return status
}

func (r *runner) cleanupRemove(tag string) bool {
	remaining := remainingSeconds(r.cleanupDeadline, time.Now()) - r.bounds.CleanupReserveSeconds
	if remaining < r.bounds.CleanupCommandSeconds+r.bounds.CleanupEscalationSeconds {
		r.appendDurations("cleanup-remove seconds=0 status=skipped-deadline\n")
		return false
	}
	argv := []string{r.docker, "image", "rm", tag}
	r.active = "cleanup-remove"
	r.activeStart = time.Now()
	r.recordCommand("cleanup-remove", argv)
	removeLog := r.logPath("cleanup-remove")
	if err := truncateEvidence(removeLog); err != nil {
		r.noteIOError(err)
		return false
	}
	status, lost := r.stream(removeLog, r.bounds.CleanupCommandSeconds,
		float64(r.bounds.CleanupEscalationSeconds), r.watchdog, argv)
	r.active = ""
	elapsed := int(time.Since(r.activeStart) / time.Second)
	r.appendDurations(fmt.Sprintf("cleanup-remove seconds=%d status=%d\n", elapsed, status))
	if lost {
		r.record("cleanup", "remove-log-lost")
		return false
	}
	if status == 0 {
		r.record("cleanup", "removed")
		return true
	}
	inspectArgv := []string{r.docker, "image", "inspect", tag}
	r.recordCommand("cleanup-inspect", inspectArgv)
	inspectLog := r.logPath("cleanup-inspect")
	if err := truncateEvidence(inspectLog); err != nil {
		r.noteIOError(err)
		return false
	}
	inspectStatus, inspectLost := r.stream(inspectLog, r.bounds.CleanupCommandSeconds,
		float64(r.bounds.CleanupEscalationSeconds), r.watchdog, inspectArgv)
	if inspectLost {
		r.record("cleanup", "inspect-log-lost")
		return false
	}
	if inspectStatus != 0 {
		body, err := os.ReadFile(inspectLog)
		if err == nil && strings.Contains(strings.ToLower(string(body)), "no such image") {
			r.record("cleanup", "absent")
			return true
		}
	}
	return false
}
