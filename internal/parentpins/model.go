// Package parentpins resolves, authenticates and stages the maintained parent-pin
// inventory (#95). It replaces script/dev/parent_pins.py and the body of
// script/dev/refresh-parent-pins.sh behind `avm-pin parent-pins` and
// `avm-pin refresh-parent-pins`.
package parentpins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gregwebs/agent-vm-images/internal/document"
)

const (
	Inventory               = "images/parent-pins.json"
	DebianSources           = "images/apt-policy/debian.sources"
	Keyrings                = "images/apt-policy/keyrings.sha256"
	AptGapOwner             = "https://github.com/gregwebs/agent-vm-images/issues/96"
	DebianPin               = "debian"
	GoPin                   = "golang-builder"
	ReleasePin              = "standard-release"
	ReleaseRepo             = "gregwebs/agent-vm-images"
	ReleaseWorkflow         = ReleaseRepo + "/.github/workflows/release-standard.yml"
	ReleaseSource           = "https://github.com/" + ReleaseRepo
	ReleaseSLSA             = "https://slsa.dev/provenance/v1"
	DebianTag               = "debian:13-slim"
	DebianSource            = "https://github.com/debuerreotype/docker-debian-artifacts.git"
	GoSource                = "https://github.com/docker-library/golang.git"
	StandardRepo            = "ghcr.io/gregwebs/agent-vm-standard"
	StandardVersion         = "0.1.3"
	StandardBootstrapDigest = "sha256:04701db70ef6c2c75078ca39a85ce4b4c15b04cacfea47836c2e5d113c4d42de"
	LocalBase               = "agent-vm-base:local"
	LayersReadme            = "examples/layers/README.md"
	BaseManifest            = "images/base-inputs.sha256"
	Extension               = "examples/base-extension/Dockerfile"
	DebianSignedBy          = "/usr/share/keyrings/debian-archive-keyring.pgp"
	HashOnlyReassess        = "Stop refresh if a supported verifiable signing scheme is published for this image"
)

var (
	Pins          = []string{DebianPin, GoPin, ReleasePin}
	PolicyFiles   = []string{DebianSources, Keyrings}
	LocalPins     = []string{DebianPin}
	DebianObjects = []struct {
		URI    string
		Suites []string
	}{
		{"http://deb.debian.org/debian", []string{"trixie", "trixie-updates"}},
		{"http://deb.debian.org/debian-security", []string{"trixie-security"}},
	}
	DebianComponents   = []string{"main"}
	IndexMediaTypes    = []string{"application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json"}
	ManifestMediaTypes = []string{"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"}
	OfficialPlatforms  = []string{"linux/amd64", "linux/arm64"}
	ReleasePlatforms   = []string{"linux/amd64", "linux/arm64"}
	HashOnlyEvidence   = []string{
		"https://docs.docker.com/engine/security/trust/",
		"https://www.docker.com/blog/docker-content-trust-retirement-and-migration-guidance/",
		"https://docs.docker.com/docker-hub/image-library/trusted-content/",
		"https://www.docker.com/blog/retiring-docker-content-trust/",
	}
	HashOnlyReasons = map[string]string{
		GoPin:     "Docker Official Image for Go, used only as the build-only compiler of the example layers' own helper modules. Same retired Docker Content Trust channel as the Debian parent and no published replacement signing scheme for this image; the reviewed choice is the registry digest plus the recorded source revision, which the build additionally cross-checks against the helper go.mod's toolchain line.",
		DebianPin: "Docker Official Image for Debian. Docker Content Trust, the scheme that signed official images, is retired and its DOI certificates expire; Docker points base image consumers at signed Docker Hardened Images and no supported replacement signing scheme is published for this image. The reviewed choice is the registry digest plus the recorded source revision and creation time, re-checked on every refresh.",
	}
	sha256Pattern         = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	revisionPattern       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	stampPattern          = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	imageName             = regexp.MustCompile(`^([a-z0-9][a-z0-9._/-]*):([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	createdPattern        = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)
	wordPattern           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	fromLine              = regexp.MustCompile(`(?i)^FROM(?:\s+(--?[a-z-]+=\S+\s+|--[a-z-]+=\S+\s+)*)?(\S+)(?:\s+AS\s+(\S+))?\s*$`)
	argLine               = regexp.MustCompile(`(?i)^ARG\s+(.+)$`)
	argReference          = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
	goTagPattern          = regexp.MustCompile(`^golang:([0-9]+\.[0-9]+\.[0-9]+)-trixie$`)
	goFragment            = regexp.MustCompile(`^([0-9a-f]{40}):([0-9]+\.[0-9]+)/trixie$`)
	repoPattern           = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*$`)
	recipePathPattern     = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	releaseVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	numberPattern         = regexp.MustCompile(`^[1-9][0-9]*$`)
)

type Refusal struct{ Message string }

func (r *Refusal) Error() string { return r.Message }

func refusal(format string, args ...any) error {
	return &Refusal{Message: fmt.Sprintf(format, args...)}
}

type Digest string

func parseDigest(value any) (Digest, error) {
	text, ok := value.(string)
	if !ok || !sha256Pattern.MatchString(text) {
		return "", refusal("invalid SHA-256 digest")
	}
	return Digest(text), nil
}

func digestOf(raw []byte) Digest {
	return Digest(fmt.Sprintf("sha256:%x", hashSHA256(raw)))
}

type SourceRevision string

func parseRevision(value any) (SourceRevision, error) {
	text, ok := value.(string)
	if !ok || !revisionPattern.MatchString(text) {
		return "", refusal("invalid 40-hex source revision")
	}
	return SourceRevision(text), nil
}

type Date string

func parseDate(value any) (Date, error) {
	text, ok := value.(string)
	if !ok || !stampPattern.MatchString(text) {
		return "", refusal("invalid YYYY-MM-DD date")
	}
	return Date(text), nil
}

type Timestamp string

func parseTimestamp(value any) (Timestamp, error) {
	text, ok := value.(string)
	if !ok || !createdPattern.MatchString(text) {
		return "", refusal("invalid RFC3339 creation timestamp")
	}
	return Timestamp(text), nil
}

