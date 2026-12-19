// Command avm-release owns the standard image release, verification and
// consumption programs (ADR 0017). The stable shell entry points under
// script/release resolve this host binary.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/alexflint/go-arg"

	"github.com/gregwebs/agent-vm-images/internal/release"
)

type arguments struct {
	Content             *contentCommand             `arg:"subcommand:content"`
	Preflight           *preflightCommand           `arg:"subcommand:preflight"`
	Build               *buildCommand               `arg:"subcommand:build"`
	Verify              *verifyCommand              `arg:"subcommand:verify"`
	Package             *packageCommand             `arg:"subcommand:package"`
	PublishPlatform     *publishPlatformCommand     `arg:"subcommand:publish-platform"`
	Prepare             *prepareCommand             `arg:"subcommand:prepare"`
	Publish             *publishCommand             `arg:"subcommand:publish"`
	Download            *downloadCommand            `arg:"subcommand:download"`
	Storage             *storageCommand             `arg:"subcommand:storage"`
	Capacity            *capacityCommand            `arg:"subcommand:capacity"`
	Transports          *transportsCommand          `arg:"subcommand:transports"`
	CheckCIBootEvidence *checkCIBootEvidenceCommand `arg:"subcommand:check-ci-boot-evidence"`
	PrepareCIDaemon     *prepareCIDaemonCommand     `arg:"subcommand:prepare-ci-daemon"`
	OpenKVM             *openKVMCommand             `arg:"subcommand:open-kvm"`
	PublicDownload      *publicDownloadCommand      `arg:"subcommand:public-download"`
	VerifyAttestation   *verifyAttestationCommand   `arg:"subcommand:verify-attestation"`
	ParseVersion        *parseVersionCommand        `arg:"subcommand:parse-version"`
	Selections          *selectionsCommand          `arg:"subcommand:selections"`
	HTTPControls        *httpControlsCommand        `arg:"subcommand:http-controls"`
}

func (arguments) Description() string {
	return "Standard image release, verification and consumption programs."
}

type contentCommand struct {
	Inventory       *contentInventoryCommand       `arg:"subcommand:inventory"`
	VerifyArchive   *contentVerifyArchiveCommand   `arg:"subcommand:verify-archive"`
	Compare         *contentCompareCommand         `arg:"subcommand:compare"`
	AssembleRelease *contentAssembleReleaseCommand `arg:"subcommand:assemble-release"`
	CheckRelease    *contentCheckReleaseCommand    `arg:"subcommand:check-release"`
	AssembleArchive *contentAssembleArchiveCommand `arg:"subcommand:assemble-archive"`
	CheckEvidence   *contentCheckEvidenceCommand   `arg:"subcommand:check-evidence"`
}

type contentInventoryCommand struct {
	Layout        string `arg:"--layout,required" placeholder:"DIR"`
	Arch          string `arg:"--arch,required" placeholder:"amd64|arm64"`
	Output        string `arg:"--output,required" placeholder:"FILE"`
	NormalizeRoot bool   `arg:"--normalize-root"`
}

type contentVerifyArchiveCommand struct {
	Archive string `arg:"--archive,required" placeholder:"FILE"`
	Graph   string `arg:"--graph,required" placeholder:"FILE"`
}

type contentCompareCommand struct {
	Registry string `arg:"--registry,required" placeholder:"FILE"`
	Archive  string `arg:"--archive,required" placeholder:"FILE"`
}

type contentAssembleReleaseCommand struct {
	Version      string   `arg:"--version,required"`
	SourceSHA    string   `arg:"--source-sha,required"`
	RunID        string   `arg:"--run-id,required"`
	RunAttempt   string   `arg:"--run-attempt,required"`
	IndexRaw     string   `arg:"--index-raw,required" placeholder:"FILE"`
	PlatformJSON []string `arg:"--platform-json,required" placeholder:"FILE"`
	Output       string   `arg:"--output,required" placeholder:"FILE"`
}

type contentCheckReleaseCommand struct {
	Release string `arg:"--release,required" placeholder:"FILE"`
}

type contentAssembleArchiveCommand struct {
	Release   string `arg:"--release,required" placeholder:"FILE"`
	Arch      string `arg:"--arch,required" placeholder:"amd64|arm64"`
	AssetsDir string `arg:"--assets-dir,required" placeholder:"DIR"`
	Output    string `arg:"--output,required" placeholder:"FILE"`
}

