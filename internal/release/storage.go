package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

type StorageSnapshot struct {
	ScratchFilesystem Filesystem
	DaemonFilesystems []Filesystem
}

func (s StorageSnapshot) JSON() any {
	daemon := make([]any, 0, len(s.DaemonFilesystems))
	for _, record := range s.DaemonFilesystems {
		daemon = append(daemon, record.JSON())
	}
	return map[string]any{
		"scratch_filesystem": s.ScratchFilesystem.JSON(),
		"daemon_filesystems": daemon,
	}
}

// checkOutput is the direct bounded command capture of daemon probes. It is
// separate from the traced operations runner because measurements are probes,
// not release actions.
var checkOutput = defaultCheckOutput

// scratchFreeBytes is the filesystem probe the measurement uses for the scratch
// path. It is a variable so the measurement test can hold a stable value while
// the host filesystem is shared with other processes.
var scratchFreeBytes = freeBytes

func defaultCheckOutput(ctx context.Context, argv []string, timeout time.Duration, env []string) ([]byte, error) {
	childCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		childCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	command := exec.CommandContext(childCtx, argv[0], argv[1:]...)
	command.Env = env
	stdout, err := command.Output()
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && len(exitError.Stderr) > 0 {
			return nil, fmt.Errorf("Command %q returned non-zero exit status %d.: %s", //nolint:staticcheck // frozen release diagnostic
				argv, exitError.ExitCode(), string(exitError.Stderr))
		}
		return nil, err
	}
	return stdout, nil
}