type Repository string

func parseRepository(value any) (Repository, error) {
	text, ok := value.(string)
	if !ok || !repoPattern.MatchString(text) {
		return "", refusal("invalid image repository")
	}
	return Repository(text), nil
}

type PinnedReference struct {
	Repository Repository
	Tag        string
	Digest     Digest
}

func parsePinnedReference(value any, requireTag bool) (PinnedReference, error) {
	text, ok := value.(string)
	if !ok {
		return PinnedReference{}, refusal("invalid pinned reference")
	}
	name, rawDigest, found := strings.Cut(text, "@")
	if !found {
		return PinnedReference{}, refusal("a pinned reference must carry a digest")
	}
	if match := imageName.FindStringSubmatch(name); match != nil {
		if !requireTag {
			return PinnedReference{}, refusal("this pin must reference a digest without a tag")
		}
		repository, err := parseRepository(match[1])
		if err != nil {
			return PinnedReference{}, err
		}
		digest, err := parseDigest(rawDigest)
		if err != nil {
			return PinnedReference{}, err
		}
		return PinnedReference{Repository: repository, Tag: match[2], Digest: digest}, nil
	}
	if requireTag {
		return PinnedReference{}, refusal("an official-image reference requires an explicit tag")
	}
	repository, err := parseRepository(name)
	if err != nil {
		return PinnedReference{}, err
	}
	digest, err := parseDigest(rawDigest)
	if err != nil {
		return PinnedReference{}, err
	}
	return PinnedReference{Repository: repository, Digest: digest}, nil
}

func (p PinnedReference) Text() string {
	tag := ""
	if p.Tag != "" {
		tag = ":" + p.Tag
	}
	return string(p.Repository) + tag + "@" + string(p.Digest)
}

type OfficialPlatform struct {
	Manifest Digest
	Revision SourceRevision
	Source   string
	Created  Timestamp
}

type ReleasePlatform struct{ Manifest Digest }

type HashOnly struct {
	ReviewedOn Date
	Reason     string
	Evidence   []string
	Reassess   string
}

type GithubAttestation struct {
	Repository        string
	SignerWorkflow    string
	SourceRef         string
	SourceSHA         SourceRevision
	ReleaseJSONSHA256 Digest
	InvocationURL     string
}

type OfficialPin struct {
	Reference      PinnedReference
	ExpectedSource string
	Platforms      map[string]OfficialPlatform
	Verification   HashOnly
	ResolvedOn     Date
}

type ReleasePinRecord struct {
	Reference    PinnedReference
	Version      string
	Platforms    map[string]ReleasePlatform
	Verification GithubAttestation
	ResolvedOn   Date
}

type Pin struct {
	Official *OfficialPin
	Release  *ReleasePinRecord
}

func (p Pin) Reference() PinnedReference {
	if p.Official != nil {
		return p.Official.Reference
	}
	return p.Release.Reference
}

func (p Pin) Kind() string {
	if p.Official != nil {
		return "docker-official-image"
	}
	return "repository-release"
}

type ParentSpec struct {
	Stage   *string
	Binding string
	Pin     string
}

type ParentInventory struct {
	Pins    map[string]Pin
	Recipes map[string][]ParentSpec
}

type FromInstruction struct {
	RawImage      string
	ResolvedImage string
	Stage         *string
	Platform      string
}

type OfficialPolicy struct {
	Name             string
	Tag              string
	ExpectedSource   string
	RevisionFragment bool
}

type Request struct {
	Pins      []string
	Bootstrap bool
	Version   string
}

func (r Request) Label() string {
	if r.Bootstrap {
		return "bootstrap"
	}
	return "refresh " + strings.Join(r.Pins, ", ")
}

// --- strict JSON ------------------------------------------------------------

