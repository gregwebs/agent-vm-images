package parentpins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gregwebs/agent-vm-images/internal/baseinputs"
)

func hashSHA256(raw []byte) []byte {
	sum := sha256.Sum256(raw)
	return sum[:]
}

func runCapture(argv []string, timeout time.Duration, env []string, stdin []byte) (string, string, int, error) {
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if env != nil {
		command.Env = env
	}
	if stdin != nil {
		command.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	status := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			status = exit.ExitCode()
		} else {
			return stdout.String(), stderr.String(), 1, err
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		return stdout.String(), stderr.String(), 124, errors.New("timed out")
	}
	return stdout.String(), stderr.String(), status, nil
}

func dockerJSON(reference string) ([]byte, any, error) {
	stdout, stderr, status, err := runCapture([]string{"docker", "buildx", "imagetools", "inspect", "--raw", reference}, 900*time.Second, nil, nil)
	if err != nil || status != 0 {
		detail := strings.TrimSpace(stderr)
		if detail == "" && err != nil {
			detail = err.Error()
		}
		return nil, nil, refusal("registry resolution failed for %s (%d): %s", reference, status, detail)
	}
	if stdout == "" {
		return nil, nil, refusal("registry returned no bytes for %s", reference)
	}
	parsed, err := strictJSON([]byte(stdout), "registry index "+reference)
	if err != nil {
		return nil, nil, err
	}
	return []byte(stdout), parsed, nil
}

func officialPlatformKey(value any, context string) (string, error) {
	record, err := members(value, context)
	if err != nil {
		return "", err
	}
	if record["os"] != "linux" {
		return "", nil
	}
	architecture, _ := record["architecture"].(string)
	if architecture == "amd64" {
		if _, present := record["variant"]; present {
			return "", refusal("%s: amd64 must not declare a variant", context)
		}
		return "linux/amd64", nil
	}
	if architecture == "arm64" {
		if record["variant"] != "v8" {
			return "", refusal("%s: official arm64 must declare variant v8", context)
		}
		return "linux/arm64", nil
	}
	return "", nil
}

func releasedPlatformKey(value any, context string) (string, error) {
	record, err := members(value, context)
	if err != nil {
		return "", err
	}
	architecture, _ := record["architecture"].(string)
	if record["os"] != "linux" || (architecture != "amd64" && architecture != "arm64") {
		return "", nil
	}
	if _, present := record["variant"]; present {
		return "", refusal("%s: a released platform must not declare a variant", context)
	}
	return "linux/" + architecture, nil
}

