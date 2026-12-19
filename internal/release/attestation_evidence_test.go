package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testDigestValue(text string) Sha256 {
	sum := sha256.Sum256([]byte(text))
	return Sha256("sha256:" + hex.EncodeToString(sum[:]))
}

func TestSPDXPredicateType(t *testing.T) {
	for sbom, want := range map[string]string{
		"SPDX-2.3": "https://spdx.dev/Document/v2.3",
		"SPDX-3.0": "https://spdx.dev/Document/v3.0",
	} {
		got, err := SPDXPredicateType(map[string]any{"spdxVersion": sbom})
		if err != nil || got != want {
			t.Fatalf("%s -> %s, %v", sbom, got, err)
		}
	}
	for _, sbom := range []map[string]any{{}, {"spdxVersion": "2.3"}, {"spdxVersion": "SPDX-"}, {"spdxVersion": "other-2.3"}} {
		if _, err := SPDXPredicateType(sbom); err == nil {
			t.Errorf("sbom %#v accepted", sbom)
		}
	}
}

func TestCheckVerifiedBindings(t *testing.T) {
	digest := testDigestValue("image")
	invocation := SourceURL + "/actions/runs/264/attempts/1"
	verification := func(predicate string, subjects []string, invocation string) []any {
		subjectValues := make([]any, 0, len(subjects))
		for _, subject := range subjects {
			subjectValues = append(subjectValues, map[string]any{
				"digest": map[string]any{"sha256": strings.TrimPrefix(subject, "sha256:")},
			})
		}
		statement := map[string]any{"predicateType": predicate, "subject": subjectValues}
		if predicate == SLSA {
			statement["predicate"] = map[string]any{"runDetails": map[string]any{
				"metadata": map[string]any{"invocationId": invocation}}}
		}
		return []any{map[string]any{"verificationResult": map[string]any{
			"verifiedTimestamps": []any{map[string]any{"type": "transparency-log", "uri": "tlog", "timestamp": "t"}},
			"statement":          statement,
		}}}
	}
	good := verification(SLSA, []string{digest.String()}, invocation)
	if err := CheckVerified(good, digest, SLSA, &invocation, nil); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{
		verification(SLSA, []string{digest.String()}, invocation+"9"),
		verification(SLSA, []string{testDigestValue("other").String()}, invocation),
		verification(SPDX, []string{digest.String()}, invocation),
		[]any{},
		nil,
	} {
		if err := CheckVerified(value, digest, SLSA, &invocation, nil); err == nil {
			t.Errorf("value %#v accepted", value)
		}
	}
	spdx := map[string]any{"spdxVersion": "SPDX-2.3", "packages": []any{map[string]any{"name": "standard"}}}
	predicate, err := SPDXPredicateType(spdx)
	if err != nil {
		t.Fatal(err)
	}
	spdxVerification := verification(predicate, []string{digest.String()}, invocation)
	verified := spdxVerification[0].(map[string]any)["verificationResult"].(map[string]any)
	verified["statement"].(map[string]any)["predicate"] = spdx
	verified["signature"] = map[string]any{"certificate": map[string]any{"runInvocationURI": invocation}}
	if err := CheckVerified(spdxVerification, digest, predicate, &invocation, spdx); err != nil {
		t.Fatal(err)
	}
	if err := CheckVerified(spdxVerification, digest, predicate, &invocation, map[string]any{"packages": []any{}}); err == nil {
		t.Fatal("wrong SPDX predicate accepted")
	}
	verified["signature"].(map[string]any)["certificate"].(map[string]any)["runInvocationURI"] = invocation + "9"
	if err := CheckVerified(spdxVerification, digest, predicate, &invocation, spdx); err == nil {
		t.Fatal("wrong invocation accepted")
	}
}