func strictJSON(raw []byte, context string) (any, error) {
	if !utf8.Valid(raw) {
		return nil, refusal("%s: invalid JSON: invalid UTF-8", context)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := decodeStrict(decoder)
	if err != nil {
		var r *Refusal
		if errors.As(err, &r) {
			return nil, r
		}
		return nil, refusal("%s: invalid JSON: %s", context, err.Error())
	}
	if decoder.More() {
		return nil, refusal("%s: invalid JSON: extra data", context)
	}
	return value, nil
}

func decodeStrict(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		result := map[string]any{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, errors.New("expected a string key")
			}
			if _, duplicate := result[key]; duplicate {
				return nil, refusal("duplicate JSON key: %s", key)
			}
			value, err := decodeStrict(decoder)
			if err != nil {
				return nil, err
			}
			result[key] = value
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return result, nil
	case '[':
		result := []any{}
		for decoder.More() {
			value, err := decodeStrict(decoder)
			if err != nil {
				return nil, err
			}
			result = append(result, value)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unexpected delimiter %q", delim)
	}
}

func members(value any, context string) (map[string]any, error) {
	result, ok := value.(map[string]any)
	if !ok {
		return nil, refusal("%s: JSON object required", context)
	}
	return result, nil
}

func sequence(value any, context string) ([]any, error) {
	result, ok := value.([]any)
	if !ok {
		return nil, refusal("%s: JSON array required", context)
	}
	return result, nil
}

func exact(value any, keys []string, context string) (map[string]any, error) {
	result, err := members(value, context)
	if err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, key := range keys {
		wanted[key] = true
	}
	if len(result) != len(wanted) {
		return nil, refusal("%s: expected exactly %s", context, pythonList(sortedStrings(keys)))
	}
	for key := range result {
		if !wanted[key] {
			return nil, refusal("%s: expected exactly %s", context, pythonList(sortedStrings(keys)))
		}
	}
	return result, nil
}

func pythonList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func sortedStrings(values []string) []string {
	out := append([]string{}, values...)
	sort.Strings(out)
	return out
}

// --- Dockerfile FROM parsing ------------------------------------------------

func logicalInstructions(text string) []string {
	instructions := []string{}
	current := ""
	for _, line := range strings.Split(text, "\n") {
		stripped := strings.TrimSpace(line)
		if current == "" && (stripped == "" || strings.HasPrefix(stripped, "#")) {
			continue
		}
		trimmedRight := strings.TrimRight(line, " \t\r\n\v\f")
		if strings.HasSuffix(trimmedRight, "\\") {
			current += trimmedRight[:len(trimmedRight)-1]
			continue
		}
		current += line
		if strings.TrimSpace(current) != "" {
			instructions = append(instructions, strings.TrimSpace(current))
		}
		current = ""
	}
	if strings.TrimSpace(current) != "" {
		instructions = append(instructions, strings.TrimSpace(current))
	}
	return instructions
}

func globalArgs(instructions []string) map[string]string {
	defaults := map[string]string{}
	for _, instruction := range instructions {
		if strings.HasPrefix(strings.ToUpper(instruction), "FROM ") {
			break
		}
		match := argLine.FindStringSubmatch(instruction)
		if match == nil {
			continue
		}
		for _, declaration := range strings.Fields(match[1]) {
			name, defaultValue, found := strings.Cut(declaration, "=")
			if found {
				defaults[name] = defaultValue
			}
		}
	}
	return defaults
}

func parseFroms(text string) ([]FromInstruction, error) {
	instructions := logicalInstructions(text)
	defaults := globalArgs(instructions)
	result := []FromInstruction{}
	for _, instruction := range instructions {
		match := fromLine.FindStringSubmatch(instruction)
		if match == nil {
			continue
		}
		platform := ""
		flags := match[1]
		for _, flag := range strings.Fields(flags) {
			name, value, _ := strings.Cut(flag, "=")
			if strings.EqualFold(name, "--platform") {
				platform = value
			}
		}
		raw := match[2]
		resolved, err := resolveImage(raw, defaults)
		if err != nil {
			return nil, err
		}
		var stage *string
		if match[3] != "" {
			copied := match[3]
			stage = &copied
		}
		result = append(result, FromInstruction{RawImage: raw, ResolvedImage: resolved, Stage: stage, Platform: platform})
	}
	return result, nil
}

func parentFroms(text string) ([]FromInstruction, error) {
	froms, err := parseFroms(text)
	if err != nil {
		return nil, err
	}
	result := []FromInstruction{}
	for _, instruction := range froms {
		if instruction.ResolvedImage != "scratch" {
			result = append(result, instruction)
		}
	}
	return result, nil
}

func resolveImage(raw string, defaults map[string]string) (string, error) {
	if !strings.Contains(raw, "$") {
		return raw, nil
	}
	match := argReference.FindStringSubmatch(raw)
	if match == nil {
		return "", refusal("unresolved or nested FROM expansion: %s", raw)
	}
	name := match[1]
	value, ok := defaults[name]
	if !ok {
		return "", refusal("FROM references an undeclared or defaultless ARG: %s", name)
	}
	return value, nil
}

// --- inventory parsing ------------------------------------------------------

func parseVerification(value any) (any, error) {
	members, err := members(value, "verification")
	if err != nil {
		return nil, err
	}
	switch members["method"] {
	case "hash-only":
		fields, err := exact(value, []string{"method", "reviewed_on", "reason", "evidence", "reassess"}, "verification")
		if err != nil {
			return nil, err
		}
		evidenceRaw, err := sequence(fields["evidence"], "verification evidence")
		if err != nil {
			return nil, err
		}
		if len(evidenceRaw) == 0 {
			return nil, refusal("verification evidence must list URLs")
		}
		evidence := []string{}
		for _, item := range evidenceRaw {
			text, ok := item.(string)
			if !ok || text == "" {
				return nil, refusal("verification evidence must list URLs")
			}
			evidence = append(evidence, text)
		}
		reason, ok := fields["reason"].(string)
		if !ok || strings.TrimSpace(reason) == "" {
			return nil, refusal("a hash-only exception requires a reason")
		}
		reassess, ok := fields["reassess"].(string)
		if !ok || strings.TrimSpace(reassess) == "" {
			return nil, refusal("a hash-only exception requires a reassessment condition")
		}
		reviewedOn, err := parseDate(fields["reviewed_on"])
		if err != nil {
			return nil, err
		}
		return HashOnly{ReviewedOn: reviewedOn, Reason: reason, Evidence: evidence, Reassess: reassess}, nil
	case "github-attestation":
		fields, err := exact(value, []string{"method", "repository", "signer_workflow", "source_ref", "source_sha", "release_json_sha256", "invocation_url"}, "verification")
		if err != nil {
			return nil, err
		}
		for _, key := range []string{"repository", "signer_workflow", "invocation_url"} {
			if text, ok := fields[key].(string); !ok || text == "" {
				return nil, refusal("verification %s must be nonempty", key)
			}
		}
		if fields["repository"] != ReleaseRepo {
			return nil, refusal("verification repository must be %s", ReleaseRepo)
		}
		if fields["signer_workflow"] != ReleaseWorkflow {
			return nil, refusal("verification signer workflow must be %s", ReleaseWorkflow)
		}
		if fields["source_ref"] != "refs/heads/main" {
			return nil, refusal("verification source_ref must be refs/heads/main")
		}
		sourceSHA, err := parseRevision(fields["source_sha"])
		if err != nil {
			return nil, err
		}
		releaseJSON, err := parseDigest(fields["release_json_sha256"])
		if err != nil {
			return nil, err
		}
		return GithubAttestation{Repository: fields["repository"].(string), SignerWorkflow: fields["signer_workflow"].(string), SourceRef: fields["source_ref"].(string), SourceSHA: sourceSHA, ReleaseJSONSHA256: releaseJSON, InvocationURL: fields["invocation_url"].(string)}, nil
	default:
		return nil, refusal("unknown verification method")
	}
}

func parsePin(name string, value any) (Pin, error) {
	top, err := members(value, fmt.Sprintf("pin %s", name))
	if err != nil {
		return Pin{}, err
	}
	switch top["kind"] {
	case "docker-official-image":
		fields, err := exact(value, []string{"kind", "reference", "expected_source", "platforms", "verification", "resolved_on"}, "pin "+name)
		if err != nil {
			return Pin{}, err
		}
		reference, err := parsePinnedReference(fields["reference"], true)
		if err != nil {
			return Pin{}, err
		}
		expected, ok := fields["expected_source"].(string)
		if !ok || expected == "" {
			return Pin{}, refusal("pin %s: expected_source must be a URL", name)
		}
		verification, err := parseVerification(fields["verification"])
		if err != nil {
			return Pin{}, err
		}
		hashOnly, ok := verification.(HashOnly)
		if !ok {
			return Pin{}, refusal("pin %s: an official image carries a reviewed hash-only exception", name)
		}
		platforms, err := members(fields["platforms"], fmt.Sprintf("pin %s platforms", name))
		if err != nil {
			return Pin{}, err
		}
		if len(platforms) != len(OfficialPlatforms) {
			return Pin{}, refusal("pin %s: exactly the amd64 and arm64 platforms are supported", name)
		}
		parsed := map[string]OfficialPlatform{}
		for _, platform := range OfficialPlatforms {
			raw, ok := platforms[platform]
			if !ok {
				return Pin{}, refusal("pin %s: exactly the amd64 and arm64 platforms are supported", name)
			}
			record, err := exact(raw, []string{"manifest", "revision", "source", "created"}, fmt.Sprintf("pin %s %s", name, platform))
			if err != nil {
				return Pin{}, err
			}
			source, ok := record["source"].(string)
			if !ok || source == "" {
				return Pin{}, refusal("pin %s %s: source is required", name, platform)
			}
			manifest, err := parseDigest(record["manifest"])
			if err != nil {
				return Pin{}, err
			}
			revision, err := parseRevision(record["revision"])
			if err != nil {
				return Pin{}, err
			}
			created, err := parseTimestamp(record["created"])
			if err != nil {
				return Pin{}, err
			}
			parsed[platform] = OfficialPlatform{Manifest: manifest, Revision: revision, Source: source, Created: created}
		}
		resolvedOn, err := parseDate(fields["resolved_on"])
		if err != nil {
			return Pin{}, err
		}
		return Pin{Official: &OfficialPin{Reference: reference, ExpectedSource: expected, Platforms: parsed, Verification: hashOnly, ResolvedOn: resolvedOn}}, nil
	case "repository-release":
		fields, err := exact(value, []string{"kind", "reference", "version", "platforms", "verification", "resolved_on"}, "pin "+name)
		if err != nil {
			return Pin{}, err
		}
		reference, err := parsePinnedReference(fields["reference"], false)
		if err != nil {
			return Pin{}, err
		}
		version, ok := fields["version"].(string)
		if !ok {
			return Pin{}, refusal("pin %s: invalid release version", name)
		}
		if _, err := parseReleaseVersion(version, "pin "+name); err != nil {
			return Pin{}, err
		}
		verification, err := parseVerification(fields["verification"])
		if err != nil {
			return Pin{}, err
		}
		attestation, ok := verification.(GithubAttestation)
		if !ok {
			return Pin{}, refusal("pin %s: a release pin requires GitHub attestation provenance", name)
		}
		platforms, err := members(fields["platforms"], fmt.Sprintf("pin %s platforms", name))
		if err != nil {
			return Pin{}, err
		}
		if len(platforms) != len(ReleasePlatforms) {
			return Pin{}, refusal("pin %s: exactly the amd64 and arm64 platforms are supported", name)
		}
		parsed := map[string]ReleasePlatform{}
		for _, platform := range ReleasePlatforms {
			raw, ok := platforms[platform]
			if !ok {
				return Pin{}, refusal("pin %s: exactly the amd64 and arm64 platforms are supported", name)
			}
			record, err := exact(raw, []string{"manifest"}, fmt.Sprintf("pin %s %s", name, platform))
			if err != nil {
				return Pin{}, err
			}
			manifest, err := parseDigest(record["manifest"])
			if err != nil {
				return Pin{}, err
			}
			parsed[platform] = ReleasePlatform{Manifest: manifest}
		}
		resolvedOn, err := parseDate(fields["resolved_on"])
		if err != nil {
			return Pin{}, err
		}
		return Pin{Release: &ReleasePinRecord{Reference: reference, Version: version, Platforms: parsed, Verification: attestation, ResolvedOn: resolvedOn}}, nil
	default:
		return Pin{}, refusal("pin %s: unknown pin kind", name)
	}
}

func parseRecipes(value any) (map[string][]ParentSpec, error) {
	recipeMap, err := members(value, "recipes")
	if err != nil {
		return nil, err
	}
	recipes := map[string][]ParentSpec{}
	for path, rawSpecs := range recipeMap {
		if !recipePathPattern.MatchString(path) {
			return nil, refusal("recipe path must be checkout-relative")
		}
		specsRaw, err := sequence(rawSpecs, "recipe "+path)
		if err != nil {
			return nil, err
		}
		entries := []ParentSpec{}
		stages := map[string]bool{}
		for _, rawSpec := range specsRaw {
			spec, err := members(rawSpec, fmt.Sprintf("recipe %s spec", path))
			if err != nil {
				return nil, err
			}
			pinValue, hasPin := spec["pin"]
			localValue, hasLocal := spec["local_base"]
			if (hasPin && hasLocal) || (!hasPin && !hasLocal) || len(spec) != 2 {
				return nil, refusal("recipe %s: expected stage plus pin or local_base", path)
			}
			if _, ok := spec["stage"]; !ok {
				return nil, refusal("recipe %s: expected stage plus pin or local_base", path)
			}
			var stage *string
			if spec["stage"] != nil {
				text, ok := spec["stage"].(string)
				if !ok || !wordPattern.MatchString(text) {
					return nil, refusal("recipe %s: invalid stage name", path)
				}
				if stages[text] {
					return nil, refusal("recipe %s: duplicate stage %s", path, text)
				}
				stages[text] = true
				stage = &text
			} else {
				if stages["<nil>"] {
					return nil, refusal("recipe %s: duplicate stage %s", path, "None")
				}
				stages["<nil>"] = true
			}
			binding := pinValue
			bindingName := "pin"
			if hasLocal {
				binding = localValue
				bindingName = "local_base"
			}
			text, ok := binding.(string)
			if !ok || text == "" {
				return nil, refusal("recipe %s: empty binding", path)
			}
			entries = append(entries, ParentSpec{Stage: stage, Binding: bindingName, Pin: text})
		}
		if len(entries) == 0 {
			return nil, refusal("recipe %s: at least one parent is required", path)
		}
		recipes[path] = entries
	}
	return recipes, nil
}

func refuseAptOpenGaps(value any) error {
	entries, err := sequence(value, "apt_open_gaps")
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return refusal("apt_open_gaps is closed: #96 removed the recorded third-party instructions, so this inventory cannot hold %d; owner %s", len(entries), AptGapOwner)
	}
	return nil
}