type contentCheckEvidenceCommand struct {
	Release     string `arg:"--release,required" placeholder:"FILE"`
	EvidenceDir string `arg:"--evidence-dir,required" placeholder:"DIR"`
}

type preflightCommand struct {
	Version    string `arg:"--version,required"`
	SourceSHA  string `arg:"--source-sha,required"`
	RunID      string `arg:"--run-id,required"`
	RunAttempt string `arg:"--run-attempt,required"`
	Out        string `arg:"--out,required" placeholder:"DIR"`
}

type buildCommand struct {
	Arch        string `arg:"--arch,required" placeholder:"amd64|arm64"`
	Version     string `arg:"--version,required"`
	Out         string `arg:"--out,required" placeholder:"DIR"`
	ScratchRoot string `arg:"--scratch-root,required" placeholder:"DIR"`
	Rehearsal   bool   `arg:"--rehearsal"`
}

type verifyCommand struct {
	Version   string `arg:"--version,required"`
	Arch      string `arg:"--arch,required" placeholder:"amd64|arm64"`
	AssetsDir string `arg:"--assets-dir,required" placeholder:"DIR"`
	MsbBin    string `arg:"--msb-bin" placeholder:"FILE"`
	Boot      bool   `arg:"--boot"`
}

type packageCommand struct {
	Layout    string `arg:"--layout,required" placeholder:"DIR"`
	Archive   string `arg:"--archive,required" placeholder:"FILE"`
	Out       string `arg:"--out,required" placeholder:"DIR"`
	DockerRef string `arg:"--docker-ref,required"`
	Version   string `arg:"--version,required"`
	Arch      string `arg:"--arch,required" placeholder:"amd64|arm64"`
	Rehearsal bool   `arg:"--rehearsal"`
}

type publishPlatformCommand struct {
	Layout   string `arg:"--layout,required" placeholder:"DIR"`
	Metadata string `arg:"--metadata,required" placeholder:"FILE"`
	Image    string `arg:"--image,required"`
	Tag      string `arg:"--tag,required"`
	Arch     string `arg:"--arch,required" placeholder:"amd64|arm64"`
}

type prepareCommand struct {
	Version      string   `arg:"--version,required"`
	SourceSHA    string   `arg:"--source-sha,required"`
	RunID        string   `arg:"--run-id,required"`
	RunAttempt   string   `arg:"--run-attempt,required"`
	PlatformDirs []string `arg:"--platform-dir,required,separate" placeholder:"DIR"`
	Out          string   `arg:"--out,required" placeholder:"DIR"`
}

type publishCommand struct {
	State string `arg:"--state,required" placeholder:"FILE"`
}

type downloadCommand struct {
	Version string `arg:"--version,required"`
	Arch    string `arg:"--arch,required" placeholder:"amd64|arm64"`
	Out     string `arg:"--out,required" placeholder:"DIR"`
}

type storageCommand struct {
	Scratch string `arg:"--scratch,required" placeholder:"DIR"`
	Output  string `arg:"--output,required" placeholder:"FILE"`
}

type capacityCommand struct {
	Check *capacityCheckCommand `arg:"subcommand:check"`
}

type capacityCheckCommand struct {
	Phase           string `arg:"--phase,required"`
	DaemonStats     string `arg:"--daemon-stats,required" placeholder:"FILE"`
	UncompressedCap int64  `arg:"--uncompressed-cap-bytes"`
	CompressedCap   int64  `arg:"--compressed-cap-bytes"`
	BuildCap        int64  `arg:"--build-cap-bytes"`
	TarBytes        int64  `arg:"--tar-bytes"`
}

type transportsCommand struct {
	Arch        string `arg:"--arch,required" placeholder:"amd64|arm64"`
	Layout      string `arg:"--layout" placeholder:"DIR"`
	MsbBin      string `arg:"--msb-bin" placeholder:"FILE"`
	ScratchRoot string `arg:"--scratch-root,required" placeholder:"DIR"`
}

type checkCIBootEvidenceCommand struct {
	SourceRoot     string `arg:"positional,required"`
	OriginalAssets string `arg:"positional,required"`
	EvidenceDir    string `arg:"positional,required"`
	Version        string `arg:"positional,required"`
	SourceSHA      string `arg:"positional,required"`
}

type prepareCIDaemonCommand struct{}
type openKVMCommand struct{}

