package release

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	PackageOwner   = "gregwebs"
	PackageRepo    = "gregwebs/agent-vm-images"
	PackageName    = "agent-vm-standard"
	PackageSource  = "https://github.com/" + PackageRepo
	AcceptManifest = "application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json"
)

var acceptList = strings.Split(AcceptManifest, ", ")

type Outcome string

const (
	OutcomePackageNotCreated Outcome = "PACKAGE_NOT_CREATED"
	OutcomeRefAbsent         Outcome = "REF_ABSENT"
	OutcomeRefPresent        Outcome = "REF_PRESENT"
	OutcomeUnauthorized      Outcome = "UNAUTHORIZED"
	OutcomeUnknown           Outcome = "UNKNOWN"
	OutcomeTransientFailure  Outcome = "TRANSIENT_FAILURE"
)

var ErrTransient = errors.New("TRANSIENT_FAILURE") //nolint:staticcheck // frozen release diagnostic

type Response struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

func (r Response) JSON() (any, error) {
	return decodeJSON(r.Body)
}

func responseError(response Response) ([]string, error) {
	value, err := response.JSON()
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok || len(object) != 1 {
		return nil, errors.New("malformed registry error response")
	}
	errorsValue, present := object["errors"]
	if !present {
		return nil, errors.New("malformed registry error response")
	}
	list, ok := errorsValue.([]any)
	if !ok || len(list) == 0 {
		return nil, errors.New("missing registry error codes")
	}
	codes := make([]string, 0, len(list))
	for _, raw := range list {
		entry, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("malformed registry error code")
		}
		code, ok := entry["code"].(string)
		if !ok {
			return nil, errors.New("malformed registry error code")
		}
		codes = append(codes, code)
	}
	return codes, nil
}

func ClassifyManifest(response Response, packageExists bool) (Outcome, error) {
	switch response.Status {
	case 401, 403:
		return OutcomeUnauthorized, nil
	case 429, 500, 502, 503, 504:
		return OutcomeTransientFailure, nil
	case 200:
		value, err := response.JSON()
		if err != nil {
			return "", err
		}
		object, ok := value.(map[string]any)
		if !ok {
			return OutcomeUnknown, nil
		}
		if schema, ok := integerValue(object["schemaVersion"]); !ok || schema != 2 {
			return OutcomeUnknown, nil
		}
		digest := sha256Bytes(response.Body).String()
		if response.Headers["docker-content-digest"] != digest {
			return OutcomeUnknown, nil
		}
		mediaType, ok := object["mediaType"].(string)
		if !ok {
			return OutcomeUnknown, nil
		}
		accepted := false
		for _, item := range acceptList {
			if mediaType == item {
				accepted = true
			}
		}
		if !accepted {
			return OutcomeUnknown, nil
		}
		return OutcomeRefPresent, nil
	case 404:
		codes, err := responseError(response)
		if err != nil {
			return "", err
		}
		if packageExists && len(codes) == 1 && codes[0] == "MANIFEST_UNKNOWN" {
			return OutcomeRefAbsent, nil
		}
	}
	return OutcomeUnknown, nil
}

func PackageRecord(value any) (map[string]any, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("malformed owner package inventory record")
	}
	visibility, okVisibility := object["visibility"].(string)
	_, okName := object["name"].(string)
	if object["package_type"] != "container" || !okName ||
		!okVisibility || (visibility != "public" && visibility != "private" && visibility != "internal") {
		return nil, errors.New("malformed owner container package record")
	}
	return object, nil
}

var linkPattern = regexp.MustCompile(`<([^>]+)>;\s*rel="([^"]+)"`)

func NextPage(link string) (*string, error) {
	matches := linkPattern.FindAllStringSubmatch(link, -1)
	if link != "" && len(matches) == 0 {
		return nil, errors.New("malformed pagination Link header")
	}
	found := make([]string, 0)
	for _, match := range matches {
		if match[2] == "next" {
			found = append(found, match[1])
		}
	}
	if len(found) > 1 {
		return nil, errors.New("multiple next inventory pages")
	}
	if len(found) == 0 {
		return nil, nil
	}
	parsed, err := url.Parse(found[0])
	if err != nil || parsed.Scheme != "https" || parsed.Host != "api.github.com" ||
		parsed.Path != "/users/"+PackageOwner+"/packages" || parsed.User != nil || parsed.Fragment != "" {
		return nil, errors.New("owner pagination left approved API endpoint")
	}
	return &found[0], nil
}

