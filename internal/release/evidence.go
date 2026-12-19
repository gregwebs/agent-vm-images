package release

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

var MandatoryChecks = map[string]bool{
	"metadata-signature":         true,
	"platform-signatures":        true,
	"public-assets":              true,
	"anonymous-index":            true,
	"anonymous-platform":         true,
	"registry-archive-graph":     true,
	"docker-artifact":            true,
	"msb-registry-inspect":       true,
	"msb-archive-inspect":        true,
	"msb-registry-boot":          true,
	"msb-archive-boot":           true,
	"corrupt-archive":            true,
	"missing-asset":              true,
	"wrong-architecture":         true,
	"fixture-corrupt-blob":       true,
	"fixture-corrupt-archive":    true,
	"fixture-wrong-architecture": true,
	"runtime-doctor":             true,
}

var recordKeys = []string{
	"schema_version", "architecture", "release_subject", "platform", "index_digest",
	"host", "tools", "uid_gid_pairs", "cold_cache", "checks", "logs",
}

var requiredTools = []string{"docker", "buildx", "skopeo", "msb", "firmware", "libkrun"}

func ValidateVerificationRecord(release ReleaseMetadata, releasePath string, record map[string]any,
	arch Arch, evidenceDir string) error {
	if _, err := objectKeys(record, recordKeys...); err != nil {
		return err
	}
	schema, ok := integerValue(record["schema_version"])
	platform, err := release.Platform(arch)
	if err != nil {
		return err
	}
	subject, _, hashErr := hashFile(releasePath, TARCap)
	if hashErr != nil {
		return hashErr
	}
	coldCache, okCold := record["cold_cache"].(bool)
	if !ok || schema != 1 || record["architecture"] != string(arch) ||
		record["release_subject"] != subject.String() || !jsonEqual(record["platform"], platform.JSON()) ||
		record["index_digest"] != release.IndexDigest.String() || !okCold || !coldCache {
		return errors.New("evidence release/platform/cold-cache binding mismatch")
	}
	host, okHost := record["host"].(string)
	if !okHost || host == "" {
		return errors.New("missing native host identity")
	}
	toolsValue, okTools := record["tools"].(map[string]any)
	if !okTools {
		return errors.New("missing runtime/tool evidence")
	}
	for _, tool := range requiredTools {
		if _, present := toolsValue[tool]; !present {
			return errors.New("missing runtime/tool evidence")
		}
	}
	for _, tool := range requiredTools {
		entry, ok := toolsValue[tool].(map[string]any)
		if !ok || !truthy(entry["version"]) || !truthy(entry["sha256"]) {
			return errors.New("missing tool version/binary hash")
		}
	}
	pairsValue, okPairs := record["uid_gid_pairs"].([]any)
	if !okPairs {
		return errors.New("missing native numeric UID/GID cases")
	}
	uniquePairs := make(map[string]bool)
	for _, raw := range pairsValue {
		text, ok := raw.(string)
		if !ok {
			return errors.New("missing native numeric UID/GID cases")
		}
		uniquePairs[text] = true
	}
	if len(uniquePairs) < 3 || !uniquePairs["12345:23456"] {
		return errors.New("missing native numeric UID/GID cases")
	}
	checks, okChecks := record["checks"].(map[string]any)
	if !okChecks || len(checks) != len(MandatoryChecks) {
		return errors.New("missing/extra mandatory native checks")
	}
	for name := range MandatoryChecks {
		if _, present := checks[name]; !present {
			return errors.New("missing/extra mandatory native checks")
		}
	}
	rawLogs, okLogs := record["logs"].([]any)
	if !okLogs || len(rawLogs) == 0 {
		return errors.New("missing evidence log inventory")
	}
	logs := make([]ArchivePart, 0, len(rawLogs))
	for _, raw := range rawLogs {
		part, err := ParseArchivePart(raw)
		if err != nil {
			return err
		}
		logs = append(logs, part)
	}
	names := make(map[string]bool)
	for _, part := range logs {
		if names[part.Name] {
			return errors.New("missing/duplicate evidence logs")
		}
		names[part.Name] = true
	}
	for name, raw := range checks {
		check, err := objectKeys(raw, "status", "duration_seconds", "logs")
		if err != nil {
			return err
		}
		status, ok := integerValue(check["status"])
		if !ok || status != 0 {
			return fmt.Errorf("incomplete native check: %s", name)
		}
		duration, numeric, err := jsonNumberFloat(check["duration_seconds"])
		if err != nil || !numeric || math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 {
			return fmt.Errorf("incomplete native check: %s", name)
		}
		checkLogs, ok := check["logs"].([]any)
		if !ok || len(checkLogs) == 0 {
			return fmt.Errorf("incomplete native check: %s", name)
		}
		for _, rawName := range checkLogs {
			logName, ok := rawName.(string)
			if !ok || !names[logName] {
				return fmt.Errorf("incomplete native check: %s", name)
			}
		}
	}
	for _, part := range logs {
		if err := part.Verify(evidenceDir); err != nil {
			return err
		}
	}
	return nil
}

func CheckEvidence(releasePath, evidenceDir string) error {
	release, err := ParseRelease(releasePath)
	if err != nil {
		return err
	}
	for _, arch := range []Arch{ArchAmd64, ArchArm64} {
		recordPath := filepath.Join(evidenceDir, fmt.Sprintf("verification-%s.json", arch))
		record, err := readJSON(recordPath)
		if err != nil {
			return err
		}
		if err := ValidateVerificationRecord(release, releasePath, record, arch, evidenceDir); err != nil {
			return err
		}
	}
	return nil
}

func ValidateAMD64Evidence(release ReleaseMetadata, releasePath, originalAssets, verificationDir string) error {
	originals, err := filepath.Glob(filepath.Join(originalAssets, "verify-amd64-*", "verification-amd64.json"))
	if err != nil {
		return err
	}
	staged := filepath.Join(verificationDir, "verification-amd64.json")
	regular := func(path string) bool {
		info, err := os.Stat(path)
		return err == nil && info.Mode().IsRegular()
	}
	if len(originals) != 1 || !regular(originals[0]) || !regular(staged) {
		return errors.New("exactly one original and a regular staged success record required")
	}
	originalDigest, originalSize, err := hashFile(originals[0], TARCap)
	if err != nil {
		return err
	}
	stagedDigest, stagedSize, err := hashFile(staged, TARCap)
	if err != nil {
		return err
	}
	if originalDigest != stagedDigest || originalSize != stagedSize {
		return errors.New("original/staged success record hash or size mismatch")
	}
	record, err := readJSON(staged)
	if err != nil {
		return err
	}
	return ValidateVerificationRecord(release, releasePath, record, ArchAmd64, verificationDir)
}
