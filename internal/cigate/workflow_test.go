// Package cigate has no code: it checks the release workflows, which nothing
// else does. A workflow that stops needing the test job, or a test job that
// drops the race detector or the kernel-TUN test, ships binaries no test ran
// on, and every Go test in the repo still passes.
//
// The gate itself is what a laptop runs before `make release`: `make preflight`
// (vet, the tests including the end-to-end ones, and -race over the packages we
// patch) plus the kernel-TUN test, which needs root and so is not in `make test`.
// See docs/wiki/concepts/e2e-tests.md and CLAUDE.md rule 13, "run the tests on
// every system you ship for".
package cigate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// jobBody returns one job of a workflow: its header and everything up to the
// next job header (two-space indent, ending in a colon).
func jobBody(t *testing.T, path, job string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := strings.Split(string(b), "\n")
	start := -1
	for i, l := range lines {
		if l == "  "+job+":" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("%s: no job named %q", path, job)
	}
	for i := start + 1; i < len(lines); i++ {
		l := lines[i]
		if len(l) > 2 && l[0] == ' ' && l[1] == ' ' && l[2] != ' ' && strings.HasSuffix(l, ":") {
			return strings.Join(lines[start:i], "\n")
		}
	}
	return strings.Join(lines[start:], "\n")
}

// needsTest reports whether a job waits for the job named test.
func needsTest(body string) bool {
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "needs:") {
			return strings.Contains(l, "test")
		}
	}
	return false
}

func TestServerReleaseRunsTheFullGate(t *testing.T) {
	for _, job := range []string{"build", "docker"} {
		if !needsTest(jobBody(t, "release.yml", job)) {
			t.Errorf("release.yml job %q does not need the test job: a release could ship binaries no test ran on", job)
		}
	}
	test := jobBody(t, "release.yml", "test")
	for _, want := range []string{"make preflight", "KernelTun", "unshare -n"} {
		if !strings.Contains(test, want) {
			t.Errorf("release.yml test job does not run %q: the release gate must be what a laptop runs (make preflight) plus the kernel-TUN test on Linux", want)
		}
	}
}

func TestDesktopReleaseWaitsForPreflight(t *testing.T) {
	for _, job := range []string{"build-macos", "build-windows", "build-linux"} {
		body := jobBody(t, "release-desktop.yml", job)
		if !strings.Contains(body, "needs: preflight") {
			t.Errorf("release-desktop.yml job %q builds a shipped binary without waiting for the preflight job", job)
		}
	}
}

// The code sqlc generates must match the migrations: CI and the release gate
// check it. Migrations 008 to 013 went in without it (found 2026-11-28), and
// the next `make generate` would have changed the types of two queries.
func TestGeneratedDatabaseCodeIsChecked(t *testing.T) {
	checkedInCIAndPreflight(t, "sqlc-check")
}

// The API docs in swagger/ (served at /swagger/) must match the handlers'
// annotations. They were made last in April and had 15 of the 33 paths, none
// of the firewall routes (found 2026-11-28).
func TestGeneratedAPIDocsAreChecked(t *testing.T) {
	checkedInCIAndPreflight(t, "swagger-check")
}

// TestCIRunsEveryKindOfTest: each of these ran only by hand, or not at all,
// until 2026-12-02, and each had let a bug through. A job dropped from CI goes
// as quietly as it came.
func TestCIRunsEveryKindOfTest(t *testing.T) {
	for _, c := range []struct {
		file, job string
		want      []string
		why       string
	}{
		{"ci.yml", "build", []string{"npm test", "npm run check", "make vet", "make test", "KernelTun"},
			"the dashboard's tests and type check, vet for every system, the Go tests, the kernel-TUN test"},
		{"ci.yml", "race", []string{"ubuntu-latest", "macos-latest", "make test-race"},
			"the race detector, and the only run of the macOS UDP and TUN code"},
		{"ci.yml", "desktop", []string{"macos-latest", "npm run check", "cargo test"},
			"the desktop app's type check and its Rust tripwires"},
		{"ci.yml", "windows", []string{"windows-latest", "core.autocrlf false", "go test", "./..."},
			"the Windows-only paths: atomicWrite's rename retry, the update's temp file, uninstall's PATH entry"},
		{"ci.yml", "root", []string{"sudo", "go test", "./internal/client", "./internal/api", "./cmd/agent"},
			"the paths only root takes: kernel TUN, TestE2E_RootStaysInUserspace"},
		{"netlab.yml", "netlab", []string{"make netlab"},
			"the paths between devices behind routers"},
	} {
		body := jobBody(t, c.file, c.job)
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s job %q does not have %q: CI would no longer run %s", c.file, c.job, w, c.why)
			}
		}
	}

	// The lab takes nine minutes, so it runs for the changes that can move a
	// path, and weekly for the rest.
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "netlab.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"pull_request:", "schedule:", "'patches/**'", "'internal/client/**'"} {
		if !strings.Contains(string(b), w) {
			t.Errorf("netlab.yml does not have %q: the lab would no longer run for each change that can move a path, or weekly", w)
		}
	}

	// vet compiles for every system we ship for: Windows-only files are built
	// nowhere else on a Mac or in Linux CI.
	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(mk), "\n") {
		if strings.HasPrefix(l, "\t") && strings.Contains(l, "go vet") { // the recipe, not a comment
			for _, goos := range []string{"darwin", "linux", "windows"} {
				if !strings.Contains(l, goos) {
					t.Errorf("make vet does not vet for %s: %q", goos, l)
				}
			}
			return
		}
	}
	t.Error("Makefile runs no go vet")
}

// checkedInCIAndPreflight fails unless CI's build job and make preflight both
// run the make target.
func checkedInCIAndPreflight(t *testing.T, target string) {
	t.Helper()
	if !strings.Contains(jobBody(t, "ci.yml", "build"), "make "+target) {
		t.Errorf("ci.yml build job does not run make %s", target)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "preflight:") {
			if !strings.Contains(l+" ", " "+target+" ") {
				t.Errorf("make preflight does not run %s: %q", target, l)
			}
			return
		}
	}
	t.Error("Makefile has no preflight target")
}