func indexChildren(raw []byte, parsed any, context string, keyer func(any, string) (string, error)) (map[string]map[string]any, error) {
	membersMap, err := members(parsed, context)
	if err != nil {
		return nil, err
	}
	schema, _ := numberInt(membersMap["schemaVersion"])
	if schema != 2 {
		return nil, refusal("%s: unsupported index schema", context)
	}
	mediaType, _ := membersMap["mediaType"].(string)
	if !containsString(IndexMediaTypes, mediaType) {
		return nil, refusal("%s: unsupported index media type", context)
	}
	manifestsRaw, err := sequence(membersMap["manifests"], context+" manifests")
	if err != nil {
		return nil, err
	}
	children := map[string]map[string]any{}
	for _, descriptorRaw := range manifestsRaw {
		entry, err := members(descriptorRaw, context+" descriptor")
		if err != nil {
			return nil, err
		}
		childMediaType, _ := entry["mediaType"].(string)
		if !containsString(ManifestMediaTypes, childMediaType) {
			return nil, refusal("%s: unsupported child media type", context)
		}
		key, err := keyer(entry["platform"], context)
		if err != nil {
			return nil, err
		}
		if key == "" {
			continue
		}
		if _, duplicate := children[key]; duplicate {
			return nil, refusal("%s: duplicate %s child", context, key)
		}
		if _, err := parseDigest(entry["digest"]); err != nil {
			return nil, err
		}
		children[key] = entry
	}
	return children, nil
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func requirePlatforms(children map[string]any, platforms []string, context string) error {
	if len(children) != len(platforms) {
		return refusal("%s: exactly %s children are required", context, strings.Join(platforms, ", "))
	}
	for _, platform := range platforms {
		if _, ok := children[platform]; !ok {
			return refusal("%s: exactly %s children are required", context, strings.Join(platforms, ", "))
		}
	}
	return nil
}

func fetchChild(repository string, descriptor map[string]any, context string) (map[string]any, error) {
	digest, err := parseDigest(descriptor["digest"])
	if err != nil {
		return nil, err
	}
	raw, parsed, err := dockerJSON(repository + "@" + string(digest))
	if err != nil {
		return nil, err
	}
	if digestOf(raw) != digest {
		return nil, refusal("%s: child bytes do not hash to %s", context, digest)
	}
	child, err := members(parsed, context+" child")
	if err != nil {
		return nil, err
	}
	schema, _ := numberInt(child["schemaVersion"])
	mediaType, _ := child["mediaType"].(string)
	if schema != 2 || !containsString(ManifestMediaTypes, mediaType) {
		return nil, refusal("%s: unsupported child manifest", context)
	}
	return child, nil
}

func annotation(descriptor, child map[string]any, key, context string) (string, error) {
	values := []string{}
	for _, sourceRaw := range []any{descriptor["annotations"], child["annotations"]} {
		source, ok := sourceRaw.(map[string]any)
		if !ok {
			continue
		}
		value, present := source[key]
		if !present || value == nil {
			continue
		}
		text, ok := value.(string)
		if !ok || text == "" {
			return "", refusal("%s: %s annotation must be a nonempty string", context, key)
		}
		values = append(values, text)
	}
	if len(values) == 0 {
		return "", refusal("%s: missing %s annotation", context, key)
	}
	for _, value := range values[1:] {
		if value != values[0] {
			return "", refusal("%s: conflicting %s annotations", context, key)
		}
	}
	return values[0], nil
}

func (policy OfficialPolicy) verification(reviewedOn Date) HashOnly {
	return HashOnly{ReviewedOn: reviewedOn, Reason: HashOnlyReasons[policy.Name],
		Evidence: append([]string{}, HashOnlyEvidence...), Reassess: HashOnlyReassess}
}

func resolveOfficial(policy OfficialPolicy, resolvedOn Date) (Pin, string, error) {
	repository, tag, _ := strings.Cut(policy.Tag, ":")
	raw, parsed, err := dockerJSON(policy.Tag)
	if err != nil {
		return Pin{}, "", err
	}
	indexDigest := digestOf(raw)
	children, err := indexChildren(raw, parsed, policy.Name+" index", officialPlatformKey)
	if err != nil {
		return Pin{}, "", err
	}
	childrenAny := map[string]any{}
	for key, value := range children {
		childrenAny[key] = value
	}
	if err := requirePlatforms(childrenAny, OfficialPlatforms, policy.Name+" index"); err != nil {
		return Pin{}, "", err
	}
	platforms := map[string]OfficialPlatform{}
	for _, platform := range OfficialPlatforms {
		descriptor := children[platform]
		child, err := fetchChild(repository, descriptor, policy.Name+" "+platform)
		if err != nil {
			return Pin{}, "", err
		}
		source, err := annotation(descriptor, child, "org.opencontainers.image.source", policy.Name+" "+platform)
		if err != nil {
			return Pin{}, "", err
		}
		revision, err := annotation(descriptor, child, "org.opencontainers.image.revision", policy.Name+" "+platform)
		if err != nil {
			return Pin{}, "", err
		}
		created, err := annotation(descriptor, child, "org.opencontainers.image.created", policy.Name+" "+platform)
		if err != nil {
			return Pin{}, "", err
		}
		if err := checkSource(source, policy, revision); err != nil {
			return Pin{}, "", err
		}
		manifestDigest, err := parseDigest(descriptor["digest"])
		if err != nil {
			return Pin{}, "", err
		}
		parsedRevision, err := parseRevision(revision)
		if err != nil {
			return Pin{}, "", err
		}
		parsedCreated, err := parseTimestamp(created)
		if err != nil {
			return Pin{}, "", err
		}
		platforms[platform] = OfficialPlatform{Manifest: manifestDigest, Revision: parsedRevision, Source: source, Created: parsedCreated}
	}
	parsedRepository, err := parseRepository(repository)
	if err != nil {
		return Pin{}, "", err
	}
	reference := PinnedReference{Repository: parsedRepository, Tag: tag, Digest: indexDigest}
	return Pin{Official: &OfficialPin{Reference: reference, ExpectedSource: policy.ExpectedSource,
		Platforms: platforms, Verification: policy.verification(resolvedOn), ResolvedOn: resolvedOn}}, "resolved by tag", nil
}

// --- released-standard authentication --------------------------------------

func releaseBinary(root string) (string, error) {
	if configured := os.Getenv("AVM_RELEASE_BIN"); configured != "" {
		return configured, nil
	}
	wrapper := filepath.Join(root, "script", "release", "avm-release.sh")
	if info, err := os.Stat(wrapper); err == nil && info.Mode().IsRegular() {
		stdout, _, status, err := runCapture([]string{"/bin/bash", wrapper, "--print-binary"}, 60*time.Second, nil, nil)
		if err == nil && status == 0 {
			if trimmed := strings.TrimSpace(stdout); trimmed != "" {
				return trimmed, nil
			}
		}
	}
	if found, err := exec.LookPath("avm-release"); err == nil {
		return found, nil
	}
	return "", refusal("cannot locate the avm-release binary")
}

func runRelease(root string, arguments ...string) (string, string, int, error) {
	binary, err := releaseBinary(root)
	if err != nil {
		return "", "", 1, err
	}
	return runCapture(append([]string{binary}, arguments...), 0, nil, nil)
}

func external(contextLabel string, action func() (string, string, int, error)) error {
	stdout, stderr, status, err := action()
	if err != nil {
		var refusalErr *Refusal
		if errors.As(err, &refusalErr) {
			return err
		}
		return refusal("%s failed: %s", contextLabel, err.Error())
	}
	if status != 0 {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = fmt.Sprintf("exit status %d", status)
		}
		return refusal("%s failed (%d): %s", contextLabel, status, detail)
	}
	_ = stdout
	return nil
}

