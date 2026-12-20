package parentpins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

func TestT0aRetriesPassingAttemptAcrossUTCRollover(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		var seen []string
		note, err := stableUTCDate("T0a", suiteRoot, newFakeClock("2026-12-10", "2026-12-11", "2026-12-11"),
			func(attemptRoot, today string) error {
				entries, err := os.ReadDir(attemptRoot)
				if err != nil {
					return err
				}
				if len(entries) != 0 {
					return fmt.Errorf("the retry inherited the previous attempt")
				}
				if err := os.WriteFile(filepath.Join(attemptRoot, "tree"), []byte(today), 0o644); err != nil {
					return err
				}
				seen = append(seen, today)
				return nil
			})
		if err != nil {
			t.Fatalf("stable date: %v", err)
		}
		if strings.Join(seen, ",") != "2026-12-10,2026-12-11" {
			t.Fatalf("seen dates %v", seen)
		}
		if note != "retried: the UTC date rolled over" {
			t.Fatalf("note %q", note)
		}
		body, err := os.ReadFile(filepath.Join(suiteRoot, "T0a-attempt-1", "tree"))
		if err != nil || string(body) != "2026-12-10" {
			t.Fatalf("first attempt tree %q, %v", body, err)
		}
		report(t, "T0a", "retries a passing attempt across one UTC rollover and accepts the next", note)
	})
}

func TestT0bRaisesStableFailureOnce(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		var seen []string
		failure := errors.New("resolved_on is 2026-12-09, not the UTC date 2026-12-10")
		_, err := stableUTCDate("T0b", suiteRoot, newFakeClock("2026-12-10"),
			func(attemptRoot, today string) error {
				seen = append(seen, today)
				return failure
			})
		if err == nil || err != failure {
			t.Fatalf("the helper replaced the failure: %v", err)
		}
		if strings.Join(seen, ",") != "2026-12-10" {
			t.Fatalf("a stable failure was retried: %v", seen)
		}
		report(t, "T0b", "raises a failing attempt under a stable UTC date immediately, once", "")
	})
}

func TestT0cFailsAfterTwoUTCRollovers(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		var seen []string
		_, err := stableUTCDate("T0c", suiteRoot, newFakeClock("2026-12-10", "2026-12-11", "2026-12-11", "2026-12-12"),
			func(attemptRoot, today string) error {
				seen = append(seen, today)
				return nil
			})
		if err == nil || !strings.Contains(err.Error(), "rolled over twice") {
			t.Fatalf("the helper accepted two rollovers: %v", err)
		}
		if strings.Join(seen, ",") != "2026-12-10,2026-12-11" {
			t.Fatalf("the helper ran the wrong attempts: %v", seen)
		}
		report(t, "T0c", "fails when the UTC date rolls over twice while the case runs", "")
	})
}

func TestT0dDiscountsRolledOverCounts(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 1, "unchanged", 1), func() {
		var attempts []string
		note, err := stableUTCDate("T0d", suiteRoot, newFakeClock("2026-12-10", "2026-12-11", "2026-12-11"),
			func(attemptRoot, today string) error {
				attempts = append(attempts, today)
				return refusedValue(1, "T0d: a discarded attempt is refused", "T0d: a discarded attempt is refused", true)
			})
		if err != nil {
			t.Fatalf("stable date: %v", err)
		}
		if strings.Join(attempts, ",") != "2026-12-10,2026-12-11" {
			t.Fatalf("attempts %v", attempts)
		}
		if note != "retried: the UTC date rolled over" {
			t.Fatalf("note %q", note)
		}
		report(t, "T0d", "discounts a rolled-over attempt's refusal and unchanged counts", note)
	})
}

func TestT3bRefusesRecipeOnDiskNotInInventory(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 1, "unchanged", 2), func() {
		c := newCase(t, suiteRoot, "t3b")
		c.adopt()
		newRecipe := filepath.Join(c.repo, "examples", "layers", "new", "Dockerfile")
		if err := os.MkdirAll(filepath.Dir(newRecipe), 0o755); err != nil {
			t.Fatal(err)
		}
		reference, _ := c.inventory()["pins"].(map[string]any)["standard-release"].(map[string]any)["reference"].(string)
		if err := os.WriteFile(newRecipe, []byte("FROM "+reference+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		c.snapshot()
		status := c.run([]string{"debian"}, nil)
		c.refused(status, "unlisted", true)
		if !strings.Contains(c.output, "examples/layers/new/Dockerfile") {
			t.Fatalf("output did not name the unlisted recipe:\n%s", c.output)
		}
		if strings.Contains(c.output, "parent-pins: published") {
			t.Fatalf("the refresh published:\n%s", c.output)
		}
		c.noWork(false)
		report(t, "T3b", "refuses a recipe on disk that the inventory does not list", "")
	})
}

func assertJSONEqual(t *testing.T, got, want any, what string) {
	t.Helper()
	gotBytes, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("%s: got %s want %s", what, gotBytes, wantBytes)
	}
}

func stringValue(t *testing.T, value any, what string) string {
	t.Helper()
	text, ok := value.(string)
	if !ok {
		t.Fatalf("%s is %T, not a string", what, value)
	}
	return text
}

func mapValue(t *testing.T, value any, what string) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, not an object", what, value)
	}
	return object
}

func arrayValue(t *testing.T, value any, what string) []any {
	t.Helper()
	array, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is %T, not an array", what, value)
	}
	return array
}

