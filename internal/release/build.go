package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type BuildArgs struct {
	Arch        string
	Version     string
	Out         string
	ScratchRoot string
	Rehearsal   bool
}

func Build(ctx context.Context, args BuildArgs, stdout, stderr io.Writer) int {
	SetUmask()
	var sampler PeakSampler
	scratch := ""
	result := 0
	runErr := func() error {
		arch, err := ParseArch(args.Arch)
		if err != nil {
			return err
		}
		if err := Native(arch); err != nil {
			return err
		}
		if _, err := CommittedVersion(args.Version); err != nil {
			return err
		}
		sha, err := SourceSHA(ctx)
		if err != nil {
			return err
		}
		if args.Rehearsal {
			if _, _, _, err := RehearsalRun(sha); err != nil {
				return err
			}
		} else {
			if _, _, _, err := TrustedRun(sha); err != nil {
				return err
			}
		}
		if err := os.Mkdir(args.Out, 0o777); err != nil {
			return err
		}
		if err := os.MkdirAll(args.ScratchRoot, 0o777); err != nil {
			return err
		}
		created, err := os.MkdirTemp(args.ScratchRoot, "standard-")
		if err != nil {
			return err
		}
		scratch = resolveExistingPath(created)
		if err := os.Mkdir(filepath.Join(scratch, "tmp"), 0o777); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "owned scratch (retained on failure): %s\n", scratch)
		builderRaw, err := Run(ctx, []string{"docker", "context", "show"}, RunOptions{})
		if err != nil {
			return err
		}
		builder := strings.TrimSpace(string(builderRaw))
		inspectedRaw, err := Run(ctx, []string{"docker", "buildx", "inspect", builder}, RunOptions{})
		if err != nil {
			return err
		}
		if !regexp.MustCompile(`(?m)^Driver:\s+docker$`).Match(inspectedRaw) {
			return errors.New("current context daemon-backed docker builder required")
		}
		prefix := "avm-release-" + strings.ReplaceAll(strings.ToLower(filepath.Base(scratch)), "_", "x")
		storageFile := filepath.Join(scratch, "storage.json")
		sampler = newPeakSampler(filepath.Join(scratch, "peak-samples.json"), []string{scratch},
			func() (any, error) {
				return storageMeasure(ctx, scratch, filepath.Join(scratch, "peak-daemon.json"))
			})
		sampler.Start()
		check := func(phase string, tarBytes *int64) error {
			slogDebug("release build phase", "section", "build", "phase", phase)
			return buildPhaseCheck(ctx, scratch, storageFile, phase, tarBytes)
		}
		if err := capabilityGate(ctx, builder, arch, scratch, prefix); err != nil {
			return err
		}
		if err := check("initial", nil); err != nil {
			return err
		}
		base := prefix + "-base:local"
		standard := prefix + "-standard:local"
		env := withEnv(environMap(), map[string]string{"TMPDIR": filepath.Join(scratch, "tmp")},
			"GITHUB_TOKEN", "GH_TOKEN", "PUBLISH_TOKEN", "GHCR_PACKAGE_INVENTORY_TOKEN")
		watchdog := []string{"python3", filepath.Join(Root, "script", "test", "host-watchdog.py")}
		helperRaw, err := Run(ctx, []string{"bash", filepath.Join(Root, "script", "build", "recipe-contract.sh"),
			"--fresh", "--os", "linux", "--arch", string(arch)}, RunOptions{Env: env, Timeout: 1800 * time.Second})
		if err != nil {
			return err
		}
		helper := strings.TrimSpace(string(helperRaw))
		if helper == "" {
			return errors.New("the recipe-contract adapter printed no build context")
		}
		helperContext := []string{"--build-context", "recipe-contract-bin=" + helper}
		baseArgs := append([]string(nil), watchdog...)
		baseArgs = append(baseArgs, "10800", "docker", "build", "--builder", builder, "--platform",
			"linux/"+string(arch), "-t", base)
		baseArgs = append(baseArgs, helperContext...)
		baseArgs = append(baseArgs, "-f", filepath.Join(Root, "images", "Dockerfile"), filepath.Join(Root, "images"))
		if _, err := publicBuildFn(ctx, baseArgs, RunOptions{
			Output: filepath.Join(scratch, "base-build.log"), Env: env, Timeout: 10860 * time.Second}); err != nil {
			return err
		}
		labelsRaw, err := Run(ctx, []string{"docker", "image", "inspect", base, "--format", "{{json .Config.Labels}}"}, RunOptions{})
		if err != nil {
			return err
		}
		labelsValue, err := decodeJSON(labelsRaw)
		if err != nil {
			return err
		}
		if err := PublicTrust(labelsValue); err != nil {
			return err
		}
		if err := check("build", nil); err != nil {
			return err
		}
		layout := filepath.Join(scratch, "layout")
		standardArgs := append([]string(nil), watchdog...)
		standardArgs = append(standardArgs, "10800", "docker", "buildx", "build", "--builder", builder,
			"--platform", "linux/"+string(arch), "--provenance=false", "--sbom=false", "-t", standard,
			"--build-arg", "BASE_IMAGE="+base,
			"--label", "org.opencontainers.image.version="+args.Version,
			"--label", "org.opencontainers.image.revision="+sha,
			"--label", "org.opencontainers.image.source="+SourceURL)
		standardArgs = append(standardArgs, helperContext...)
		standardArgs = append(standardArgs, "--output",
			fmt.Sprintf("type=oci,dest=%s,tar=false,compression=gzip", layout),
			"-f", filepath.Join(Root, "images", "standard", "Dockerfile"), filepath.Join(Root, "images"))
		if _, err := publicBuildFn(ctx, standardArgs, RunOptions{
			Output: filepath.Join(scratch, "standard-build.log"), Env: env, Timeout: 10860 * time.Second}); err != nil {
			return err
		}
		graph, err := InventoryLayout(layout, arch, false)
		if err != nil {
			return err
		}
		if err := NormalizeRoot(layout, graph); err != nil {
			return err
		}
		if err := atomicJSON(filepath.Join(scratch, "graph.json"), graph.JSON()); err != nil {
			return err
		}
		if err := check("load", nil); err != nil {
			return err
		}
		archiveDir := filepath.Join(scratch, "archive")
		if _, err := Run(ctx, []string{"bash", filepath.Join(Root, "script", "release", "archive-oci.sh"),
			"--layout", layout, "--arch", string(arch), "--out", archiveDir}, RunOptions{
			Output: filepath.Join(scratch, "archive.log")}); err != nil {
			return err
		}
		archive := filepath.Join(archiveDir, "archive.oci.tar")
		archiveInfo, err := os.Stat(archive)
		if err != nil {
			return err
		}
		tarSize := archiveInfo.Size()
		if err := check("load", &tarSize); err != nil {
			return err
		}
		if _, err := Run(ctx, []string{"docker", "image", "load", "--input", archive}, RunOptions{
			Output: filepath.Join(scratch, "standard-load.log")}); err != nil {
			return err
		}
		if _, err := dockerMatchesFn(ctx, layout, graph, standard); err != nil {
			return err
		}
		audits := []struct {
			argv []string
			name string
		}{
			{[]string{"pnpm-runtime.sh", base, standard, "--platform", "linux/" + string(arch)}, "pnpm-runtime"},
			{[]string{"standard-image.sh", base, standard, "--platform", "linux/" + string(arch)}, "finished-standard"},
			{[]string{"pi-runtime.sh", base, standard}, "pi-runtime"},
			{[]string{"standard-image.sh", "--pi-audit-status", base, "--platform", "linux/" + string(arch)}, "pi-access"},
			{[]string{"standard-certification.sh"}, "certification-controls"},
			{[]string{"shipped-installer-network.sh", base, "--platform", "linux/" + string(arch)}, "strict-egress"},
		}
		for _, audit := range audits {
			argv := append([]string(nil), watchdog...)
			argv = append(argv, "5400", "bash", filepath.Join(Root, "script", "test", audit.argv[0]))
			argv = append(argv, audit.argv[1:]...)
			if _, err := Run(ctx, argv, RunOptions{
				Output: filepath.Join(scratch, audit.name+".log"), Env: env, Timeout: 5460 * time.Second}); err != nil {
				return err
			}
		}
		if err := check("stage", &tarSize); err != nil {
			return err
		}
		packageOut := filepath.Join(scratch, "package")
		if err := PackageStandard(ctx, PackageRequest{Layout: layout, DockerRef: standard, Archive: archive,
			Version: args.Version, Arch: arch, Out: packageOut}, args.Rehearsal); err != nil {
			return err
		}
		entries, err := os.ReadDir(packageOut)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := StageFile(filepath.Join(packageOut, entry.Name()), filepath.Join(args.Out, entry.Name())); err != nil {
				return err
			}
		}
		if err := sampler.Stop(); err != nil {
			return err
		}
		sampler = nil
		evidence := filepath.Join(args.Out, "evidence")
		if err := os.Mkdir(evidence, 0o777); err != nil {
			return err
		}
		scratchEntries, err := os.ReadDir(scratch)
		if err != nil {
			return err
		}
		for _, entry := range scratchEntries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".log") && !strings.HasSuffix(name, ".json") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if err := StageFile(filepath.Join(scratch, name), filepath.Join(evidence, name)); err != nil {
				return err
			}
		}
		if _, err := Run(ctx, []string{"docker", "image", "rm", standard, base}, RunOptions{}); err != nil {
			return err
		}
		platformData, err := readJSON(filepath.Join(args.Out, "platform.json"))
		if err != nil {
			return err
		}
		platformInventory, err := ParsePlatformInventory(platformData)
		if err != nil {
			return err
		}
		sbomPath := resolvePathLenient(filepath.Join(args.Out, platformInventory.SBOM.Name))
		if err := atomicJSON(filepath.Join(args.Out, "result.json"), map[string]any{
			"layout":          layout,
			"scratch":         scratch,
			"platform_digest": graph.Manifest.Digest.String(),
			"sbom":            sbomPath,
		}); err != nil {
			return err
		}
		return nil
	}()
	scratchDisplay := scratch
	if scratchDisplay == "" {
		scratchDisplay = "None"
	}
	if runErr != nil {
		_, _ = fmt.Fprintf(stderr, "build-standard: %v; retained scratch: %s\n", runErr, scratchDisplay)
		result = 1
	}
	if sampler != nil {
		if stopErr := sampler.Stop(); stopErr != nil {
			_, _ = fmt.Fprintf(stderr, "build peak sampling: %v\n", stopErr)
			result = 1
		}
	}
	return result
}