func publicDownload(root, name, version, out string) error {
	return external("download of "+name, func() (string, string, int, error) {
		return runRelease(root, "public-download", "--name", name, "--version", version, "--out", out)
	})
}

type verifyOptions struct {
	SourceSHA  *string
	Digest     *Digest
	Predicate  string
	Invocation string
}

func verifyAttestation(root, subject, bundle string, options verifyOptions) error {
	argv := []string{"verify-attestation", "--subject", subject, "--bundle", bundle}
	if options.SourceSHA != nil {
		argv = append(argv, "--source-sha", *options.SourceSHA)
	}
	if options.Digest != nil {
		argv = append(argv, "--digest", string(*options.Digest))
	}
	if options.Predicate != "" {
		argv = append(argv, "--predicate", options.Predicate)
	}
	if options.Invocation != "" {
		argv = append(argv, "--invocation", options.Invocation)
	}
	return external("attestation verification", func() (string, string, int, error) {
		return runRelease(root, argv...)
	})
}

func downloadReleaseAssets(root, version, scratch string) error {
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"release.json", "release-metadata.sigstore.json", "release-index.sigstore.json"} {
		if err := publicDownload(root, name, version, scratch); err != nil {
			return err
		}
	}
	return nil
}

func boundReleasePlatform(value any, context string) (string, Digest, string, error) {
	membersMap, err := members(value, context)
	if err != nil {
		return "", "", "", err
	}
	if membersMap["product"] != "standard" {
		return "", "", "", refusal("%s: not a standard product inventory", context)
	}
	graph, err := members(membersMap["graph"], context+" graph")
	if err != nil {
		return "", "", "", err
	}
	architecture, _ := graph["architecture"].(string)
	if graph["os"] != "linux" || (architecture != "amd64" && architecture != "arm64") {
		return "", "", "", refusal("%s: unsupported platform", context)
	}
	manifest, err := members(graph["manifest"], context+" manifest")
	if err != nil {
		return "", "", "", err
	}
	invocation, ok := membersMap["invocation_url"].(string)
	if !ok || invocation == "" {
		return "", "", "", refusal("%s: invocation URL is required", context)
	}
	selections, err := members(membersMap["selections"], context+" selections")
	if err != nil {
		return "", "", "", err
	}
	if len(selections) == 0 {
		return "", "", "", refusal("%s: empty selection record", context)
	}
	for _, item := range selections {
		if text, ok := item.(string); !ok || text == "" {
			return "", "", "", refusal("%s: empty selection record", context)
		}
	}
	digest, err := parseDigest(manifest["digest"])
	if err != nil {
		return "", "", "", err
	}
	return architecture, digest, invocation, nil
}

