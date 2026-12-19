package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func reply(status int, body any, headers ...map[string]string) Response {
	encoded, _ := json.Marshal(body)
	header := map[string]string{}
	if len(headers) > 0 {
		header = headers[0]
	}
	return Response{Status: status, Headers: header, Body: encoded}
}

type fakeClient struct {
	responses []Response
	requests  []struct {
		url    string
		kwargs map[string]string
	}
	snapshot bool
}

func (f *fakeClient) SetSnapshot(value bool) { f.snapshot = value }
func (f *fakeClient) IsSnapshot() bool       { return f.snapshot }

func (f *fakeClient) Get(ctx context.Context, rawURL, authorization, accept string) (Response, error) {
	f.requests = append(f.requests, struct {
		url    string
		kwargs map[string]string
	}{rawURL, map[string]string{"authorization": authorization, "accept": accept}})
	if len(f.responses) == 0 {
		return Response{}, errors.New("unexpected HTTP request")
	}
	response := f.responses[0]
	f.responses = f.responses[1:]
	if f.snapshot && (response.Status == 0 || response.Status == 429 || response.Status == 500 ||
		response.Status == 502 || response.Status == 503 || response.Status == 504) {
		return Response{}, ErrTransient
	}
	return response, nil
}

func TestManifestOutcomes(t *testing.T) {
	cases := []struct {
		status int
		code   string
		want   Outcome
	}{
		{401, "UNAUTHORIZED", OutcomeUnauthorized},
		{403, "DENIED", OutcomeUnauthorized},
		{404, "MANIFEST_UNKNOWN", OutcomeRefAbsent},
		{404, "NAME_UNKNOWN", OutcomeUnknown},
		{503, "UNAVAILABLE", OutcomeTransientFailure},
		{429, "TOOMANYREQUESTS", OutcomeTransientFailure},
	}
	for _, item := range cases {
		response := reply(item.status, map[string]any{"errors": []any{map[string]any{"code": item.code}}})
		got, err := ClassifyManifest(response, true)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(item.want) {
			t.Errorf("status %d code %s -> %s want %s", item.status, item.code, got, item.want)
		}
	}
	got, err := ClassifyManifest(reply(404, map[string]any{"errors": []any{map[string]any{"code": "MANIFEST_UNKNOWN"}}}), false)
	if err != nil || got != OutcomeUnknown {
		t.Fatalf("package absent manifest unknown -> %v, %v", got, err)
	}
	body := map[string]any{"schemaVersion": 2, "mediaType": ManifestMediaType}
	encoded, _ := json.Marshal(body)
	digest := sha256.Sum256(encoded)
	good := Response{Status: 200, Headers: map[string]string{"docker-content-digest": "sha256:" + hex.EncodeToString(digest[:])}, Body: encoded}
	if got, err := ClassifyManifest(good, true); err != nil || got != OutcomeRefPresent {
		t.Fatalf("occupied ref -> %v, %v", got, err)
	}
	bad := good
	bad.Headers = map[string]string{"docker-content-digest": "sha256:" + strings.Repeat("0", 64)}
	if got, err := ClassifyManifest(bad, true); err != nil || got != OutcomeUnknown {
		t.Fatalf("bad digest -> %v, %v", got, err)
	}
	for _, body := range []any{map[string]any{}, map[string]any{"errors": []any{}},
		map[string]any{"errors": []any{map[string]any{"message": "missing code"}}}} {
		if _, err := ClassifyManifest(reply(404, body), true); err == nil {
			t.Errorf("malformed reply %#v accepted", body)
		}
	}
}

func inventoryClient(records []Response, status int, scopes, login string) *fakeClient {
	headers := map[string]string{"x-oauth-scopes": scopes}
	if scopes == "" {
		headers["x-oauth-scopes"] = ""
	}
	responses := []Response{reply(status, map[string]any{"login": login}, headers)}
	responses = append(responses, records...)
	return &fakeClient{responses: responses}
}

