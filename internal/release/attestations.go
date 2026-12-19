package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	ReleaseRepository = "gregwebs/agent-vm-images"
	ReleaseWorkflow   = ReleaseRepository + "/.github/workflows/release-standard.yml"
	SLSA              = "https://slsa.dev/provenance/v1"
	SPDX              = "https://spdx.dev/Document"
)

func SPDXPredicateType(sbom map[string]any) (string, error) {
	value, present := sbom["spdxVersion"]
	text := ""
	if present && value != nil {
		if typed, ok := value.(string); ok {
			text = typed
		} else {
			text = fmt.Sprint(value)
		}
	}
	parts := strings.Split(text, "-")
	if len(parts) != 2 || parts[0] != "SPDX" || parts[1] == "" {
		return "", errors.New("SPDX document must declare spdxVersion as SPDX-<version>") //nolint:staticcheck // frozen release diagnostic
	}
	return SPDX + "/v" + parts[1], nil
}

func CheckVerified(value any, digest Sha256, predicate string, invocation *string, spdx map[string]any) error {
	results, err := sequence(value, "gh verification results")
	if err != nil {
		return err
	}
	for _, raw := range results {
		result, err := mapping(raw, "gh verification result")
		if err != nil {
			return err
		}
		verified, err := mapping(result["verificationResult"], "verified result")
		if err != nil {
			return err
		}
		timestampsValue, present := verified["verifiedTimestamps"]
		if !present {
			timestampsValue = []any{}
		}
		timestamps, err := sequence(timestampsValue, "verified timestamps")
		if err != nil {
			return err
		}
		for _, timestamp := range timestamps {
			if _, err := mapping(timestamp, "verified timestamp"); err != nil {
				return err
			}
		}
		statement, err := mapping(verified["statement"], "verified statement")
		if err != nil {
			return err
		}
		if statement["predicateType"] != predicate {
			continue
		}
		subjects, err := sequence(statement["subject"], "statement subjects")
		if err != nil {
			return err
		}
		matched := false
		for _, rawSubject := range subjects {
			subject, err := mapping(rawSubject, "subject")
			if err != nil {
				return err
			}
			digestMap, err := mapping(subject["digest"], "subject digest")
			if err != nil {
				return err
			}
			if digestMap["sha256"] == digest.Hex() {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		claim, err := mapping(statement["predicate"], "statement predicate")
		if err != nil {
			return err
		}
		if invocation != nil {
			var actual any
			if predicate == SLSA {
				runDetails, err := mapping(claim["runDetails"], "run details")
				if err != nil {
					return err
				}
				metadata, err := mapping(runDetails["metadata"], "run metadata")
				if err != nil {
					return err
				}
				actual = metadata["invocationId"]
			} else {
				signature, err := mapping(verified["signature"], "verified signature")
				if err != nil {
					return err
				}
				certificate, err := mapping(signature["certificate"], "verified certificate")
				if err != nil {
					return err
				}
				actual = certificate["runInvocationURI"]
			}
			actualText, ok := actual.(string)
			if !ok || actualText != *invocation {
				continue
			}
		}
		if strings.HasPrefix(predicate, SPDX) {
			if spdx == nil || !jsonEqual(claim, spdx) {
				continue
			}
		}
		return nil
	}
	return errors.New("verified attestation subject/predicate/invocation/SPDX mismatch")
}

type AttestationOptions struct {
	SourceSHA  *string
	Digest     *Sha256
	Predicate  string
	Invocation *string
	Output     string
	SPDXFile   string
}

type attestationResult struct {
	Status int
	Stdout []byte
	Stderr []byte
}

var runAttestation = defaultRunAttestation

func defaultRunAttestation(ctx context.Context, argv []string, timeout time.Duration) (attestationResult, error) {
	childCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		childCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	command := exec.CommandContext(childCtx, argv[0], argv[1:]...)
	stdout := &limitedWriter{}
	stderr := &limitedWriter{}
	command.Stdout = stdout
	command.Stderr = stderr
	err := command.Run()
	status := 0
	if err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			status = exitError.ExitCode()
		} else if childCtx.Err() != nil {
			status = 124
		} else {
			return attestationResult{}, err
		}
	}
	return attestationResult{Status: status, Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}, nil
}

func VerifyAttestation(ctx context.Context, subject string, bundle string, options AttestationOptions) error {
	predicate := options.Predicate
	if predicate == "" {
		predicate = SLSA
	}
	var expected Sha256
	if options.Digest != nil {
		expected = *options.Digest
	} else {
		digest, _, err := hashFile(subject, TARCap)
		if err != nil {
			return err
		}
		expected = digest
	}
	var spdx map[string]any
	if options.SPDXFile != "" {
		loaded, err := readJSON(options.SPDXFile)
		if err != nil {
			return err
		}
		spdx = loaded
		derived, err := SPDXPredicateType(spdx)
		if err != nil {
			return err
		}
		predicate = derived
	} else if strings.HasPrefix(predicate, SPDX) {
		return errors.New("SPDX verification requires the signed SBOM document") //nolint:staticcheck // frozen release diagnostic
	}
	argv := []string{"gh", "attestation", "verify", subject, "--bundle", bundle, "--repo",
		ReleaseRepository, "--signer-workflow", ReleaseWorkflow, "--deny-self-hosted-runners",
		"--source-ref", "refs/heads/main", "--predicate-type", predicate, "--format", "json"}
	if options.SourceSHA != nil {
		argv = append(argv, "--source-digest", *options.SourceSHA)
	}
	result, err := runAttestation(ctx, argv, 1800*time.Second)
	if err != nil {
		return err
	}
	emitTrace(ctx, argv, result.Status, result.Stdout, result.Stderr)
	if result.Status != 0 {
		return &CommandError{Argv: argv, Code: result.Status, Stderr: result.Stderr}
	}
	value, err := decodeJSON(result.Stdout)
	if err != nil {
		return err
	}
	if err := CheckVerified(value, expected, predicate, options.Invocation, spdx); err != nil {
		return err
	}
	if options.Output != "" {
		if err := os.WriteFile(options.Output, result.Stdout, 0o600); err != nil {
			return err
		}
	}
	return nil
}
