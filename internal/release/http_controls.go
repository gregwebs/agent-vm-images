package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RunHTTPControls is the loopback HTTP control the fixture transport execution
// runs after its docker fixtures. It exercises the same Curl snapshot/retry
// policy and bounded public transfer against sanitized local responses.
func RunHTTPControls(ctx context.Context) error {
	if err := httpDraftControls(ctx); err != nil {
		return err
	}
	return httpPublicTransferControl()
}

func httpDraftControls(ctx context.Context) error {
	type queued struct {
		status  int
		body    any
		headers map[string]string
	}
	queue := make([]queued, 0)
	paths := make([]string, 0)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		paths = append(paths, request.URL.RequestURI())
		if len(queue) == 0 {
			http.Error(writer, "unexpected HTTP request", http.StatusInternalServerError)
			return
		}
		item := queue[0]
		queue = queue[1:]
		for name, value := range item.headers {
			writer.Header().Set(name, value)
		}
		writer.WriteHeader(item.status)
		body, _ := json.Marshal(item.body)
		_, _ = writer.Write(body)
	}))
	defer server.Close()
	private, err := os.MkdirTemp("", "release-http-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(private) }()
	client := NewCurl(private)
	client.Protocol = "=http"
	client.RequestURL = func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme != "https" || parsed.Host != "api.github.com" {
			panic("unapproved fixture source")
		}
		target := server.URL + parsed.Path
		if parsed.RawQuery != "" {
			target += "?" + parsed.RawQuery
		}
		return target
	}
	savedSleep := sleepDelay
	sleepDelay = func(time.Duration) {}
	defer func() { sleepDelay = savedSleep }()
	check := func() ReleaseOutcome {
		return ReleaseTagAbsence(ctx, client, "nonsecret-fixture-token", "0.1.0")
	}
	response := func(status int, body any, headers ...map[string]string) {
		header := map[string]string{}
		if len(headers) > 0 {
			header = headers[0]
		}
		queue = append(queue, queued{status: status, body: body, headers: header})
	}
	link := map[string]string{"Link": `<https://api.github.com/repos/gregwebs/agent-vm-images/releases?per_page=100&page=2>; rel="next"`}
	setupAbsence := func(draft, page2 bool) {
		response(200, map[string]any{"full_name": PackageRepo})
		record := map[string]any{"id": 264, "tag_name": "v0.1.0", "draft": true}
		headers := map[string]string{}
		if page2 {
			headers = link
		}
		page := []any{}
		if draft && !page2 {
			page = []any{record}
		}
		response(200, page, headers)
		if page2 {
			second := []any{}
			if draft {
				second = []any{record}
			}
			response(200, second)
		}
		response(404, map[string]any{"message": "Not Found"})
		response(404, map[string]any{"message": "Not Found"})
	}
	setupAbsence(false, false)
	if got := check(); got != ReleaseAbsent {
		return fmt.Errorf("absence control got %s", got)
	}
	queue, paths = nil, nil
	setupAbsence(true, true)
	if got := check(); got != ReleaseOccupiedByDraft {
		return fmt.Errorf("draft page2 control got %s", got)
	}
	foundPage2 := false
	for _, path := range paths {
		if strings.Contains(path, "page=2") {
			foundPage2 = true
		}
	}
	if !foundPage2 {
		return errors.New("page 2 was not requested")
	}
	queue, paths = nil, nil
	setupAbsence(true, false)
	if got := check(); got != ReleaseOccupiedByDraft {
		return fmt.Errorf("draft page1 control got %s", got)
	}
	queue, paths = nil, nil
	response(200, map[string]any{"full_name": PackageRepo})
	response(200, []any{}, link)
	response(503, map[string]any{"message": "transient"})
	setupAbsence(true, false)
	if got := check(); got != ReleaseOccupiedByDraft {
		return fmt.Errorf("retry snapshot control got %s", got)
	}
	pageOneCount := 0
	for _, path := range paths {
		if strings.HasSuffix(path, "&page=1") {
			pageOneCount++
		}
	}
	if pageOneCount != 2 {
		return fmt.Errorf("snapshot retry requested page 1 %d times", pageOneCount)
	}
	for _, status := range []int{401, 403, 404} {
		queue, paths = nil, nil
		response(status, map[string]any{"message": "Not Found"})
		if got := check(); got != ReleaseUnauthorizedConcealed {
			return fmt.Errorf("status %d control got %s", status, got)
		}
	}
	queue, paths = nil, nil
	for attempt := 0; attempt < 3; attempt++ {
		response(503, map[string]any{"message": "fixture unavailable"})
	}
	if got := check(); got != ReleaseTransientFailure {
		return fmt.Errorf("transient exhaustion control got %s", got)
	}
	if len(paths) != 3 {
		return fmt.Errorf("transient exhaustion made %d requests", len(paths))
	}
	return nil
}

func httpPublicTransferControl() error {
	headersSeen := make(chan http.Header, 4)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		headersSeen <- request.Header.Clone()
		writer.WriteHeader(http.StatusOK)
		flusher, _ := writer.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		for attempt := 0; attempt < 100; attempt++ {
			if _, err := writer.Write([]byte(strings.Repeat("x", 4096))); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()
	root, err := os.MkdirTemp("", "release-public-http-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(root) }()
	if err := os.WriteFile(filepath.Join(root, ".curlrc"),
		[]byte("header = \"Authorization: Bearer synthetic-secret\"\ninsecure\n"), 0o600); err != nil {
		return err
	}
	destination := filepath.Join(root, "out")
	err = Transfer(context.Background(), []string{"--silent", "--max-time", "10",
		server.URL + "/stream"}, destination, 1024)
	if err == nil {
		return errors.New("bounded public transfer accepted an oversized stream")
	}
	if _, statErr := os.Stat(destination); statErr == nil {
		return errors.New("bounded public transfer left a partial output")
	}
	select {
	case headers := <-headersSeen:
		if headers.Get("Authorization") != "" {
			return errors.New("public transfer sent curlrc Authorization")
		}
	case <-time.After(2 * time.Second):
		return errors.New("public transfer made no request")
	}
	return nil
}

var _ = io.Discard