func TestRealGHCertificateShape(t *testing.T) {
	path := filepath.Join(Root, "script", "test", "fixtures", "gh-attestation-verify-spdx.json")
	value, err := decodeJSON(mustReadFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	items := value.([]any)
	verified := items[0].(map[string]any)["verificationResult"].(map[string]any)
	certificate := verified["signature"].(map[string]any)["certificate"].(map[string]any)
	if _, present := certificate["extensions"]; present {
		t.Fatal("fixture unexpectedly has extensions")
	}
	invocation := SourceURL + "/actions/runs/37702678174/attempts/1"
	if certificate["runInvocationURI"] != invocation {
		t.Fatalf("invocation=%v", certificate["runInvocationURI"])
	}
	digest, _ := ParseSha256("sha256:48d51425a678f8643360a09be274f3ef92735b7060a36af0c62ae3b32c294ade")
	spdx := verified["statement"].(map[string]any)["predicate"].(map[string]any)
	predicate, err := SPDXPredicateType(spdx)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckVerified(value, digest, predicate, &invocation, spdx); err != nil {
		t.Fatal(err)
	}
	certificate["runInvocationURI"] = strings.Replace(invocation, "/attempts/1", "/attempts/2", 1)
	if err := CheckVerified(value, digest, predicate, &invocation, spdx); err == nil {
		t.Fatal("mutated certificate accepted")
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSPDXVerificationRequiresDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "payload")
	_ = os.WriteFile(path, []byte("payload"), 0o644)
	saved := runAttestation
	called := false
	runAttestation = func(ctx context.Context, argv []string, timeout time.Duration) (attestationResult, error) {
		called = true
		return attestationResult{}, nil
	}
	defer func() { runAttestation = saved }()
	err := VerifyAttestation(context.Background(), path, filepath.Join(t.TempDir(), "bundle"),
		AttestationOptions{SourceSHA: stringPtr(strings.Repeat("a", 40)), Predicate: SPDX})
	if err == nil {
		t.Fatal("SPDX without document accepted")
	}
	if called {
		t.Fatal("verifier ran without SPDX document")
	}
}

func stringPtr(value string) *string { return &value }

func makeReleaseFixture(t *testing.T) (ReleaseMetadata, string, []PlatformInventory) {
	t.Helper()
	root := t.TempDir()
	platforms := make([]PlatformInventory, 0, 2)
	for _, arch := range []Arch{ArchAmd64, ArchArm64} {
		if err := os.MkdirAll(filepath.Join(root, string(arch)), 0o755); err != nil {
			t.Fatal(err)
		}
		layout := filepath.Join(root, string(arch), "layout")
		graph := makeContentLayout(t, layout, arch, false, true).graph
		value := makeInventoryValue(t, graph, "1", "1", 1024, nil)
		platform, err := ParsePlatformInventory(value)
		if err != nil {
			t.Fatal(err)
		}
		platforms = append(platforms, platform)
	}
	metadata := ReleaseMetadata{Version: "0.1.0", SourceSha: strings.Repeat("a", 40), RunID: "1", RunAttempt: "1",
		IndexDigest: Sha256("sha256:" + strings.Repeat("e", 64)), Platforms: platforms}
	releasePath := filepath.Join(root, "release.json")
	if err := atomicJSON(releasePath, metadata.JSON()); err != nil {
		t.Fatal(err)
	}
	return metadata, releasePath, platforms
}

func makeVerificationRecord(t *testing.T, release ReleaseMetadata, releasePath, evidenceDir string, arch Arch) map[string]any {
	return makeVerificationRecordAt(t, release, releasePath, filepath.Join(evidenceDir, "verify-amd64-one"), arch)
}

func makeVerificationRecordAt(t *testing.T, release ReleaseMetadata, releasePath, logDir string, arch Arch) map[string]any {
	t.Helper()
	platform, err := release.Platform(arch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logs := make([]any, 0)
	for name, data := range map[string]string{"first.log": "first command", "second.log": "second command log"} {
		path := filepath.Join(logDir, name)
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		part, err := Asset(path)
		if err != nil {
			t.Fatal(err)
		}
		logs = append(logs, part.JSON())
	}
	tools := map[string]any{}
	for _, name := range []string{"docker", "buildx", "skopeo", "msb", "firmware", "libkrun"} {
		tools[name] = map[string]any{"version": "1", "sha256": "sha256:" + strings.Repeat("f", 64)}
	}
	checks := map[string]any{}
	for name := range MandatoryChecks {
		checks[name] = map[string]any{"status": 0, "duration_seconds": 0.1,
			"logs": []any{"first.log", "second.log"}}
	}
	subject, _, err := hashFile(releasePath, TARCap)
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"schema_version": 1, "architecture": string(arch), "release_subject": subject.String(),
		"platform": platform.JSON(), "index_digest": release.IndexDigest.String(),
		"host": "offline fixture", "tools": tools,
		"uid_gid_pairs": []any{"1000:1000", "12345:23456", "54321:34567"}, "cold_cache": true,
		"checks": checks, "logs": logs,
	}
	if err := atomicJSON(filepath.Join(logDir, "verification-"+string(arch)+".json"), record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestEvidenceValidation(t *testing.T) {
	release, releasePath, _ := makeReleaseFixture(t)
	evidenceDir := t.TempDir()
	for _, arch := range []Arch{ArchAmd64, ArchArm64} {
		recordDir := filepath.Join(evidenceDir, "verify-"+string(arch)+"-one")
		if err := os.MkdirAll(recordDir, 0o755); err != nil {
			t.Fatal(err)
		}
		makeVerificationRecordAt(t, release, releasePath, recordDir, arch)
	}
	checkDir := filepath.Join(evidenceDir, "evidence")
	if err := os.Mkdir(checkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, arch := range []Arch{ArchAmd64, ArchArm64} {
		recordDir := filepath.Join(evidenceDir, "verify-"+string(arch)+"-one")
		data, _ := os.ReadFile(filepath.Join(recordDir, "verification-"+string(arch)+".json"))
		_ = os.WriteFile(filepath.Join(checkDir, "verification-"+string(arch)+".json"), data, 0o644)
		for _, name := range []string{"first.log", "second.log"} {
			logData, _ := os.ReadFile(filepath.Join(recordDir, name))
			_ = os.WriteFile(filepath.Join(checkDir, name), logData, 0o644)
		}
	}
	if err := CheckEvidence(releasePath, checkDir); err != nil {
		t.Fatal(err)
	}
	stagedDir := filepath.Join(evidenceDir, "staged")
	if err := os.Mkdir(stagedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	originalRecord := filepath.Join(evidenceDir, "verify-amd64-one", "verification-amd64.json")
	stagedRecord := filepath.Join(stagedDir, "verification-amd64.json")
	data, _ := os.ReadFile(originalRecord)
	if err := os.WriteFile(stagedRecord, data, 0o644); err != nil {
		t.Fatal(err)
	}
	// Copy logs next to staged record for validation.
	for _, name := range []string{"first.log", "second.log"} {
		logData, _ := os.ReadFile(filepath.Join(evidenceDir, "verify-amd64-one", name))
		if err := os.WriteFile(filepath.Join(stagedDir, name), logData, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := ValidateAMD64Evidence(release, releasePath, evidenceDir, stagedDir); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(stagedRecord, append(data, []byte("changed")...), 0o644)
	if err := ValidateAMD64Evidence(release, releasePath, evidenceDir, stagedDir); err == nil {
		t.Fatal("changed staged record accepted")
	}
}

func TestEvidenceRejectsInvalidRecords(t *testing.T) {
	release, releasePath, platforms := makeReleaseFixture(t)
	evidenceDir := t.TempDir()
	base := makeVerificationRecord(t, release, releasePath, evidenceDir, ArchAmd64)
	basePlatform := platforms[0].JSON()
	goodSubject := base["release_subject"]
	mutations := []func(map[string]any){
		func(r map[string]any) { r["release_subject"] = "sha256:" + strings.Repeat("0", 64) },
		func(r map[string]any) { r["platform"] = map[string]any{} },
		func(r map[string]any) { r["index_digest"] = "sha256:" + strings.Repeat("0", 64) },
		func(r map[string]any) { r["logs"] = append(r["logs"].([]any), r["logs"].([]any)[0]) },
		func(r map[string]any) { r["logs"].([]any)[0].(map[string]any)["name"] = "../unsafe.log" },
		func(r map[string]any) {
			r["checks"].(map[string]any)["runtime-doctor"].(map[string]any)["status"] = 1
		},
		func(r map[string]any) {
			r["checks"].(map[string]any)["runtime-doctor"].(map[string]any)["status"] = false
		},
		func(r map[string]any) {
			r["checks"].(map[string]any)["runtime-doctor"].(map[string]any)["logs"] = []any{"unlisted.log"}
		},
		func(r map[string]any) {
			r["checks"].(map[string]any)["runtime-doctor"].(map[string]any)["duration_seconds"] = -1
		},
		func(r map[string]any) { r["logs"] = []any{} },
		func(r map[string]any) { r["cold_cache"] = false },
		func(r map[string]any) { r["uid_gid_pairs"] = []any{"1000:1000"} },
		func(r map[string]any) { r["tools"] = map[string]any{} },
		func(r map[string]any) { r["host"] = "" },
		func(r map[string]any) { r["extra"] = "unexpected" },
	}
	for number, mutate := range mutations {
		if err := ValidateVerificationRecord(release, releasePath, base, ArchAmd64, filepath.Join(evidenceDir, "verify-amd64-one")); err != nil {
			t.Fatalf("baseline invalid: %v", err)
		}
		data, _ := json.Marshal(base)
		copyRecord := map[string]any{}
		_ = json.Unmarshal(data, &copyRecord)
		mutate(copyRecord)
		if err := ValidateVerificationRecord(release, releasePath, copyRecord, ArchAmd64, filepath.Join(evidenceDir, "verify-amd64-one")); err == nil {
			t.Errorf("mutation %d accepted", number)
		}
		_ = goodSubject
		_ = basePlatform
	}
}

func TestCheckCIBootEvidenceBindsSourceVersionAndRecord(t *testing.T) {
	release, releasePath, _ := makeReleaseFixture(t)
	root := t.TempDir()
	evidence := filepath.Join(root, "evidence")
	if err := os.MkdirAll(filepath.Join(evidence, "release"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(evidence, "verification"), 0o755); err != nil {
		t.Fatal(err)
	}
	releaseData, _ := os.ReadFile(releasePath)
	stagedRelease := filepath.Join(evidence, "release", "release.json")
	if err := os.WriteFile(stagedRelease, releaseData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evidence, "release", "release-metadata.sigstore.json"),
		[]byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	originalAssets := filepath.Join(root, "assets")
	originalDir := filepath.Join(originalAssets, "verify-amd64-one")
	if err := os.MkdirAll(originalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	makeVerificationRecordAt(t, release, releasePath, originalDir, ArchAmd64)
	for _, name := range []string{"verification-amd64.json", "first.log", "second.log"} {
		data, err := os.ReadFile(filepath.Join(originalDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(evidence, "verification", name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	invocation := release.Platforms[0].InvocationURL
	savedAttest := runAttestation
	runAttestation = func(ctx context.Context, argv []string, timeout time.Duration) (attestationResult, error) {
		subject := argv[3]
		digest, _, err := hashFile(subject, TARCap)
		if err != nil {
			return attestationResult{Status: 1, Stderr: []byte(err.Error())}, nil
		}
		statement := map[string]any{
			"subject":       []any{map[string]any{"digest": map[string]any{"sha256": digest.Hex()}}},
			"predicateType": SLSA,
			"predicate": map[string]any{"runDetails": map[string]any{
				"metadata": map[string]any{"invocationId": invocation}}},
		}
		value := []any{map[string]any{"verificationResult": map[string]any{
			"verifiedTimestamps": []any{}, "statement": statement,
			"signature": map[string]any{"certificate": map[string]any{"runInvocationURI": invocation}},
		}}}
		encoded, _ := json.Marshal(value)
		return attestationResult{Status: 0, Stdout: encoded}, nil
	}
	defer func() { runAttestation = savedAttest }()
	args := CheckCIBootEvidenceArgs{OriginalAssets: originalAssets, EvidenceDir: evidence,
		Version: "0.1.0", SourceSha: release.SourceSha}
	if err := CheckCIBootEvidence(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	wrongSource := args
	wrongSource.SourceSha = strings.Repeat("0", 40)
	if err := CheckCIBootEvidence(context.Background(), wrongSource); err == nil {
		t.Fatal("wrong source accepted")
	}
	wrongVersion := args
	wrongVersion.Version = "9.9.9"
	if err := CheckCIBootEvidence(context.Background(), wrongVersion); err == nil {
		t.Fatal("wrong version accepted")
	}
	_ = os.WriteFile(stagedRelease, []byte("{}"), 0o644)
	if err := CheckCIBootEvidence(context.Background(), args); err == nil {
		t.Fatal("tampered metadata accepted")
	}
}