func pythonRepr(value any) string {
	if text, ok := value.(string); ok {
		return "'" + text + "'"
	}
	return fmt.Sprintf("%v", value)
}

func resolveRelease(root, version, scratch string, expectedDigest *Digest, repository string, resolvedOn Date) (Pin, string, error) {
	if err := downloadReleaseAssets(root, version, scratch); err != nil {
		return Pin{}, "", err
	}
	releasePath := filepath.Join(scratch, "release.json")
	metadataBundle := filepath.Join(scratch, "release-metadata.sigstore.json")
	indexBundle := filepath.Join(scratch, "release-index.sigstore.json")
	if err := verifyAttestation(root, releasePath, metadataBundle, verifyOptions{Predicate: ReleaseSLSA}); err != nil {
		return Pin{}, "", err
	}
	raw, err := os.ReadFile(releasePath)
	if err != nil {
		return Pin{}, "", err
	}
	releaseValue, err := strictJSON(raw, "release metadata")
	if err != nil {
		return Pin{}, "", err
	}
	release, err := members(releaseValue, "release metadata")
	if err != nil {
		return Pin{}, "", err
	}
	schema, _ := numberInt(release["schema_version"])
	if schema != 1 || release["product"] != "standard" {
		return Pin{}, "", refusal("release metadata is not a schema-1 standard release")
	}
	if release["version"] != version {
		return Pin{}, "", refusal("release metadata is version %s, not '%s'", pythonRepr(release["version"]), version)
	}
	sourceSHA, err := parseRevision(release["source_sha"])
	if err != nil {
		return Pin{}, "", err
	}
	indexDigest, err := parseDigest(release["index_digest"])
	if err != nil {
		return Pin{}, "", err
	}
	if expectedDigest != nil && indexDigest != *expectedDigest {
		return Pin{}, "", refusal("authenticated release index %s is not the expected %s", indexDigest, *expectedDigest)
	}
	runID, runIDOK := release["build_run_id"].(string)
	attempt, attemptOK := release["build_run_attempt"].(string)
	if !runIDOK || !attemptOK || !numberPattern.MatchString(runID) || !numberPattern.MatchString(attempt) {
		return Pin{}, "", refusal("release metadata carries no build run/attempt")
	}
	invocation := ReleaseSource + "/actions/runs/" + runID + "/attempts/" + attempt
	if release["invocation_url"] != invocation {
		return Pin{}, "", refusal("release invocation URL does not match its run/attempt")
	}
	if release["source_url"] != ReleaseSource {
		return Pin{}, "", refusal("release metadata source URL is not this repository")
	}
	if release["release_tag"] != "v"+version {
		return Pin{}, "", refusal("release metadata tag does not match its version")
	}
	platformsRaw, err := sequence(release["platforms"], "release platforms")
	if err != nil {
		return Pin{}, "", err
	}
	if len(platformsRaw) != 2 {
		return Pin{}, "", refusal("release metadata must describe exactly two platforms")
	}
	records := map[string]struct {
		architecture string
		manifest     Digest
		invocation   string
	}{}
	for _, value := range platformsRaw {
		architecture, manifest, platformInvocation, err := boundReleasePlatform(value, "release platform")
		if err != nil {
			return Pin{}, "", err
		}
		key := "linux/" + architecture
		if _, duplicate := records[key]; duplicate {
			return Pin{}, "", refusal("release metadata repeats the %s platform", key)
		}
		if platformInvocation != invocation {
			return Pin{}, "", refusal("release platform invocation URL disagrees with the release")
		}
		records[key] = struct {
			architecture string
			manifest     Digest
			invocation   string
		}{architecture, manifest, platformInvocation}
	}
	recordsAny := map[string]any{}
	for key := range records {
		recordsAny[key] = true
	}
	if err := requirePlatforms(recordsAny, ReleasePlatforms, "release metadata"); err != nil {
		return Pin{}, "", err
	}
	sourceSHAValue := string(sourceSHA)
	if err := verifyAttestation(root, releasePath, metadataBundle, verifyOptions{
		SourceSHA: &sourceSHAValue, Predicate: ReleaseSLSA, Invocation: invocation,
	}); err != nil {
		return Pin{}, "", err
	}
	digestCopy := indexDigest
	if err := verifyAttestation(root, "oci://"+repository+"@"+string(indexDigest), indexBundle, verifyOptions{
		SourceSHA: &sourceSHAValue, Digest: &digestCopy, Predicate: ReleaseSLSA, Invocation: invocation,
	}); err != nil {
		return Pin{}, "", err
	}
	rawIndex, parsedIndex, err := dockerJSON(repository + "@" + string(indexDigest))
	if err != nil {
		return Pin{}, "", err
	}
	if digestOf(rawIndex) != indexDigest {
		return Pin{}, "", refusal("registry index bytes do not hash to the authenticated digest")
	}
	children, err := indexChildren(rawIndex, parsedIndex, "released standard index", releasedPlatformKey)
	if err != nil {
		return Pin{}, "", err
	}
	childrenAny := map[string]any{}
	for key, value := range children {
		childrenAny[key] = value
	}
	if err := requirePlatforms(childrenAny, ReleasePlatforms, "released standard index"); err != nil {
		return Pin{}, "", err
	}
	for _, platform := range ReleasePlatforms {
		descriptor := children[platform]
		if _, err := fetchChild(repository, descriptor, "released standard "+platform); err != nil {
			return Pin{}, "", err
		}
		served, err := parseDigest(descriptor["digest"])
		if err != nil {
			return Pin{}, "", err
		}
		if served != records[platform].manifest {
			return Pin{}, "", refusal("%s: registry child %s is not the authenticated %s", platform, served, records[platform].manifest)
		}
	}
	parsedRepository, err := parseRepository(repository)
	if err != nil {
		return Pin{}, "", err
	}
	platforms := map[string]ReleasePlatform{}
	for _, platform := range ReleasePlatforms {
		platforms[platform] = ReleasePlatform{Manifest: records[platform].manifest}
	}
	releaseJSONDigest := digestOf(raw)
	pin := Pin{Release: &ReleasePinRecord{
		Reference: PinnedReference{Repository: parsedRepository, Digest: indexDigest},
		Version:   version, Platforms: platforms,
		Verification: GithubAttestation{Repository: ReleaseRepo, SignerWorkflow: ReleaseWorkflow,
			SourceRef: "refs/heads/main", SourceSHA: sourceSHA,
			ReleaseJSONSHA256: releaseJSONDigest, InvocationURL: invocation},
		ResolvedOn: resolvedOn,
	}}
	return pin, "authenticated v" + version + " at " + invocation, nil
}

