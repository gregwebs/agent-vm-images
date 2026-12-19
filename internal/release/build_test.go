package release

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type noopSampler struct {
	output string
}

func (n *noopSampler) Start()         {}
func (n *noopSampler) Stop() error    { return nil }
func (n *noopSampler) AddPath(string) {}
func (n *noopSampler) Output() string { return n.output }

func commitBuildFixture(t *testing.T, repo string) string {
	t.Helper()
	for _, argv := range [][]string{
		{"init", "-q"}, {"config", "maintenance.auto", "false"}, {"config", "gc.auto", "0"},
		{"config", "core.fsmonitor", "false"}, {"config", "user.name", "Fixture"},
		{"config", "user.email", "fixture@example.invalid"}, {"add", "."},
		{"commit", "-qm", "fixture"},
	} {
		command := exec.Command("git", append([]string{"-C", repo}, argv...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", argv, err, output)
		}
	}
	command := exec.Command("git", "-C", repo, "rev-parse", "HEAD")
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

func TestBuildInterfaceOnceContextAndPhaseFailures(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(filepath.Join(Root, "images"), filepath.Join(repo, "images")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "images", "standard", "version"), []byte("0.1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sha := commitBuildFixture(t, repo)
	selected, err := func() (map[string]string, error) {
		oldRoot := Root
		Root = repo
		defer func() { Root = oldRoot }()
		return Selections()
	}()
	if err != nil {
		t.Fatal(err)
	}
	arch := Arch(runtime.GOARCH)
	savedRoot := Root
	savedCapability := capabilityGate
	savedStorage := storageMeasure
	savedSampler := newPeakSampler
	savedDockerMatches := dockerMatchesFn
	savedPublicBuild := publicBuildFn
	savedRun := runCommand
	defer func() {
		Root = savedRoot
		capabilityGate = savedCapability
		storageMeasure = savedStorage
		newPeakSampler = savedSampler
		dockerMatchesFn = savedDockerMatches
		publicBuildFn = savedPublicBuild
		runCommand = savedRun
	}()
	Root = repo
	capabilityGate = func(ctx context.Context, builder string, arch Arch, scratch, prefix string) error {
		return nil
	}
	scratchFS := Filesystem{Host: "fixture-client", Filesystem: "disk", Path: "/owned", FreeBytes: 100 * GIB}
	daemonFS := []Filesystem{{Host: "fixture-daemon", Filesystem: "disk", Path: "/owned", FreeBytes: 100 * GIB}}
	storageMeasure = func(ctx context.Context, scratch, output string) (StorageSnapshot, error) {
		return StorageSnapshot{ScratchFilesystem: scratchFS, DaemonFilesystems: daemonFS}, nil
	}
	newPeakSampler = func(output string, paths []string, daemon func() (any, error)) PeakSampler {
		return &noopSampler{output: output}
	}
	image := map[string]any{"Id": "sha256:" + strings.Repeat("d", 64), "Config": map[string]any{"Labels": map[string]any{
		"org.agent-vm.version.codex": "1", "org.agent-vm.version.opencode": "1",
		"org.agent-vm.version.claude": "1", "org.agent-vm.version.copilot": "1",
		"org.agent-vm.version.agy": "1", "org.agent-vm.version.dsh": "1",
		"org.agent-vm.version.pi": "1", "org.agent-vm.version.pi-claude-bridge": "1",
		"org.agent-vm.version.opencode-claude": "1", "org.agent-vm.version.pnpm": "1",
		"org.opencontainers.image.version": "0.1.0", "org.opencontainers.image.revision": sha,
		"org.opencontainers.image.source": SourceURL,
	}}}
	for name, value := range selected {
		image["Config"].(map[string]any)["Labels"].(map[string]any)["org.agent-vm.version."+name] = value
	}
	dockerMatchesFn = func(ctx context.Context, layout string, graph ImageGraph, ref string) (map[string]any, error) {
		return image, nil
	}
	phases := []string{"none", "base", "standard", "archive", "load", "audit", "sbom", "cleanup"}
	for _, phase := range phases {
		for _, rehearsal := range []bool{false, true} {
			if phase != "none" && rehearsal {
				continue
			}
			calls := make([][]string, 0)
			helperCalls := make([][]string, 0)
			publicBuildCount := 0
			publicBuildFn = func(ctx context.Context, argv []string, options RunOptions) ([]byte, error) {
				publicBuildCount++
				return PublicBuild(ctx, argv, options)
			}
			runCommand = func(ctx context.Context, argv []string, options RunOptions) ([]byte, error) {
				calls = append(calls, append([]string(nil), argv...))
				joined := strings.Join(argv, " ")
				if argv[0] == "git" {
					return defaultRun(ctx, argv, options)
				}
				for _, argument := range argv {
					if strings.HasSuffix(argument, "script/build/recipe-contract.sh") {
						helperCalls = append(helperCalls, append([]string(nil), argv...))
						return []byte("fixture-helper-context\n"), nil
					}
				}
				stage := ""
				switch {
				case strings.Contains(joined, "Dockerfile") && !strings.Contains(joined, "capability"):
					if strings.Contains(joined, "/standard/Dockerfile") {
						stage = "standard"
					} else {
						stage = "base"
					}
				case strings.Contains(joined, "archive-oci.sh"):
					stage = "archive"
				case len(argv) >= 3 && argv[0] == "docker" && argv[1] == "image" && argv[2] == "load":
					stage = "load"
				case argv[0] == "syft":
					stage = "sbom"
				case len(argv) >= 3 && argv[0] == "docker" && argv[1] == "image" && argv[2] == "rm":
					stage = "cleanup"
				case func() bool {
					for _, argument := range argv {
						if strings.Contains(argument, "/script/test/") && strings.HasSuffix(argument, ".sh") {
							return true
						}
					}
					return false
				}():
					stage = "audit"
				}
				if phase != "none" && stage == phase {
					return nil, &CommandError{Argv: argv, Code: 17}
				}
				if options.Output != "" {
					_ = os.WriteFile(options.Output, []byte("fixture command output\n"), 0o644)
				}
				if len(argv) >= 3 && argv[0] == "docker" && argv[1] == "context" && argv[2] == "show" {
					return []byte("fixture-builder\n"), nil
				}
				if len(argv) >= 3 && argv[0] == "docker" && argv[1] == "buildx" && argv[2] == "inspect" {
					return []byte("Driver: docker\n"), nil
				}
				if len(argv) >= 3 && argv[0] == "docker" && argv[1] == "image" && argv[2] == "inspect" &&
					argv[len(argv)-2] == "--format" {
					return []byte(`{"org.agent-vm.build-ca.sha256":""}`), nil
				}
				if stage == "standard" {
					dest := ""
					for _, argument := range argv {
						if strings.HasPrefix(argument, "type=oci,dest=") {
							dest = strings.Split(strings.TrimPrefix(argument, "type=oci,dest="), ",")[0]
						}
					}
					if dest == "" {
						return nil, fmt.Errorf("no dest in %v", argv)
					}
					makeContentLayout(t, dest, arch, false, false)
				}
				if stage == "archive" {
					var layoutDir, outDir string
					for index := 0; index < len(argv)-1; index++ {
						if argv[index] == "--layout" {
							layoutDir = argv[index+1]
						}
						if argv[index] == "--out" {
							outDir = argv[index+1]
						}
					}
					if err := os.Mkdir(outDir, 0o755); err != nil {
						return nil, err
					}
					archivePath := filepath.Join(outDir, "archive.oci.tar")
					tarLayoutTest(t, layoutDir, archivePath, nil, nil)
				}
				if stage == "sbom" {
					sbomPath := strings.SplitN(argv[len(argv)-1], "=", 2)[1]
					_ = os.WriteFile(sbomPath, []byte(`{"spdxVersion":"SPDX-2.3","packages":[{"name":"standard"}]}`), 0o644)
				}
				if len(argv) >= 2 && argv[0] == "docker" && argv[1] == "info" {
					return []byte("[]"), nil
				}
				if len(argv) >= 2 && argv[0] == "docker" && argv[1] == "version" {
					return []byte("fixture-docker"), nil
				}
				return nil, nil
			}
			out := filepath.Join(root, fmt.Sprintf("out-%s-%v", phase, rehearsal))
			scratch := filepath.Join(root, fmt.Sprintf("scratch-%s-%v", phase, rehearsal))
			ref := "refs/heads/main"
			if rehearsal {
				ref = RehearsalRefPrefix + "fixture"
			}
			_ = os.Setenv("GITHUB_REPOSITORY", PackageRepo)
			_ = os.Setenv("GITHUB_SHA", sha)
			_ = os.Setenv("GITHUB_REF", ref)
			_ = os.Setenv("GITHUB_RUN_ID", "264")
			_ = os.Setenv("GITHUB_RUN_ATTEMPT", "1")
			var stdout, stderr bytes.Buffer
			status := Build(context.Background(), BuildArgs{Arch: string(arch), Version: "0.1.0",
				Out: out, ScratchRoot: scratch, Rehearsal: rehearsal}, &stdout, &stderr)
			want := 0
			if phase != "none" {
				want = 1
			}
			if status != want {
				t.Fatalf("phase %q rehearsal %v status=%d want %d\nstdout=%s\nstderr=%s", phase, rehearsal, status, want, stdout.String(), stderr.String())
			}
			if phase != "none" {
				if _, err := os.Stat(filepath.Join(out, "result.json")); err == nil {
					t.Fatalf("failed phase %q left result.json\nstderr=%s", phase, stderr.String())
				}
				continue
			}
			recipeBuilds := make([][]string, 0)
			for _, argv := range calls {
				containsF := false
				for _, arg := range argv {
					if arg == "-f" {
						containsF = true
					}
				}
				if containsF {
					recipeBuilds = append(recipeBuilds, argv)
				}
			}
			if len(recipeBuilds) != 2 {
				t.Fatalf("recipe builds=%d", len(recipeBuilds))
			}
			if publicBuildCount != 2 {
				t.Fatalf("publicBuild count=%d", publicBuildCount)
			}
			standardCount := 0
			for _, argv := range recipeBuilds {
				if strings.Contains(strings.Join(argv, " "), "/standard/Dockerfile") {
					standardCount++
				}
				if argv[len(argv)-1] != filepath.Join(repo, "images") {
					t.Fatalf("recipe build last arg=%s", argv[len(argv)-1])
				}
				foundArch := false
				for _, arg := range argv {
					if arg == "linux/"+string(arch) {
						foundArch = true
					}
				}
				if !foundArch {
					t.Fatalf("recipe build missing arch: %v", argv)
				}
			}
			if standardCount != 1 {
				t.Fatalf("standard recipe count=%d", standardCount)
			}
			if len(helperCalls) != 1 || !containsString(helperCalls[0], "--fresh") {
				t.Fatalf("helper calls=%v", helperCalls)
			}
			encodedCalls, _ := json.Marshal(calls)
			_ = encodedCalls
			_ = time.Second
		}
	}
}
