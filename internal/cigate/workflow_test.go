// Package cigate has no code: it checks the workflows, which nothing else
// does. A CI job that is dropped or skipped, or a release that stops needing
// CI's result, ships binaries no test ran on, and every Go test in the repo
// still passes.
//
// CI (ci.yml, macos.yml) runs every kind of test, on every system we ship for
// (CLAUDE.md rule 13). A release builds only a commit on which both passed
// (scripts/ci-passed.sh); `make release` checks that and runs no test of its
// own. See docs/wiki/concepts/e2e-tests.md.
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
	TimeoutMinutes  int    `yaml:"timeout-minutes"`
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

// No binaries and no image from a commit CI did not pass. main is not
// protected, so the release checks CI's result on its commit itself; what
// can change since CI ran is a new advisory. Until 2026-12-02 the release ran
// the tests again instead, 27 minutes before anything was built.
func TestServerReleaseRunsTheFullGate(t *testing.T) {
	for _, job := range []string{"build", "docker"} {
		requireNeeds(t, "release.yml", job, "frontend", "gate")
	}
	requireGate(t, "release.yml", "gate",
		"the release gate: CI and the macOS workflow passed on this commit of main, and no new advisory",
		"scripts/ci-passed.sh", "make vulncheck")
}

// Every desktop installer carries a hop-agent built from the tag. Until
// 2026-12-02 the desktop release's only gate was its "preflight" job, which
// checks for signing secrets and runs no test: a tag whose tests failed still
// shipped installers, and /version offered them to the apps.
func TestDesktopReleaseRunsTheFullGate(t *testing.T) {
	for _, job := range []string{"build-macos", "build-windows", "build-linux"} {
		requireNeeds(t, "release-desktop.yml", job, "preflight", "gate", "desktop-audit")
	}
	requireGate(t, "release-desktop.yml", "gate",
		"the server release's gate", "scripts/ci-passed.sh", "make vulncheck")
	// Cargo.lock is not committed: the builds take the newest crates the
	// manifest allows, which CI may not have audited.
	requireGate(t, "release-desktop.yml", "desktop-audit",
		"the audit of the Rust crates the installers link", "make desktop-audit")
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
		{"ci.yml", "checks", []string{"npm test", "npm run check", "make vet", "KernelTun"},
			"the dashboard's tests and type check, vet for every system, the kernel-TUN test"},
		{"ci.yml", "test", []string{"ubuntu-latest", "make test PART=${{ matrix.part }}"},
			"the Go tests"},
		{"ci.yml", "race", []string{"ubuntu-latest", "make test-race PART=${{ matrix.part }}"},
			"the race detector"},
		{"ci.yml", "desktop", []string{"ubuntu-latest", "windows-latest", "npm run check", "npm run build", "cargo test"},
			"the desktop app's type check and its Rust tests on Linux and Windows, where macos.yml runs them only on a Mac"},
		{"macos.yml", "macos", []string{"macos-latest", "make test", "make test-race"},
			"the whole Go suite on a Mac, which otherwise ran only in a laptop's preflight, with the laptop's Go, and the race detector there, the only run of the macOS UDP and TUN code"},
		{"macos.yml", "desktop", []string{"macos-latest", "npm run check", "cargo test", "desktop-audit"},
			"the desktop app's type check, its Rust tripwires and the audit of its Rust crates"},
		{"ci.yml", "windows", []string{"windows-latest", "core.autocrlf false", "make -s test-flags PART=${{ matrix.part }}", "go test", "$flags ./...", "github.com/slackhq/nebula/udp"},
			"the Windows-only paths: atomicWrite's rename retry, the update's temp file, uninstall's PATH entry, and a UDP socket closed while it sends (patch windows-rio-close)"},
		{"ci.yml", "root", []string{"sudo", "make -s test-flags PART=${{ matrix.part }}", "go test", "$flags ./internal/client ./internal/api ./cmd/agent"},
			"the paths only root takes: kernel TUN, TestE2E_RootStaysInUserspace"},
		{"netlab.yml", "netlab", []string{"make netlab PART=${{ matrix.part }}"},
			"the paths between devices behind routers"},
	} {
		requireGate(t, c.file, c.job, c.why, c.want...)
	}
	// Each job in parts runs all of them.
	for _, c := range []struct{ file, job string }{
		{"ci.yml", "test"}, {"ci.yml", "race"}, {"ci.yml", "windows"}, {"ci.yml", "root"}, {"netlab.yml", "netlab"},
	} {
		requireAllParts(t, c.file, c.job)
	}

	// The lab takes 20 minutes of machine time, so it runs for the changes
	// that can move a path, before the merge and after it, and weekly for the
	// rest.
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

// TestMacJobRunsBothSuitesInOneRun: the Mac job holds the whole Go suite and
// then the race detector (b73cd3a merged the two jobs, because a Mac runner
// is the scarce resource). Two things keep that merge honest and neither was
// pinned: the race step must run even when `make test` failed, or a red test
// hides the race result and a rerun is needed to see it; and the job's
// timeout must cover both suites, or GitHub kills it before the second
// finishes.
func TestMacJobRunsBothSuitesInOneRun(t *testing.T) {
	j := readJob(t, "macos.yml", "macos")

	var race *step
	for i := range j.Steps {
		if hasCommand(j.Steps[i].Run, "make test-race") {
			race = &j.Steps[i]
			break
		}
	}
	if race == nil {
		t.Fatal("macos.yml job macos does not run make test-race")
	}
	// An absent `if:` does run after a failure, so the test asks for the
	// condition itself: what the condition may become (`false`, a branch, an
	// input) is what silently stops the second suite.
	if !strings.Contains(race.If, "!cancelled()") {
		t.Errorf("the race step's if: is %q, want it to carry !cancelled(): a failed `make test` would skip it, and one run would no longer show both", race.If)
	}

	// Each suite is `go test -timeout 30m` plus `make setup`; 60 minutes was
	// the two separate jobs' budget, and the merged job needs more.
	if j.TimeoutMinutes < 90 {
		t.Errorf("macos.yml job macos has timeout-minutes %d, want at least 90: the job runs the Go suite and then the race detector", j.TimeoutMinutes)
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

// checkedInCIAndPreflight fails unless CI's checks job and make preflight both
// run the make target.
func checkedInCIAndPreflight(t *testing.T, target string) {
	t.Helper()
	requireGate(t, "ci.yml", "checks", "make "+target, "make "+target)
	if !slices.Contains(prerequisites(t, "preflight"), target) {
		t.Errorf("make preflight does not run %s", target)
	}
}
