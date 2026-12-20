package release

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/harness"
	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/release/fixture"
)

func TestFixtureRepositoriesAreCreatedOnlyByCommitFixture(t *testing.T) {
	startCase(t)
	root := harness.Repository(t)
	problems := fixture.CensusProblems(t, root, fixture.HandRolledExempt)
	if len(problems) > 0 {
		t.Fatalf("hand-rolled fixture repository outside fixture.CommitFixture():\n  %s\n"+
			"A fixture that runs git init/add/commit itself reintroduces the race #85 removed: the"+
			" commit's detached `git maintenance run --auto` is still writing .git when the test removes"+
			" the directory, so cleanup fails with `ENOTEMPTY: '.git'`. Build the fixture with"+
			" fixture.CommitFixture() in script/test/pinsuite/release/fixture/repo.go, review the site into"+
			" HandRolledExempt with a one-line reason, or add the reviewed control to"+
			" script/test/pinsuite/release/fixture_repo_test.go.", strings.Join(problems, "\n  "))
	}
}

func TestFixtureCommitLeavesNoBackgroundMaintenance(t *testing.T) {
	startCase(t)
	directory := harness.TempDir(t, "maintenance.")
	repo := filepath.Join(directory, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatalf("cannot create fixture repo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatalf("cannot write fixture file: %v", err)
	}
	trace := filepath.Join(directory, "trace.json")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	fixture.CommitFixture(t, repo)
	if spawned := fixture.Trace2Children(t, trace, "maintenance", "gc"); len(spawned) != 0 {
		t.Fatalf("fixture commit spawned background maintenance: %v", spawned)
	}
	result := runHarness(t, harness.Spec{
		Argv: []string{"git", "-C", repo, "-c", "maintenance.auto=true", "-c", "maintenance.autoDetach=false",
			"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
			"commit", "--allow-empty", "-qm", "control"},
	})
	requireStatus(t, result, 0)
	if spawned := fixture.Trace2Children(t, trace, "maintenance", "gc"); len(spawned) == 0 {
		t.Fatalf("forced control commit spawned no maintenance/gc child")
	}
}

func gitStatusBounded(t *testing.T, directory string) (int, string, string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "git", "-C", directory, "status", "--porcelain")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return 0, stdout.String(), stderr.String(), true
	}
	if err == nil {
		return 0, stdout.String(), stderr.String(), false
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stdout.String(), stderr.String(), false
	}
	t.Fatalf("cannot run bounded git status: %v", err)
	return 0, "", "", false
}

func TestGlobalFsmonitorStartsNoDaemonInFixture(t *testing.T) {
	startCase(t)
	if !fixture.FsmonitorDaemonBuiltin(t) {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("CI git lacks the builtin fsmonitor--daemon, so this test would be vacuous")
		}
		recordCapabilityOmission(t, fsmonitorMissingBackendSkip)
		t.Skip(fsmonitorMissingBackendSkip)
	}
	directory := harness.TempDir(t, "fsmonitor.")
	repo := filepath.Join(directory, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatalf("cannot create fixture repo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatalf("cannot write fixture file: %v", err)
	}
	control := filepath.Join(directory, "control")
	t.Cleanup(func() {
		for _, problem := range fixture.StopFsmonitorDaemons(t, repo, control) {
			t.Log("fsmonitor cleanup: " + problem)
		}
	})
	trace := filepath.Join(directory, "trace.json")
	config := filepath.Join(directory, "global.gitconfig")
	if err := os.WriteFile(config, []byte("[core]\n\tfsmonitor = true\n"), 0o644); err != nil {
		t.Fatalf("cannot write global git config: %v", err)
	}
	t.Setenv("GIT_TRACE2_EVENT", trace)
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	fixture.CommitFixture(t, repo)
	statusResult := runHarness(t, harness.Spec{Argv: []string{"git", "-C", repo, "status", "--porcelain"}})
	if statusResult.Status != 0 {
		t.Fatalf("fixture status failed\n%s", statusResult.Report())
	}
	if spawned := fixture.Trace2Children(t, trace, "fsmonitor--daemon"); len(spawned) != 0 {
		t.Fatalf("fixture spawned fsmonitor--daemon: %v", spawned)
	}
	initResult := runHarness(t, harness.Spec{Argv: []string{"git", "init", "-q", control}})
	if initResult.Status != 0 {
		t.Fatalf("unpinned control init failed\n%s", initResult.Report())
	}
	status, stdout, stderr, timedOut := gitStatusBounded(t, control)
	if timedOut {
		for _, problem := range fixture.StopFsmonitorDaemons(t, repo, control) {
			t.Log("fsmonitor cleanup: " + problem)
		}
		recordCapabilityOmission(t, fsmonitorTimeoutSkip)
		t.Skip(fsmonitorTimeoutSkip)
	}
	if status != 0 {
		t.Fatalf("control status failed: %d %s%s", status, stdout, stderr)
	}
	if problems := fixture.StopFsmonitorDaemons(t, repo, control); len(problems) > 0 {
		t.Fatalf("fsmonitor cleanup problems: %v", problems)
	}
	if spawned := fixture.Trace2Children(t, trace, "fsmonitor--daemon"); len(spawned) == 0 {
		t.Fatalf("unpinned control spawned no fsmonitor--daemon child")
	}
}
