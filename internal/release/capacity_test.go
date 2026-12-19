package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testFilesystem(host, filesystem string, free int64) Filesystem {
	return Filesystem{Host: host, Filesystem: filesystem, Path: "/owned", FreeBytes: free}
}

func capacityCheckTest(scratch Filesystem, daemon []Filesystem, phase string, tar *int64) (map[string]any, error) {
	return CapacityCheck(phase, scratch, daemon, 8*GIB, 4*GIB, 25*GIB, tar)
}

func TestCapacityAccounting(t *testing.T) {
	result, err := capacityCheckTest(testFilesystem("native", "disk", 100*GIB),
		[]Filesystem{testFilesystem("native", "disk", 100*GIB)}, "build", nil)
	if err != nil {
		t.Fatal(err)
	}
	filesystems := result["filesystems"].([]any)
	if len(filesystems) != 1 {
		t.Fatalf("filesystems=%d", len(filesystems))
	}
	if filesystems[0].(map[string]any)["required_bytes"] != 38*GIB {
		t.Fatalf("required=%v", filesystems[0].(map[string]any)["required_bytes"])
	}
	if _, err := capacityCheckTest(testFilesystem("native", "disk", 37*GIB),
		[]Filesystem{testFilesystem("native", "disk", 37*GIB)}, "build", nil); err == nil {
		t.Fatal("insufficient shared filesystem accepted")
	}
	result, err = capacityCheckTest(testFilesystem("client", "disk", 100*GIB),
		[]Filesystem{testFilesystem("daemon", "disk", 100*GIB)}, "build", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result["filesystems"].([]any)) != 2 {
		t.Fatal("distinct hosts shared one filesystem")
	}
	result, err = capacityCheckTest(testFilesystem("native", "disk", 13*GIB),
		[]Filesystem{testFilesystem("daemon", "disk", 30*GIB)}, "build", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result["filesystems"].([]any)) != 2 {
		t.Fatal("distinct daemon host not separate")
	}
	if _, err := capacityCheckTest(testFilesystem("native", "disk", 13*GIB-1),
		[]Filesystem{testFilesystem("daemon", "disk", 100*GIB)}, "build", nil); err == nil {
		t.Fatal("below boundary accepted")
	}
	tar := int64(4*GIB + 10240)
	result, err = capacityCheckTest(testFilesystem("native", "disk", 100*GIB),
		[]Filesystem{testFilesystem("native", "disk", 100*GIB)}, "stage", &tar)
	if err != nil {
		t.Fatal(err)
	}
	if result["filesystems"].([]any)[0].(map[string]any)["required_bytes"] != 9*GIB+10240 {
		t.Fatalf("stage required=%v", result["filesystems"].([]any)[0].(map[string]any)["required_bytes"])
	}
	loadTar := int64(4*GIB + 10240)
	if _, err := capacityCheckTest(testFilesystem("native", "disk", 100*GIB),
		[]Filesystem{testFilesystem("native", "disk", 100*GIB)}, "load", &loadTar); err != nil {
		t.Fatal(err)
	}
	over := int64(4*GIB + TAROverhead + 1)
	if _, err := capacityCheckTest(testFilesystem("native", "disk", 100*GIB),
		[]Filesystem{testFilesystem("native", "disk", 100*GIB)}, "load", &over); err == nil {
		t.Fatal("framing cap exceeded accepted")
	}
	if _, err := capacityCheckTest(testFilesystem("native", "disk", 100*GIB), nil, "build", nil); err == nil {
		t.Fatal("missing daemon measurements accepted")
	}
	for _, value := range []any{jsonNumber("-1"), true, "100"} {
		if _, err := ParseFilesystem(map[string]any{"host": "native", "filesystem": "disk", "path": "/owned",
			"free_bytes": value}); err == nil {
			t.Errorf("free_bytes %#v accepted", value)
		}
	}
	record := map[string]any{"host": "native", "filesystem": "disk", "path": "/owned", "free_bytes": 100 * GIB}
	scratch, daemon, err := Snapshot(map[string]any{"scratch_filesystem": record,
		"daemon_filesystems": []any{record}})
	if err != nil {
		t.Fatal(err)
	}
	if scratch != testFilesystem("native", "disk", 100*GIB) || len(daemon) != 1 || daemon[0] != scratch {
		t.Fatal("snapshot roundtrip differs")
	}
	for _, value := range []any{
		map[string]any{"scratch_host": "native", "daemon_filesystems": []any{record}},
		map[string]any{"scratch_filesystem": record},
		map[string]any{"scratch_filesystem": record, "daemon_filesystems": map[string]any{}},
		map[string]any{"scratch_filesystem": record, "daemon_filesystems": []any{}, "extra": 1},
	} {
		if _, _, err := Snapshot(value); err == nil {
			t.Errorf("snapshot %#v accepted", value)
		}
	}
}

