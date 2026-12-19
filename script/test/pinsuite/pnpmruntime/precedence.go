package pnpmruntime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// installOutcome is one real pnpm invocation against the conflicting project.
type installOutcome struct {
	project string
	status  int
	output  string
}

// installRunner runs one pnpm install with extra environment overrides.
type installRunner func(args []string, overrides map[string]string) (installOutcome, error)

const (
	conflictYAML = "minimumReleaseAge: 0\n" +
		"minimumReleaseAgeStrict: false\n" +
		"minimumReleaseAgeIgnoreMissingTime: true\n" +
		"trustPolicy: off\n" +
		"ignoreScripts: false\n"
	conflictNPMRC = "minimum-release-age=0\n" +
		"minimum-release-age-strict=false\n" +
		"minimum-release-age-ignore-missing-time=true\n" +
		"trust-policy=off\n" +
		"ignore-scripts=false\n"
)

// writeConflictingProject writes both project files that try to relax the five
// image defaults. A config query only displays a value; these files decide what
// a real install does, so the precedence case drives installs through them.
func writeConflictingProject(project string) error {
	if err := os.WriteFile(filepath.Join(project, "pnpm-workspace.yaml"), []byte(conflictYAML), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(project, ".npmrc"), []byte(conflictNPMRC), 0o644)
}

func splitLines(body []byte) []string {
	if len(body) == 0 {
		return nil
	}
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return []string{""}
	}
	return strings.Split(text, "\n")
}

