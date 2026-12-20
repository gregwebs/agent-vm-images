package layerbuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("cannot write %s: %v", path, err)
	}
	return path
}

func TestInspectQueries(t *testing.T) {
	rows := []struct {
		name       string
		body       string
		id         string
		idOK       bool
		platform   string
		platformOK bool
		size       string
		sizeOK     bool
	}{
		{
			name: "valid",
			body: `[{"Id":"sha256:abcd","Os":"linux","Architecture":"amd64","Size":12345}]`,
			id:   "sha256:abcd", idOK: true, platform: "linux/amd64", platformOK: true, size: "12345", sizeOK: true,
		},
		{
			name: "missing fields",
			body: `[{"RepoDigests":["x"]}]`,
			id:   "", idOK: false, platform: "/", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "null fields",
			body: `[{"Id":null,"Os":null,"Architecture":null,"Size":null}]`,
			id:   "", idOK: false, platform: "/", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "false is a query failure",
			body: `[{"Id":false,"Os":"linux","Architecture":"amd64","Size":false}]`,
			id:   "", idOK: false, platform: "linux/amd64", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "true renders as text",
			body: `[{"Id":true,"Os":"linux","Architecture":"amd64","Size":true}]`,
			id:   "true", idOK: true, platform: "linux/amd64", platformOK: true, size: "true", sizeOK: true,
		},
		{
			name: "numeric id and string size",
			body: `[{"Id":123,"Os":"linux","Architecture":"amd64","Size":"123"}]`,
			id:   "123", idOK: true, platform: "linux/amd64", platformOK: true, size: "123", sizeOK: true,
		},
		{
			name: "array and object compact",
			body: `[{"Id":[1],"Os":"linux","Architecture":"amd64","Size":{"a":1}}]`,
			id:   "[1]", idOK: true, platform: "linux/amd64", platformOK: true, size: `{"a":1}`, sizeOK: true,
		},
		{
			name: "partial platform",
			body: `[{"Os":"linux"}]`,
			id:   "", idOK: false, platform: "linux/", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "wrong platform component type",
			body: `[{"Os":1,"Architecture":"amd64"}]`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "bool platform component",
			body: `[{"Os":"linux","Architecture":true}]`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "top-level null",
			body: `null`,
			id:   "", idOK: false, platform: "/", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "empty array",
			body: `[]`,
			id:   "", idOK: false, platform: "/", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "null element",
			body: `[null]`,
			id:   "", idOK: false, platform: "/", platformOK: true, size: "", sizeOK: false,
		},
		{
			name: "top-level object",
			body: `{}`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "top-level string",
			body: `"linux/amd64"`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "top-level number",
			body: `1`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "top-level bool",
			body: `true`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "numeric element",
			body: `[1]`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "malformed empty",
			body: ``,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "malformed garbage",
			body: `garbage`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "malformed trailing",
			body: `[{"Id":"sha256:aa"}] trailing`,
			id:   "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
		{
			name: "multiple concatenated documents",
			body: `[{"Id":"sha256:aa","Os":"linux","Architecture":"amd64","Size":1}]
[{"Id":"sha256:bb","Os":"linux","Architecture":"amd64","Size":2}]`,
			id: "", idOK: false, platform: "", platformOK: false, size: "", sizeOK: false,
		},
	}
	for _, row := range rows {
		path := writeTemp(t, "inspect.json", row.body)
		id, idOK := inspectID(path)
		if idOK != row.idOK || (idOK && id != row.id) {
			t.Errorf("%s: inspectID = (%q, %v), want (%q, %v)", row.name, id, idOK, row.id, row.idOK)
		}
		platform, platformOK := inspectPlatform(path)
		if platformOK != row.platformOK || (platformOK && platform != row.platform) {
			t.Errorf("%s: inspectPlatform = (%q, %v), want (%q, %v)", row.name, platform, platformOK, row.platform, row.platformOK)
		}
		size, sizeOK := inspectSize(path)
		if sizeOK != row.sizeOK || (sizeOK && size != row.size) {
			t.Errorf("%s: inspectSize = (%q, %v), want (%q, %v)", row.name, size, sizeOK, row.size, row.sizeOK)
		}
	}
}

func TestImageIDAndSizeRules(t *testing.T) {
	for _, value := range []string{"sha256:abcd", "sha256:" + strings.Repeat("a", 64)} {
		if !validImageID(value) {
			t.Errorf("%q must be a valid ID", value)
		}
	}
	for _, value := range []string{"", "sha256:", "abcd", "sha256:ABCD", "sha256:ab cz", "sha256:" + strings.Repeat("A", 64)} {
		if validImageID(value) {
			t.Errorf("%q must be refused as an ID", value)
		}
	}
	for _, value := range []string{"0", "12345", "000"} {
		if !digitsOnly(value) {
			t.Errorf("%q must be digits", value)
		}
	}
	for _, value := range []string{"", "-1", "12.5", "12a", " 1"} {
		if digitsOnly(value) {
			t.Errorf("%q must not be digits", value)
		}
	}
}

func TestReadParent(t *testing.T) {
	root := t.TempDir()
	context := "examples/layers/demo"
	dir := filepath.Join(root, filepath.FromSlash(context))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("FROM scratch\nARG BASE_IMAGE=" + ParentRepository + "@sha256:" + digest + "\n")
	parent, err := readParent(root, context)
	if err != nil {
		t.Fatalf("valid parent refused: %v", err)
	}
	if parent != ParentRepository+"@sha256:"+digest {
		t.Fatalf("parent = %q", parent)
	}
	rows := []struct {
		name string
		body string
		want string
	}{
		{"missing", "FROM scratch\n", "found 0"},
		{"two", "ARG BASE_IMAGE=a\nARG BASE_IMAGE=b\n", "found 2"},
		{"wrong repository", "ARG BASE_IMAGE=example.com/x@sha256:" + digest + "\n", "parent must be a released"},
		{"empty value", "ARG BASE_IMAGE=\n", "got nothing"},
		{"short digest", "ARG BASE_IMAGE=" + ParentRepository + "@sha256:abc\n", "parent digest is not 64 lowercase hex"},
		{"uppercase digest", "ARG BASE_IMAGE=" + ParentRepository + "@sha256:" + strings.Repeat("A", 64) + "\n", "parent digest is not 64 lowercase hex"},
	}
	for _, row := range rows {
		write(row.body)
		if _, err := readParent(root, context); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: refusal %v does not name %q", row.name, err, row.want)
		}
	}
}

