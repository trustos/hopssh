package cigate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// isolatedGitEnv is the environment for git in these tests: the commits are
// made with a test identity, and the user's git configuration is not read.
func isolatedGitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=cigate", "GIT_AUTHOR_EMAIL=cigate@example.invalid",
		"GIT_COMMITTER_NAME=cigate", "GIT_COMMITTER_EMAIL=cigate@example.invalid",
	)
}

// gitInDir runs git in dir and returns what it printed.
func gitInDir(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = isolatedGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// initRepo makes dir a git repository with one commit.
func initRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitInDir(t, dir, "init", "-q")
	gitInDir(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
}

// initNomadRepo makes dir the Nomad repository: one commit with the job file,
// holding the dev tag of an older build. remote, if not empty, is the bare
// repository it pushes to; without one a push fails.
func initNomadRepo(t *testing.T, dir, remote string) {
	t.Helper()
	initRepo(t, dir)
	job := filepath.Join(dir, "jobs", "hopssh.nomad.hcl")
	if err := os.MkdirAll(filepath.Dir(job), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job, []byte("  image = \"ghcr.io/trustos/hopssh:dev-0000000\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInDir(t, dir, "add", "jobs/hopssh.nomad.hcl")
	gitInDir(t, dir, "commit", "-q", "-m", "job")
	if remote != "" {
		gitInDir(t, dir, "remote", "add", "origin", remote)
		gitInDir(t, dir, "push", "-q", "-u", "origin", "HEAD")
	}
}

// fakeDocker returns a directory holding a docker that logs its arguments to the
// returned file and exits with exit, so the test never builds or pushes an image.
func fakeDocker(t *testing.T, exit int) (dir, log string) {
	t.Helper()
	dir, log = t.TempDir(), filepath.Join(t.TempDir(), "docker.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> '%s'\nexit %d\n", log, exit)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, log
}

// runServerDeploy runs scripts/dev-deploy-server.sh in dir with the given
// environment settings, and returns what it printed and its error.
func runServerDeploy(t *testing.T, dir, dockerDir string, settings ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "scripts", "dev-deploy-server.sh"))
	cmd.Dir = dir
	cmd.Env = append(isolatedGitEnv(), append([]string{"PATH=" + dockerDir + string(os.PathListSeparator) + os.Getenv("PATH")}, settings...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func skipServerDeployOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the dev deploy is a shell script run on macOS")
	}
}

// The image is tagged with the commit, the Nomad job is pointed at that tag and
// the update is pushed. Under set -u the script used to stop before the build,
// because the tag was made from a COMMIT that was not set yet.
func TestDevDeployServerTagsTheImageWithTheCommit(t *testing.T) {
	skipServerDeployOnWindows(t)
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	initRepo(t, mainRepo)
	commit := gitInDir(t, mainRepo, "rev-parse", "--short", "HEAD")

	origin := filepath.Join(base, "origin.git")
	gitInDir(t, base, "init", "-q", "--bare", origin)
	nomad := filepath.Join(base, "oci_nomad_cluster")
	initNomadRepo(t, nomad, origin)

	dockerDir, log := fakeDocker(t, 0)
	out, err := runServerDeploy(t, mainRepo, dockerDir, "NOMAD_REPO="+nomad)
	if err != nil {
		t.Fatalf("the deploy failed: %v\n%s", err, out)
	}
	want := "ghcr.io/trustos/hopssh:dev-" + commit
	if calls, _ := os.ReadFile(log); !strings.Contains(string(calls), want) {
		t.Errorf("docker was not asked for %s:\n%s", want, calls)
	}
	job, _ := os.ReadFile(filepath.Join(nomad, "jobs", "hopssh.nomad.hcl"))
	if !strings.Contains(string(job), want) {
		t.Errorf("the Nomad job does not use %s:\n%s", want, job)
	}
	if got := gitInDir(t, origin, "log", "-1", "--format=%s"); !strings.HasPrefix(got, "hopssh: dev deploy") {
		t.Errorf("the job update was not pushed (last commit in origin: %q)", got)
	}
}

// From a linked worktree the Nomad repo is still the one beside the main
// checkout, not beside the worktree. The image build stands in for the rest:
// the test stops it with a failing docker, once the job has been found.
func TestDevDeployServerFindsTheNomadRepoBesideTheMainCheckout(t *testing.T) {
	skipServerDeployOnWindows(t)
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	initRepo(t, mainRepo)
	worktree := filepath.Join(mainRepo, ".claude", "worktrees", "w")
	gitInDir(t, mainRepo, "worktree", "add", "-q", "--detach", worktree)
	initNomadRepo(t, filepath.Join(base, "oci_nomad_cluster"), "")

	dockerDir, log := fakeDocker(t, 1)
	out, _ := runServerDeploy(t, worktree, dockerDir, "NOMAD_REPO=")
	if strings.Contains(out, "Nomad job not found") {
		t.Errorf("from a worktree the Nomad repo was looked for beside the worktree:\n%s", out)
	}
	if calls, _ := os.ReadFile(log); len(calls) == 0 {
		t.Errorf("the script did not reach the image build:\n%s", out)
	}
}

// A failed push is an error. The script used to print a warning and exit 0.
func TestDevDeployServerStopsWhenThePushFails(t *testing.T) {
	skipServerDeployOnWindows(t)
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	initRepo(t, mainRepo)
	nomad := filepath.Join(base, "oci_nomad_cluster")
	initNomadRepo(t, nomad, "") // no remote: the push fails

	dockerDir, _ := fakeDocker(t, 0)
	out, err := runServerDeploy(t, mainRepo, dockerDir, "NOMAD_REPO="+nomad)
	if err == nil {
		t.Fatalf("the deploy exited 0 although the push failed:\n%s", out)
	}
	if !strings.Contains(out, "git push failed") {
		t.Errorf("the failed push is not named in the output:\n%s", out)
	}
}