func TestT6BootstrapsAllPinsAndReportsUnchanged(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 4), func() {
		c := newCase(t, suiteRoot, "t6")
		c.bootstrap()
		if live := c.liveContainers(); len(live) != 0 {
			t.Fatalf("an extraction container was left behind: %v", live)
		}
		inventory := c.inventory()
		if fmt.Sprint(inventory["schema"]) != "1" {
			t.Fatalf("schema %v", inventory["schema"])
		}
		pins := mapValue(t, inventory["pins"], "pins")
		var pinNames []string
		for name := range pins {
			pinNames = append(pinNames, name)
		}
		sort.Strings(pinNames)
		assertJSONEqual(t, pinNames, []string{"debian", "golang-builder", "standard-release"}, "pin names")
		debian := mapValue(t, pins["debian"], "debian pin")
		if got := stringValue(t, debian["reference"], "debian reference"); got != "debian:13-slim@"+digestOf(c.fixture("registry/debian-index.json"), t) {
			t.Fatalf("debian reference %q", got)
		}
		debianPlatforms := mapValue(t, debian["platforms"], "debian platforms")
		var platformNames []string
		for name := range debianPlatforms {
			platformNames = append(platformNames, name)
		}
		sort.Strings(platformNames)
		assertJSONEqual(t, platformNames, []string{"linux/amd64", "linux/arm64"}, "debian platforms")
		if got := stringValue(t, mapValue(t, debianPlatforms["linux/amd64"], "amd64")["manifest"], "amd64 manifest"); got != digestOf(c.fixture("registry/debian-amd64.json"), t) {
			t.Fatalf("amd64 manifest %q", got)
		}
		arm64 := mapValue(t, debianPlatforms["linux/arm64"], "arm64")
		if got := stringValue(t, arm64["manifest"], "arm64 manifest"); got != digestOf(c.fixture("registry/debian-arm64.json"), t) {
			t.Fatalf("arm64 manifest %q", got)
		}
		if got := stringValue(t, arm64["revision"], "arm64 revision"); got != debianRevision {
			t.Fatalf("arm64 revision %q", got)
		}
		if got := stringValue(t, debian["expected_source"], "debian source"); got != debianSource {
			t.Fatalf("debian source %q", got)
		}
		verification := mapValue(t, debian["verification"], "debian verification")
		if stringValue(t, verification["method"], "method") != "hash-only" {
			t.Fatalf("debian verification %v", verification)
		}
		if stringValue(t, verification["reviewed_on"], "reviewed_on") != stringValue(t, debian["resolved_on"], "resolved_on") {
			t.Fatalf("reviewed_on != resolved_on: %v", verification)
		}
		if evidence := arrayValue(t, verification["evidence"], "evidence"); len(evidence) != 4 {
			t.Fatalf("evidence length %d", len(evidence))
		}
		release := mapValue(t, pins["standard-release"], "release pin")
		if got := stringValue(t, release["reference"], "release reference"); got != released+"@"+digestOf(c.fixture("registry/standard-index.json"), t) {
			t.Fatalf("release reference %q", got)
		}
		if stringValue(t, release["version"], "release version") != "0.1.3" {
			t.Fatalf("release version %v", release["version"])
		}
		if _, present := release["expected_source"]; present {
			t.Fatal("release pin carries expected_source")
		}
		releasePlatforms := mapValue(t, release["platforms"], "release platforms")
		assertJSONEqual(t, releasePlatforms["linux/amd64"], map[string]any{"manifest": digestOf(c.fixture("registry/standard-amd64.json"), t)}, "release amd64")
		releaseVerification := mapValue(t, release["verification"], "release verification")
		for key, wanted := range map[string]string{
			"method":              "github-attestation",
			"signer_workflow":     c.attest["workflow"],
			"source_ref":          "refs/heads/main",
			"source_sha":          sourceSHA,
			"invocation_url":      invocation,
			"release_json_sha256": "sha256:" + c.attest["release_json_sha256"],
		} {
			if got := stringValue(t, releaseVerification[key], key); got != wanted {
				t.Fatalf("release verification %s = %q, want %q", key, got, wanted)
			}
		}
		golang := mapValue(t, pins["golang-builder"], "golang pin")
		if got := stringValue(t, golang["reference"], "golang reference"); got != "golang:1.27.3-trixie@"+digestOf(c.fixture("registry/golang-index.json"), t) {
			t.Fatalf("golang reference %q", got)
		}
		golangPlatforms := mapValue(t, golang["platforms"], "golang platforms")
		if source := stringValue(t, mapValue(t, golangPlatforms["linux/amd64"], "golang amd64")["source"], "golang source"); !strings.Contains(source, ":1.27/trixie") {
			t.Fatalf("golang source %q", source)
		}
		recipes := mapValue(t, inventory["recipes"], "recipes")
		rustRecipe := arrayValue(t, recipes["examples/layers/rust-dev/Dockerfile"], "rust recipe")
		assertJSONEqual(t, rustRecipe[0], map[string]any{"stage": "rust-dev-helper", "pin": "golang-builder"}, "rust recipe first parent")
		assertJSONEqual(t, recipes["images/Dockerfile"], []any{map[string]any{"stage": nil, "pin": "debian"}}, "images recipe")
		standardRecipe := arrayValue(t, recipes["images/standard/Dockerfile"], "standard recipe")
		assertJSONEqual(t, standardRecipe[len(standardRecipe)-1], map[string]any{"stage": nil, "local_base": "standard"}, "standard last parent")
		assertJSONEqual(t, recipes["examples/base-extension/Dockerfile"], []any{map[string]any{"stage": nil, "local_base": "extension"}}, "extension recipe")
		if len(recipes) != 7 {
			t.Fatalf("recipe count %d", len(recipes))
		}
		base := string(harness.ReadFile(t, filepath.Join(c.repo, baseDockerfile)))
		if !strings.Contains(base, "FROM debian:13-slim@"+digestOf(c.fixture("registry/debian-index.json"), t)) {
			t.Fatalf("base Dockerfile did not move:\n%s", base)
		}
		sources := string(harness.ReadFile(t, filepath.Join(c.repo, policyFiles[0])))
		if strings.Count(sources, "Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp") != 2 {
			t.Fatalf("sources Signed-By count:\n%s", sources)
		}
		if strings.Count(sources, "# http://snapshot.debian.org/") != 2 {
			t.Fatalf("snapshot comments were not preserved:\n%s", sources)
		}
		keyrings := strings.Split(strings.TrimRight(string(harness.ReadFile(t, filepath.Join(c.repo, policyFiles[1]))), "\n"), "\n")
		sortedKeyrings := append([]string(nil), keyrings...)
		sort.Strings(sortedKeyrings)
		assertJSONEqual(t, keyrings, sortedKeyrings, "keyrings sorted")
		foundSigned, foundTrusted := false, false
		for _, line := range keyrings {
			if len(strings.SplitN(line, "  ", 2)[0]) != 64 {
				t.Fatalf("keyring line malformed: %q", line)
			}
			if strings.HasSuffix(line, "  usr/share/keyrings/debian-archive-keyring.pgp") {
				foundSigned = true
			}
			if strings.Contains(line, "  etc/apt/trusted.gpg.d/") {
				foundTrusted = true
			}
		}
		if !foundSigned || !foundTrusted {
			t.Fatalf("keyrings missing entries: %v", keyrings)
		}
		for _, fragment := range []string{
			"after  debian: debian:13-slim@sha256:",
			"linux/arm64: " + digestOf(c.fixture("registry/debian-arm64.json"), t),
			"proposal",
			"+FROM debian:13-slim@",
			"authenticated v0.1.3 at " + invocation,
		} {
			if !strings.Contains(c.output, fragment) {
				t.Fatalf("output missing %q:\n%s", fragment, c.output)
			}
		}
		if gaps := arrayValue(t, inventory["apt_open_gaps"], "apt_open_gaps"); len(gaps) != 0 {
			t.Fatalf("bootstrap recorded an apt gap: %v", gaps)
		}
		c.noWork(false)
		c.commit("adopt")
		c.unchanged()
		for _, arguments := range [][]string{{"debian"}, {"golang-builder"}, {"standard-release", "0.1.3"}} {
			if status := c.run(arguments, nil); status != 0 {
				t.Fatalf("arguments %v status %d:\n%s", arguments, status, c.output)
			}
			if !strings.Contains(c.output, "unchanged") {
				t.Fatalf("arguments %v did not report unchanged:\n%s", arguments, c.output)
			}
			c.unchanged()
			c.noWork(false)
		}
		metadataRaw := harness.ReadFile(t, c.fixture(releaseFixture))
		metadata := objValue(t, decodeJSON(t, metadataRaw), "release metadata")
		platforms := arrValue(t, metadata["platforms"], "release platforms")
		second := objValue(t, platforms[1], "second platform")
		selections := objValue(t, second["selections"], "selections")
		if len(selections) != 8 {
			t.Fatalf("metadata selections %d", len(selections))
		}
		if _, present := selections["opencode-claude"]; present {
			t.Fatal("metadata carries opencode-claude")
		}
		graph := objValue(t, second["graph"], "graph")
		if _, present := graph["variant"]; present {
			t.Fatal("metadata graph carries a variant")
		}
		report(t, "T6", "bootstraps all pins, keeps review data and reports unchanged reruns", "")
	})
}

