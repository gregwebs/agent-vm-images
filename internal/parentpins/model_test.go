package parentpins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rootRelative = "../.."

func fixturePath(relative string) string {
	return filepath.Join(rootRelative, "script", "test", "fixtures", "parent-pins", relative)
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestInventoryRefusesDuplicateKeysAndMalformedRecords(t *testing.T) {
	inventory := readText(t, filepath.Join(rootRelative, Inventory))
	if _, err := parseInventory(inventory); err != nil {
		t.Fatalf("committed inventory: %v", err)
	}
	duplicates := map[string][2]string{
		"top level":           {`"schema": 1,`, `"schema": 1, "schema": 1,`},
		"pin":                 {`"debian": {`, `"debian": {}, "debian": {`},
		"platform":            {`"linux/amd64": {`, `"linux/amd64": {}, "linux/amd64": {`},
		"nested verification": {`"method": "hash-only",`, `"method": "hash-only", "method": "hash-only",`},
		"recipe entry":        {`"local_base": "standard"`, `"stage": null, "local_base": "standard"`},
	}
	for label, pair := range duplicates {
		text := strings.Replace(inventory, pair[0], pair[1], 1)
		if text == inventory {
			t.Fatalf("%s mutation did not apply", label)
		}
		_, err := parseInventory(text)
		if err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
			t.Fatalf("accepted duplicate %s key: %v", label, err)
		}
	}
	mutations := map[string][2]string{
		"unknown pin kind":            {`"docker-official-image"`, `"docker-official-image-x"`},
		"tag-only official reference": {`debian:13-slim@sha256:`, `debian:13-slim`},
		"tagged release reference":    {StandardRepo + `@sha256:`, StandardRepo + `:0.1.3@sha256:`},
		"missing amd64 platform":      {`"linux/amd64"`, `"linux/amd32"`},
		"unknown key":                 {`"expected_source":`, `"expected-source":`},
		"bad date":                    {`"resolved_on": "2`, `"resolved_on": "x`},
		"wrong signer ref":            {`"refs/heads/main"`, `"refs/heads/dev"`},
		"wrong method":                {`"method": "hash-only"`, `"method": "hash-ish"`},
	}
	for label, pair := range mutations {
		text := strings.Replace(inventory, pair[0], pair[1], 1)
		if text == inventory {
			t.Fatalf("%s mutation did not apply", label)
		}
		if _, err := parseInventory(text); err == nil {
			t.Fatalf("accepted inventory mutation: %s", label)
		}
	}
	forked := strings.Replace(inventory, "gregwebs/agent-vm-images", "gregwebs/agent-vm-images-fork", 1)
	if _, err := parseInventory(forked); err == nil || !strings.Contains(err.Error(), "repository") && !strings.Contains(err.Error(), "signer") {
		t.Fatalf("accepted a forked signer: %v", err)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(inventory), &value); err != nil {
		t.Fatal(err)
	}
	value["apt_open_gaps"] = []any{map[string]any{"recipe": "images/Dockerfile", "instruction": "RUN true", "owner": AptGapOwner}}
	raw, _ := json.Marshal(value)
	if _, err := parseInventoryBytes(raw); err == nil || !strings.Contains(err.Error(), "apt_open_gaps is closed") {
		t.Fatalf("accepted a recorded apt gap: %v", err)
	}
}

func TestParseFromsKeepsRawResolvedFormsAndGlobalArgs(t *testing.T) {
	inventory, err := parseInventoryBytes([]byte(readText(t, filepath.Join(rootRelative, Inventory))))
	if err != nil {
		t.Fatal(err)
	}
	froms, err := parseFroms(readText(t, filepath.Join(rootRelative, "images/Dockerfile")))
	if err != nil {
		t.Fatal(err)
	}
	if len(froms) != 2 || froms[0].Stage == nil || *froms[0].Stage != "recipe-contract-bin" || froms[0].ResolvedImage != "scratch" {
		t.Fatalf("base FROMs: %+v", froms)
	}
	parents, err := parentFroms(readText(t, filepath.Join(rootRelative, "images/Dockerfile")))
	if err != nil || len(parents) != 1 || parents[0].ResolvedImage != inventory.Pins[DebianPin].Reference().Text() {
		t.Fatalf("base parent FROM: %+v %v", parents, err)
	}
	standard, err := parseFroms(readText(t, filepath.Join(rootRelative, "images/standard/Dockerfile")))
	if err != nil {
		t.Fatal(err)
	}
	last := standard[len(standard)-1]
	if last.RawImage != "${BASE_IMAGE}" || last.ResolvedImage != LocalBase {
		t.Fatalf("standard parent FROM: %+v", last)
	}
	joined, err := parseFroms("ARG BASE_IMAGE=agent-vm-base:local\nFROM --platform=$BUILDPLATFORM golang:1.27.3-trixie \\\n    AS builder\n# a comment between instructions\nFROM ${BASE_IMAGE}\n")
	if err != nil || len(joined) != 2 || joined[0].Stage == nil || *joined[0].Stage != "builder" || joined[1].ResolvedImage != LocalBase {
		t.Fatalf("joined FROMs: %+v %v", joined, err)
	}
	for _, text := range []string{"FROM ${BASE_IMAGE}\n", "FROM ${BASE_IMAGE:-agent-vm-base:local}\n", "FROM pre${BASE_IMAGE}\n", "ARG BASE_IMAGE\nFROM ${BASE_IMAGE}\n"} {
		if _, err := parseFroms(text); err == nil {
			t.Fatalf("accepted unresolved FROM: %s", text)
		}
	}
}