func TestBuildkitVersionsAndFirstLine(t *testing.T) {
	log := writeTemp(t, "builder.log", "Driver: docker\nBuildKit version: v1\nother line\nBuildKit version: v2  \n")
	if got := buildkitVersions(log); got != "v1\nv2" {
		t.Fatalf("buildkit versions = %q", got)
	}
	if got := buildkitVersions(writeTemp(t, "empty.log", "no match\n")); got != "" {
		t.Fatalf("empty buildkit versions = %q", got)
	}
	if got := firstLine(writeTemp(t, "first.log", "linux/amd64\nsecond\n")); got != "linux/amd64" {
		t.Fatalf("first line = %q", got)
	}
	if got := firstLine(writeTemp(t, "none.log", "")); got != "" {
		t.Fatalf("empty first line = %q", got)
	}
}

func TestNativePlatformFor(t *testing.T) {
	rows := map[string]string{
		"x86_64": "linux/amd64", "amd64": "linux/amd64",
		"arm64": "linux/arm64", "aarch64": "linux/arm64",
		"riscv64": "unknown", "": "unknown",
	}
	for machine, want := range rows {
		if got := nativePlatformFor(machine); got != want {
			t.Errorf("nativePlatformFor(%q) = %q, want %q", machine, got, want)
		}
	}
}