func TestT7RefusesAllResolutionMutations(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 31), func() {
		type mutation struct {
			label    string
			fragment string
			mutate   func(*Case)
			refresh  bool
		}
		replaceSource := func(value, old, replacement string) string {
			return strings.Replace(value, old, replacement, 1)
		}
		debianSourceMutation := func(source string) func(*Case) {
			return func(c *Case) {
				child := c.fixture("registry/debian-arm64.json")
				c.editJSON(child, func(value any) {
					root := objValue(t, value, "debian arm64")
					annotations := map[string]any{}
					if existing, ok := root["annotations"].(map[string]any); ok {
						annotations = existing
					}
					annotations[sourceKey] = source
					root["annotations"] = annotations
				})
				index := c.fixture(debianIndex)
				c.editJSON(index, func(value any) {
					root := objValue(t, value, "debian index")
					for _, entry := range arrValue(t, root["manifests"], "manifests") {
						descriptor := objValue(t, entry, "descriptor")
						platform := objValue(t, descriptor["platform"], "platform")
						if platform["architecture"] != "arm64" {
							continue
						}
						annotations := map[string]any{}
						if existing, ok := descriptor["annotations"].(map[string]any); ok {
							annotations = existing
						}
						annotations[sourceKey] = source
						descriptor["annotations"] = annotations
						descriptor["digest"] = digestOf(child, t)
						info, err := os.Stat(child)
						if err != nil {
							t.Fatal(err)
						}
						descriptor["size"] = info.Size()
					}
				})
				c.writeState()
			}
		}
		mutations := []mutation{
			{"child bytes mismatch", "child bytes do not hash to", func(c *Case) {
				c.specs["debian"].Children["arm64"] = "registry/debian-amd64.json"
			}, false},
			{"wrong repository", "not the reviewed repository", debianSourceMutation(replaceSource(debianSource, "debuerreotype", "debuerreotype-evil")), false},
			{"dot-git-evil suffix", "not the reviewed repository", debianSourceMutation(debianSource + ".evil"), false},
			{"lookalike host", "not the reviewed repository", debianSourceMutation(replaceSource(debianSource, "github.com", "github.com.evil")), false},
			{"encoded separator", "encoded or escaped source URL", debianSourceMutation(replaceSource(debianSource, "debuerreotype", "debuerre%6ftype")), false},
			{"source query", "source carries query, userinfo or parameters", debianSourceMutation(debianSource + "?x=1"), false},
			{"source fragment", "unexpected source fragment", debianSourceMutation(debianSource + "#" + debianRevision), false},
			{"missing revision", "missing org.opencontainers.image.revision", func(c *Case) {
				c.mutate(debianIndex, func(path string) {
					c.editJSON(path, func(value any) {
						root := objValue(t, value, "debian index")
						manifests := arrValue(t, root["manifests"], "manifests")
						annotations := objValue(t, objValue(t, manifests[0], "manifest")["annotations"], "annotations")
						delete(annotations, "org.opencontainers.image.revision")
					})
				})
			}, false},
			{"missing source", "missing org.opencontainers.image.source", func(c *Case) {
				c.mutate(debianIndex, func(path string) {
					c.editJSON(path, func(value any) {
						root := objValue(t, value, "debian index")
						manifests := arrValue(t, root["manifests"], "manifests")
						annotations := objValue(t, objValue(t, manifests[0], "manifest")["annotations"], "annotations")
						delete(annotations, "org.opencontainers.image.source")
					})
				})
			}, false},
			{"conflicting revision", "conflicting org.opencontainers.image.revision", func(c *Case) {
				child := c.fixture("registry/debian-amd64.json")
				c.editJSON(child, func(value any) {
					root := objValue(t, value, "debian amd64")
					annotations := map[string]any{}
					if existing, ok := root["annotations"].(map[string]any); ok {
						annotations = existing
					}
					annotations["org.opencontainers.image.revision"] = strings.Repeat("0", 40)
					root["annotations"] = annotations
				})
				index := c.fixture(debianIndex)
				c.editJSON(index, func(value any) {
					root := objValue(t, value, "debian index")
					manifests := arrValue(t, root["manifests"], "manifests")
					descriptor := objValue(t, manifests[0], "descriptor")
					descriptor["digest"] = digestOf(child, t)
					info, err := os.Stat(child)
					if err != nil {
						t.Fatal(err)
					}
					descriptor["size"] = info.Size()
				})
			}, false},
			{"duplicate platform", "duplicate linux/amd64 child", func(c *Case) {
				c.mutate(debianIndex, func(path string) {
					c.editJSON(path, func(value any) {
						root := objValue(t, value, "debian index")
						manifests := arrValue(t, root["manifests"], "manifests")
						copyEntry := map[string]any{}
						for key, item := range objValue(t, manifests[0], "first manifest") {
							copyEntry[key] = item
						}
						root["manifests"] = append(append(append([]any(nil), manifests[:1]...), copyEntry), manifests[1:]...)
					})
				})
			}, false},
			{"official arm64 without variant", "must declare variant v8", func(c *Case) {
				c.mutate(debianIndex, func(path string) {
					c.editJSON(path, func(value any) {
						root := objValue(t, value, "debian index")
						for _, entry := range arrValue(t, root["manifests"], "manifests") {
							descriptor := objValue(t, entry, "descriptor")
							platform := objValue(t, descriptor["platform"], "platform")
							if platform["architecture"] == "arm64" {
								delete(platform, "variant")
							}
						}
					})
				})
			}, false},
			{"missing arm64 child", "children are required", func(c *Case) {
				c.mutate(debianIndex, func(path string) {
					c.editJSON(path, func(value any) {
						root := objValue(t, value, "debian index")
						var kept []any
						for _, entry := range arrValue(t, root["manifests"], "manifests") {
							descriptor := objValue(t, entry, "descriptor")
							platform, _ := descriptor["platform"].(map[string]any)
							if platform != nil && platform["architecture"] == "arm64" {
								continue
							}
							kept = append(kept, entry)
						}
						root["manifests"] = kept
					})
				})
			}, false},
			{"unsupported index media type", "unsupported index media type", func(c *Case) {
				c.mutate(debianIndex, func(path string) {
					c.editJSON(path, func(value any) {
						objValue(t, value, "debian index")["mediaType"] = "application/vnd.example+json"
					})
				})
			}, false},
			{"changed Debian suite", "URI/suite policy changed", func(c *Case) {
				c.mutate("apt/etc/apt/sources.list.d/debian.sources", func(path string) {
					c.replaceFile(path, "Suites: trixie trixie-updates", "Suites: trixie")
				})
			}, false},
			{"changed Debian key path", "Signed-By policy changed", func(c *Case) {
				c.mutate("apt/etc/apt/sources.list.d/debian.sources", func(path string) {
					c.replaceFile(path, "Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp", "Signed-By: /usr/share/keyrings/other.pgp")
				})
			}, false},
			{"trusted.gpg present", "ships /etc/apt/trusted.gpg", func(c *Case) {
				if err := os.WriteFile(c.fixture("apt/etc/apt/trusted.gpg"), []byte("legacy keyring\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}, false},
			{"cross-arch apt difference", "apt sources differ", func(c *Case) {
				arm := c.fixture("apt-arm64")
				harness.CopyTree(t, c.fixture("apt"), arm)
				c.replaceFile(filepath.Join(arm, "etc/apt/sources.list.d/debian.sources"), "Components: main", "Components: contrib")
				c.specs["debian"].Apt["arm64"] = "apt-arm64"
			}, false},
			{"missing metadata signature", "no matching attestations", func(c *Case) {
				c.failures["attestation"] = []string{"release-metadata.sigstore.json"}
			}, false},
			{"missing index signature", "no matching attestations", func(c *Case) {
				c.failures["attestation"] = []string{"release-index.sigstore.json"}
			}, false},
			{"missing release asset", "download of release.json failed", func(c *Case) {
				c.failures["downloads"] = []string{"release.json"}
			}, false},
			{"tampered metadata bytes", "does not match the signed subject", func(c *Case) {
				c.replaceFile(c.releaseJSON, `"version": "0.1.3"`, `"version": "0.1.4"`)
			}, false},
			{"metadata version mismatch", "is version '0.1.4', not '0.1.3'", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) { value["version"] = "0.1.4" })
			}, false},
			{"metadata product mismatch", "not a schema-1 standard release", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) { value["product"] = "other" })
			}, false},
			{"metadata index mismatch", "is not the expected", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) { value["index_digest"] = "sha256:" + strings.Repeat("0", 64) })
			}, false},
			{"metadata source sha mismatch", "wrong --source-digest", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) { value["source_sha"] = strings.Repeat("1", 40) })
			}, false},
			{"metadata invocation mismatch", "invocation URL disagrees", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) {
					platforms := arrValue(t, value["platforms"], "platforms")
					objValue(t, platforms[0], "first platform")["invocation_url"] = strings.Replace(invocation, "37775269427", "37775269428", 1)
				})
			}, false},
			{"metadata tag mismatch", "tag does not match its version", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) { value["release_tag"] = "v0.1.4" })
			}, false},
			{"duplicate platform in metadata", "repeats the linux/arm64 platform", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) {
					platforms := arrValue(t, value["platforms"], "platforms")
					graph := objValue(t, objValue(t, platforms[0], "first platform")["graph"], "graph")
					graph["architecture"] = "arm64"
				})
			}, false},
			{"empty selection record", "empty selection record", func(c *Case) {
				c.tamperMarker(releaseFixture, func(value map[string]any) {
					platforms := arrValue(t, value["platforms"], "platforms")
					objValue(t, platforms[0], "first platform")["selections"] = map[string]any{}
				})
			}, false},
			{"registry index bytes differ", "bytes do not hash to", func(c *Case) {
				c.override[released+"@sha256:"+c.attest["index_digest"]] = c.fixture("registry/standard-amd64.json")
			}, false},
		}
		for index, entry := range mutations {
			c := newCase(t, suiteRoot, fmt.Sprintf("t7-%02d", index+1))
			if entry.refresh {
				c.adopt()
			}
			entry.mutate(c)
			c.writeState()
			arguments := []string{"--bootstrap"}
			if entry.refresh {
				arguments = []string{"debian"}
			}
			status := c.run(arguments, nil)
			if status != 1 {
				t.Fatalf("%s: expected a refusal, got %d:\n%s", entry.label, status, c.output)
			}
			if !strings.Contains(c.output, entry.fragment) {
				t.Fatalf("%s: expected %q in:\n%s", entry.label, entry.fragment, c.output)
			}
			if err := c.unchangedErr(); err != nil {
				t.Fatalf("%s: %v", entry.label, err)
			}
			c.noWork(false)
			if live := c.liveContainers(); len(live) != 0 {
				t.Fatalf("%s: an extraction container survived: %v", entry.label, live)
			}
		}
		report(t, "T7", fmt.Sprintf("refuses all %d resolution mutations without changing sources", len(mutations)), "")
	})
}