// --- Debian apt policy extraction -------------------------------------------

func extractAptPolicy(root string, pin *OfficialPin, scratch string) (map[string][]byte, error) {
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return nil, err
	}
	trees := map[string]AptTree{}
	for _, platform := range OfficialPlatforms {
		arch := strings.Split(platform, "/")[1]
		reference := string(pin.Reference.Repository) + "@" + string(pin.Platforms[platform].Manifest)
		_, stderr, status, err := runCapture([]string{"docker", "pull", "--platform", platform, reference}, 1800*time.Second, nil, nil)
		if err != nil || status != 0 {
			detail := strings.TrimSpace(stderr)
			return nil, refusal("cannot pull %s: %s", reference, detail)
		}
		createdOut, createdErr, createdStatus, createdRunErr := runCapture([]string{"docker", "create", "--platform", platform, reference}, 600*time.Second, nil, nil)
		if createdRunErr != nil || createdStatus != 0 || strings.TrimSpace(createdOut) == "" {
			detail := strings.TrimSpace(createdErr)
			return nil, refusal("cannot create %s: %s", reference, detail)
		}
		container := strings.TrimSpace(createdOut)
		tree, extractErr := func() (AptTree, error) {
			defer func() {
				_, _, _, _ = runCapture([]string{"docker", "rm", "-f", container}, 300*time.Second, nil, nil)
			}()
			target := filepath.Join(scratch, arch)
			if err := os.Mkdir(target, 0o755); err != nil {
				return AptTree{}, err
			}
			for _, pair := range []struct{ source, destination string }{
				{container + ":/etc/apt", filepath.Join(target, "apt")},
				{container + ":/usr/share/keyrings", filepath.Join(target, "keyrings")},
			} {
				_, stderr, status, err := runCapture([]string{"docker", "cp", pair.source, pair.destination}, 600*time.Second, nil, nil)
				if err != nil || status != 0 {
					return AptTree{}, refusal("cannot extract %s: %s", pair.source, strings.TrimSpace(stderr))
				}
			}
			return readAptTree(filepath.Join(target, "apt"), filepath.Join(target, "keyrings"))
		}()
		if extractErr != nil {
			return nil, extractErr
		}
		trees[arch] = tree
	}
	if err := checkDebianPolicy(trees["amd64"].Sources); err != nil {
		return nil, err
	}
	if !bytes.Equal(trees["amd64"].Sources, trees["arm64"].Sources) {
		return nil, refusal("amd64 and arm64 parent apt sources differ")
	}
	if !equalKeyrings(trees["amd64"].Keyrings, trees["arm64"].Keyrings) {
		return nil, refusal("amd64 and arm64 parent keyrings differ")
	}
	return map[string][]byte{
		DebianSources: trees["amd64"].Sources,
		Keyrings:      keyringsText(trees["amd64"].Keyrings),
	}, nil
}