type Curl struct {
	Private    string
	Protocol   string
	RequestURL func(string) string
	Snapshot   bool
	Sequence   int
}

// PreflightClient is the request surface the create-once checks use. Curl is
// the production implementation; the control table supplies scripted replies.
type PreflightClient interface {
	Get(ctx context.Context, rawURL, authorization, accept string) (Response, error)
	SetSnapshot(bool)
	IsSnapshot() bool
}

func (c *Curl) SetSnapshot(value bool) { c.Snapshot = value }
func (c *Curl) IsSnapshot() bool       { return c.Snapshot }

func NewCurl(private string) *Curl {
	return &Curl{Private: private, Protocol: "=https"}
}

var sleepDelay = time.Sleep

func (c *Curl) Get(ctx context.Context, rawURL, authorization string, accept string) (Response, error) {
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	c.Sequence++
	prefix := filepath.Join(c.Private, strconv.Itoa(c.Sequence))
	configPath := prefix + ".curl"
	headersPath := prefix + ".headers"
	bodyPath := prefix + ".body"
	combined := rawURL + authorization + accept
	if strings.ContainsAny(combined, "\r\n\"\\") {
		return Response{}, errors.New("invalid HTTP config input")
	}
	requestURL := rawURL
	if c.RequestURL != nil {
		requestURL = c.RequestURL(rawURL)
	}
	config := fmt.Sprintf("url = %q\nheader = %q\nheader = %q\nheader = \"X-GitHub-Api-Version: 2022-11-28\"\n",
		requestURL, "Authorization: "+authorization, "Accept: "+accept)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		return Response{}, err
	}
	protocol := c.Protocol
	if protocol == "" {
		protocol = "=https"
	}
	attempts := 3
	if c.Snapshot {
		attempts = 1
	}
	status := 0
	for attempt := 0; attempt < attempts; attempt++ {
		_ = os.Remove(bodyPath)
		transferErr := Transfer(ctx, []string{"--silent", "--show-error", "--proto", protocol,
			"--connect-timeout", "10", "--max-time", "45", "--config", configPath,
			"--dump-header", headersPath}, bodyPath, 8*1024*1024)
		status = 0
		if transferErr == nil {
			if headerData, err := os.ReadFile(headersPath); err == nil {
				statuses := regexp.MustCompile(`(?m)^HTTP/\S+ (\d{3})`).FindAllStringSubmatch(string(headerData), -1)
				if len(statuses) > 0 {
					status, _ = strconv.Atoi(statuses[len(statuses)-1][1])
				}
			}
		}
		if status != 0 && status != 429 && status != 500 && status != 502 && status != 503 && status != 504 {
			break
		}
		_ = os.Remove(bodyPath)
		if !c.Snapshot && attempt < attempts-1 {
			sleepDelay(time.Duration(1<<attempt) * time.Second)
		}
	}
	if status == 0 || status == 429 || status == 500 || status == 502 || status == 503 || status == 504 {
		return Response{}, ErrTransient
	}
	headers := make(map[string]string)
	if headerData, err := os.ReadFile(headersPath); err == nil {
		for _, line := range strings.Split(string(headerData), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if index := strings.Index(line, ":"); index >= 0 {
				name := strings.ToLower(line[:index])
				headers[name] = strings.TrimSpace(line[index+1:])
			}
		}
	}
	info, err := os.Stat(bodyPath)
	if err != nil {
		return Response{}, err
	}
	if info.Size() > 8*1024*1024 {
		return Response{}, errors.New("oversized preflight metadata response")
	}
	body, err := os.ReadFile(bodyPath)
	if err != nil {
		return Response{}, err
	}
	return Response{Status: status, Headers: headers, Body: body}, nil
}

func RequireStatus(response Response, expected int) error {
	if response.Status != expected {
		outcome := OutcomeUnknown
		if response.Status == 401 || response.Status == 403 {
			outcome = OutcomeUnauthorized
		}
		return fmt.Errorf("%s: expected HTTP %d, got %d", outcome, expected, response.Status)
	}
	return nil
}