func TestT8SelectionAndAdoptionStates(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 4, "unchanged", 6), func() {
		c := newCase(t, suiteRoot, "t8")
		for _, arguments := range [][]string{
			{"latest"}, {"debian", "debian:13-slim"}, {"standard-release"},
			{"standard-release", "1.0"}, {"golang-builder", "golang:latest-trixie"},
			{"--bootstrap", "debian"}, {"nonsense"}, {},
		} {
			if status := c.run(arguments, nil); status != 2 {
				t.Fatalf("arguments %v status %d:\n%s", arguments, status, c.output)
			}
		}
		if status := c.run([]string{"--bootstrap"}, map[string]string{"GITHUB_ACTIONS": "true"}); status != 2 {
			t.Fatalf("GitHub Actions status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "GitHub Actions") || !strings.Contains(c.output, "#105") {
			t.Fatalf("GitHub Actions refusal text:\n%s", c.output)
		}
		c.unchanged()

		partial := newCase(t, suiteRoot, "t8b")
		if err := os.WriteFile(filepath.Join(partial.repo, inventoryPath), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		partial.snapshot()
		partial.run([]string{"--bootstrap"}, nil)
		partial.refused(partial.status, "partial adoption", true)
		if body := harness.ReadFile(t, filepath.Join(partial.repo, inventoryPath)); string(body) != "{}\n" {
			t.Fatalf("inventory changed to %q", body)
		}

		partialApt := newCase(t, suiteRoot, "t8c")
		if err := os.MkdirAll(filepath.Join(partialApt.repo, "images", "apt-policy"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(partialApt.repo, policyFiles[0]), []byte("Types: deb\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		partialApt.snapshot()
		partialApt.run([]string{"--bootstrap"}, nil)
		partialApt.refused(partialApt.status, "partial adoption", true)

		noInventory := newCase(t, suiteRoot, "t8d")
		noInventory.run([]string{"debian"}, nil)
		noInventory.refused(noInventory.status, "no inventory to refresh", true)

		adopted := newCase(t, suiteRoot, "t8e")
		adopted.adopt()
		adopted.run([]string{"--bootstrap"}, nil)
		adopted.refused(adopted.status, "only valid before the inventory is adopted", true)
		report(t, "T8", "refuses usage errors, CI execution and every partial adoption state", "")
	})
}

func TestT9RefusesDirtyInputsAndDestinations(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 6, "unchanged", 8), func() {
		c := newCase(t, suiteRoot, "t9")
		c.adopt()
		dirty := func(relative, text string) {
			handle, err := os.OpenFile(filepath.Join(c.repo, relative), os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := handle.WriteString(text); err != nil {
				t.Fatal(err)
			}
			if err := handle.Close(); err != nil {
				t.Fatal(err)
			}
			c.snapshot()
		}
		clean := func(relative string) {
			c.git("reset", "-q", "HEAD", relative)
			c.git("checkout", "--", relative)
			c.snapshot()
		}
		dirty(baseDockerfile, "# local edit\n")
		c.run([]string{"debian"}, nil)
		c.refused(c.status, "refusing dirty or untracked input/destination: "+baseDockerfile, true)
		clean(baseDockerfile)
		dirty(baseDockerfile, "# staged edit\n")
		c.git("add", baseDockerfile)
		c.run([]string{"debian"}, nil)
		c.refused(c.status, "refusing dirty or untracked input/destination: "+baseDockerfile, true)
		clean(baseDockerfile)
		dirty("images/pnpm/verify-pnpm.sh", "# local edit\n")
		c.run([]string{"debian"}, nil)
		c.refused(c.status, "refusing dirty or untracked input/destination: images/pnpm/verify-pnpm.sh", true)
		c.git("add", "images/pnpm/verify-pnpm.sh")
		c.run([]string{"debian"}, nil)
		c.refused(c.status, "refusing dirty or untracked input/destination: images/pnpm/verify-pnpm.sh", true)
		clean("images/pnpm/verify-pnpm.sh")
		dirty(policyFiles[0], "# local edit\n")
		c.run([]string{"standard-release", "0.1.3"}, nil)
		c.refused(c.status, "refusing dirty or untracked input/destination: "+policyFiles[0], true)
		clean(policyFiles[0])
		c.git("rm", "-q", "--cached", inventoryPath)
		c.run([]string{"debian"}, nil)
		c.refused(c.status, "refusing dirty or untracked input/destination: "+inventoryPath, true)
		c.git("reset", "-q", "HEAD", inventoryPath)
		c.snapshot()
		c.unchanged()
		c.noWork(false)
		report(t, "T9", "refuses worktree, index and untracked input/destination changes", "")
	})
}

func TestT10RefusesDestinationAncestorProblems(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 3, "unchanged", 6), func() {
		c := newCase(t, suiteRoot, "t10")
		outside := filepath.Join(c.root, "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(c.repo, "images", "apt-policy")); err != nil {
			t.Fatal(err)
		}
		c.snapshot()
		c.run([]string{"--bootstrap"}, nil)
		c.refused(c.status, "symlinked destination ancestor: images/apt-policy", true)
		c.noWork(false)

		fileAncestor := newCase(t, suiteRoot, "t10b")
		if err := os.WriteFile(filepath.Join(fileAncestor.repo, "images", "apt-policy"), []byte("not a directory\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fileAncestor.snapshot()
		fileAncestor.run([]string{"--bootstrap"}, nil)
		fileAncestor.refused(fileAncestor.status, "non-directory destination ancestor: images/apt-policy", true)

		linked := newCase(t, suiteRoot, "t10c")
		linked.adopt()
		if err := os.Rename(filepath.Join(linked.repo, "examples", "layers"), filepath.Join(linked.repo, "examples", "layers-real")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("layers-real", filepath.Join(linked.repo, "examples", "layers")); err != nil {
			t.Fatal(err)
		}
		linked.snapshot()
		linked.run([]string{"standard-release", "0.1.3"}, nil)
		linked.refused(linked.status, "symlinked destination ancestor: examples/layers", true)

		worktreeCase := newCase(t, suiteRoot, "t10d")
		worktreeCase.adopt()
		worktree := filepath.Join(worktreeCase.root, "worktree")
		added := worktreeCase.git("worktree", "add", "-q", "-b", "pins-worktree", worktree)
		if added.Status != 0 {
			t.Fatalf("worktree add failed: %s", added.Report())
		}
		gitDirResult := harness.Run(t, harness.Spec{Argv: []string{"git", "-C", worktree, "rev-parse", "--absolute-git-dir"}})
		if gitDirResult.Status != 0 {
			t.Fatalf("rev-parse failed: %s", gitDirResult.Report())
		}
		gitDir := strings.TrimSpace(gitDirResult.Stdout)
		if gitDir == filepath.Join(worktree, ".git") {
			t.Fatal("a linked worktree keeps .git in the repository")
		}
		if status := worktreeCase.runScript(filepath.Join(worktree, publisherPath), []string{"debian"}, nil); status != 0 {
			t.Fatalf("worktree run failed:\n%s", worktreeCase.output)
		}
		if !strings.Contains(worktreeCase.output, "unchanged") {
			t.Fatalf("worktree output:\n%s", worktreeCase.output)
		}
		if _, err := os.Lstat(filepath.Join(gitDir, "parent-pins.lock")); err == nil {
			t.Fatal("the worktree lock leaked")
		}
		worktreeCase.noWork(false)

		tmpCase := newCase(t, suiteRoot, "t10e")
		tmpCase.adopt()
		status := tmpCase.run([]string{"debian"}, map[string]string{"TMPDIR": filepath.Join(tmpCase.root, "absent-tmpdir")})
		if status != 1 || !strings.Contains(tmpCase.output, "mktemp") {
			t.Fatalf("unwritable TMPDIR status %d:\n%s", status, tmpCase.output)
		}
		if _, err := os.Lstat(filepath.Join(tmpCase.repo, ".git", "parent-pins.lock")); err == nil {
			t.Fatal("the lock leaked on a failed mktemp")
		}
		if status := tmpCase.run([]string{"debian"}, nil); status != 0 {
			t.Fatalf("retry failed: %s", tmpCase.output)
		}
		tmpCase.noWork(false)
		report(t, "T10", "refuses symlinked and non-directory destination ancestors", "")
	})
}

func TestT11RefusesMidRunChanges(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 2, "unchanged", 2), func() {
		c := newCase(t, suiteRoot, "t11")
		c.adopt()
		c.shiftDebian()
		c.commit("shift the Debian fixture")
		aptPolicy := filepath.Join(c.repo, "images", "apt-policy")
		c.hooks = []map[string]any{
			{"after_events": 3, "rename": map[string]any{"path": aptPolicy, "to": filepath.Join(c.repo, "images", "apt-policy-real")}},
			{"after_events": 3, "symlink": map[string]any{"path": aptPolicy, "target": "apt-policy-real"}},
		}
		c.writeState()
		status := c.run([]string{"debian"}, nil)
		c.refused(status, "symlinked destination ancestor: images/apt-policy", false)
		for _, relative := range []string{baseDockerfile, inventoryPath} {
			if !bytes.Equal(c.files()[relative], c.before[relative]) {
				t.Fatalf("publication touched %s", relative)
			}
		}
		c.noWork(false)

		inputCase := newCase(t, suiteRoot, "t11b")
		inputCase.adopt()
		inputCase.shiftDebian()
		inputCase.commit("shift the Debian fixture")
		inputCase.hooks = []map[string]any{
			{"after_events": 3, "write": map[string]any{"path": filepath.Join(inputCase.repo, "images", "pnpm", "pin.json"), "text": "{\"edited\": true}\n"}},
		}
		inputCase.writeState()
		status = inputCase.run([]string{"debian"}, nil)
		inputCase.refused(status, "refusing dirty or untracked input/destination: images/pnpm/pin.json", false)
		if strings.Contains(inputCase.output, "parent-pins: published") {
			t.Fatalf("the mid-run edit did not stop publication:\n%s", inputCase.output)
		}
		for _, relative := range []string{baseDockerfile, inventoryPath} {
			if !bytes.Equal(inputCase.files()[relative], inputCase.before[relative]) {
				t.Fatalf("publication touched %s", relative)
			}
		}
		report(t, "T11", "refuses an ancestor or checked input that changes mid-run", "")
	})
}

func TestT12RestoresEveryDestinationAfterFailedCopy(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t12")
		before := c.files()
		index := indexOfString(bootstrapDestinations, policyFiles[0])
		status := c.run([]string{"--bootstrap"}, map[string]string{"AVM_PIN_FIXTURE_SEAMS": fmt.Sprintf("fail-write=%d", index)})
		if status != 1 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "publication failed") {
			t.Fatalf("output:\n%s", c.output)
		}
		after := c.files()
		for name, body := range before {
			restored, ok := after[name]
			if !ok || !bytes.Equal(restored, body) {
				t.Fatalf("a destination was not restored: %s", name)
			}
		}
		if _, err := os.Stat(filepath.Join(c.repo, inventoryPath)); err == nil {
			t.Fatal("an originally absent destination survived")
		}
		if _, err := os.Stat(filepath.Join(c.repo, "images", "apt-policy")); err == nil {
			t.Fatal("a directory created for a restored publication is removed")
		}
		if strings.Contains(c.output, "STOP: recover") {
			t.Fatalf("a recoverable failure was reported:\n%s", c.output)
		}
		c.noWork(false)
		if status := c.run([]string{"--bootstrap"}, nil); status != 0 {
			t.Fatalf("retry status %d:\n%s", status, c.output)
		}
		c.publishedOnly(bootstrapDestinations)
		report(t, "T12", "restores every destination after a failed publication copy", "")
	})
}