func equalKeyrings(left, right map[string][]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for path, raw := range left {
		other, ok := right[path]
		if !ok || !bytes.Equal(raw, other) {
			return false
		}
	}
	return true
}

// --- git helpers ------------------------------------------------------------

func gitCommand(root string, arguments []string, environment []string, stdin []byte) (string, error) {
	argv := append([]string{"git", "-C", root}, arguments...)
	var env []string
	if environment != nil {
		env = append(os.Environ(), environment...)
	}
	stdout, stderr, status, err := runCapture(argv, 0, env, stdin)
	if err != nil {
		return "", refusal("git %s failed (%d): %s", arguments[0], status, err.Error())
	}
	if status != 0 {
		return "", refusal("git %s failed (%d): %s", arguments[0], status, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

func candidateIndex(root string, staged map[string][]byte, tracked []string, index string) ([]string, error) {
	gitDirText, err := gitCommand(root, []string{"rev-parse", "--absolute-git-dir"}, nil, nil)
	if err != nil {
		return nil, err
	}
	gitDir := strings.TrimSpace(gitDirText)
	environment := []string{"GIT_INDEX_FILE=" + index}
	committedIndex := filepath.Join(gitDir, "index")
	if info, statErr := os.Stat(committedIndex); statErr == nil && info.Mode().IsRegular() {
		raw, readErr := os.ReadFile(committedIndex)
		if readErr != nil {
			return nil, readErr
		}
		if writeErr := os.WriteFile(index, raw, 0o600); writeErr != nil {
			return nil, writeErr
		}
	} else {
		if _, err := gitCommand(root, []string{"read-tree", "HEAD"}, environment, nil); err != nil {
			return nil, err
		}
	}
	trackedSet := map[string]bool{}
	for _, path := range tracked {
		trackedSet[path] = true
	}
	published := []string{}
	for path := range staged {
		if strings.HasPrefix(path, "images/") {
			published = append(published, path)
		}
	}
	sort.Strings(published)
	extra := []string{}
	for _, path := range published {
		if !trackedSet[path] {
			extra = append(extra, path)
		}
	}
	if len(extra) > 0 {
		blobText, err := gitCommand(root, []string{"hash-object", "--stdin"}, nil, []byte{})
		if err != nil {
			return nil, err
		}
		blob := strings.TrimSpace(blobText)
		for _, path := range extra {
			entry := "100644," + blob + "," + path
			if _, err := gitCommand(root, []string{"update-index", "--add", "--cacheinfo", entry}, environment, nil); err != nil {
				return nil, err
			}
		}
	}
	return environment, nil
}

func baseInputIdentity(root string, staged map[string][]byte, out string) (map[string][]byte, error) {
	parent := filepath.Dir(out)
	base := filepath.Base(out)
	tree := filepath.Join(parent, base+".base-inputs")
	rendered := filepath.Join(parent, base+".base-inputs.out")
	index := filepath.Join(parent, base+".base-inputs.index")
	for _, scratch := range []string{tree, rendered, index} {
		if _, err := os.Lstat(scratch); err == nil {
			return nil, refusal("refusing an existing base-input scratch path: %s", scratch)
		}
	}
	pathspecs := []string{}
	for _, name := range baseinputs.InputRoots {
		pathspecs = append(pathspecs, "images/"+name)
	}
	lsOut, err := gitCommand(root, append([]string{"ls-files", "-z", "--"}, pathspecs...), nil, nil)
	if err != nil {
		return nil, err
	}
	tracked := []string{}
	for _, entry := range strings.Split(lsOut, "\x00") {
		if entry != "" {
			tracked = append(tracked, entry)
		}
	}
	if len(tracked) == 0 {
		return nil, refusal("the tracked base input set is empty")
	}
	environment, err := candidateIndex(root, staged, tracked, index)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(tree, 0o755); err != nil {
		return nil, err
	}
	for _, path := range tracked {
		relative := strings.TrimPrefix(path, "images/")
		destination := filepath.Join(tree, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(destination, raw, 0o644); err != nil {
			return nil, err
		}
	}
	stagedPaths := make([]string, 0, len(staged))
	for path := range staged {
		stagedPaths = append(stagedPaths, path)
	}
	sort.Strings(stagedPaths)
	for _, path := range stagedPaths {
		if !strings.HasPrefix(path, "images/") {
			continue
		}
		relative := strings.TrimPrefix(path, "images/")
		destination := filepath.Join(tree, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(destination, staged[path], 0o644); err != nil {
			return nil, err
		}
	}
	manifest, err := baseinputs.RenderManifest(root, tree, environment)
	if err != nil {
		return nil, refusal("rendering the repository base identity failed: %s", err.Error())
	}
	identity := baseinputs.ManifestIdentity(manifest)
	extension, err := baseinputs.RenderExtension(root, identity)
	if err != nil {
		return nil, refusal("rendering the repository base identity failed: %s", err.Error())
	}
	return map[string][]byte{BaseManifest: manifest, Extension: extension}, nil
}

var _ = json.Marshal