func OwnerInventory(ctx context.Context, client PreflightClient, token string) (bool, string, error) {
	auth := "Bearer " + token
	user, err := client.Get(ctx, "https://api.github.com/user", auth, "")
	if err != nil {
		return false, "", err
	}
	if err := RequireStatus(user, 200); err != nil {
		return false, "", err
	}
	userValue, err := user.JSON()
	if err != nil {
		return false, "", err
	}
	userObject, ok := userValue.(map[string]any)
	if !ok || userObject["login"] != PackageOwner {
		return false, "", errors.New("UNAUTHORIZED: inventory token is not the package owner") //nolint:staticcheck // frozen release diagnostic
	}
	scopes := make(map[string]bool)
	for _, scope := range strings.Split(user.Headers["x-oauth-scopes"], ",") {
		scopes[strings.TrimSpace(scope)] = true
	}
	if !scopes["read:packages"] {
		return false, "", errors.New("UNAUTHORIZED: require read-only owner read:packages token") //nolint:staticcheck // frozen release diagnostic
	}
	for _, forbidden := range []string{"write:packages", "delete:packages", "repo", "admin:org"} {
		if scopes[forbidden] {
			return false, "", errors.New("UNAUTHORIZED: require read-only owner read:packages token") //nolint:staticcheck // frozen release diagnostic
		}
	}
	nextURL := "https://api.github.com/users/" + PackageOwner + "/packages?package_type=container&per_page=100"
	visited := make(map[string]bool)
	matches := make([]map[string]any, 0)
	for nextURL != "" {
		if visited[nextURL] {
			return false, "", errors.New("cyclic owner inventory pagination")
		}
		visited[nextURL] = true
		response, err := client.Get(ctx, nextURL, auth, "")
		if err != nil {
			return false, "", err
		}
		if err := RequireStatus(response, 200); err != nil {
			return false, "", err
		}
		value, err := response.JSON()
		if err != nil {
			return false, "", err
		}
		records, ok := value.([]any)
		if !ok {
			return false, "", errors.New("malformed owner package inventory")
		}
		for _, raw := range records {
			record, err := PackageRecord(raw)
			if err != nil {
				return false, "", err
			}
			if record["name"] == PackageName {
				matches = append(matches, record)
			}
		}
		link := response.Headers["link"]
		next, err := NextPage(link)
		if err != nil {
			return false, "", err
		}
		if next == nil {
			nextURL = ""
		} else {
			nextURL = *next
		}
	}
	if len(matches) > 1 {
		return false, "", errors.New("duplicate target package inventory")
	}
	metadata, err := client.Get(ctx, "https://api.github.com/users/"+PackageOwner+"/packages/container/"+PackageName,
		auth, "")
	if err != nil {
		return false, "", err
	}
	var evidence map[string]any
	if len(matches) > 0 {
		if err := RequireStatus(metadata, 200); err != nil {
			return false, "", err
		}
		value, err := metadata.JSON()
		if err != nil {
			return false, "", err
		}
		target, err := PackageRecord(value)
		if err != nil {
			return false, "", err
		}
		if target["name"] != PackageName || target["visibility"] != matches[0]["visibility"] {
			return false, "", errors.New("owner inventory/metadata disagreement")
		}
		evidence = map[string]any{"target": PackageName, "present": true, "visibility": target["visibility"]}
	} else {
		if err := RequireStatus(metadata, 404); err != nil {
			return false, "", err
		}
		value, err := metadata.JSON()
		if err != nil {
			return false, "", err
		}
		object, ok := value.(map[string]any)
		if !ok || object["message"] != "Package not found." {
			return false, "", errors.New("malformed authoritative package absence")
		}
		evidence = map[string]any{"target": PackageName, "present": false}
	}
	digest := sha256.Sum256([]byte(pythonSortedJSON(evidence)))
	return len(matches) > 0, hex.EncodeToString(digest[:]), nil
}