func TestRecipeBindingAndClosedAptGaps(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(rootRelative))
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := parseInventoryBytes([]byte(readText(t, filepath.Join(root, Inventory))))
	if err != nil {
		t.Fatal(err)
	}
	recipes, err := walkRecipes(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRecipeParents(inventory, recipes); err != nil {
		t.Fatalf("committed recipes: %v", err)
	}
	if _, found := recipes["examples/layers/rust-dev/helper/vendor/example.com/lib/Dockerfile"]; found {
		t.Fatal("walkRecipes included a vendored Dockerfile")
	}
	reference := inventory.Pins[DebianPin].Reference()
	mutated := map[string]string{}
	for path, text := range recipes {
		mutated[path] = text
	}
	mutated["images/Dockerfile"] = strings.Replace(mutated["images/Dockerfile"], reference.Text(), string(reference.Repository)+":"+reference.Tag+"@sha256:"+strings.Repeat("0", 64), 1)
	if err := checkRecipeParents(inventory, mutated); err == nil {
		t.Fatal("accepted a changed Debian digest in a recipe")
	}
	for path := range recipes {
		mutated[path] = recipes[path]
	}
	mutated["images/Dockerfile"] = strings.Replace(mutated["images/Dockerfile"], reference.Text(), string(reference.Repository)+":"+reference.Tag, 1)
	if err := checkRecipeParents(inventory, mutated); err == nil {
		t.Fatal("accepted a tag-only parent")
	}
	for path := range recipes {
		mutated[path] = recipes[path]
	}
	mutated["examples/base-extension/Dockerfile"] = strings.Replace(mutated["examples/base-extension/Dockerfile"], "agent-vm-base:local", "agent-vm-base:other", 1)
	if err := checkRecipeParents(inventory, mutated); err == nil {
		t.Fatal("accepted a changed local base")
	}
}

func TestDebianPolicyAndSymlinkRefusal(t *testing.T) {
	policy, err := os.ReadFile(fixturePath("apt/etc/apt/sources.list.d/debian.sources"))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkDebianPolicy(policy); err != nil {
		t.Fatalf("fixture policy: %v", err)
	}
	mutations := [][2]string{
		{"Suites: trixie trixie-updates", "Suites: trixie"},
		{"URIs: http://deb.debian.org/debian\n", "URIs: https://deb.debian.org/debian\n"},
		{"Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp", "Signed-By: /etc/apt/keyrings/debian.pgp"},
		{"Components: main", "Components: main\nTrusted: yes"},
		{"Types: deb", "Types: deb deb-src"},
		{"Components: main", "Components:\n main"},
		{"Components: main", "Components: main\nComponents: main"},
	}
	for _, pair := range mutations {
		mutated := strings.Replace(string(policy), pair[0], pair[1], 1)
		if mutated == string(policy) {
			t.Fatalf("mutation did not apply: %q", pair[0])
		}
		if err := checkDebianPolicy([]byte(mutated)); err == nil {
			t.Fatalf("accepted Debian policy mutation: %q", pair[1])
		}
	}
	root := t.TempDir()
	link := filepath.Join(root, "apt-link")
	if err := os.Symlink(fixturePath("apt/etc/apt"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := readAptTree(link, fixturePath("apt/usr/share/keyrings")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("followed a symlinked apt tree: %v", err)
	}
}

func TestSourcePolicyAndReleaseVersion(t *testing.T) {
	debian := OfficialPolicy{Name: DebianPin, Tag: DebianTag, ExpectedSource: DebianSource}
	golang := OfficialPolicy{Name: GoPin, Tag: "golang:1.27.3-trixie", ExpectedSource: GoSource, RevisionFragment: true}
	goRevision := "41d9b4da70324ae7b6461ac2cc401b06719ff57d"
	for _, good := range []string{GoSource, strings.TrimSuffix(GoSource, ".git"), GoSource + "#" + goRevision + ":1.27/trixie"} {
		if err := checkSource(good, golang, goRevision); err != nil {
			t.Fatalf("refused Go source %s: %v", good, err)
		}
	}
	for _, bad := range []string{
		GoSource + "#" + goRevision + ":1.26/trixie",
		GoSource + "#" + goRevision + ":1.27/trixie/x",
		GoSource + "#" + strings.Repeat("0", 40) + ":1.27/trixie",
		GoSource + "#1.27/trixie",
	} {
		if err := checkSource(bad, golang, goRevision); err == nil {
			t.Fatalf("accepted Go source fragment: %s", bad)
		}
	}
	for _, good := range []string{DebianSource, strings.TrimSuffix(DebianSource, ".git")} {
		if err := checkSource(good, debian, "9c4818e3bfd35139d3798b0420e9c46836658b2e"); err != nil {
			t.Fatalf("refused Debian source %s: %v", good, err)
		}
	}
	for _, bad := range []string{
		DebianSource + ".evil",
		strings.Replace(DebianSource, "github.com", "github.com.evil", 1),
		strings.Replace(DebianSource, "github.com", "GitHub.com", 1),
		strings.Replace(DebianSource, "https://", "http://", 1),
		DebianSource + "?x=1",
		DebianSource + "/",
		strings.Replace(DebianSource, "debuerreotype", "debuerre%6ftype", 1),
	} {
		if err := checkSource(bad, debian, "9c4818e3bfd35139d3798b0420e9c46836658b2e"); err == nil {
			t.Fatalf("accepted source lookalike: %s", bad)
		}
	}
	if _, err := parseReleaseVersion("1.0", "test"); err == nil {
		t.Fatal("accepted a non-X.Y.Z release version")
	}
}