func parseInventoryBytes(raw []byte) (*ParentInventory, error) {
	value, err := strictJSON(raw, Inventory)
	if err != nil {
		return nil, err
	}
	rootMap, err := exact(value, []string{"schema", "pins", "recipes", "apt_open_gaps"}, Inventory)
	if err != nil {
		return nil, err
	}
	schema, err := numberInt(rootMap["schema"])
	if err != nil || schema != 1 {
		return nil, refusal("unsupported parent inventory schema")
	}
	pinsRaw, err := members(rootMap["pins"], "pins")
	if err != nil {
		return nil, err
	}
	pins := map[string]Pin{}
	for name, value := range pinsRaw {
		found := false
		for _, wanted := range Pins {
			if name == wanted {
				found = true
				break
			}
		}
		if !found {
			return nil, refusal("unknown pin: %s", name)
		}
		pin, err := parsePin(name, value)
		if err != nil {
			return nil, err
		}
		pins[name] = pin
	}
	missing := []string{}
	for _, name := range Pins {
		if _, ok := pins[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, refusal("pin inventory is incomplete: %s", pythonList(sortedStrings(missing)))
	}
	recipes, err := parseRecipes(rootMap["recipes"])
	if err != nil {
		return nil, err
	}
	if err := refuseAptOpenGaps(rootMap["apt_open_gaps"]); err != nil {
		return nil, err
	}
	return &ParentInventory{Pins: pins, Recipes: recipes}, nil
}

func parseInventory(text string) (*ParentInventory, error) {
	return parseInventoryBytes([]byte(text))
}

func numberInt(value any) (int64, error) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, errors.New("not a number")
	}
	return number.Int64()
}