func indexOfString(values []string, wanted string) int {
	for index, value := range values {
		if value == wanted {
			return index
		}
	}
	return -1
}

func TestT13RefreshesChangedDebianDigestWithStableUTCDate(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 2), func() {
		note := withStableUTCDate(t, "T13", suiteRoot, utcToday, func(attemptRoot, today string) error {
			c := newCase(t, attemptRoot, "t13")
			if err := c.adoptErr(); err != nil {
				return err
			}
			review := map[string]any{
				"reviewed_on": "2026-01-01",
				"reason":      "reviewer-edited rationale for the committed digest",
				"reassess":    "reviewer-edited reassessment condition",
			}
			c.editJSON(filepath.Join(c.repo, inventoryPath), func(value any) {
				root := objValue(t, value, "inventory")
				pins := objValue(t, root["pins"], "pins")
				debian := objValue(t, pins["debian"], "debian pin")
				verification := objValue(t, debian["verification"], "verification")
				for key, item := range review {
					verification[key] = item
				}
				debian["resolved_on"] = "2025-06-01"
			})
			c.commit("record the reviewed Debian exception")
			before := c.inventory()
			beforeDebian := mapValue(t, mapValue(t, before["pins"], "pins")["debian"], "before debian")
			old := stringValue(t, beforeDebian["reference"], "old reference")
			c.shiftDebian()
			c.commit("shift the Debian fixture")
			if status := c.run([]string{"debian"}, nil); status != 0 {
				return fmt.Errorf("refresh status %d\n%s", status, c.output)
			}
			if err := c.publishedOnlyErr(debianDestinations); err != nil {
				return err
			}
			after := c.inventory()
			pin := mapValue(t, mapValue(t, after["pins"], "pins")["debian"], "debian pin")
			newReference := stringValue(t, pin["reference"], "new reference")
			if newReference == old {
				return fmt.Errorf("the reference did not move")
			}
			if !strings.HasSuffix(newReference, "@"+digestOf(c.fixture(debianIndex), t)) {
				return fmt.Errorf("new reference %q", newReference)
			}
			verification := mapValue(t, pin["verification"], "verification")
			beforeVerification := mapValue(t, beforeDebian["verification"], "before verification")
			if stringValue(t, verification["reviewed_on"], "reviewed_on") != review["reviewed_on"] {
				return fmt.Errorf("reviewed_on changed: %v", verification)
			}
			if stringValue(t, verification["reason"], "reason") != review["reason"] {
				return fmt.Errorf("reason changed: %v", verification)
			}
			if stringValue(t, verification["reassess"], "reassess") != review["reassess"] {
				return fmt.Errorf("reassess changed: %v", verification)
			}
			if !jsonBytesEqual(verification["evidence"], beforeVerification["evidence"]) {
				return fmt.Errorf("evidence changed: %v", verification)
			}
			if stringValue(t, pin["resolved_on"], "resolved_on") != today {
				return fmt.Errorf("resolved_on %v, want %s", pin["resolved_on"], today)
			}
			if stringValue(t, pin["resolved_on"], "resolved_on") == stringValue(t, beforeDebian["resolved_on"], "before resolved_on") {
				return fmt.Errorf("the resolution date did not advance")
			}
			platforms := mapValue(t, pin["platforms"], "platforms")
			if stringValue(t, mapValue(t, platforms["linux/amd64"], "amd64")["manifest"], "manifest") != digestOf(c.fixture("registry/debian-amd64.json"), t) {
				return fmt.Errorf("amd64 manifest did not follow the fixture")
			}
			afterPins := mapValue(t, after["pins"], "after pins")
			beforePins := mapValue(t, before["pins"], "before pins")
			if !jsonBytesEqual(afterPins["standard-release"], beforePins["standard-release"]) {
				return fmt.Errorf("standard-release changed")
			}
			digestPart := strings.SplitN(newReference, "@", 2)[1]
			for _, fragment := range []string{
				"before debian: " + old,
				"after  debian: " + newReference,
				"hash-only exception requires renewed review: debian " + digestPart,
				"set it to the review date",
				"+FROM debian:13-slim@" + digestPart,
			} {
				if !strings.Contains(c.output, fragment) {
					return fmt.Errorf("output missing %q:\n%s", fragment, c.output)
				}
			}
			if !strings.Contains(string(harness.ReadFile(t, filepath.Join(c.repo, baseDockerfile))), "FROM "+newReference) {
				return fmt.Errorf("base Dockerfile does not carry FROM %s", newReference)
			}
			for _, relative := range []string{standardDockerfile, policyFiles[0], policyFiles[1], layersReadme} {
				afterFiles, err := c.filesErr()
				if err != nil {
					return err
				}
				if !bytes.Equal(afterFiles[relative], c.before[relative]) {
					return fmt.Errorf("%s changed", relative)
				}
			}
			if err := c.noWorkErr(false); err != nil {
				return err
			}
			c.commit("refresh the Debian pin")
			if status := c.run([]string{"debian"}, nil); status != 0 {
				return fmt.Errorf("rerun status %d\n%s", status, c.output)
			}
			if !strings.Contains(c.output, "unchanged") {
				return fmt.Errorf("rerun did not report unchanged:\n%s", c.output)
			}
			if err := c.unchangedErr(); err != nil {
				return err
			}
			return c.noWorkErr(false)
		})
		report(t, "T13", "refreshes a changed Debian digest and keeps the reviewed exception", note)
	})
}

