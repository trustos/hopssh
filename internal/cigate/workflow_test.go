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
//
// The workflows are parsed, not searched as text: the first version of these
// checks passed with a gate step commented out, skipped with `if: false`, or
// let through with continue-on-error (review of 2026-12-02).
package cigate

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflow struct {
	On   map[string]any `yaml:"on"`
	Jobs map[string]job `yaml:"jobs"`
}

type job struct {
	Needs           any    `yaml:"needs"`
	If              string `yaml:"if"`
	ContinueOnError any    `yaml:"continue-on-error"`
	RunsOn          any    `yaml:"runs-on"`
	Strategy        any    `yaml:"strategy"`
	Steps           []step `yaml:"steps"`
}

type step struct {
	Name            string `yaml:"name"`
	Run             string `yaml:"run"`
	Uses            string `yaml:"uses"`
	If              string `yaml:"if"`
	ContinueOnError any    `yaml:"continue-on-error"`
}

func readWorkflow(t *testing.T, path string) workflow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var w workflow
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return w
}

func readJob(t *testing.T, path, name string) job {
	t.Helper()
	j, ok := readWorkflow(t, path).Jobs[name]
	if !ok {
		t.Fatalf("%s: no job named %q", path, name)
	}
	return j
}

// mayFail reports whether a continue-on-error value lets a failure through.
func mayFail(v any) bool {
	return v != nil && v != false
}

// runsWhenever reports whether a step's if: runs it at least whenever the steps
// before it succeeded. Any other condition (`false`, a branch, an input) can
// skip it.
func runsWhenever(cond string) bool {
	c := strings.Join(strings.Fields(cond), "")
	c = strings.TrimSuffix(strings.TrimPrefix(c, "${{"), "}}")
	return c == "" || c == "!cancelled()" || c == "always()"
}

// hasCommand reports whether s runs w as a whole command: "make test" is not
// in "make test-race".
func hasCommand(s, w string) bool {
	for i := strings.Index(s, w); i >= 0; {
		end := i + len(w)
		if end == len(s) || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_", rune(s[end])) {
			return true
		}
		next := strings.Index(s[end:], w)
		if next < 0 {
			break
		}
		i = end + next
	}
	return false
}

// requireGate fails unless the job runs each of want, in a step that runs
// whenever the job does and whose failure fails the job; runner names and
// matrix values are looked up in the job's settings. A gate job itself has no
// if: and no continue-on-error.
func requireGate(t *testing.T, path, name, why string, want ...string) {
	t.Helper()
	j := readJob(t, path, name)
	if j.If != "" {
		t.Errorf("%s job %q has if: %q: it can be skipped, and CI would no longer run %s", path, name, j.If, why)
	}
	if mayFail(j.ContinueOnError) {
		t.Errorf("%s job %q has continue-on-error: its failure stops nothing (%s)", path, name, why)
	}
	settings, err := yaml.Marshal(map[string]any{"runs-on": j.RunsOn, "strategy": j.Strategy})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		found, gated := false, false
		for _, s := range j.Steps {
			if !hasCommand(s.Run+"\n"+s.Uses, w) {
				continue
			}
			found = true
			switch {
			case !runsWhenever(s.If):
				t.Errorf("%s job %q runs %q only if %q: it can be skipped (%s)", path, name, w, s.If, why)
			case mayFail(s.ContinueOnError):
				t.Errorf("%s job %q runs %q with continue-on-error: its failure stops nothing (%s)", path, name, w, why)
			default:
				gated = true
			}
		}
		if !found && hasCommand(string(settings), w) {
			found, gated = true, true
		}
		if !found {
			t.Errorf("%s job %q does not run %q: CI would no longer run %s", path, name, w, why)
		} else if !gated {
			t.Errorf("%s job %q: no step that runs %q stops the job when it fails", path, name, w)
		}
	}
}

// requireNeeds fails unless the job waits for each of deps and runs only when
// they succeeded: an if: with always(), cancelled() or failure() runs it after
// a failed dependency.
func requireNeeds(t *testing.T, path, name string, deps ...string) {
	t.Helper()
	j := readJob(t, path, name)
	var needs []string
	switch v := j.Needs.(type) {
	case string:
		needs = []string{v}
	case []any:
		for _, n := range v {
			if s, ok := n.(string); ok {
				needs = append(needs, s)
			}
		}
	}
	for _, d := range deps {
		if !slices.Contains(needs, d) {
			t.Errorf("%s job %q does not need %q (needs: %v): it can ship what that job did not pass", path, name, d, needs)
		}
	}
	for _, f := range []string{"always()", "cancelled()", "failure()"} {
		if strings.Contains(strings.Join(strings.Fields(j.If), ""), f) {
			t.Errorf("%s job %q has if: %q: it runs after a failed %v", path, name, j.If, deps)
		}
	}
}