// inventoryText renders the canonical inventory document in Python's key order.
func inventoryText(pins map[string]Pin, recipes map[string][]ParentSpec) []byte {
	pinEntries := []document.NewMappingEntry{}
	for _, name := range Pins {
		pinEntries = append(pinEntries, document.NewMappingEntry{Key: mustJS(name), Value: pinValue(pins[name])})
	}
	recipeKeys := make([]string, 0, len(recipes))
	for path := range recipes {
		recipeKeys = append(recipeKeys, path)
	}
	sort.Strings(recipeKeys)
	recipeEntries := []document.NewMappingEntry{}
	for _, path := range recipeKeys {
		specs := []document.Value{}
		for _, spec := range recipes[path] {
			entries := []document.NewMappingEntry{}
			if spec.Stage == nil {
				entries = append(entries, document.NewMappingEntry{Key: mustJS("stage"), Value: document.NullValue()})
			} else {
				entries = append(entries, document.NewMappingEntry{Key: mustJS("stage"), Value: document.NewString(*spec.Stage)})
			}
			entries = append(entries, document.NewMappingEntry{Key: mustJS(spec.Binding), Value: document.NewString(spec.Pin)})
			specs = append(specs, document.NewMapping(entries...))
		}
		recipeEntries = append(recipeEntries, document.NewMappingEntry{Key: mustJS(path), Value: document.NewSequence(specs)})
	}
	root := document.NewMapping(
		document.NewMappingEntry{Key: mustJS("schema"), Value: document.NewNumber(1)},
		document.NewMappingEntry{Key: mustJS("pins"), Value: document.NewMapping(pinEntries...)},
		document.NewMappingEntry{Key: mustJS("recipes"), Value: document.NewMapping(recipeEntries...)},
		document.NewMappingEntry{Key: mustJS("apt_open_gaps"), Value: document.NewSequence(nil)},
	)
	return append(root.AppendJSIndent(nil, "  "), '\n')
}

func mustJS(text string) document.JSString {
	value, err := document.StringFromUTF8(text)
	if err != nil {
		panic(err)
	}
	return value
}

