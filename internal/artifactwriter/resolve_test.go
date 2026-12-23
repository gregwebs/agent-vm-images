package artifactwriter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gregwebs/agent-vm-images/internal/artifactpin"
)

func TestGHBundleUsesPinnedTrustedRootAndDropsCredentials(t *testing.T) {
	work := t.TempDir()
	archive := filepath.Join(work, "gh_2.103.2_linux_amd64.tar.gz")
	if err := os.WriteFile(archive, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	trustedRoot := filepath.Join(work, "gh-trusted-root.jsonl")
	if err := os.WriteFile(trustedRoot, []byte("trusted-root"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := artifactpin.Sum256([]byte("archive"))
	var verifyArgv, verifyEnv []string
	for name, value := range map[string]string{
		"GH_TOKEN": "secret", "GITHUB_TOKEN": "secret", "GH_ENTERPRISE_TOKEN": "secret",
		"GH_HOST": "example.invalid", "GH_CONFIG_DIR": "/secret/config",
	} {
		t.Setenv(name, value)
	}
	client := &Client{
		Env: Environment{Path: "/usr/bin:/bin"},
		Runner: Runner{Run: func(_ context.Context, argv []string, dir string,
			environment []string) (CommandResult, error) {
			if len(argv) < 3 || argv[0] != "gh" || argv[1] != "attestation" {
				t.Fatalf("unexpected command %v", argv)
			}
			switch argv[2] {
			case "download":
				bundle := filepath.Join(dir, "sha256:"+string(digest)+".jsonl")
				if err := os.WriteFile(bundle, []byte(`{"fixture":"bundle"}`+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return CommandResult{}, nil
			case "verify":
				verifyArgv = append([]string(nil), argv...)
				verifyEnv = append([]string(nil), environment...)
				if environment == nil {
					t.Fatal("verification inherited the maintainer environment")
				}
				return CommandResult{}, nil
			default:
				t.Fatalf("unexpected gh subcommand %v", argv)
				return CommandResult{}, nil
			}
		}},
	}
	bundle, err := client.ghBundle(context.Background(), filepath.Base(archive), archive,
		digest, trustedRoot, work)
	if err != nil {
		t.Fatalf("ghBundle failed: %v", err)
	}
	if string(bundle) != `{"fixture":"bundle"}`+"\n" {
		t.Fatalf("unexpected bundle %q", bundle)
	}
	joined := strings.Join(verifyArgv, " ")
	if !strings.Contains(joined, "--custom-trusted-root "+trustedRoot) {
		t.Fatalf("verify argv lacks the pinned trusted root: %v", verifyArgv)
	}
	for _, entry := range verifyEnv {
		for _, secret := range []string{"GH_TOKEN=", "GITHUB_TOKEN=", "GH_ENTERPRISE_TOKEN=",
			"GH_HOST=", "GH_CONFIG_DIR="} {
			if strings.HasPrefix(entry, secret) {
				t.Fatalf("verify environment retained %s", entry)
			}
		}
	}
}

func TestResolveGHRefusesMissingOrSymlinkedTrustedRoot(t *testing.T) {
	artifacts := t.TempDir()
	fetcher := FetcherFunc(func(context.Context, string, int64) ([]byte, error) {
		t.Fatal("fetch started before the trusted root was validated")
		return nil, nil
	})
	client := &Client{Env: Environment{Artifacts: artifacts}, Fetch: fetcher}
	version, err := artifactpin.ParseVersion("2.103.2", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.resolveGH(context.Background(), version, t.TempDir(),
		map[artifactpin.Platform]artifactpin.Archive{}); err == nil ||
		!strings.Contains(err.Error(), "trusted root") {
		t.Fatalf("missing trusted root reported %v", err)
	}
	target := filepath.Join(t.TempDir(), "real.jsonl")
	if err := os.WriteFile(target, []byte("trusted-root"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(artifacts, "gh-trusted-root.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.resolveGH(context.Background(), version, t.TempDir(),
		map[artifactpin.Platform]artifactpin.Archive{}); err == nil ||
		!strings.Contains(err.Error(), "trusted root") {
		t.Fatalf("symlinked trusted root reported %v", err)
	}
}

type FetcherFunc func(context.Context, string, int64) ([]byte, error)

func (f FetcherFunc) Get(ctx context.Context, url string, limit int64) ([]byte, error) {
	return f(ctx, url, limit)
}