type publicDownloadCommand struct {
	Name    string `arg:"--name,required"`
	Version string `arg:"--version,required"`
	Out     string `arg:"--out,required" placeholder:"DIR"`
	Limit   int64  `arg:"--limit" placeholder:"BYTES"`
}

type verifyAttestationCommand struct {
	Subject    string `arg:"--subject,required"`
	Bundle     string `arg:"--bundle,required" placeholder:"FILE"`
	SourceSHA  string `arg:"--source-sha"`
	Digest     string `arg:"--digest"`
	Predicate  string `arg:"--predicate"`
	Invocation string `arg:"--invocation"`
	SPDXFile   string `arg:"--spdx-file" placeholder:"FILE"`
	Output     string `arg:"--output" placeholder:"FILE"`
}

type parseVersionCommand struct {
	Value string `arg:"--value,required"`
}

type selectionsCommand struct{}
type httpControlsCommand struct{}

func main() {
	os.Exit(run(context.Background(), os.Args[1:]))
}

func run(ctx context.Context, argv []string) int {
	release.ConfigureLogging(os.Stderr)
	var parsed arguments
	parser, err := arg.NewParser(arg.Config{Program: "avm-release", Out: os.Stderr, Exit: func(int) {}}, &parsed)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "avm-release: %v\n", err)
		return 1
	}
	if err := parser.Parse(argv); err != nil {
		if errors.Is(err, arg.ErrHelp) {
			parser.WriteHelp(os.Stdout)
			return 0
		}
		_, _ = fmt.Fprintln(os.Stderr, err.Error())
		parser.WriteHelp(os.Stderr)
		return 2
	}
	switch {
	case parsed.Content != nil:
		return runContent(ctx, parsed.Content)
	case parsed.Preflight != nil:
		return runPreflight(ctx, parsed.Preflight)
	case parsed.Build != nil:
		return release.Build(ctx, release.BuildArgs{Arch: parsed.Build.Arch, Version: parsed.Build.Version,
			Out: parsed.Build.Out, ScratchRoot: parsed.Build.ScratchRoot, Rehearsal: parsed.Build.Rehearsal},
			os.Stdout, os.Stderr)
	case parsed.Verify != nil:
		msb := parsed.Verify.MsbBin
		if msb == "" {
			if found, err := exec.LookPath("msb"); err == nil {
				msb = found
			} else {
				msb = "/missing-msb"
			}
		}
		arch, err := release.ParseArch(parsed.Verify.Arch)
		if err != nil {
			return verifyFailure(err)
		}
		return release.VerifyRun(ctx, release.VerifyRequest{Version: parsed.Verify.Version, Arch: arch,
			AssetsDir: parsed.Verify.AssetsDir, MsbBin: msb, Boot: parsed.Verify.Boot}, os.Stdout, os.Stderr)
	case parsed.Package != nil:
		arch, err := release.ParseArch(parsed.Package.Arch)
		if err != nil {
			return operationsFailure("package", err)
		}
		release.SetUmask()
		if err := release.PackageStandard(ctx, release.PackageRequest{Layout: parsed.Package.Layout,
			DockerRef: parsed.Package.DockerRef, Archive: parsed.Package.Archive, Version: parsed.Package.Version,
			Arch: arch, Out: parsed.Package.Out}, parsed.Package.Rehearsal); err != nil {
			return operationsFailure("package", err)
		}
		return 0
	case parsed.PublishPlatform != nil:
		arch, err := release.ParseArch(parsed.PublishPlatform.Arch)
		if err != nil {
			return operationsFailure("publish-platform", err)
		}
		release.SetUmask()
		if err := release.PublishStandard(ctx, release.PlatformPublishRequest{Layout: parsed.PublishPlatform.Layout,
			Metadata: parsed.PublishPlatform.Metadata, Image: parsed.PublishPlatform.Image,
			Tag: parsed.PublishPlatform.Tag, Arch: arch}); err != nil {
			return operationsFailure("publish-platform", err)
		}
		return 0
	case parsed.Prepare != nil:
		release.SetUmask()
		if err := release.PrepareRelease(ctx, release.PrepareRequest{Version: parsed.Prepare.Version,
			SourceSha: parsed.Prepare.SourceSHA, RunID: parsed.Prepare.RunID,
			RunAttempt: parsed.Prepare.RunAttempt, PlatformDir: parsed.Prepare.PlatformDirs,
			Out: parsed.Prepare.Out}); err != nil {
			return operationsFailure("prepare", err)
		}
		return 0
	case parsed.Publish != nil:
		release.SetUmask()
		if err := release.PublishRelease(ctx, release.PublishRequest{State: parsed.Publish.State}); err != nil {
			return operationsFailure("publish", err)
		}
		return 0
	case parsed.Download != nil:
		arch, err := release.ParseArch(parsed.Download.Arch)
		if err != nil {
			return operationsFailure("download", err)
		}
		release.SetUmask()
		if err := release.DownloadRelease(ctx, release.DownloadRequest{Version: parsed.Download.Version,
			Arch: arch, Out: parsed.Download.Out}); err != nil {
			return operationsFailure("download", err)
		}
		return 0
	case parsed.Storage != nil:
		release.SetUmask()
		snapshot, err := release.MeasureStorage(ctx, parsed.Storage.Scratch, parsed.Storage.Output)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "storage: %v\n", err)
			return 1
		}
		encoded, _ := jsonMarshalIndent(snapshot.JSON())
		_, _ = os.Stdout.Write(encoded)
		return 0
	case parsed.Capacity != nil && parsed.Capacity.Check != nil:
		return runCapacity(parsed.Capacity.Check)
	case parsed.Transports != nil:
		return runTransports(ctx, parsed.Transports)
	case parsed.CheckCIBootEvidence != nil:
		return runCheckCIBootEvidence(ctx, parsed.CheckCIBootEvidence)
	case parsed.PrepareCIDaemon != nil:
		if err := release.PrepareCIDaemon(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "prepare-ci-daemon: %v\n", err)
			return 1
		}
		return 0
	case parsed.OpenKVM != nil:
		if err := release.OpenKVM(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "open-kvm: %v\n", err)
			return 1
		}
		return 0
	case parsed.PublicDownload != nil:
		limit := parsed.PublicDownload.Limit
		if limit == 0 {
			limit = release.JSONCap
		}
		if err := release.PublicDownload(ctx, parsed.PublicDownload.Name, parsed.PublicDownload.Version,
			parsed.PublicDownload.Out, limit); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "public-download: %v\n", err)
			return 1
		}
		return 0
	case parsed.VerifyAttestation != nil:
		return runVerifyAttestation(ctx, parsed.VerifyAttestation)
	case parsed.ParseVersion != nil:
		if _, err := release.ParseVersion(parsed.ParseVersion.Value); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "content: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(os.Stdout, parsed.ParseVersion.Value)
		return 0
	case parsed.Selections != nil:
		selected, err := release.Selections()
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "selections: %v\n", err)
			return 1
		}
		encoded, _ := jsonMarshalCompact(selected)
		_, _ = os.Stdout.Write(append(encoded, '\n'))
		return 0
	case parsed.HTTPControls != nil:
		if err := release.RunHTTPControls(ctx); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "release-http-controls: %v\n", err)
			return 1
		}
		return 0
	}
	parser.WriteHelp(os.Stderr)
	return 2
}