func pinValue(pin Pin) document.Value {
	if pin.Official != nil {
		official := pin.Official
		platforms := []document.NewMappingEntry{}
		for _, platform := range OfficialPlatforms {
			record := official.Platforms[platform]
			platforms = append(platforms, document.NewMappingEntry{Key: mustJS(platform), Value: document.NewMapping(
				document.NewMappingEntry{Key: mustJS("manifest"), Value: document.NewString(string(record.Manifest))},
				document.NewMappingEntry{Key: mustJS("revision"), Value: document.NewString(string(record.Revision))},
				document.NewMappingEntry{Key: mustJS("source"), Value: document.NewString(record.Source)},
				document.NewMappingEntry{Key: mustJS("created"), Value: document.NewString(string(record.Created))},
			)})
		}
		evidence := []document.Value{}
		for _, item := range official.Verification.Evidence {
			evidence = append(evidence, document.NewString(item))
		}
		return document.NewMapping(
			document.NewMappingEntry{Key: mustJS("kind"), Value: document.NewString("docker-official-image")},
			document.NewMappingEntry{Key: mustJS("reference"), Value: document.NewString(official.Reference.Text())},
			document.NewMappingEntry{Key: mustJS("expected_source"), Value: document.NewString(official.ExpectedSource)},
			document.NewMappingEntry{Key: mustJS("platforms"), Value: document.NewMapping(platforms...)},
			document.NewMappingEntry{Key: mustJS("verification"), Value: document.NewMapping(
				document.NewMappingEntry{Key: mustJS("method"), Value: document.NewString("hash-only")},
				document.NewMappingEntry{Key: mustJS("reviewed_on"), Value: document.NewString(string(official.Verification.ReviewedOn))},
				document.NewMappingEntry{Key: mustJS("reason"), Value: document.NewString(official.Verification.Reason)},
				document.NewMappingEntry{Key: mustJS("evidence"), Value: document.NewSequence(evidence)},
				document.NewMappingEntry{Key: mustJS("reassess"), Value: document.NewString(official.Verification.Reassess)},
			)},
			document.NewMappingEntry{Key: mustJS("resolved_on"), Value: document.NewString(string(official.ResolvedOn))},
		)
	}
	release := pin.Release
	platforms := []document.NewMappingEntry{}
	for _, platform := range ReleasePlatforms {
		platforms = append(platforms, document.NewMappingEntry{Key: mustJS(platform), Value: document.NewMapping(
			document.NewMappingEntry{Key: mustJS("manifest"), Value: document.NewString(string(release.Platforms[platform].Manifest))},
		)})
	}
	verification := release.Verification
	return document.NewMapping(
		document.NewMappingEntry{Key: mustJS("kind"), Value: document.NewString("repository-release")},
		document.NewMappingEntry{Key: mustJS("reference"), Value: document.NewString(release.Reference.Text())},
		document.NewMappingEntry{Key: mustJS("version"), Value: document.NewString(release.Version)},
		document.NewMappingEntry{Key: mustJS("platforms"), Value: document.NewMapping(platforms...)},
		document.NewMappingEntry{Key: mustJS("verification"), Value: document.NewMapping(
			document.NewMappingEntry{Key: mustJS("method"), Value: document.NewString("github-attestation")},
			document.NewMappingEntry{Key: mustJS("repository"), Value: document.NewString(verification.Repository)},
			document.NewMappingEntry{Key: mustJS("signer_workflow"), Value: document.NewString(verification.SignerWorkflow)},
			document.NewMappingEntry{Key: mustJS("source_ref"), Value: document.NewString(verification.SourceRef)},
			document.NewMappingEntry{Key: mustJS("source_sha"), Value: document.NewString(string(verification.SourceSHA))},
			document.NewMappingEntry{Key: mustJS("release_json_sha256"), Value: document.NewString(string(verification.ReleaseJSONSHA256))},
			document.NewMappingEntry{Key: mustJS("invocation_url"), Value: document.NewString(verification.InvocationURL)},
		)},
		document.NewMappingEntry{Key: mustJS("resolved_on"), Value: document.NewString(string(release.ResolvedOn))},
	)
}

// --- recipe binding rules ---------------------------------------------------

func walkRecipes(root string) (map[string]string, error) {
	recipes := map[string]string{}
	for _, base := range []string{"images", "examples"} {
		paths := []string{}
		err := filepath.WalkDir(filepath.Join(root, base), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if entry.Name() != "Dockerfile" {
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			for _, part := range strings.Split(relative, "/") {
				if part == "vendor" {
					return nil
				}
			}
			paths = append(paths, relative)
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(paths)
		for _, relative := range paths {
			raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relative)))
			if err != nil {
				return nil, err
			}
			recipes[relative] = string(raw)
		}
	}
	return recipes, nil
}

var repositoryPins = []struct{ pin, repository string }{
	{DebianPin, "debian"}, {GoPin, "golang"}, {ReleasePin, StandardRepo},
}