func CheckRefs(ctx context.Context, client PreflightClient, workflowToken, actor, version string,
	packageExists bool) (map[string]Outcome, error) {
	basic := base64.StdEncoding.EncodeToString([]byte(actor + ":" + workflowToken))
	token, err := client.Get(ctx,
		"https://ghcr.io/token?service=ghcr.io&scope=repository:"+PackageOwner+"/"+PackageName+":pull,push",
		"Basic "+basic, "")
	if err != nil {
		return nil, err
	}
	refs := []string{"v" + version, "v" + version + "-amd64", "v" + version + "-arm64"}
	if token.Status == 403 && !packageExists {
		codes, err := responseError(token)
		if err != nil {
			return nil, err
		}
		if len(codes) == 1 && codes[0] == "DENIED" {
			results := make(map[string]Outcome)
			for _, ref := range refs {
				results[ref] = OutcomePackageNotCreated
			}
			return results, nil
		}
	}
	if err := RequireStatus(token, 200); err != nil {
		return nil, err
	}
	value, err := token.JSON()
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	bearer, okBearer := object["token"].(string)
	if !ok || !okBearer || bearer == "" {
		return nil, errors.New("malformed registry bearer token")
	}
	results := make(map[string]Outcome)
	for _, ref := range refs {
		response, err := client.Get(ctx,
			"https://ghcr.io/v2/"+PackageOwner+"/"+PackageName+"/manifests/"+ref,
			"Bearer "+bearer, AcceptManifest)
		if err != nil {
			return nil, err
		}
		outcome, err := ClassifyManifest(response, packageExists)
		if err != nil {
			return nil, err
		}
		if !packageExists && response.Status == 404 {
			codes, err := responseError(response)
			if err != nil {
				return nil, err
			}
			if len(codes) == 1 && codes[0] == "MANIFEST_UNKNOWN" {
				outcome = OutcomePackageNotCreated
			}
		}
		results[ref] = outcome
	}
	return results, nil
}

type ReleaseOutcome string

const (
	ReleaseAbsent                ReleaseOutcome = "ABSENT"
	ReleaseOccupiedByDraft       ReleaseOutcome = "OCCUPIED_BY_DRAFT"
	ReleaseOccupiedByPublished   ReleaseOutcome = "OCCUPIED_BY_PUBLISHED"
	ReleaseOccupiedByTag         ReleaseOutcome = "OCCUPIED_BY_TAG"
	ReleaseUnauthorizedConcealed ReleaseOutcome = "UNAUTHORIZED_OR_CONCEALED"
	ReleaseTransientFailure      ReleaseOutcome = "TRANSIENT_FAILURE"
)

func RequireTrustedInvocation() error {
	if os.Getenv("GITHUB_REPOSITORY") != PackageRepo ||
		os.Getenv("GITHUB_REF") != "refs/heads/main" ||
		os.Getenv("GITHUB_ACTIONS") != "true" {
		return errors.New(string(ReleaseUnauthorizedConcealed))
	}
	return nil
}

func releaseRecord(value any) (map[string]any, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("malformed Release record")
	}
	id, okID := integerValue(object["id"])
	_, okTag := object["tag_name"].(string)
	_, okDraft := object["draft"].(bool)
	if !okID || id <= 0 || !okTag || !okDraft {
		return nil, errors.New("malformed Release record")
	}
	return object, nil
}