func marshalIndent(value any) ([]byte, error) {
	return json.MarshalIndent(value, "", "  ")
}

func jsonMarshalIndent(value any) ([]byte, error) {
	encoded, err := marshalIndent(value)
	return append(encoded, '\n'), err
}

func jsonMarshalCompact(value any) ([]byte, error) {
	return json.Marshal(value)
}

func operationsFailure(command string, err error) int {
	_, _ = fmt.Fprintf(os.Stderr, "release %s: %v\n", command, err)
	return 1
}

func verifyFailure(err error) int {
	_, _ = fmt.Fprintf(os.Stderr, "verify-release: %v; retained evidence: None\n", err)
	return 1
}

func runContent(ctx context.Context, command *contentCommand) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintf(os.Stderr, "content: %v\n", err)
		return 1
	}
	switch {
	case command.Inventory != nil:
		arch, err := release.ParseArch(command.Inventory.Arch)
		if err != nil {
			return fail(err)
		}
		graph, err := release.InventoryLayout(command.Inventory.Layout, arch, false)
		if err != nil {
			return fail(err)
		}
		if command.Inventory.NormalizeRoot {
			if err := release.NormalizeRoot(command.Inventory.Layout, graph); err != nil {
				return fail(err)
			}
		}
		if err := release.AtomicJSON(command.Inventory.Output, graph.JSON()); err != nil {
			return fail(err)
		}
		return 0
	case command.VerifyArchive != nil:
		graphValue, err := release.ReadJSON(command.VerifyArchive.Graph)
		if err != nil {
			return fail(err)
		}
		graph, err := release.ParseImageGraph(graphValue)
		if err != nil {
			return fail(err)
		}
		if _, err := release.VerifyArchive(command.VerifyArchive.Archive, graph); err != nil {
			return fail(err)
		}
		return 0
	case command.Compare != nil:
		registryValue, err := release.ReadJSON(command.Compare.Registry)
		if err != nil {
			return fail(err)
		}
		registry, err := release.ParseImageGraph(registryValue)
		if err != nil {
			return fail(err)
		}
		archiveValue, err := release.ReadJSON(command.Compare.Archive)
		if err != nil {
			return fail(err)
		}
		archive, err := release.ParseImageGraph(archiveValue)
		if err != nil {
			return fail(err)
		}
		if err := release.ComparePlatforms(ctx, registry, archive); err != nil {
			return fail(err)
		}
		return 0
	case command.AssembleRelease != nil:
		platforms := make([]release.PlatformInventory, 0, len(command.AssembleRelease.PlatformJSON))
		for _, path := range command.AssembleRelease.PlatformJSON {
			value, err := release.ReadJSON(path)
			if err != nil {
				return fail(err)
			}
			platform, err := release.ParsePlatformInventory(value)
			if err != nil {
				return fail(err)
			}
			platforms = append(platforms, platform)
		}
		digest, err := release.CheckIndex(command.AssembleRelease.IndexRaw, platforms)
		if err != nil {
			return fail(err)
		}
		version, err := release.ParseVersion(command.AssembleRelease.Version)
		if err != nil {
			return fail(err)
		}
		metadata := release.ReleaseMetadata{Version: version, SourceSha: command.AssembleRelease.SourceSHA,
			RunID: command.AssembleRelease.RunID, RunAttempt: command.AssembleRelease.RunAttempt,
			IndexDigest: digest, Platforms: platforms}
		parsed, err := release.ParseReleaseMetadata(metadata.JSON())
		if err != nil {
			return fail(err)
		}
		if err := release.AtomicJSON(command.AssembleRelease.Output, parsed.JSON()); err != nil {
			return fail(err)
		}
		return 0
	case command.CheckRelease != nil:
		releaseMetadata, err := release.ParseRelease(command.CheckRelease.Release)
		if err != nil {
			return fail(err)
		}
		encoded, _ := jsonMarshalCompact(releaseMetadata.JSON())
		_, _ = os.Stdout.Write(append(encoded, '\n'))
		return 0
	case command.AssembleArchive != nil:
		releaseMetadata, err := release.ParseRelease(command.AssembleArchive.Release)
		if err != nil {
			return fail(err)
		}
		arch, err := release.ParseArch(command.AssembleArchive.Arch)
		if err != nil {
			return fail(err)
		}
		platform, err := releaseMetadata.Platform(arch)
		if err != nil {
			return fail(err)
		}
		if err := release.AssembleArchive(ctx, platform, command.AssembleArchive.AssetsDir,
			command.AssembleArchive.Output); err != nil {
			return fail(err)
		}
		return 0
	case command.CheckEvidence != nil:
		if err := release.CheckEvidence(command.CheckEvidence.Release,
			command.CheckEvidence.EvidenceDir); err != nil {
			return fail(err)
		}
		return 0
	}
	_, _ = fmt.Fprintln(os.Stderr, "content: a subcommand is required")
	return 2
}