func goModToolchain(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	values := []string{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 1 && fields[0] == "toolchain" {
			if len(fields) < 2 {
				continue
			}
			values = append(values, fields[1])
		}
	}
	if len(values) != 1 || !regexp.MustCompile(`^go[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(values[0]) {
		return "", refusal("go.mod must carry exactly one `toolchain goX.Y.Z` line")
	}
	return values[0], nil
}

func goTagDefault(root string) (string, error) {
	toolchain, err := goModToolchain(root)
	if err != nil {
		return "", err
	}
	return "golang:" + strings.TrimPrefix(toolchain, "go") + "-trixie", nil
}

func imageRepository(image string) string {
	name := image
	if index := strings.Index(name, "@"); index >= 0 {
		name = name[:index]
	}
	index := strings.LastIndex(name, ":")
	if index >= 0 {
		tail := name[index+1:]
		if !strings.Contains(tail, "/") {
			return name[:index]
		}
	}
	return name
}

func pinForImage(image string) string {
	repository := imageRepository(image)
	for _, entry := range repositoryPins {
		if repository == entry.repository {
			return entry.pin
		}
	}
	return ""
}

func localBaseFor(path string) string {
	if strings.HasPrefix(path, "examples/base-extension/") {
		return "extension"
	}
	return "standard"
}

func deriveRecipes(root string) (map[string][]ParentSpec, error) {
	walked, err := walkRecipes(root)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(walked))
	for path := range walked {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	recipes := map[string][]ParentSpec{}
	for _, path := range paths {
		froms, err := parentFroms(walked[path])
		if err != nil {
			return nil, err
		}
		specs := []ParentSpec{}
		for _, instruction := range froms {
			name := pinForImage(instruction.ResolvedImage)
			if name != "" {
				specs = append(specs, ParentSpec{Stage: instruction.Stage, Binding: "pin", Pin: name})
			} else if instruction.ResolvedImage == LocalBase {
				specs = append(specs, ParentSpec{Stage: instruction.Stage, Binding: "local_base", Pin: localBaseFor(path)})
			} else {
				return nil, refusal("%s: unresolvable parent %s", path, instruction.ResolvedImage)
			}
		}
		if len(specs) == 0 {
			return nil, refusal("%s: no parent FROM instruction", path)
		}
		recipes[path] = specs
	}
	return recipes, nil
}

func checkRecipeParents(inventory *ParentInventory, recipes map[string]string) error {
	inventoryPaths := []string{}
	for path := range inventory.Recipes {
		inventoryPaths = append(inventoryPaths, path)
	}
	recipePaths := []string{}
	for path := range recipes {
		recipePaths = append(recipePaths, path)
	}
	inventorySet := map[string]bool{}
	for _, path := range inventoryPaths {
		inventorySet[path] = true
	}
	recipeSet := map[string]bool{}
	for _, path := range recipePaths {
		recipeSet[path] = true
	}
	missing := []string{}
	for _, path := range sortedStrings(inventoryPaths) {
		if !recipeSet[path] {
			missing = append(missing, path)
		}
	}
	unlisted := []string{}
	for _, path := range sortedStrings(recipePaths) {
		if !inventorySet[path] {
			unlisted = append(unlisted, path)
		}
	}
	if len(missing) > 0 || len(unlisted) > 0 {
		return refusal("recipe inventory mismatch: missing %s, unlisted %s",
			pythonList(missing), pythonList(unlisted))
	}
	for _, path := range sortedStrings(recipePaths) {
		froms, err := parentFroms(recipes[path])
		if err != nil {
			return err
		}
		specs := inventory.Recipes[path]
		if len(froms) != len(specs) {
			return refusal("%s: %d FROM instructions but %d inventory entries", path, len(froms), len(specs))
		}
		for index, instruction := range froms {
			spec := specs[index]
			if !sameStage(instruction.Stage, spec.Stage) {
				return refusal("%s: FROM stage %s does not match inventory stage %s", path, stageText(instruction.Stage), stageText(spec.Stage))
			}
			if spec.Binding == "pin" {
				pin := inventory.Pins[spec.Pin]
				reference := pin.Reference()
				if instruction.ResolvedImage != reference.Text() {
					return refusal("%s: FROM %s is not the pinned %s reference %s", path, instruction.ResolvedImage, spec.Pin, reference.Text())
				}
				if !strings.Contains(instruction.RawImage, "$") && instruction.RawImage != reference.Text() {
					return refusal("%s: a literal FROM must stay inside its pinned repository", path)
				}
			} else {
				if instruction.ResolvedImage != LocalBase {
					return refusal("%s: local base must resolve to %s, not %s", path, LocalBase, instruction.ResolvedImage)
				}
				if spec.Pin != localBaseFor(path) {
					return refusal("%s: local base %s does not describe this recipe", path, spec.Pin)
				}
				if pinForImage(instruction.ResolvedImage) != "" {
					return refusal("%s: a local base must not address a pinned parent", path)
				}
			}
		}
	}
	return nil
}

func sameStage(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func stageText(stage *string) string {
	if stage == nil {
		return "None"
	}
	return *stage
}

func stagedInventory(text string, recipes map[string]string) (*ParentInventory, error) {
	inventory, err := parseInventory(text)
	if err != nil {
		return nil, err
	}
	if err := checkRecipeParents(inventory, recipes); err != nil {
		return nil, err
	}
	return inventory, nil
}

// --- Debian policy and source policy ---------------------------------------

func checkSource(raw string, policy OfficialPolicy, revision string) error {
	if strings.ContainsAny(raw, "%\\") {
		return refusal("%s: encoded or escaped source URL: '%s'", policy.Name, raw)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return refusal("%s: source is not the reviewed repository: %s", policy.Name, raw)
	}
	expected, err := url.Parse(policy.ExpectedSource)
	if err != nil {
		return refusal("%s: source is not the reviewed repository: %s", policy.Name, raw)
	}
	if parsed.Scheme != "https" || parsed.Host != expected.Host {
		return refusal("%s: source is not the reviewed repository: %s", policy.Name, raw)
	}
	if parsed.RawQuery != "" || parsed.User != nil {
		return refusal("%s: source carries query, userinfo or parameters: %s", policy.Name, raw)
	}
	names := map[string]bool{expected.Path: true}
	if strings.HasSuffix(expected.Path, ".git") {
		names[strings.TrimSuffix(expected.Path, ".git")] = true
	}
	if !names[parsed.Path] {
		return refusal("%s: source is not the reviewed repository: %s", policy.Name, raw)
	}
	if parsed.Fragment == "" {
		return nil
	}
	if !policy.RevisionFragment {
		return refusal("%s: unexpected source fragment: %s", policy.Name, raw)
	}
	match := goFragment.FindStringSubmatch(parsed.Fragment)
	if match == nil {
		return refusal("%s: unexpected source fragment: %s", policy.Name, raw)
	}
	if match[1] != revision {
		return refusal("%s: source fragment revision differs from the image revision", policy.Name)
	}
	tag := goTagPattern.FindStringSubmatch(policy.Tag)
	if tag == nil {
		return refusal("%s: a Go tag must be golang:<version>-trixie", policy.Name)
	}
	parts := strings.Split(tag[1], ".")
	if match[2] != parts[0]+"."+parts[1] {
		return refusal("%s: source fragment directory differs from the selected tag", policy.Name)
	}
	return nil
}

func debianStanzas(text string) ([]map[string][]string, error) {
	stanzas := []map[string][]string{}
	current := map[string][]string{}
	flush := func() {
		if len(current) > 0 {
			stanzas = append(stanzas, current)
			current = map[string][]string{}
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			return nil, refusal("debian.sources carries continuation lines")
		}
		name, value, found := strings.Cut(line, ":")
		if !found {
			return nil, refusal("debian.sources has a non-field line: '%s'", line)
		}
		if _, duplicate := current[name]; duplicate {
			return nil, refusal("debian.sources repeats the %s field", name)
		}
		current[name] = strings.Fields(value)
	}
	flush()
	return stanzas, nil
}

func checkDebianPolicy(sources []byte) error {
	stanzas, err := debianStanzas(string(sources))
	if err != nil {
		return err
	}
	if len(stanzas) != len(DebianObjects) {
		return refusal("debian.sources must declare exactly %d stanzas, not %d", len(DebianObjects), len(stanzas))
	}
	for index, stanza := range stanzas {
		expected := DebianObjects[index]
		allowed := map[string]bool{"Types": true, "URIs": true, "Suites": true, "Components": true, "Signed-By": true}
		for name := range stanza {
			if !allowed[name] {
				return refusal("debian.sources carries an unreviewed field: %s", pythonList([]string{name}))
			}
		}
		types := stanza["Types"]
		if types == nil {
			types = []string{"deb"}
		}
		if len(types) != 1 || types[0] != "deb" {
			return refusal("a debian.sources stanza must be deb only")
		}
		if !equalStrings(stanza["URIs"], []string{expected.URI}) || !equalStrings(stanza["Suites"], expected.Suites) {
			return refusal("debian.sources URI/suite policy changed: %v", stanza)
		}
		if !equalStrings(stanza["Components"], DebianComponents) {
			return refusal("debian.sources Components policy changed")
		}
		if !equalStrings(stanza["Signed-By"], []string{DebianSignedBy}) {
			return refusal("debian.sources Signed-By policy changed: %v", stanza["Signed-By"])
		}
	}
	return nil
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

type AptTree struct {
	Sources  []byte
	Keyrings map[string][]byte
}

func insideCopy(root, relative string) (string, error) {
	path := root
	for _, component := range strings.Split(relative, "/") {
		if component == "" {
			continue
		}
		path = filepath.Join(path, component)
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", refusal("parent apt tree component is a symlink: %s", relative)
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	relativeCheck, err := filepath.Rel(rootResolved, resolved)
	if err != nil || relativeCheck == ".." || strings.HasPrefix(relativeCheck, ".."+string(filepath.Separator)) {
		return "", refusal("parent apt tree path leaves the copy: %s", relative)
	}
	return resolved, nil
}

func readAptTree(apt, keyrings string) (AptTree, error) {
	for _, path := range []string{apt, keyrings} {
		info, err := os.Lstat(path)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return AptTree{}, refusal("parent apt tree is a symlink; refusing to read it")
		}
	}
	sourcesPath, err := insideCopy(apt, "sources.list.d/debian.sources")
	if err != nil {
		return AptTree{}, err
	}
	if info, err := os.Stat(sourcesPath); err != nil || !info.Mode().IsRegular() {
		return AptTree{}, refusal("parent has no regular /etc/apt/sources.list.d/debian.sources")
	}
	trustedGPG, err := insideCopy(apt, "trusted.gpg")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return AptTree{}, err
	}
	if err == nil {
		if _, statErr := os.Lstat(trustedGPG); statErr == nil {
			return AptTree{}, refusal("parent ships /etc/apt/trusted.gpg; the reviewed policy has none")
		}
	}
	signed, err := insideCopy(keyrings, filepath.Base(DebianSignedBy))
	if err != nil {
		return AptTree{}, err
	}
	if info, err := os.Stat(signed); err != nil || !info.Mode().IsRegular() {
		return AptTree{}, refusal("parent is missing the reviewed Signed-By key %s", DebianSignedBy)
	}
	files := map[string][]byte{}
	signedRaw, err := os.ReadFile(signed)
	if err != nil {
		return AptTree{}, err
	}
	files["usr/share/keyrings/"+filepath.Base(signed)] = signedRaw
	trustedDir, err := insideCopy(apt, "trusted.gpg.d")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return AptTree{}, err
	}
	if err == nil {
		if info, statErr := os.Stat(trustedDir); statErr == nil && info.IsDir() {
			entries, readErr := os.ReadDir(trustedDir)
			if readErr != nil {
				return AptTree{}, readErr
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			for _, entry := range entries {
				keyring, err := insideCopy(apt, "trusted.gpg.d/"+entry.Name())
				if err != nil {
					return AptTree{}, err
				}
				info, err := os.Stat(keyring)
				if err != nil || !info.Mode().IsRegular() {
					return AptTree{}, refusal("unreviewed apt keyring entry: %s", entry.Name())
				}
				raw, err := os.ReadFile(keyring)
				if err != nil {
					return AptTree{}, err
				}
				files["etc/apt/trusted.gpg.d/"+entry.Name()] = raw
			}
		}
	}
	sourcesRaw, err := os.ReadFile(sourcesPath)
	if err != nil {
		return AptTree{}, err
	}
	return AptTree{Sources: sourcesRaw, Keyrings: files}, nil
}

func keyringsText(keyrings map[string][]byte) []byte {
	paths := make([]string, 0, len(keyrings))
	for path := range keyrings {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	var out bytes.Buffer
	for _, path := range paths {
		_, _ = fmt.Fprintf(&out, "%x  %s\n", hashSHA256(keyrings[path]), path)
	}
	return out.Bytes()
}

func parseReleaseVersion(text, context string) (string, error) {
	if !releaseVersionPattern.MatchString(text) {
		return "", refusal("%s: release version must be exactly X.Y.Z", context)
	}
	return text, nil
}

func parseSelection(pin *string, selection *string, bootstrap bool) (Request, error) {
	if bootstrap {
		if pin != nil || selection != nil {
			return Request{}, refusal("--bootstrap resolves every pin and takes no selection")
		}
		return Request{Pins: append([]string{}, Pins...), Bootstrap: true, Version: StandardVersion}, nil
	}
	name := ""
	if pin != nil {
		name = *pin
	}
	found := false
	for _, wanted := range Pins {
		if name == wanted {
			found = true
			break
		}
	}
	if !found {
		return Request{}, refusal("unknown pin '%s'; expected one of %s", name, strings.Join(Pins, ", "))
	}
	switch name {
	case DebianPin:
		if selection != nil {
			return Request{}, refusal("debian takes no selection; the reviewed candidate is %s", DebianTag)
		}
		return Request{Pins: []string{DebianPin}}, nil
	case GoPin:
		if selection != nil {
			return Request{}, refusal("golang-builder takes no selection; the candidate is the root go.mod toolchain")
		}
		return Request{Pins: []string{GoPin}}, nil
	}
	if selection == nil {
		return Request{}, refusal("standard-release requires an explicit X.Y.Z version")
	}
	version, err := parseReleaseVersion(*selection, "standard-release")
	if err != nil {
		return Request{}, err
	}
	return Request{Pins: []string{ReleasePin}, Version: version}, nil
}