func jsonBytesEqual(left, right any) bool {
	a, err := json.Marshal(left)
	if err != nil {
		return false
	}
	b, err := json.Marshal(right)
	if err != nil {
		return false
	}
	return bytes.Equal(a, b)
}

func TestT14RefreshesReleasedStandardVersion(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 2), func() {
		note := withStableUTCDate(t, "T14", suiteRoot, utcToday, func(attemptRoot, today string) error {
			c := newCase(t, attemptRoot, "t14")
			if err := c.adoptErr(); err != nil {
				return err
			}
			beforePins := mapValue(t, c.inventory()["pins"], "pins")
			before := mapValue(t, beforePins["standard-release"], "before release")
			old := stringValue(t, before["reference"], "old reference")
			newReference := c.publishRelease("0.1.4")
			if status := c.run([]string{"standard-release", "0.1.4"}, nil); status != 0 {
				return fmt.Errorf("refresh status %d\n%s", status, c.output)
			}
			if err := c.publishedOnlyErr(releaseDestinations); err != nil {
				return err
			}
			pin := mapValue(t, mapValue(t, c.inventory()["pins"], "pins")["standard-release"], "release pin")
			if stringValue(t, pin["reference"], "reference") != newReference {
				return fmt.Errorf("reference %v, want %s", pin["reference"], newReference)
			}
			if stringValue(t, pin["version"], "version") != "0.1.4" {
				return fmt.Errorf("version %v", pin["version"])
			}
			if !jsonBytesEqual(pin["platforms"], before["platforms"]) {
				return fmt.Errorf("the child digests did not move")
			}
			if stringValue(t, pin["resolved_on"], "resolved_on") != today {
				return fmt.Errorf("resolved_on %v, want %s", pin["resolved_on"], today)
			}
			verification := mapValue(t, pin["verification"], "verification")
			if stringValue(t, verification["release_json_sha256"], "release_json_sha256") != "sha256:"+c.attest["release_json_sha256"] {
				return fmt.Errorf("release_json_sha256 %v", verification["release_json_sha256"])
			}
			if stringValue(t, verification["invocation_url"], "invocation_url") != invocation {
				return fmt.Errorf("invocation_url %v", verification["invocation_url"])
			}
			for _, fragment := range []string{
				"before standard-release: " + old,
				"after  standard-release: " + newReference,
				"authenticated v0.1.4 at " + invocation,
			} {
				if !strings.Contains(c.output, fragment) {
					return fmt.Errorf("output missing %q:\n%s", fragment, c.output)
				}
			}
			stale := strings.SplitN(old, "@", 2)[1]
			files, err := c.filesErr()
			if err != nil {
				return err
			}
			for _, relative := range layerRecipes {
				text := string(files[relative])
				if !strings.Contains(text, newReference) {
					return fmt.Errorf("%s did not move", relative)
				}
				if strings.Contains(text, stale) {
					return fmt.Errorf("%s still carries the old digest", relative)
				}
			}
			if strings.Count(string(files[layerRecipes[1]]), newReference) != 2 {
				return fmt.Errorf("go-dev carries the digest %d times", strings.Count(string(files[layerRecipes[1]]), newReference))
			}
			readme := string(files[layersReadme])
			if !strings.Contains(readme, newReference) || strings.Contains(readme, stale) {
				return fmt.Errorf("the layers README is stale")
			}
			for _, relative := range []string{baseDockerfile, standardDockerfile, policyFiles[0]} {
				if !bytes.Equal(files[relative], c.before[relative]) {
					return fmt.Errorf("%s changed", relative)
				}
			}
			if err := c.noWorkErr(false); err != nil {
				return err
			}
			c.commit("refresh the released parent")
			if status := c.run([]string{"standard-release", "0.1.4"}, nil); status != 0 {
				return fmt.Errorf("rerun status %d\n%s", status, c.output)
			}
			if !strings.Contains(c.output, "unchanged") {
				return fmt.Errorf("rerun did not report unchanged:\n%s", c.output)
			}
			return c.unchangedErr()
		})
		report(t, "T14", "refreshes a released-standard version across every recipe and the README", note)
	})
}