func runPreflight(ctx context.Context, command *preflightCommand) int {
	release.SetUmask()
	evidence, err := release.PreflightRun(ctx, release.PreflightArgs{Version: command.Version,
		SourceSha: command.SourceSHA, RunID: command.RunID, RunAttempt: command.RunAttempt, Out: command.Out})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "preflight: %v\n", err)
		return 1
	}
	encoded, _ := jsonMarshalCompact(evidence)
	_, _ = os.Stdout.Write(append(encoded, '\n'))
	return 0
}

func runCapacity(command *capacityCheckCommand) int {
	statsValue, err := release.ReadJSON(command.DaemonStats)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "capacity: %v\n", err)
		return 1
	}
	scratch, daemon, err := release.Snapshot(statsValue)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "capacity: %v\n", err)
		return 1
	}
	uncompressed, compressed, build := command.UncompressedCap, command.CompressedCap, command.BuildCap
	if uncompressed == 0 {
		uncompressed = 8 * release.GIB
	}
	if compressed == 0 {
		compressed = 4 * release.GIB
	}
	if build == 0 {
		build = 25 * release.GIB
	}
	var tarBytes *int64
	if command.TarBytes >= 0 {
		value := command.TarBytes
		tarBytes = &value
	}
	result, err := release.CapacityCheck(command.Phase, scratch, daemon, uncompressed, compressed, build, tarBytes)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "capacity: %v\n", err)
		return 1
	}
	encoded, _ := jsonMarshalIndent(result)
	_, _ = os.Stdout.Write(encoded)
	return 0
}