// markerLines reads the marker file package hooks append to.
func markerLines(project string) ([]string, error) {
	body, err := os.ReadFile(filepath.Join(project, "markers"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return splitLines(body), nil
}

func markerSet(project string) (map[string]bool, error) {
	lines, err := markerLines(project)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, line := range lines {
		if line != "" {
			set[line] = true
		}
	}
	return set, nil
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func requireNoMarkers(outcome installOutcome, label string) error {
	exists, err := pathExists(filepath.Join(outcome.project, "markers"))
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%s: markers file exists", label)
	}
	return nil
}

func installedVersion(project string) (string, error) {
	body, err := os.ReadFile(filepath.Join(project, "node_modules", "fixture-package", "package.json"))
	if err != nil {
		return "", err
	}
	var metadata struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &metadata); err != nil {
		return "", err
	}
	return metadata.Version, nil
}

func equalSet(set map[string]bool, want ...string) bool {
	if len(set) != len(want) {
		return false
	}
	for _, name := range want {
		if !set[name] {
			return false
		}
	}
	return true
}

// assertDefaultsWin holds the installation-time precedence matrix: conflicting
// project keys lose, and only the env/CLI overrides the launcher documents flip
// the outcome.
func assertDefaultsWin(run installRunner) error {
	failures := []struct {
		args      []string
		overrides map[string]string
		errorCode string
		label     string
	}{
		{[]string{"add", "fixture-package@1.1.0"}, nil, "ERR_PNPM_NO_MATURE_MATCHING_VERSION", "age"},
		{[]string{"add", "fixture-trust@1.1.0"}, nil, "ERR_PNPM_TRUST_DOWNGRADE", "trust"},
	}
	for _, row := range failures {
		outcome, err := run(row.args, row.overrides)
		if err != nil {
			return fmt.Errorf("%s: %w", row.label, err)
		}
		if outcome.status == 0 || !strings.Contains(outcome.output, row.errorCode) {
			return fmt.Errorf("%s: status=%d, want refusal carrying %s\n%s",
				row.label, outcome.status, row.errorCode, outcome.output)
		}
		if err := requireNoMarkers(outcome, row.label); err != nil {
			return err
		}
	}
	suppressed, err := run([]string{"add", "fixture-hooks@1.0.0"}, nil)
	if err != nil {
		return err
	}
	if suppressed.status != 0 {
		return fmt.Errorf("hooks suppressed: status=%d\n%s", suppressed.status, suppressed.output)
	}
	if err := requireNoMarkers(suppressed, "hooks suppressed"); err != nil {
		return err
	}

	// Missing-time is isolated from trust: stock trust checking also reports
	// ERR_PNPM_MISSING_TIME, so trust is disabled here. The only remaining cause
	// is the image's ignore-missing-time default beating the project's true;
	// flipping that one env key alone must flip the outcome.
	missingTime, err := run([]string{"add", "fixture-missing@1.0.0"}, map[string]string{"PNPM_CONFIG_TRUST_POLICY": "off"})
	if err != nil {
		return err
	}
	if missingTime.status == 0 || !strings.Contains(missingTime.output, "ERR_PNPM_MISSING_TIME") {
		return fmt.Errorf("missing time: status=%d, want ERR_PNPM_MISSING_TIME\n%s",
			missingTime.status, missingTime.output)
	}
	if err := requireNoMarkers(missingTime, "missing time"); err != nil {
		return err
	}
	missingTimeAllowed, err := run([]string{"add", "fixture-missing@1.0.0"}, map[string]string{
		"PNPM_CONFIG_TRUST_POLICY":                            "off",
		"PNPM_CONFIG_MINIMUM_RELEASE_AGE_IGNORE_MISSING_TIME": "true",
	})
	if err != nil {
		return err
	}
	if missingTimeAllowed.status != 0 {
		return fmt.Errorf("missing time allowed: status=%d\n%s", missingTimeAllowed.status, missingTimeAllowed.output)
	}

	young, err := run([]string{"add", "fixture-package@1.1.0"}, map[string]string{"PNPM_CONFIG_MINIMUM_RELEASE_AGE": "0"})
	if err != nil {
		return err
	}
	if young.status != 0 {
		return fmt.Errorf("young package: status=%d\n%s", young.status, young.output)
	}
	if version, err := installedVersion(young.project); err != nil || version != "1.1.0" {
		return fmt.Errorf("young package installed version %q: %v", version, err)
	}
	nonstrict, err := run([]string{"add", "fixture-package@1.1.0"}, map[string]string{"PNPM_CONFIG_MINIMUM_RELEASE_AGE_STRICT": "false"})
	if err != nil {
		return err
	}
	if nonstrict.status != 0 {
		return fmt.Errorf("non-strict age: status=%d\n%s", nonstrict.status, nonstrict.output)
	}
	if version, err := installedVersion(nonstrict.project); err != nil || version != "1.1.0" {
		return fmt.Errorf("non-strict age installed version %q: %v", version, err)
	}
	trust, err := run([]string{"add", "fixture-trust@1.1.0"}, map[string]string{"PNPM_CONFIG_TRUST_POLICY": "off"})
	if err != nil {
		return err
	}
	if trust.status != 0 {
		return fmt.Errorf("trust off: status=%d\n%s", trust.status, trust.output)
	}
	cli, err := run([]string{"--config.minimum-release-age=0", "add", "fixture-package@1.1.0"}, nil)
	if err != nil {
		return err
	}
	if cli.status != 0 {
		return fmt.Errorf("cli override: status=%d\n%s", cli.status, cli.output)
	}
	if version, err := installedVersion(cli.project); err != nil || version != "1.1.0" {
		return fmt.Errorf("cli override installed version %q: %v", version, err)
	}
	approved, err := run([]string{"add", "fixture-hooks@1.0.0",
		"--allow-build=fixture-hooks", "--allow-build=fixture-dependency"},
		map[string]string{"PNPM_CONFIG_IGNORE_SCRIPTS": "false"})
	if err != nil {
		return err
	}
	if approved.status != 0 {
		return fmt.Errorf("approved builds: status=%d\n%s", approved.status, approved.output)
	}
	markers, err := markerSet(approved.project)
	if err != nil {
		return err
	}
	if !equalSet(markers, "fixture-hooks", "fixture-dependency") {
		return fmt.Errorf("approved builds wrote markers %v\n%s", markers, approved.output)
	}
	return nil
}