func releaseTagSnapshot(ctx context.Context, client PreflightClient, token, version string) (ReleaseOutcome, error) {
	auth := "Bearer " + token
	repository, err := client.Get(ctx, "https://api.github.com/repos/"+PackageRepo, auth, "")
	if err != nil {
		return "", err
	}
	if err := RequireStatus(repository, 200); err != nil {
		return "", err
	}
	repositoryValue, err := repository.JSON()
	if err != nil {
		return "", err
	}
	repositoryObject, ok := repositoryValue.(map[string]any)
	if !ok || repositoryObject["full_name"] != PackageRepo {
		return "", errors.New("wrong repository")
	}
	tag := "v" + version
	nextURL := "https://api.github.com/repos/" + PackageRepo + "/releases?per_page=100&page=1"
	visited := make(map[string]bool)
	matches := make([]map[string]any, 0)
	for nextURL != "" {
		if visited[nextURL] {
			return "", errors.New("cyclic Release pagination")
		}
		visited[nextURL] = true
		response, err := client.Get(ctx, nextURL, auth, "")
		if err != nil {
			return "", err
		}
		if err := RequireStatus(response, 200); err != nil {
			return "", err
		}
		value, err := response.JSON()
		if err != nil {
			return "", err
		}
		records, ok := value.([]any)
		if !ok {
			return "", errors.New("Release list required") //nolint:staticcheck // frozen release diagnostic
		}
		for _, raw := range records {
			record, err := releaseRecord(raw)
			if err != nil {
				return "", err
			}
			if record["tag_name"] == tag {
				matches = append(matches, record)
			}
		}
		link := response.Headers["link"]
		links := linkPattern.FindAllStringSubmatch(link, -1)
		if link != "" && len(links) == 0 {
			return "", errors.New("malformed Release pagination")
		}
		found := make([]string, 0)
		for _, match := range links {
			if match[2] == "next" {
				found = append(found, match[1])
			}
		}
		if len(found) > 1 {
			return "", errors.New("ambiguous Release pagination")
		}
		nextURL = ""
		if len(found) == 1 {
			parsed, err := url.Parse(found[0])
			if err != nil || parsed.Scheme != "https" || parsed.Host != "api.github.com" ||
				parsed.Path != "/repos/"+PackageRepo+"/releases" || parsed.Fragment != "" ||
				parsed.User != nil || parsed.RawQuery == "" {
				return "", errors.New("Release pagination left approved endpoint") //nolint:staticcheck // frozen release diagnostic
			}
			nextURL = found[0]
		}
	}
	if len(matches) > 1 {
		return "", errors.New("duplicate exact-version Releases")
	}
	published, err := client.Get(ctx,
		"https://api.github.com/repos/"+PackageRepo+"/releases/tags/"+url.PathEscape(tag), auth, "")
	if err != nil {
		return "", err
	}
	ref, err := client.Get(ctx,
		"https://api.github.com/repos/"+PackageRepo+"/git/ref/tags/"+url.PathEscape(tag), auth, "")
	if err != nil {
		return "", err
	}
	for _, response := range []Response{published, ref} {
		if response.Status != 200 && response.Status != 404 {
			return "", errors.New("unauthorized/unknown tag response")
		}
		if response.Status == 404 {
			value, err := response.JSON()
			if err != nil {
				return "", err
			}
			object, ok := value.(map[string]any)
			if !ok || object["message"] != "Not Found" {
				return "", errors.New("malformed authorized absence")
			}
		}
	}
	if published.Status == 200 {
		value, err := published.JSON()
		if err != nil {
			return "", err
		}
		record, err := releaseRecord(value)
		if err != nil {
			return "", err
		}
		draft, _ := record["draft"].(bool)
		if record["tag_name"] != tag || draft || len(matches) == 0 || !jsonEqual(matches[0], record) {
			return "", errors.New("list/published evidence disagreement")
		}
	} else if len(matches) > 0 {
		if draft, _ := matches[0]["draft"].(bool); !draft {
			return "", errors.New("published Release concealed by tag probe")
		}
	}
	if ref.Status == 200 {
		value, err := ref.JSON()
		if err != nil {
			return "", err
		}
		object, ok := value.(map[string]any)
		if !ok {
			return "", errors.New("malformed exact git ref")
		}
		objValue, present := object["object"]
		if !present {
			objValue = map[string]any{}
		}
		obj, ok := objValue.(map[string]any)
		if !ok {
			return "", errors.New("malformed exact git ref")
		}
		kind, okKind := obj["type"].(string)
		sha, okSha := obj["sha"].(string)
		if object["ref"] != "refs/tags/"+tag || !okKind || (kind != "commit" && kind != "tag") ||
			!okSha || !sha40Pattern.MatchString(sha) {
			return "", errors.New("malformed exact git ref")
		}
	}
	if len(matches) > 0 {
		if draft, _ := matches[0]["draft"].(bool); draft {
			return ReleaseOccupiedByDraft, nil
		}
		return ReleaseOccupiedByPublished, nil
	}
	if ref.Status == 200 {
		return ReleaseOccupiedByTag, nil
	}
	return ReleaseAbsent, nil
}

func ValidateRepository(ctx context.Context, client PreflightClient, token string) error {
	repository, err := client.Get(ctx, "https://api.github.com/repos/"+PackageRepo, "Bearer "+token, "")
	if err != nil {
		return err
	}
	if err := RequireStatus(repository, 200); err != nil {
		return err
	}
	value, err := repository.JSON()
	if err != nil {
		return err
	}
	object, ok := value.(map[string]any)
	if !ok || object["full_name"] != PackageRepo {
		return errors.New("workflow repository authority mismatch")
	}
	return nil
}