func TestStorageMeasureProbeAndHostIdentity(t *testing.T) {
	root := t.TempDir()
	scratch := filepath.Join(root, "scratch")
	if err := os.Mkdir(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "storage.json")
	info := `{"DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]],"ID":"fixture-daemon",` +
		`"DockerRootDir":"/daemon-root","Containerd":{"Address":"/run/docker/containerd/containerd.sock"}}`
	probe := "179\n/dev/root 100 0 8388608 0 0\n180\n/dev/containerd 100 0 4194304 0 0\n" +
		"181\n/dev/buildkit 100 0 2097152 0 0\n"
	contextJSON := `[{"Endpoints":{"docker":{"Host":"unix:///var/run/podman.sock"}}}]`
	var probes [][]string
	savedCheck := checkOutput
	checkOutput = func(ctx context.Context, argv []string, timeout time.Duration, env []string) ([]byte, error) {
		switch {
		case len(argv) >= 2 && argv[0] == "docker" && argv[1] == "info":
			return []byte(info), nil
		case len(argv) >= 3 && argv[0] == "docker" && argv[1] == "context" && argv[2] == "inspect":
			return []byte(contextJSON), nil
		case len(argv) >= 2 && argv[0] == "docker" && argv[1] == "run":
			probes = append(probes, argv)
			return []byte(probe), nil
		default:
			return nil, errors.New("unexpected command")
		}
	}
	defer func() { checkOutput = savedCheck }()
	oldBacking, hadBacking := os.LookupEnv("RELEASE_VM_BACKING_PATH")
	backing := filepath.Join(root, "backing")
	_ = os.WriteFile(backing, []byte("firmware"), 0o644)
	_ = os.Setenv("RELEASE_VM_BACKING_PATH", backing)
	defer func() {
		if hadBacking {
			_ = os.Setenv("RELEASE_VM_BACKING_PATH", oldBacking)
		} else {
			_ = os.Unsetenv("RELEASE_VM_BACKING_PATH")
		}
	}()
	const scratchFree int64 = 17 * GIB
	probedPath := ""
	savedFree := scratchFreeBytes
	scratchFreeBytes = func(path string) (int64, error) {
		probedPath = path
		return scratchFree, nil
	}
	defer func() { scratchFreeBytes = savedFree }()
	snapshot, err := MeasureStorage(context.Background(), scratch, output)
	if err != nil {
		t.Fatal(err)
	}
	data, err := readJSON(output)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(data, snapshot.JSON()) {
		t.Fatal("output JSON differs from returned snapshot")
	}
	hostname, _ := os.Hostname()
	if snapshot.ScratchFilesystem.Host != "client:"+hostname || snapshot.ScratchFilesystem.Path != scratch {
		t.Fatalf("scratch record=%+v", snapshot.ScratchFilesystem)
	}
	if probedPath != scratch || snapshot.ScratchFilesystem.FreeBytes != scratchFree {
		t.Fatalf("scratch free bytes %d from %q, want %d from %q",
			snapshot.ScratchFilesystem.FreeBytes, probedPath, scratchFree, scratch)
	}
	if len(probes) != 1 {
		t.Fatalf("probes=%d", len(probes))
	}
	bindMounts := make([]string, 0)
	for _, arg := range probes[0] {
		if strings.HasPrefix(arg, "type=bind") {
			bindMounts = append(bindMounts, arg)
		}
	}
	want := []string{
		"type=bind,src=/daemon-root,dst=/probe/0,readonly",
		"type=bind,src=/daemon-root/containerd/daemon,dst=/probe/1,readonly",
		"type=bind,src=/daemon-root/buildkit,dst=/probe/2,readonly",
	}
	if strings.Join(bindMounts, "|") != strings.Join(want, "|") {
		t.Fatalf("bind mounts=%v", bindMounts)
	}
	expectedCount := 3
	if runtime.GOOS == "darwin" {
		expectedCount = 4
	}
	if len(snapshot.DaemonFilesystems) != expectedCount {
		t.Fatalf("daemon records=%d", len(snapshot.DaemonFilesystems))
	}
	first := snapshot.DaemonFilesystems[0]
	if first.Host != "daemon:fixture-daemon" || first.Filesystem != "179" ||
		first.FreeBytes != 8*GIB || first.Path != "/daemon-root" {
		t.Fatalf("first daemon record=%+v", first)
	}
}
