package pnpmruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixturesDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "fixtures", "pnpm"))
	if err != nil {
		t.Fatalf("cannot resolve the fixture directory: %v", err)
	}
	return dir
}

func TestReadScenariosAcceptsCommittedListAndRefusesMalformed(t *testing.T) {
	scenarios, err := readScenarios(filepath.Join(fixturesDir(t), "packages.json"))
	if err != nil {
		t.Fatalf("committed packages.json refused: %v", err)
	}
	if len(scenarios) != 8 {
		t.Fatalf("committed list has %d packages, want 8", len(scenarios))
	}
	if scenarios[0].name != "fixture-package" || len(scenarios[0].versions) != 2 {
		t.Fatalf("first package is %+v", scenarios[0])
	}
	if scenarios[0].versions[1].ageHours == nil || *scenarios[0].versions[1].ageHours != 1 {
		t.Fatalf("fixture-package 1.1.0 age is %v, want 1", scenarios[0].versions[1].ageHours)
	}
	if scenarios[1].versions[0].ageHours != nil {
		t.Fatalf("fixture-missing 1.0.0 age is %v, want null", *scenarios[1].versions[0].ageHours)
	}
	if !scenarios[2].versions[0].provenance || !scenarios[3].versions[0].corrupt || !scenarios[5].versions[0].dependency {
		t.Fatalf("scenario flags did not survive: %+v", scenarios)
	}

	cases := []struct {
		name string
		body string
	}{
		{"empty", `[]`},
		{"not-list", `{}`},
		{"extra-package-field", `[{"name":"fixture","extra":1,"versions":[{"version":"1.0.0","ageHours":1}]}]`},
		{"bad-name", `[{"name":"Fixture","versions":[{"version":"1.0.0","ageHours":1}]}]`},
		{"duplicate-name", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":1}]},{"name":"fixture","versions":[{"version":"1.0.0","ageHours":1}]}]`},
		{"empty-versions", `[{"name":"fixture","versions":[]}]`},
		{"missing-age-field", `[{"name":"fixture","versions":[{"version":"1.0.0"}]}]`},
		{"extra-version-field", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":1,"extra":true}]}]`},
		{"bad-version", `[{"name":"fixture","versions":[{"version":"1.0","ageHours":1}]}]`},
		{"duplicate-version", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":1},{"version":"1.0.0","ageHours":2}]}]`},
		{"negative-age", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":-1}]}]`},
		{"fractional-age", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":1.5}]}]`},
		{"string-age", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":"1"}]}]`},
		{"string-flag", `[{"name":"fixture","versions":[{"version":"1.0.0","ageHours":1,"corrupt":"false"}]}]`},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "packages.json")
			if err := os.WriteFile(path, []byte(row.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := readScenarios(path); err == nil {
				t.Fatalf("malformed scenario list was accepted: %s", row.body)
			}
		})
	}
}

func TestMakePackageWritesTheReviewedMembers(t *testing.T) {
	hook := []byte("hook body")
	bin := []byte("bin body")
	first, err := makePackage("fixture-hooks", "1.0.0", true, hook, bin)
	if err != nil {
		t.Fatal(err)
	}
	second, err := makePackage("fixture-hooks", "1.0.0", true, hook, bin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("makePackage is not deterministic")
	}
	compressed, err := gzip.NewReader(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewReader(compressed)
	files := map[string]struct {
		body []byte
		mode int64
	}{}
	var order []string
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = struct {
			body []byte
			mode int64
		}{body, header.Mode}
		order = append(order, header.Name)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	wantOrder := "package/bin.js,package/hook.js,package/package.json"
	if strings.Join(order, ",") != wantOrder {
		t.Fatalf("members are %v, want %s", order, wantOrder)
	}
	if !bytes.Equal(files["package/hook.js"].body, hook) || files["package/hook.js"].mode != 0o644 {
		t.Fatalf("hook member is %+v", files["package/hook.js"])
	}
	if !bytes.Equal(files["package/bin.js"].body, bin) || files["package/bin.js"].mode != 0o755 {
		t.Fatalf("bin member is %+v", files["package/bin.js"])
	}
	var metadata struct {
		Name         string            `json:"name"`
		Version      string            `json:"version"`
		Bin          map[string]string `json:"bin"`
		Scripts      map[string]string `json:"scripts"`
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(files["package/package.json"].body, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata.Name != "fixture-hooks" || metadata.Version != "1.0.0" ||
		metadata.Bin["fixture-hooks"] != "bin.js" || metadata.Scripts["postinstall"] != "node hook.js" ||
		metadata.Dependencies["fixture-dependency"] != "1.0.0" {
		t.Fatalf("package metadata is %+v", metadata)
	}
	scoped, err := makePackage("@private/missing", "1.0.0", false, hook, bin)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err = gzip.NewReader(bytes.NewReader(scoped))
	if err != nil {
		t.Fatal(err)
	}
	archive = tar.NewReader(compressed)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == "package/package.json" {
			body, err := io.ReadAll(archive)
			if err != nil {
				t.Fatal(err)
			}
			var scopedMetadata struct {
				Bin          map[string]string `json:"bin"`
				Dependencies map[string]string `json:"dependencies"`
			}
			if err := json.Unmarshal(body, &scopedMetadata); err != nil {
				t.Fatal(err)
			}
			if scopedMetadata.Bin["missing"] != "bin.js" || scopedMetadata.Dependencies != nil {
				t.Fatalf("scoped package metadata is %+v", scopedMetadata)
			}
		}
	}
	_ = compressed.Close()
}

func TestRegistryServesMetadataAndIntegrityFailure(t *testing.T) {
	registry, err := NewRegistry(fixturesDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.CheckSeed(); err != nil {
		_ = registry.Close()
		t.Fatal(err)
	}
	client := &http.Client{}
	get := func(path string) (int, []byte) {
		response, err := client.Get(registry.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	status, body := get("/fixture-package")
	if status != http.StatusOK {
		t.Fatalf("metadata status %d", status)
	}
	var document struct {
		Name     string            `json:"name"`
		DistTags map[string]string `json:"dist-tags"`
		Versions map[string]struct {
			Dist struct {
				Tarball   string `json:"tarball"`
				Integrity string `json:"integrity"`
			} `json:"dist"`
		} `json:"versions"`
		Time map[string]string `json:"time"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	if document.Name != "fixture-package" || document.DistTags["latest"] != "1.1.0" {
		t.Fatalf("metadata document is %+v", document)
	}
	if _, present := document.Time["1.1.0"]; !present {
		t.Fatalf("metadata time lacks 1.1.0: %+v", document.Time)
	}
	archivePath := "/fixture-package/-/fixture-package-1.0.0.tgz"
	status, archive := get(archivePath)
	if status != http.StatusOK {
		t.Fatalf("tarball status %d", status)
	}
	digest := sha512.Sum512(archive)
	wantIntegrity := "sha512-" + base64.StdEncoding.EncodeToString(digest[:])
	if got := document.Versions["1.0.0"].Dist.Integrity; got != wantIntegrity {
		t.Fatalf("tarball integrity is %q, want %q", got, wantIntegrity)
	}
	if got := document.Versions["1.0.0"].Dist.Tarball; got != registry.URL+archivePath {
		t.Fatalf("tarball URL is %q", got)
	}
	status, corrupt := get("/fixture-corrupt/-/fixture-corrupt-1.0.0.tgz")
	if status != http.StatusOK || !bytes.HasSuffix(corrupt, []byte("corrupt")) {
		t.Fatalf("corrupt tarball status %d suffix %q", status, corrupt[len(corrupt)-7:])
	}
	status, trust := get("/fixture-trust")
	if status != http.StatusOK {
		t.Fatalf("fixture-trust status %d", status)
	}
	var trustDocument map[string]any
	if err := json.Unmarshal(trust, &trustDocument); err != nil {
		t.Fatal(err)
	}
	versions := trustDocument["versions"].(map[string]any)
	dist := versions["1.0.0"].(map[string]any)["dist"].(map[string]any)
	if _, ok := dist["attestations"]; !ok {
		t.Fatalf("fixture-trust 1.0.0 has no provenance: %+v", dist)
	}
	status, _ = get("/@private/missing")
	if status != http.StatusOK {
		t.Fatalf("scoped metadata status %d", status)
	}
	status, _ = get("/absent")
	if status != http.StatusNotFound {
		t.Fatalf("unknown path status %d, want 404", status)
	}
	requests := strings.Join(registry.Requests(), "\n")
	if !strings.Contains(requests, "fixture-package") || !strings.Contains(requests, "@private/missing") {
		t.Fatalf("requests did not record served paths:\n%s", requests)
	}
	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestAssertDefaultsWinRunsTheFullInstallMatrix(t *testing.T) {
	calls := 0
	runner := func(args []string, overrides map[string]string) (installOutcome, error) {
		calls++
		project := t.TempDir()
		if err := writeConflictingProject(project); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		outcome := installOutcome{project: project}
		switch calls {
		case 1, 2:
			outcome.status = 1
			if calls == 1 {
				outcome.output = "ERR_PNPM_NO_MATURE_MATCHING_VERSION"
			} else {
				outcome.output = "ERR_PNPM_TRUST_DOWNGRADE"
			}
		case 3:
			outcome.status = 0
		case 4:
			outcome.status = 1
			outcome.output = "ERR_PNPM_MISSING_TIME"
			if overrides["PNPM_CONFIG_TRUST_POLICY"] != "off" {
				t.Fatalf("missing-time row did not disable trust: %v", overrides)
			}
		case 5:
			outcome.status = 0
			if overrides["PNPM_CONFIG_MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME"] != "true" {
				t.Fatalf("missing-time allowed row overrides %v", overrides)
			}
		case 6, 7, 9:
			outcome.status = 0
			if err := os.MkdirAll(filepath.Join(project, "node_modules", "fixture-package"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, "node_modules", "fixture-package", "package.json"),
				[]byte(`{"version":"1.1.0"}`), 0o644); err != nil {
				t.Fatal(err)
			}
		case 8:
			outcome.status = 0
		case 10:
			outcome.status = 0
			if err := os.WriteFile(filepath.Join(project, "markers"),
				[]byte("fixture-hooks\nfixture-dependency\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("unexpected row %d: %s", calls, joined)
		}
		if calls == 10 && !strings.Contains(joined, "--allow-build=fixture-hooks") {
			t.Fatalf("approved row args %v", args)
		}
		return outcome, nil
	}
	if err := assertDefaultsWin(runner); err != nil {
		t.Fatalf("full matrix refused: %v", err)
	}
	if calls != 10 {
		t.Fatalf("matrix made %d calls, want 10", calls)
	}
	// A refusal row that succeeds must fail the assertion, not pass silently.
	calls = 0
	badRunner := func(args []string, overrides map[string]string) (installOutcome, error) {
		calls++
		project := t.TempDir()
		return installOutcome{project: project}, nil
	}
	if err := assertDefaultsWin(badRunner); err == nil {
		t.Fatal("a succeeding age refusal row passed assertDefaultsWin")
	}
}
