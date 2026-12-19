package release

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// CheckCapability proves the ordinary local-base -> canonical OCI export ->
// Docker load -> numeric-UID run path before the expensive recipes run.
func CheckCapability(ctx context.Context, builder string, arch Arch, scratch, prefix string) error {
	contextDir := filepath.Join(scratch, "capability-context")
	if err := os.Mkdir(contextDir, 0o777); err != nil {
		return err
	}
	base := prefix + "-cap-base:local"
	child := prefix + "-cap-child:local"
	pins, err := readJSON(filepath.Join(Root, "script", "release", "tool-pins.json"))
	if err != nil {
		return err
	}
	fixtureBase, ok := pins["fixture_base"].(string)
	if !ok || fixtureBase == "" {
		return fmt.Errorf("fixture_base pin must be a nonempty string")
	}
	if err := os.WriteFile(filepath.Join(contextDir, "Dockerfile.base"),
		[]byte("FROM "+fixtureBase+"\n"), 0o666); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(contextDir, "Dockerfile"),
		[]byte(fmt.Sprintf("FROM %s\nUSER 12345:23456\nRUN true\nRUN true\n", base)), 0o666); err != nil {
		return err
	}
	env := withEnv(environMap(), map[string]string{"TMPDIR": filepath.Join(scratch, "tmp")})
	if _, err := Run(ctx, []string{"docker", "build", "--builder", builder, "--platform", "linux/" + string(arch),
		"-t", base, "-f", filepath.Join(contextDir, "Dockerfile.base"), contextDir}, RunOptions{
		Output: filepath.Join(scratch, "capability-base.log"), Env: env}); err != nil {
		return err
	}
	layout := filepath.Join(scratch, "capability-layout")
	if _, err := Run(ctx, []string{"docker", "buildx", "build", "--builder", builder, "--platform",
		"linux/" + string(arch), "--provenance=false", "--sbom=false", "-t", child, "--output",
		"type=oci,dest=" + layout + ",tar=false,compression=gzip", contextDir}, RunOptions{
		Output: filepath.Join(scratch, "capability-export.log"), Env: env}); err != nil {
		return err
	}
	graph, err := InventoryLayout(layout, arch, false)
	if err != nil {
		return err
	}
	if err := NormalizeRoot(layout, graph); err != nil {
		return err
	}
	archive := filepath.Join(scratch, "capability.tar")
	tarEnv := withEnv(env, map[string]string{"COPYFILE_DISABLE": "1"})
	if _, err := Run(ctx, []string{"tar", "-C", layout, "-cf", archive, "oci-layout", "index.json", "blobs"},
		RunOptions{Env: tarEnv}); err != nil {
		return err
	}
	if _, err := Run(ctx, []string{"docker", "image", "load", "--input", archive}, RunOptions{
		Output: filepath.Join(scratch, "capability-load.log")}); err != nil {
		return err
	}
	if _, err := DockerMatches(ctx, layout, graph, child); err != nil {
		return err
	}
	if _, err := Run(ctx, []string{"docker", "run", "--rm", "--network", "none", "--cap-drop", "ALL",
		"--user", "12345:23456", child, "sh", "-c",
		`set -eu; test "$(id -u)" = 12345; test "$(id -g)" = 23456; echo capability-ok`}, RunOptions{
		Output: filepath.Join(scratch, "capability-uid.log")}); err != nil {
		return err
	}
	_, err = Run(ctx, []string{"docker", "image", "rm", child, base}, RunOptions{})
	return err
}

func buildPhaseCheck(ctx context.Context, scratch, storageFile, phase string, tarBytes *int64) error {
	stats, err := storageMeasure(ctx, scratch, storageFile)
	if err != nil {
		return err
	}
	result, err := CapacityCheck(phase, stats.ScratchFilesystem, stats.DaemonFilesystems,
		UncompressedCap, CompressedCap, 25*GIB, tarBytes)
	if err != nil {
		return err
	}
	if err := atomicJSON(filepath.Join(scratch, phase+"-capacity.json"), result); err != nil {
		return err
	}
	if phase == "build" {
		for _, record := range stats.DaemonFilesystems {
			if record.FreeBytes < 25*GIB {
				return fmt.Errorf("below existing 25 GiB post-base source capacity floor")
			}
		}
	}
	return nil
}

var _ = time.Second