func TestOwnerInventoryAuthority(t *testing.T) {
	client := inventoryClient([]Response{
		reply(200, []any{}),
		reply(404, map[string]any{"message": "Package not found."}),
	}, 200, "read:packages", "gregwebs")
	exists, digest, err := OwnerInventory(context.Background(), client, "fixture-read-token")
	if err != nil {
		t.Fatal(err)
	}
	if exists || len(digest) != 64 || len(client.requests) != 3 {
		t.Fatalf("exists=%v digest=%d requests=%d", exists, len(digest), len(client.requests))
	}
	for _, request := range client.requests {
		if request.kwargs["authorization"] != "Bearer fixture-read-token" {
			t.Fatal("authorization header differs")
		}
	}
	for _, message := range []string{"Not Found", "Package not found", "forbidden", ""} {
		client := inventoryClient([]Response{reply(200, []any{}), reply(404, map[string]any{"message": message})},
			200, "read:packages", "gregwebs")
		if _, _, err := OwnerInventory(context.Background(), client, "token"); err == nil {
			t.Errorf("message %q accepted", message)
		}
	}
	record := map[string]any{"name": "agent-vm-standard", "package_type": "container", "visibility": "private"}
	other := map[string]any{"name": "unrelated-private-package", "package_type": "container", "visibility": "private"}
	link := map[string]string{"link": `<https://api.github.com/users/gregwebs/packages?package_type=container&page=2>; rel="next"`}
	client = inventoryClient([]Response{reply(200, []any{other}, link), reply(200, []any{record}),
		reply(200, record)}, 200, "read:packages", "gregwebs")
	exists, digest, err = OwnerInventory(context.Background(), client, "fixture-read-token")
	if err != nil {
		t.Fatal(err)
	}
	if !exists || len(client.requests) != 4 {
		t.Fatalf("exists=%v requests=%d", exists, len(client.requests))
	}
	evidence := map[string]any{"target": "agent-vm-standard", "present": true, "visibility": "private"}
	sum := sha256.Sum256([]byte(pythonSortedJSON(evidence)))
	if digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest=%s", digest)
	}
	for _, kwargs := range []struct {
		status int
		login  string
		scopes string
	}{
		{403, "gregwebs", "read:packages"},
		{200, "other", "read:packages"},
		{200, "gregwebs", ""},
		{200, "gregwebs", "read:packages, write:packages"},
		{200, "gregwebs", "repo, read:packages"},
	} {
		client := inventoryClient(nil, kwargs.status, kwargs.scopes, kwargs.login)
		if _, _, err := OwnerInventory(context.Background(), client, "token"); err == nil {
			t.Errorf("inventory kwargs %+v accepted", kwargs)
		}
	}
	client = inventoryClient([]Response{reply(200, []any{record}), reply(404, map[string]any{"message": "Package not found."})},
		200, "read:packages", "gregwebs")
	if _, _, err := OwnerInventory(context.Background(), client, "token"); err == nil {
		t.Fatal("concealed package accepted")
	}
	for _, raw := range []string{
		"<http://api.github.com/users/gregwebs/packages?page=2>; rel=\"next\"",
		"<https://attacker.test/users/gregwebs/packages?page=2>; rel=\"next\"",
		"<https://api.github.com/user?page=2>; rel=\"next\"",
	} {
		if _, err := NextPage(raw); err == nil {
			t.Errorf("pagination %q accepted", raw)
		}
	}
}