func TestServerReleaseRunsTheFullGate(t *testing.T) {
	for _, job := range []string{"build", "docker"} {
		requireNeeds(t, "release.yml", job, "frontend", "test")
	}
	// hop-server embeds the dashboard: its tests and type check run on the
	// tag too, not only in CI before the merge (main is not protected).
	requireGate(t, "release.yml", "test",
		"the release gate: what a laptop runs (make preflight), the kernel-TUN test on Linux, the dashboard's tests and type check",
		"make preflight", "KernelTun", "unshare -n", "npm test", "npm run check")
}

// Every desktop installer carries a hop-agent built from the tag. Until
// 2026-12-02 the desktop release's only gate was its "preflight" job, which
// checks for signing secrets and runs no test: a tag whose tests failed still
// shipped installers, and /version offered them to the apps.
func TestDesktopReleaseRunsTheFullGate(t *testing.T) {
	for _, job := range []string{"build-macos", "build-windows", "build-linux"} {
		requireNeeds(t, "release-desktop.yml", job, "preflight", "test", "desktop-test")
	}
	requireGate(t, "release-desktop.yml", "test",
		"the server release's gate", "make preflight", "KernelTun", "unshare -n")
	// The app's own checks, which until 2026-12-02 ran only in CI before the
	// merge: a tag on a commit with a red desktop job built and shipped.
	requireGate(t, "release-desktop.yml", "desktop-test",
		"the desktop app's type check, its Rust tripwires and the audit of its Rust crates",
		"macos-latest", "npm run check", "cargo test", "desktop-audit")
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

// Known vulnerabilities in the code we call, the vendored modules and the
// standard library, stop CI and a release. The dependency audit of November
// was run by hand, and nothing would have noticed the next advisory. That the
// scan covers every system we ship for is in makefile_test.go.
func TestKnownVulnerabilitiesAreChecked(t *testing.T) {
	checkedInCIAndPreflight(t, "vulncheck")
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
		{"ci.yml", "macos", []string{"macos-latest", "make test"},
			"the whole Go suite on a Mac, which otherwise ran only in a laptop's preflight, with the laptop's Go"},
		{"ci.yml", "desktop", []string{"macos-latest", "npm run check", "cargo test", "desktop-audit"},
			"the desktop app's type check, its Rust tripwires and the audit of its Rust crates"},
		{"ci.yml", "windows", []string{"windows-latest", "core.autocrlf false", "go test", "./..."},
			"the Windows-only paths: atomicWrite's rename retry, the update's temp file, uninstall's PATH entry"},
		{"ci.yml", "root", []string{"sudo", "go test", "./internal/client", "./internal/api", "./cmd/agent"},
			"the paths only root takes: kernel TUN, TestE2E_RootStaysInUserspace"},
		{"netlab.yml", "netlab", []string{"make netlab"},
			"the paths between devices behind routers"},
	} {
		requireGate(t, c.file, c.job, c.why, c.want...)
	}

	// The lab takes nine minutes, so it runs for the changes that can move a
	// path, before the merge and after it, and weekly for the rest.
	on := readWorkflow(t, "netlab.yml").On
	if _, ok := on["schedule"]; !ok {
		t.Error("netlab.yml has no schedule: the lab would no longer run weekly")
	}
	want := []string{"patches/**", "go.mod", "internal/client/**", "internal/netlab/**", "internal/nebulacfg/**",
		"internal/portmap/**", "internal/mesh/**", "internal/api/renew.go", "cmd/agent/**", "cmd/server/**",
		"scripts/netlab.sh", ".github/workflows/netlab.yml"}
	for _, trigger := range []string{"pull_request", "push"} {
		paths := triggerPaths(on, trigger)
		for _, p := range want {
			if !slices.Contains(paths, p) {
				t.Errorf("netlab.yml %s paths do not have %q: a change there would not run the lab", trigger, p)
			}
		}
	}
}

func triggerPaths(on map[string]any, trigger string) []string {
	m, _ := on[trigger].(map[string]any)
	list, _ := m["paths"].([]any)
	var paths []string
	for _, p := range list {
		if s, ok := p.(string); ok {
			paths = append(paths, s)
		}
	}
	return paths
}

// checkedInCIAndPreflight fails unless CI's build job and make preflight both
// run the make target.
func checkedInCIAndPreflight(t *testing.T, target string) {
	t.Helper()
	requireGate(t, "ci.yml", "build", "make "+target, "make "+target)
	if !slices.Contains(prerequisites(t, "preflight"), target) {
		t.Errorf("make preflight does not run %s", target)
	}
}