func TestT15RetainsRecoveryRecordAfterFailedRestore(t *testing.T) {
	runRow(t, t.Name(), nil, func() {
		c := newCase(t, suiteRoot, "t15")
		before := c.files()
		index := indexOfString(bootstrapDestinations, baseDockerfile)
		status := c.run([]string{"--bootstrap"}, map[string]string{
			"AVM_PIN_FIXTURE_SEAMS": fmt.Sprintf("fail-write=%d,fail-restore=%d", index, index),
		})
		if status != 3 {
			t.Fatalf("status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "restore incomplete") || !strings.Contains(c.output, baseDockerfile) {
			t.Fatalf("output:\n%s", c.output)
		}
		if !strings.Contains(c.output, "STOP: recover") {
			t.Fatalf("output:\n%s", c.output)
		}
		work := c.recoverPath()
		if _, err := os.Lstat(filepath.Join(c.repo, ".git", "parent-pins.lock")); err == nil {
			t.Fatal("the lock leaked")
		}
		raw, err := os.ReadFile(filepath.Join(work, "recovery.json"))
		if err != nil {
			t.Fatal(err)
		}
		recovery := objValue(t, decodeJSON(t, raw), "recovery")
		entries := arrValue(t, recovery["destinations"], "destinations")
		var destinations []string
		for _, entry := range entries {
			destinations = append(destinations, stringValue(t, objValue(t, entry, "recovery entry")["destination"], "destination"))
		}
		assertJSONEqual(t, destinations, bootstrapDestinations, "recovery destination order")
		if created := arrValue(t, recovery["created_directories"], "created_directories"); len(created) != 0 {
			t.Fatalf("created_directories %v", created)
		}
		var absent []string
		existing := 0
		for _, entry := range entries {
			record := objValue(t, entry, "recovery entry")
			existed, _ := record["existed"].(bool)
			if existed {
				existing++
				backup := stringValue(t, record["backup"], "backup")
				info, err := os.Stat(backup)
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("backup %s is not a regular file", backup)
				}
				if !strings.HasPrefix(backup, filepath.Join(work, "backup")) {
					t.Fatalf("backup %s is not under the work backup directory", backup)
				}
				continue
			}
			absent = append(absent, stringValue(t, record["destination"], "destination"))
		}
		if len(absent) == 0 || existing+len(absent) != len(entries) {
			t.Fatalf("recovery partition existing=%d absent=%v", existing, absent)
		}
		assertJSONEqual(t, sortedStrings(absent), sortedStrings(concat([]string{inventoryPath}, policyFiles)), "absent destinations")
		if bytes.Equal(c.files()[baseDockerfile], before[baseDockerfile]) {
			t.Fatal("the failed copy left no partial file behind")
		}
		for index := len(entries) - 1; index >= 0; index-- {
			record := objValue(t, entries[index], "recovery entry")
			target := filepath.Join(c.repo, stringValue(t, record["destination"], "destination"))
			existed, _ := record["existed"].(bool)
			if existed {
				backup := stringValue(t, record["backup"], "backup")
				body, err := os.ReadFile(backup)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, body, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if _, err := os.Lstat(target); err == nil {
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
			}
		}
		restored, err := c.filesErr()
		if err != nil {
			t.Fatal(err)
		}
		if len(restored) != len(before) {
			t.Fatalf("manual recovery changed the file set")
		}
		for name, body := range before {
			if !bytes.Equal(restored[name], body) {
				t.Fatalf("manual recovery did not restore the tree: %s", name)
			}
		}
		if entries, err := os.ReadDir(filepath.Join(c.repo, "images", "apt-policy")); err == nil && len(entries) != 0 {
			t.Fatalf("a created directory stays empty: %v", entries)
		}
		for _, line := range strings.Split(c.output, "\n") {
			for _, label := range []string{"recovery material retained at ", "owner scratch retained at "} {
				if strings.Contains(line, label) {
					path := strings.TrimSpace(strings.SplitN(line, label, 2)[1])
					_ = os.RemoveAll(path)
				}
			}
		}
		c.noWork(false)
		if status := c.run([]string{"--bootstrap"}, nil); status != 0 {
			t.Fatalf("clean rerun status %d:\n%s", status, c.output)
		}
		c.publishedOnly(bootstrapDestinations)
		c.noWork(false)
		report(t, "T15", "retains recovery.json and backups after a failed restore, then reruns", "")
	})
}

func TestT15bSignalWindows(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 2), func() {
		backupCase := newCase(t, suiteRoot, "t15b-backup")
		before := backupCase.files()
		status := backupCase.run([]string{"--bootstrap"}, map[string]string{"AVM_PIN_FIXTURE_SEAMS": "pause-at=backup:0"})
		if status != 143 {
			t.Fatalf("status %d:\n%s", status, backupCase.output)
		}
		if !strings.Contains(backupCase.output, "interrupted before publication; sources unchanged") {
			t.Fatalf("output:\n%s", backupCase.output)
		}
		if strings.Contains(backupCase.output, "STOP: recover ") {
			t.Fatalf("output:\n%s", backupCase.output)
		}
		backupCase.unchanged()
		if !mapsEqualBytes(backupCase.files(), before) {
			t.Fatal("files changed under a backup signal")
		}
		backupCase.noWork(false)

		copyCase := newCase(t, suiteRoot, "t15b-copy")
		before = copyCase.files()
		index := indexOfString(bootstrapDestinations, baseDockerfile)
		status = copyCase.run([]string{"--bootstrap"}, map[string]string{
			"AVM_PIN_FIXTURE_SEAMS": fmt.Sprintf("pause-at=publish:%d", index),
		})
		if status != 143 {
			t.Fatalf("status %d:\n%s", status, copyCase.output)
		}
		if !strings.Contains(copyCase.output, "publication interrupted; sources restored") {
			t.Fatalf("output:\n%s", copyCase.output)
		}
		if !strings.Contains(copyCase.output, "STOP: recover ") {
			t.Fatalf("output:\n%s", copyCase.output)
		}
		copyCase.retained()
		copyCase.unchanged()
		if !mapsEqualBytes(copyCase.files(), before) {
			t.Fatal("the interrupted publication was not restored")
		}
		copyCase.noWork(true)
		report(t, "T15b", "leaves backups unretained on a backup signal and retains a copy signal", "")
	})
}

func mapsEqualBytes(left, right map[string][]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for name, body := range left {
		other, ok := right[name]
		if !ok || !bytes.Equal(body, other) {
			return false
		}
	}
	return true
}

func TestT16RefusesHostileStagerOutput(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 6), func() {
		cases := []struct {
			label    string
			script   string
			fragment string
		}{
			{"absolute destination", "absolute.sh", "non-checkout-relative destination"},
			{"traversal destination", "traversal.sh", "non-checkout-relative destination"},
			{"empty plan", "empty.sh", "no destinations"},
			{"unplanned staged path", "extra.sh", "unplanned destination"},
			{"incomplete staged set", "partial.sh", "destination list is incomplete"},
			{"malformed staged set", "malformed.sh", "malformed"},
		}
		for index, row := range cases {
			c := newCase(t, suiteRoot, fmt.Sprintf("t16-%02d", index+1))
			body := harness.ReadFile(t, filepath.Join(suiteRepoRoot, fixturesRelative, "stagers", row.script))
			stager := filepath.Join(c.repo, stagerPath)
			if err := os.WriteFile(stager, body, 0o755); err != nil {
				t.Fatal(err)
			}
			c.snapshot()
			status := c.run([]string{"--bootstrap"}, map[string]string{"AVM_PIN_PARENT_PINS_STAGER": stager})
			if status != 1 {
				t.Fatalf("%s: status %d:\n%s", row.label, status, c.output)
			}
			if !strings.Contains(c.output, row.fragment) {
				t.Fatalf("%s: expected %q in:\n%s", row.label, row.fragment, c.output)
			}
			c.unchanged()
			c.noWork(false)
		}
		report(t, "T16", "refuses unplanned, absolute, traversal and empty destination sets", "")
	})
}