func MeasureStorage(ctx context.Context, scratch, output string) (StorageSnapshot, error) {
	infoRaw, err := checkOutput(ctx, []string{"docker", "info", "--format", "{{json .}}"}, 120*time.Second, nil)
	if err != nil {
		return StorageSnapshot{}, err
	}
	infoValue, err := decodeJSON(infoRaw)
	if err != nil {
		return StorageSnapshot{}, err
	}
	info, err := mapping(infoValue, "daemon info")
	if err != nil {
		return StorageSnapshot{}, err
	}
	rawStatus, err := sequence(info["DriverStatus"], "daemon driver status")
	if err != nil {
		return StorageSnapshot{}, err
	}
	driverStatus := make([][]any, 0, len(rawStatus))
	for _, raw := range rawStatus {
		row, err := sequence(raw, "daemon driver status row")
		if err != nil {
			return StorageSnapshot{}, err
		}
		driverStatus = append(driverStatus, row)
	}
	supported := false
	for _, row := range driverStatus {
		if len(row) == 2 && row[0] == "driver-type" && row[1] == "io.containerd.snapshotter.v1" {
			supported = true
		}
	}
	if !supported {
		return StorageSnapshot{}, errors.New("Docker containerd image store required") //nolint:staticcheck // frozen release diagnostic
	}
	root, okRoot := info["DockerRootDir"].(string)
	daemonID, okID := info["ID"].(string)
	if !okID || daemonID == "" {
		return StorageSnapshot{}, errors.New("daemon ID must be a nonempty string")
	}
	containerdValue, present := info["Containerd"]
	if !present {
		containerdValue = map[string]any{}
	}
	containerdObject, err := mapping(containerdValue, "daemon containerd")
	if err != nil {
		return StorageSnapshot{}, err
	}
	address := ""
	if rawAddress, present := containerdObject["Address"]; present {
		if text, ok := rawAddress.(string); ok {
			address = text
		} else {
			return StorageSnapshot{}, errors.New("daemon storage root/address must be strings")
		}
	}
	if !okRoot || root == "" {
		return StorageSnapshot{}, errors.New("daemon storage root/address must be strings")
	}
	var containerd string
	switch {
	case strings.HasPrefix(address, "/run/docker/containerd/") ||
		strings.HasPrefix(address, "/var/run/docker/containerd/"):
		containerd = root + "/containerd/daemon"
	case address == "/run/containerd/containerd.sock":
		containerd = "/var/lib/containerd"
		if runtime.GOOS == "linux" {
			configPath := "/etc/containerd/config.toml"
			if _, statErr := os.Stat(configPath); statErr == nil {
				data, readErr := os.ReadFile(configPath)
				if readErr != nil {
					return StorageSnapshot{}, readErr
				}
				var parsed map[string]any
				if parseErr := toml.Unmarshal(data, &parsed); parseErr != nil {
					return StorageSnapshot{}, parseErr
				}
				if rawRoot, present := parsed["root"]; present {
					if text, ok := rawRoot.(string); ok {
						containerd = text
					} else {
						return StorageSnapshot{}, errors.New("unknown configured containerd storage root")
					}
				}
			}
		}
	default:
		return StorageSnapshot{}, errors.New("unknown configured containerd storage root")
	}
	paths := []string{root, containerd, root + "/buildkit"}
	pins, err := readJSON(Root + "/script/release/tool-pins.json")
	if err != nil {
		return StorageSnapshot{}, err
	}
	fixtureBase, ok := pins["fixture_base"].(string)
	if !ok || fixtureBase == "" {
		return StorageSnapshot{}, errors.New("fixture_base pin must be a nonempty string")
	}
	argv := []string{"docker", "run", "--rm", "--network", "none", "--cap-drop", "ALL", "--read-only"}
	for number, path := range paths {
		if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") ||
			strings.Contains(path, ",") || strings.Contains(path, "\n") {
			return StorageSnapshot{}, errors.New("invalid daemon path")
		}
		argv = append(argv, "--mount",
			fmt.Sprintf("type=bind,src=%s,dst=/probe/%d,readonly", path, number))
	}
	argv = append(argv, fixtureBase, "sh", "-c",
		`set -eu; for p in /probe/0 /probe/1 /probe/2; do stat -c "%d" "$p"; df -Pk "$p" | tail -n 1; done`)
	probeRaw, err := checkOutput(ctx, argv, 60*time.Second, nil)
	if err != nil {
		return StorageSnapshot{}, err
	}
	probeText := strings.ReplaceAll(string(probeRaw), "\r\n", "\n")
	probeText = strings.TrimSuffix(probeText, "\n")
	result := strings.Split(probeText, "\n")
	if len(result) != 6 {
		return StorageSnapshot{}, errors.New("malformed daemon filesystem probe")
	}
	hostName, err := os.Hostname()
	if err != nil {
		return StorageSnapshot{}, err
	}
	clientHost := "client:" + hostName
	daemonHost := "daemon:" + daemonID
	contextRaw, err := checkOutput(ctx, []string{"docker", "context", "inspect"}, 120*time.Second, nil)
	if err != nil {
		return StorageSnapshot{}, err
	}
	contextValue, err := decodeJSON(contextRaw)
	if err != nil {
		return StorageSnapshot{}, err
	}
	endpoint, err := DockerEndpoint(contextValue)
	if err != nil {
		return StorageSnapshot{}, err
	}
	if runtime.GOOS == "linux" &&
		(endpoint == "unix:///var/run/docker.sock" || endpoint == "unix:///run/docker.sock") {
		daemonHost = clientHost
	}
	records := make([]Filesystem, 0, len(paths)+1)
	for number, path := range paths {
		device := result[2*number]
		fields := strings.Fields(result[2*number+1])
		parsedDevice, decimalErr := strconv.ParseUint(device, 10, 64)
		if decimalErr != nil || len(fields) < 6 {
			return StorageSnapshot{}, errors.New("invalid daemon capacity measurement")
		}
		available, parseErr := strconv.ParseInt(fields[3], 10, 64)
		if parseErr != nil {
			return StorageSnapshot{}, errors.New("invalid daemon capacity measurement")
		}
		records = append(records, Filesystem{Host: daemonHost, Filesystem: strconv.FormatUint(parsedDevice, 10),
			Path: path, FreeBytes: available * 1024})
	}
	if runtime.GOOS == "darwin" {
		backingText := os.Getenv("RELEASE_VM_BACKING_PATH")
		backing, err := resolveStrict(backingText)
		if err != nil {
			return StorageSnapshot{}, err
		}
		info, err := os.Stat(backing)
		if err != nil {
			return StorageSnapshot{}, err
		}
		free, err := freeBytes(resolveExistingPath(parentDir(backing)))
		if err != nil {
			return StorageSnapshot{}, err
		}
		device, err := deviceNumber(info)
		if err != nil {
			return StorageSnapshot{}, err
		}
		records = append(records, Filesystem{Host: clientHost, Filesystem: device,
			Path: backing, FreeBytes: free})
	}
	scratchInfo, err := os.Stat(scratch)
	if err != nil {
		return StorageSnapshot{}, err
	}
	scratchFree, err := scratchFreeBytes(scratch)
	if err != nil {
		return StorageSnapshot{}, err
	}
	scratchDevice, err := deviceNumber(scratchInfo)
	if err != nil {
		return StorageSnapshot{}, err
	}
	scratchFilesystem := Filesystem{Host: clientHost, Filesystem: scratchDevice,
		Path: scratch, FreeBytes: scratchFree}
	snapshot := StorageSnapshot{ScratchFilesystem: scratchFilesystem, DaemonFilesystems: records}
	if err := atomicJSON(output, snapshot.JSON()); err != nil {
		return StorageSnapshot{}, err
	}
	return snapshot, nil
}

func parentDir(path string) string {
	index := strings.LastIndex(path, "/")
	if index <= 0 {
		return "/"
	}
	return path[:index]
}

func resolveStrict(path string) (string, error) {
	if path == "" {
		return "", errors.New("missing path")
	}
	resolved, err := filepathEvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return resolved, nil
}