func ReleaseTagAbsence(ctx context.Context, client PreflightClient, token, version string) ReleaseOutcome {
	client.SetSnapshot(true)
	defer client.SetSnapshot(false)
	for attempt := 0; attempt < 3; attempt++ {
		outcome, err := releaseTagSnapshot(ctx, client, token, version)
		if err != nil {
			if errors.Is(err, ErrTransient) {
				if attempt < 2 {
					sleepDelay(time.Duration(1<<attempt) * time.Second)
					continue
				}
				return ReleaseTransientFailure
			}
			return ReleaseUnauthorizedConcealed
		}
		if outcome != ReleaseTransientFailure {
			return outcome
		}
		if attempt < 2 {
			sleepDelay(time.Duration(1<<attempt) * time.Second)
		}
	}
	return ReleaseTransientFailure
}

func RequireReleaseAbsent(ctx context.Context, client PreflightClient, token, version string) error {
	if err := RequireTrustedInvocation(); err != nil {
		return err
	}
	outcome := ReleaseTagAbsence(ctx, client, token, version)
	if outcome != ReleaseAbsent {
		return errors.New("Release/tag collision check: " + string(outcome)) //nolint:staticcheck // frozen release diagnostic
	}
	return nil
}

func PreflightRun(ctx context.Context, args PreflightArgs) (map[string]any, error) {
	if !versionPattern.MatchString(args.Version) {
		return nil, errors.New("invalid stable image version")
	}
	if !sha40Pattern.MatchString(args.SourceSha) {
		return nil, errors.New("invalid source SHA")
	}
	runPattern := regexp.MustCompile(`^[1-9][0-9]*$`)
	if !runPattern.MatchString(args.RunID) || !runPattern.MatchString(args.RunAttempt) {
		return nil, errors.New("invalid workflow run binding")
	}
	if os.Getenv("GITHUB_REPOSITORY") != PackageRepo ||
		os.Getenv("GITHUB_REF") != "refs/heads/main" ||
		os.Getenv("GITHUB_SHA") != args.SourceSha ||
		os.Getenv("GITHUB_RUN_ID") != args.RunID ||
		os.Getenv("GITHUB_RUN_ATTEMPT") != args.RunAttempt {
		return nil, errors.New("preflight requires the exact trusted main workflow invocation")
	}
	if err := os.Mkdir(args.Out, 0o700); err != nil {
		return nil, err
	}
	private, err := os.MkdirTemp("", "release-private-auth-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(private) }()
	client := NewCurl(private)
	workflowToken := os.Getenv("GITHUB_TOKEN")
	ownerToken := os.Getenv("GHCR_PACKAGE_INVENTORY_TOKEN")
	actor := os.Getenv("GITHUB_ACTOR")
	if err := ValidateRepository(ctx, client, workflowToken); err != nil {
		return nil, err
	}
	exists, inventoryHash, err := OwnerInventory(ctx, client, ownerToken)
	if err != nil {
		return nil, err
	}
	if err := RequireReleaseAbsent(ctx, client, workflowToken, args.Version); err != nil {
		return nil, err
	}
	refs, err := CheckRefs(ctx, client, workflowToken, actor, args.Version, exists)
	if err != nil {
		return nil, err
	}
	orderedRefs := []string{"v" + args.Version, "v" + args.Version + "-amd64", "v" + args.Version + "-arm64"}
	refValues := make(map[string]any, len(refs))
	parts := make([]string, 0)
	for _, ref := range orderedRefs {
		outcome, present := refs[ref]
		if !present {
			continue
		}
		if outcome != OutcomePackageNotCreated && outcome != OutcomeRefAbsent {
			parts = append(parts, ref+"="+string(outcome))
		}
		refValues[ref] = string(outcome)
	}
	if len(parts) > 0 {
		return nil, errors.New("create-once preflight refused: " + strings.Join(parts, ", "))
	}
	evidence := map[string]any{
		"schema_version":         1,
		"product":                "standard",
		"version":                args.Version,
		"source_sha":             args.SourceSha,
		"build_run_id":           args.RunID,
		"build_run_attempt":      args.RunAttempt,
		"inventory_timestamp":    time.Now().Unix(),
		"maximum_age_seconds":    900,
		"owner_inventory_sha256": inventoryHash,
		"refs":                   refValues,
	}
	encoded, err := jsonMarshalIndentNewline(evidence)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(args.Out, "preflight.json"), encoded, 0o600); err != nil {
		return nil, err
	}
	return evidence, nil
}

type PreflightArgs struct {
	Version    string
	SourceSha  string
	RunID      string
	RunAttempt string
	Out        string
}