func TestT17KeepsClosedAptGapRecord(t *testing.T) {
	runRow(t, t.Name(), deltaMap("unchanged", 3), func() {
		c := newCase(t, suiteRoot, "t17")
		c.adopt()
		if gaps := arrayValue(t, c.inventory()["apt_open_gaps"], "apt_open_gaps"); len(gaps) != 0 {
			t.Fatalf("bootstrap recorded an exemption: %v", gaps)
		}
		basePath := filepath.Join(c.repo, baseDockerfile)
		base := string(harness.ReadFile(t, basePath))
		updated := strings.Replace(base, `CMD ["/bin/bash"]`, gapInstruction+"\n\nCMD [\"/bin/bash\"]", 1)
		if updated == base {
			t.Fatal("the apt gap instruction did not apply")
		}
		if err := os.WriteFile(basePath, []byte(updated), 0o644); err != nil {
			t.Fatal(err)
		}
		c.renderBaseInputs()
		c.commit("re-add a legacy third-party apt instruction")
		c.snapshot()
		if status := c.run([]string{"debian"}, nil); status != 0 {
			t.Fatalf("refresh status %d:\n%s", status, c.output)
		}
		if gaps := arrayValue(t, c.inventory()["apt_open_gaps"], "apt_open_gaps"); len(gaps) != 0 {
			t.Fatalf("a refresh dropped the empty record: %v", gaps)
		}
		if !strings.Contains(c.output, "apt open gaps: none") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		c.noWork(false)

		inventory := c.inventory()
		inventory["apt_open_gaps"] = []any{map[string]any{
			"recipe": baseDockerfile, "instruction": gapInstruction,
			"owner": "https://github.com/gregwebs/agent-vm-images/issues/96",
		}}
		writeJSON(t, filepath.Join(c.repo, inventoryPath), inventory, 2)
		c.commit("record a gap by hand")
		c.snapshot()
		if status := c.run([]string{"debian"}, nil); status != 1 {
			t.Fatalf("recorded gap status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "apt_open_gaps is closed") {
			t.Fatalf("output:\n%s", c.output)
		}
		c.unchanged()
		c.noWork(false)
		report(t, "T17", "keeps the closed apt gap record empty and refuses any recorded gap", "")
	})
}

func TestT18CoPublishesBaseManifestAndExtensionDefault(t *testing.T) {
	runRow(t, t.Name(), deltaMap("refusals", 2, "unchanged", 8), func() {
		c := newCase(t, suiteRoot, "t18")
		c.adopt()
		manifest := harness.ReadFile(t, filepath.Join(c.repo, baseManifest))
		identity := "sha256:" + sha256Bytes(manifest)
		extension := string(harness.ReadFile(t, filepath.Join(c.repo, extensionPath)))
		if !strings.Contains(extension, "ARG AGENT_VM_BASE_IDENTITY="+identity) {
			t.Fatal("the committed extension default is not the manifest identity")
		}
		lines := strings.Split(strings.TrimRight(string(manifest), "\n"), "\n")
		var paths []string
		for _, line := range lines {
			parts := strings.SplitN(line, "  ", 2)
			if len(parts) != 2 {
				t.Fatalf("manifest line malformed: %q", line)
			}
			if sha256Bytes(harness.ReadFile(t, filepath.Join(c.repo, "images", parts[1]))) != parts[0] {
				t.Fatalf("manifest entry does not match bytes: %q", line)
			}
			paths = append(paths, parts[1])
		}
		sortedPaths := append([]string(nil), paths...)
		sort.Strings(sortedPaths)
		assertJSONEqual(t, paths, sortedPaths, "manifest path order")
		for _, line := range lines {
			if strings.HasSuffix(line, "  parent-pins.json") {
				t.Fatal("the inventory is metadata the base does not consume")
			}
		}
		c.shiftDebian()
		c.commit("shift the Debian fixture")
		if status := c.run([]string{"debian"}, nil); status != 0 {
			t.Fatalf("refresh status %d:\n%s", status, c.output)
		}
		c.publishedOnly(debianDestinations)
		moved := harness.ReadFile(t, filepath.Join(c.repo, baseManifest))
		if bytes.Equal(moved, manifest) {
			t.Fatal("the moved recipe did not change the manifest")
		}
		movedIdentity := "sha256:" + sha256Bytes(moved)
		if !strings.Contains(string(harness.ReadFile(t, filepath.Join(c.repo, extensionPath))), "ARG AGENT_VM_BASE_IDENTITY="+movedIdentity) {
			t.Fatal("the extension default did not follow the manifest")
		}
		var dockerfileEntry string
		for _, line := range strings.Split(strings.TrimRight(string(moved), "\n"), "\n") {
			if strings.HasSuffix(line, "  Dockerfile") {
				dockerfileEntry = line
				break
			}
		}
		if dockerfileEntry == "" {
			t.Fatal("the manifest has no Dockerfile entry")
		}
		if strings.SplitN(dockerfileEntry, "  ", 2)[0] != sha256Bytes(harness.ReadFile(t, filepath.Join(c.repo, baseDockerfile))) {
			t.Fatal("the Dockerfile manifest entry does not match the published Dockerfile")
		}
		if !strings.Contains(c.output, movedIdentity) {
			t.Fatal("the proposal did not name the published identity")
		}
		c.noWork(false)
		c.commit("refresh the local parent")
		if status := c.run([]string{"debian"}, nil); status != 0 {
			t.Fatalf("rerun status %d:\n%s", status, c.output)
		}
		if !strings.Contains(c.output, "unchanged") {
			t.Fatalf("rerun did not report unchanged:\n%s", c.output)
		}
		c.unchanged()

		for _, collision := range []struct{ name, relative string }{
			{"t18b", baseManifest}, {"t18c", extensionPath},
		} {
			other := newCase(t, suiteRoot, collision.name)
			other.adopt()
			other.git("rm", "-q", "--cached", collision.relative)
			other.snapshot()
			other.run([]string{"debian"}, nil)
			other.refused(other.status, "refusing dirty or untracked input/destination: "+collision.relative, true)
			other.noWork(false)
		}

		failed := newCase(t, suiteRoot, "t18d")
		failed.adopt()
		failed.shiftDebian()
		failed.commit("shift the Debian fixture")
		failedBefore := failed.files()
		index := indexOfString(debianDestinations, baseManifest)
		status := failed.run([]string{"debian"}, map[string]string{"AVM_PIN_FIXTURE_SEAMS": fmt.Sprintf("fail-write=%d", index)})
		if status != 1 {
			t.Fatalf("failed status %d:\n%s", status, failed.output)
		}
		if !strings.Contains(failed.output, "publication failed") {
			t.Fatalf("output:\n%s", failed.output)
		}
		failedAfter := failed.files()
		for _, relative := range []string{baseManifest, extensionPath, baseDockerfile} {
			if !bytes.Equal(failedAfter[relative], failedBefore[relative]) {
				t.Fatalf("not restored: %s", relative)
			}
		}
		failed.noWork(false)
		if status := failed.run([]string{"debian"}, nil); status != 0 {
			t.Fatalf("retry status %d:\n%s", status, failed.output)
		}
		failed.publishedOnly(debianDestinations)

		interrupted := newCase(t, suiteRoot, "t18e")
		interrupted.adopt()
		interrupted.shiftDebian()
		interrupted.commit("shift the Debian fixture")
		before := interrupted.files()
		status = interrupted.run([]string{"debian"}, map[string]string{
			"AVM_PIN_FIXTURE_SEAMS": fmt.Sprintf("pause-at=publish:%d", index),
		})
		if status != 143 {
			t.Fatalf("interrupted status %d:\n%s", status, interrupted.output)
		}
		if !strings.Contains(interrupted.output, "publication interrupted; sources restored") {
			t.Fatalf("output:\n%s", interrupted.output)
		}
		after := interrupted.files()
		for _, relative := range []string{baseManifest, extensionPath, baseDockerfile} {
			if !bytes.Equal(after[relative], before[relative]) {
				t.Fatalf("not restored: %s", relative)
			}
		}
		interrupted.noWork(true)
		report(t, "T18", "co-publishes the base manifest and the extension default", "")
	})
}