func TestCheckRefsBootstrapAuthority(t *testing.T) {
	denied := reply(403, map[string]any{"errors": []any{map[string]any{"code": "DENIED"}}})
	client := &fakeClient{responses: []Response{denied}}
	results, err := CheckRefs(context.Background(), client, "fixture-workflow-token", "fixture", "0.1.0", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, outcome := range results {
		if outcome != OutcomePackageNotCreated {
			t.Fatalf("outcome=%s", outcome)
		}
	}
	if _, err := CheckRefs(context.Background(), &fakeClient{responses: []Response{denied}},
		"token", "fixture", "0.1.0", true); err == nil {
		t.Fatal("denied with package accepted")
	}
	if _, err := CheckRefs(context.Background(), &fakeClient{responses: []Response{
		reply(401, map[string]any{"errors": []any{map[string]any{"code": "UNAUTHORIZED"}}})}},
		"token", "fixture", "0.1.0", false); err == nil {
		t.Fatal("unauthorized accepted")
	}
	for _, item := range []struct {
		code          string
		packageExists bool
		want          Outcome
	}{
		{"MANIFEST_UNKNOWN", false, OutcomePackageNotCreated},
		{"MANIFEST_UNKNOWN", true, OutcomeRefAbsent},
		{"NAME_UNKNOWN", false, OutcomeUnknown},
	} {
		client := &fakeClient{responses: []Response{reply(200, map[string]any{"token": "fixture-bearer"})}}
		for i := 0; i < 3; i++ {
			client.responses = append(client.responses,
				reply(404, map[string]any{"errors": []any{map[string]any{"code": item.code}}}))
		}
		results, err := CheckRefs(context.Background(), client, "token", "fixture", "0.1.0", item.packageExists)
		if err != nil {
			t.Fatal(err)
		}
		for _, outcome := range results {
			if outcome != item.want {
				t.Errorf("%s package=%v -> %s want %s", item.code, item.packageExists, outcome, item.want)
			}
		}
	}
}

func draftClient(records []any, page2 []any, published any, tag any, status int) *fakeClient {
	if records == nil {
		records = []any{}
	}
	responses := []Response{reply(200, map[string]any{"full_name": PackageRepo})}
	headers := map[string]string{}
	if page2 != nil {
		headers["link"] = `<https://api.github.com/repos/gregwebs/agent-vm-images/releases?per_page=100&page=2>; rel="next"`
	}
	responses = append(responses, reply(status, records, headers))
	if page2 != nil {
		responses = append(responses, reply(200, page2))
	}
	if published == nil {
		responses = append(responses, reply(404, map[string]any{"message": "Not Found"}))
	} else {
		responses = append(responses, reply(200, published))
	}
	if tag == nil {
		responses = append(responses, reply(404, map[string]any{"message": "Not Found"}))
	} else {
		responses = append(responses, reply(200, tag))
	}
	return &fakeClient{responses: responses}
}

func TestReleaseTagAbsenceAuthority(t *testing.T) {
	savedSleep := sleepDelay
	sleepDelay = func(time.Duration) {}
	defer func() { sleepDelay = savedSleep }()
	check := func(client PreflightClient) ReleaseOutcome {
		return ReleaseTagAbsence(context.Background(), client, "fixture-workflow-token", "0.1.0")
	}
	client := draftClient(nil, nil, nil, nil, 200)
	if got := check(client); got != ReleaseAbsent || len(client.requests) != 4 {
		t.Fatalf("absence got %s requests %d", got, len(client.requests))
	}
	if !strings.Contains(client.requests[1].url, "/releases?per_page=100&page=1") {
		t.Fatal("page=1 not requested")
	}
	draft := map[string]any{"id": 1, "tag_name": "v0.1.0", "draft": true}
	if got := check(draftClient([]any{draft}, nil, nil, nil, 200)); got != ReleaseOccupiedByDraft {
		t.Fatalf("draft got %s", got)
	}
	if got := check(draftClient(nil, []any{draft}, nil, nil, 200)); got != ReleaseOccupiedByDraft {
		t.Fatalf("page2 draft got %s", got)
	}
	publishedRelease := map[string]any{"id": 2, "tag_name": "v0.1.0", "draft": false}
	if got := check(draftClient([]any{publishedRelease}, nil, publishedRelease, nil, 200)); got != ReleaseOccupiedByPublished {
		t.Fatalf("published got %s", got)
	}
	tag := map[string]any{"ref": "refs/tags/v0.1.0", "object": map[string]any{"type": "tag", "sha": strings.Repeat("a", 40)}}
	if got := check(draftClient(nil, nil, nil, tag, 200)); got != ReleaseOccupiedByTag {
		t.Fatalf("tag got %s", got)
	}
	if got := check(draftClient(nil, nil, publishedRelease, nil, 200)); got != ReleaseUnauthorizedConcealed {
		t.Fatalf("published without list got %s", got)
	}
	if got := check(draftClient([]any{publishedRelease}, nil, nil, nil, 200)); got != ReleaseUnauthorizedConcealed {
		t.Fatalf("concealed published got %s", got)
	}
	for _, status := range []int{401, 403, 404} {
		if got := check(draftClient(nil, nil, nil, nil, status)); got != ReleaseUnauthorizedConcealed {
			t.Errorf("status %d got %s", status, got)
		}
	}
	if got := check(draftClient(nil, []any{map[string]any{"tag_name": "v0.1.0"}}, nil, nil, 200)); got != ReleaseUnauthorizedConcealed {
		t.Fatalf("malformed page2 got %s", got)
	}
	client = draftClient(nil, nil, nil, nil, 200)
	client.responses[1] = reply(200, []any{}, map[string]string{"link": `<https://evil.test/>; rel="next"`})
	if got := check(client); got != ReleaseUnauthorizedConcealed {
		t.Fatalf("malicious pagination got %s", got)
	}
}

func TestReleaseTagTransientRetriesWholeSnapshot(t *testing.T) {
	savedSleep := sleepDelay
	sleepDelay = func(time.Duration) {}
	defer func() { sleepDelay = savedSleep }()
	client := &fakeClient{responses: []Response{
		reply(200, map[string]any{"full_name": PackageRepo}),
		reply(200, []any{}, map[string]string{"link": `<https://api.github.com/repos/gregwebs/agent-vm-images/releases?per_page=100&page=2>; rel="next"`}),
		reply(503, map[string]any{"message": "transient"}),
	}}
	client.responses = append(client.responses, draftClient([]any{map[string]any{"id": 3, "tag_name": "v0.1.0", "draft": true}}, nil, nil, nil, 200).responses...)
	if got := ReleaseTagAbsence(context.Background(), client, "token", "0.1.0"); got != ReleaseOccupiedByDraft {
		t.Fatalf("retry got %s", got)
	}
	pageOne := 0
	for _, request := range client.requests {
		if strings.HasSuffix(request.url, "&page=1") {
			pageOne++
		}
	}
	if pageOne != 2 {
		t.Fatalf("page one requests=%d", pageOne)
	}
	client = &fakeClient{responses: []Response{reply(503, map[string]any{}), reply(503, map[string]any{}), reply(503, map[string]any{})}}
	if got := ReleaseTagAbsence(context.Background(), client, "token", "0.1.0"); got != ReleaseTransientFailure {
		t.Fatalf("exhaustion got %s", got)
	}
	if len(client.requests) != 3 {
		t.Fatalf("exhaustion requests=%d", len(client.requests))
	}
}

func TestRunHTTPControlsPasses(t *testing.T) {
	if err := RunHTTPControls(context.Background()); err != nil {
		t.Fatal(err)
	}
}
