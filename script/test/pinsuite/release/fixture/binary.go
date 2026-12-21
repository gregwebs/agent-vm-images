package fixture

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
)

var fixtureReleaseBuild struct {
	mu   sync.Mutex
	path string
}

// BuildFixtureRelease builds the release_fixture-tagged binary once per process
// and returns its path. The output is installed by rename in the target
// directory so a concurrent reader never observes a partial binary.
func BuildFixtureRelease(r harness.Reporter) string {
	r.Helper()
	fixtureReleaseBuild.mu.Lock()
	defer fixtureReleaseBuild.mu.Unlock()
	if fixtureReleaseBuild.path != "" {
		return fixtureReleaseBuild.path
	}
	root := harness.Repository(r)
	target := filepath.Join(root, "target", "avm-release-bin")
	if err := os.MkdirAll(target, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", target, err)
	}
	final := filepath.Join(target, "avm-release-fixture")
	temporary := filepath.Join(target, fmt.Sprintf("avm-release-fixture.%d.tmp", os.Getpid()))
	result := harness.Run(r, harness.Spec{
		Argv: []string{"go", "build", "-tags", "release_fixture", "-o", temporary, "./cmd/avm-release"},
		Dir:  root,
		Env:  map[string]string{"GOFLAGS": "-mod=vendor", "GOTOOLCHAIN": "auto"},
	})
	if result.Status != 0 {
		r.Fatalf("cannot build the fixture release binary\n%s", result.Report())
	}
	if err := os.Rename(temporary, final); err != nil {
		_ = os.Remove(temporary)
		r.Fatalf("cannot install the fixture release binary: %v", err)
	}
	info, err := os.Stat(final)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		r.Fatalf("the fixture release binary at %s is not executable", final)
	}
	fixtureReleaseBuild.path = final
	return final
}

// InstallFixtureBinary installs the fixture binary as target/avm-release-bin/avm-release
// in a disposable checkout, hardlinking when possible and writing .gitignore.
func InstallFixtureBinary(r harness.Reporter, checkout string) {
	r.Helper()
	target := filepath.Join(checkout, "target", "avm-release-bin")
	if err := os.MkdirAll(target, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", target, err)
	}
	destination := filepath.Join(target, "avm-release")
	if _, err := os.Lstat(destination); err == nil {
		if err := os.Remove(destination); err != nil {
			r.Fatalf("cannot remove %s: %v", destination, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		r.Fatalf("cannot inspect %s: %v", destination, err)
	}
	source := BuildFixtureRelease(r)
	if err := os.Link(source, destination); err != nil {
		body, readErr := os.ReadFile(source)
		if readErr != nil {
			r.Fatalf("cannot read %s: %v", source, readErr)
		}
		if err := os.WriteFile(destination, body, 0o755); err != nil {
			r.Fatalf("cannot copy fixture binary to %s: %v", destination, err)
		}
	}
	if err := os.Chmod(destination, 0o755); err != nil {
		r.Fatalf("cannot chmod %s: %v", destination, err)
	}
	gitignore := filepath.Join(checkout, ".gitignore")
	if _, err := os.Stat(gitignore); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(gitignore, []byte("target/\n"), 0o644); err != nil {
			r.Fatalf("cannot write %s: %v", gitignore, err)
		}
	} else if err != nil {
		r.Fatalf("cannot inspect %s: %v", gitignore, err)
	}
}

// CopySuiteCheckout copies images/ and script/ into a disposable checkout and
// pins the copied image version to 0.1.0.
func CopySuiteCheckout(r harness.Reporter, repoRoot, destination string) {
	r.Helper()
	if err := os.MkdirAll(destination, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", destination, err)
	}
	copyTreeSkipping(r, filepath.Join(repoRoot, "images"), filepath.Join(destination, "images"), skipNames)
	copyTreeSkipping(r, filepath.Join(repoRoot, "script"), filepath.Join(destination, "script"), skipNames)
	if err := os.WriteFile(filepath.Join(destination, "images", "standard", "version"), []byte("0.1.0\n"), 0o644); err != nil {
		r.Fatalf("cannot pin fixture version: %v", err)
	}
}

// CopyReleaseCheckout is the clean-checkout variant: it copies only
// script/release and writes images/standard/version.
func CopyReleaseCheckout(r harness.Reporter, repoRoot, destination string) {
	r.Helper()
	if err := os.MkdirAll(destination, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", destination, err)
	}
	copyTreeSkipping(r, filepath.Join(repoRoot, "script", "release"),
		filepath.Join(destination, "script", "release"), skipNames)
	versionDir := filepath.Join(destination, "images", "standard")
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		r.Fatalf("cannot create %s: %v", versionDir, err)
	}
	if err := os.WriteFile(filepath.Join(versionDir, "version"), []byte("0.1.0\n"), 0o644); err != nil {
		r.Fatalf("cannot pin fixture version: %v", err)
	}
}

var skipNames = map[string]bool{"__pycache__": true, ".DS_Store": true}

func copyTreeSkipping(r harness.Reporter, source, destination string, skip map[string]bool) {
	r.Helper()
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if relative != "." {
			if skip[entry.Name()] {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		target := filepath.Join(destination, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			return os.WriteFile(target, body, info.Mode().Perm())
		}
	})
	if err != nil {
		r.Fatalf("cannot copy %s to %s: %v", source, destination, err)
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