func runTransports(ctx context.Context, command *transportsCommand) int {
	arch, err := release.ParseArch(command.Arch)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "transport: %v; retained None\n", err)
		return 1
	}
	if err := os.MkdirAll(command.ScratchRoot, 0o777); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "transport: %v; retained None\n", err)
		return 1
	}
	created, err := os.MkdirTemp(command.ScratchRoot, "transport-")
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "transport: %v; retained None\n", err)
		return 1
	}
	scratch, err := filepath.EvalSymlinks(created)
	if err != nil {
		scratch = created
	}
	if absolute, err := filepath.Abs(scratch); err == nil {
		scratch = absolute
	}
	var controls *release.Controls
	result := 0
	msb := ""
	if command.MsbBin != "" {
		resolved, err := filepath.EvalSymlinks(command.MsbBin)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "transport: %v; retained %s\n", err, scratch)
			return 1
		}
		if absolute, err := filepath.Abs(resolved); err == nil {
			resolved = absolute
		}
		msb = resolved
	}
	controls, err = release.NewControls(ctx, scratch, arch, msb)
	var runErr error
	if err != nil {
		runErr = err
	} else {
		runErr = controls.Execute(ctx, command.Layout)
		if runErr == nil {
			runErr = controls.Cleanup(ctx)
			if runErr == nil {
				controls = nil
				_, _ = fmt.Fprintf(os.Stdout, "fixture transports passed; retained evidence: %s\n", scratch)
			}
		}
	}
	if runErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "transport: %v; retained %s\n", runErr, scratch)
		result = 1
	}
	if controls != nil {
		if cleanupErr := controls.Cleanup(ctx); cleanupErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "cleanup: %v; retained %s\n", cleanupErr, scratch)
			result = 1
		}
	}
	return result
}

func runCheckCIBootEvidence(ctx context.Context, command *checkCIBootEvidenceCommand) int {
	sourceWrapper := filepath.Join(command.SourceRoot, "script", "release", "avm-release.sh")
	if command.SourceRoot != "" && filepath.Clean(command.SourceRoot) != filepath.Clean(release.Root) {
		if info, err := os.Stat(sourceWrapper); err == nil && info.Mode().IsRegular() {
			child := exec.CommandContext(ctx, "bash", sourceWrapper, "check-ci-boot-evidence",
				command.SourceRoot, command.OriginalAssets, command.EvidenceDir, command.Version, command.SourceSHA)
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			child.Env = os.Environ()
			if err := child.Run(); err != nil {
				var exitError *exec.ExitError
				if errors.As(err, &exitError) {
					return exitError.ExitCode()
				}
				_, _ = fmt.Fprintf(os.Stderr, "check-ci-boot-evidence: %v\n", err)
				return 1
			}
			return 0
		}
	}
	if err := release.CheckCIBootEvidence(ctx, release.CheckCIBootEvidenceArgs{
		SourceRoot: command.SourceRoot, OriginalAssets: command.OriginalAssets,
		EvidenceDir: command.EvidenceDir, Version: command.Version, SourceSha: command.SourceSHA}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "check-ci-boot-evidence: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(os.Stdout, "staged amd64 success record and every inventoried log verified")
	return 0
}

func runVerifyAttestation(ctx context.Context, command *verifyAttestationCommand) int {
	options := release.AttestationOptions{Predicate: command.Predicate, Output: command.Output,
		SPDXFile: command.SPDXFile}
	if command.SourceSHA != "" {
		value := command.SourceSHA
		options.SourceSHA = &value
	}
	if command.Digest != "" {
		digest, err := release.ParseSha256(command.Digest)
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "verify-attestation: %v\n", err)
			return 1
		}
		options.Digest = &digest
	}
	if command.Invocation != "" {
		value := command.Invocation
		options.Invocation = &value
	}
	if err := release.VerifyAttestation(ctx, command.Subject, command.Bundle, options); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "verify-attestation: %v\n", err)
		return 1
	}
	return 0
}
