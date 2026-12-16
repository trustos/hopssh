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
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflow struct {
	On   map[string]any `yaml:"on"`
	Jobs map[string]job `yaml:"jobs"`
}

type job struct {
	Needs           any               `yaml:"needs"`
	If              string            `yaml:"if"`
	ContinueOnError any               `yaml:"continue-on-error"`
	RunsOn          any               `yaml:"runs-on"`
	Strategy        any               `yaml:"strategy"`
	TimeoutMinutes  int               `yaml:"timeout-minutes"`
	Outputs         map[string]string `yaml:"outputs"`
	Steps           []step            `yaml:"steps"`
}

type step struct {
	Name            string         `yaml:"name"`
	Run             string         `yaml:"run"`
	Uses            string         `yaml:"uses"`
	With            map[string]any `yaml:"with"`
	If              string         `yaml:"if"`
	ContinueOnError any            `yaml:"continue-on-error"`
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

// norm drops the spaces of a condition, so that the layout of YAML does not
// matter.
func norm(cond string) string {
	return strings.Join(strings.Fields(cond), "")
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
	requireGateIf(t, path, name, "", why, want...)
}

// requireGateIf is requireGate for a job whose if: is wantIf (a path gate, or
// a job for main only); "" is no if:.
func requireGateIf(t *testing.T, path, name, wantIf, why string, want ...string) {
	t.Helper()
	j := readJob(t, path, name)
	if norm(j.If) != norm(wantIf) {
		t.Errorf("%s job %q has if: %q, want %q: it would run when CI no longer runs %s", path, name, j.If, wantIf, why)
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

// Nothing is published from a commit CI did not pass. main is not protected, so
// the release checks CI's result on its commit itself; what can change since CI
// ran is a new advisory. Until 2026-12-02 the release ran the tests again
// instead, 27 minutes before anything was built. The builds that hold no key run
// beside the gate; the signing and the publishing jobs wait for it
// (promote_graph_test.go).
func TestServerReleaseRunsTheFullGate(t *testing.T) {
	requireNeeds(t, "release.yml", "docker", "frontend", "gate", "locate")
	requireSucceeded(t, "release.yml", "release", "sign", "gate")
	// The release tool finds this job by its display name (internal/release,
	// uploadJob). GitHub shows the key of a job that has no name:.
	if w, _ := readGraph(t, "release.yml"); w.Jobs["release"].Name != "" {
		t.Errorf("release.yml job release has name %q: the release tool looks for the job by \"release\", its display name", w.Jobs["release"].Name)
	}
	requireGate(t, "release.yml", "gate",
		"the release gate: CI's push run passed on this commit of main, the nightly passed within 24 hours, and no new advisory",
		"scripts/ci-passed.sh", "make vulncheck")
}

// Nothing of the desktop release is uploaded from a commit whose tests failed,
// nor from one whose crates have an advisory. Until 2026-12-02 the desktop
// release's only gate was its "preflight" job, which checks for signing secrets
// and runs no test: a tag whose tests failed still shipped installers, and
// /version offered them to the apps. publish-desktop and mark-latest need both
// checks; the signing and the Mac build, which hold keys, wait for the gate too
// (TestWritesAndSigningNeedTheGate), and the Mac build waits for the audit as well.
func TestDesktopReleaseRunsTheFullGate(t *testing.T) {
	requireSucceeded(t, "release-desktop.yml", "publish-desktop", "sign-desktop", "gate", "desktop-audit")
	requireSucceeded(t, "release-desktop.yml", "mark-latest", "gate")
	requireGate(t, "release-desktop.yml", "gate",
		"the server release's gate", "scripts/ci-passed.sh", "make vulncheck")
	// The audit checks the committed Cargo.lock, the one the builds use (--locked).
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
// as quietly as it came. Where it runs is in the layout of ci.yml (a pull
// request, or a push to main, which the release gate reads), macos.yml (by hand)
// and nightly.yml (each night): every test runs in one of them.
func TestCIRunsEveryKindOfTest(t *testing.T) {
	const (
		pr      = "${{ github.event_name == 'pull_request' }}"
		main    = "${{ github.event_name == 'push' }}"
		macGate = "${{ needs.changes.outputs.mac == 'true' }}"
		keys    = "${{ needs.changes.outputs.keys == 'true' }}"
		desk    = "${{ needs.changes.outputs.desktop == 'true' }}"
		lab     = "${{ needs.changes.outputs.netlab == 'true' }}"
	)
	for _, c := range []struct {
		file, job, if_ string
		want           []string
		why            string
	}{
		{"ci.yml", "vet", "", []string{"make vet", "make patch-check", "make sqlc-check", "make swagger-check", "make vulncheck"},
			"vet for every system, the patches, the generated database code, the API docs and the known vulnerabilities"},
		{"ci.yml", "frontend", "", []string{"npm test", "npm run check", "make build", "make build-linux GOARCH=arm64"},
			"the dashboard's tests and type check, and the binaries with it built in"},
		{"ci.yml", "test", "", []string{"ubuntu-latest", "make test SHARD=${{ matrix.shard }}"},
			"the Go tests on Linux, as a user, in seven shards"},
		{"ci.yml", "race", pr, []string{"ubuntu-latest", "make test-race-no-e2e"},
			"the race detector, without the end-to-end tests (they run on main and nightly)"},
		{"ci.yml", "root", pr, []string{"sudo", "make -s root-flags", "KernelTun", "./internal/client ./internal/api ./cmd/agent"},
			"the kernel-TUN test in its own namespace, and the named tests that only root takes"},
		{"ci.yml", "windows", pr, []string{"windows-latest", "core.autocrlf false", "-skip '^TestE2E_' ./...", "github.com/slackhq/nebula/udp", "-run '^TestE2E_LighthouseAnswers$' ./internal/client"},
			"the Windows-only paths, and one end-to-end over Windows' UDP"},
		{"ci.yml", "desktop", "", []string{"ubuntu-latest", "windows-latest", "npm run check", "npm run build", "cargo test"},
			"the desktop app's type check and its Rust tests on Linux and Windows, and on a Mac in desktop-mac (a pull request that changes the app) and nightly.yml's mac-race"},
		{"ci.yml", "netlab", lab, []string{"make netlab PART=${{ matrix.part }}", "-test.parallel 20"},
			"the paths between devices behind routers, parts 2 and 3, when a change can move a path"},
		{"ci.yml", "netlab-part1", main, []string{"make netlab PART=1"},
			"the lab's part 1 on main: the one-way LAN, TestIdle and the one-way direct path"},
		{"ci.yml", "darwin", macGate, []string{"macos-latest", "go test -mod=vendor -race", "github.com/slackhq/nebula/udp", "CGO_ENABLED=0 go test -mod=vendor -count=1 -run '^TestOSThreadHint' github.com/slackhq/nebula/udp", "make test-darwin PKGS='./internal/client ./internal/api ./internal/selfupdate ./internal/scdns'"},
			"the Nebula UDP and TUN code under the race detector, the QoS hint of the packet threads built without cgo (a CGO_ENABLED=0 build, such as a cross-compile, has it too), and the Mac tests of internal/client, internal/api, internal/selfupdate and internal/scdns, in one job (the account's Mac runners come one at a time), when a change touches what a Mac builds"},
		{"ci.yml", "darwin-keys", keys, []string{"macos-latest", "brew install minisign", "make test-darwin-keys"},
			"the release-keys tests on a Mac (its /bin/bash is 3.2, and they run the real minisign), in a job of their own: they were most of the darwin job's time"},
		{"ci.yml", "desktop-mac", desk, []string{"macos-latest", "npm run check", "cargo test"},
			"the desktop app's type check and its Rust tripwires on a Mac, when the app or what its tests read changes"},
		{"ci.yml", "race-main", main, []string{"ubuntu-latest", "make test-race PART=${{ matrix.part }}"},
			"the race detector, in full, on main"},
		{"ci.yml", "windows-main", main, []string{"windows-latest", "core.autocrlf false", "make -s test-flags PART=${{ matrix.part }}", "go test", "./..."},
			"the Windows suite in full, end-to-end tests included, on main"},
		{"ci.yml", "root-main", main, []string{"sudo", "KernelTun", "make -s test-flags PART=${{ matrix.part }}", "./internal/client ./internal/api ./cmd/agent"},
			"the root suite in full, and the kernel-TUN test, on main"},
		{"macos.yml", "macos", "", []string{"macos-latest", "make test", "make test-race"},
			"the whole Go suite on a Mac and the race detector there, by hand; nightly.yml runs both each night"},
		{"nightly.yml", "mac-test", "", []string{"macos-latest", "brew install minisign", "make test PART=${{ matrix.part }}"},
			"the whole Go suite on a Mac, in three parts"},
		{"nightly.yml", "mac-race", "", []string{"macos-latest", "make test-race"},
			"the race detector on a Mac, the whole of it"},
		{"nightly.yml", "race", "", []string{"ubuntu-latest", "make test-race PART=${{ matrix.part }}"},
			"the race detector with the end-to-end tests"},
		{"nightly.yml", "windows", "", []string{"windows-latest", "core.autocrlf false", "make -s test-flags PART=${{ matrix.part }}", "go test", "./..."},
			"the Windows suite with the end-to-end tests"},
		{"nightly.yml", "root", "", []string{"sudo", "KernelTun", "make -s test-flags PART=${{ matrix.part }}", "./internal/client ./internal/api ./cmd/agent"},
			"the root suite, and the kernel-TUN test"},
		{"nightly.yml", "netlab", "", []string{"make netlab PART=${{ matrix.part }}", "-test.parallel 20"},
			"the whole lab, parts 1 to 3"},
		{"nightly.yml", "upgrade", "", []string{"make setup", "HOP_E2E_OLD", "-run '^TestE2E_Upgrade$'", "--- PASS: TestE2E_Upgrade"},
			"the upgrade from the last release, which no other run has (it is skipped without HOP_E2E_OLD); its test builds from the vendored tree, so make setup runs first"},
		{"nightly.yml", "preflight", "", []string{"make patch-check vet sqlc-check swagger-check vulncheck"},
			"the vet checks of make preflight, against the newest advisories"},
	} {
		requireGateIf(t, c.file, c.job, c.if_, c.why, c.want...)
	}

	// The jobs that run the whole suite in parts run all of them.
	for _, c := range []struct {
		file, job string
		parts     []int
	}{
		{"ci.yml", "race-main", []int{1, 2, 3}}, {"ci.yml", "windows-main", []int{1, 2, 3}}, {"ci.yml", "root-main", []int{1, 2, 3}},
		{"nightly.yml", "mac-test", []int{1, 2, 3}}, {"nightly.yml", "race", []int{1, 2, 3}}, {"nightly.yml", "windows", []int{1, 2, 3}},
		{"nightly.yml", "root", []int{1, 2, 3}}, {"nightly.yml", "netlab", []int{1, 2, 3}},
	} {
		requireMatrix(t, c.file, c.job, "part", c.parts...)
	}
	requireMatrix(t, "ci.yml", "netlab", "part", 2, 3)
	var shards []int
	for _, sn := range shardNumbers(t) {
		n, _ := strconv.Atoi(sn)
		shards = append(shards, n)
	}
	requireMatrix(t, "ci.yml", "test", "shard", shards...)
	// The shard that holds the release-keys tests installs minisign; the
	// guard that the shard holds them is in shards_test.go.
	requireMatrixInclude(t, "ci.yml", "test", 5, "minisign")

	// The lab takes 20 minutes of machine time, so it runs for the changes
	// that can move a path, and the whole of it nightly.
	if _, ok := readWorkflow(t, "nightly.yml").On["schedule"]; !ok {
		t.Error("nightly.yml has no schedule: the suites that a pull request leaves out would no longer run each night")
	}
	if _, ok := readWorkflow(t, "nightly.yml").On["workflow_dispatch"]; !ok {
		t.Error("nightly.yml has no workflow_dispatch: a nightly run could not be started by hand, which the release gate allows")
	}
	// The Makefile holds the lab's target and its part lists.
	want := []string{"patches/*", "go.mod", "internal/client/*", "internal/netlab/*", "internal/nebulacfg/*",
		"internal/portmap/*", "internal/mesh/*", "internal/api/renew.go", "cmd/agent/*", "cmd/server/*",
		"scripts/netlab.sh", "Makefile", ".github/workflows/ci.yml"}
	gate := shellGlobs(t, "scripts/ci-changes.sh", "netlab_globs")
	for _, p := range want {
		if !slices.Contains(gate, p) {
			t.Errorf("the lab's gate (scripts/ci-changes.sh netlab_globs) does not have %q: a change there would not run the lab before the merge", p)
		}
	}
}

// requireMatrix fails unless the job's matrix key takes exactly the values want.
func requireMatrix(t *testing.T, file, name, key string, want ...int) {
	t.Helper()
	b, err := yaml.Marshal(readJob(t, file, name).Strategy)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Matrix map[string]any `yaml:"matrix"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatalf("%s job %q: strategy: %v", file, name, err)
	}
	vals, _ := s.Matrix[key].([]any)
	var got []int
	for _, v := range vals {
		if n, ok := v.(int); ok {
			got = append(got, n)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s job %q runs %s %v, want %v: the tests of a value left out would run nowhere", file, name, key, got, want)
	}
}

// requireMatrixInclude fails unless the job's matrix entry with the given
// shard/part number has the key set (a matrix include).
func requireMatrixInclude(t *testing.T, file, name string, value int, key string) {
	t.Helper()
	j := readJob(t, file, name)
	b, err := yaml.Marshal(j.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Matrix struct {
			Include []map[string]any `yaml:"include"`
		} `yaml:"matrix"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatalf("%s job %q: strategy: %v", file, name, err)
	}
	for _, inc := range s.Matrix.Include {
		if _, ok := inc[key]; ok && fmt.Sprint(inc["shard"]) == fmt.Sprint(value) {
			return
		}
	}
	t.Errorf("%s job %q has no matrix entry with %s set for %d", file, name, key, value)
}

// TestPRGateNeedsEveryPRJob: the repository requires one check, pr-gate, so it
// has to need every job a pull request runs, and fail on any that failed or
// was cancelled. A job that runs for main only is not one of them.
func TestPRGateNeedsEveryPRJob(t *testing.T) {
	w := readWorkflow(t, "ci.yml")
	gate, ok := w.Jobs["pr-gate"]
	if !ok {
		t.Fatal("ci.yml has no pr-gate job")
	}
	if norm(gate.If) != "${{always()}}" {
		t.Errorf("pr-gate has if: %q, want always(): a skipped gate passes a pull request nothing checked", gate.If)
	}
	var needs []string
	switch v := gate.Needs.(type) {
	case []any:
		for _, n := range v {
			if s, ok := n.(string); ok {
				needs = append(needs, s)
			}
		}
	case string:
		needs = []string{v}
	}
	for name, j := range w.Jobs {
		if name == "pr-gate" {
			continue
		}
		cond := norm(j.If)
		mainOnly := strings.Contains(cond, "github.event_name=='push'") && !strings.Contains(cond, "pull_request")
		switch {
		case mainOnly && slices.Contains(needs, name):
			t.Errorf("pr-gate needs %s, which runs for main only", name)
		case !mainOnly && !slices.Contains(needs, name):
			t.Errorf("ci.yml job %s runs on a pull request, and pr-gate does not need it: a failure there would pass", name)
		}
	}
	var script string
	for _, st := range gate.Steps {
		script += st.Run
	}
	if !strings.Contains(script, `.value.result != "success" and .value.result != "skipped"`) || !strings.Contains(script, "exit 1") {
		t.Error("pr-gate does not fail on a job that failed or was cancelled")
	}
}

// TestDesktopAuditRunsOnLinux: the audit of the Rust crates is the same on every
// system, so it is one step of the Linux desktop job. Its cargo-audit is the
// release binary of rustsec, the version the Makefile pins, installed by a step
// before the audit that checks the archive's SHA-256: cargo install builds it
// from source, about two minutes of every run. It is not on the Mac or on
// Windows.
func TestDesktopAuditRunsOnLinux(t *testing.T) {
	audit := func(file, job string) int {
		for i, st := range readJob(t, file, job).Steps {
			if hasCommand(st.Run, "make -C ../.. desktop-audit") {
				return i
			}
		}
		return -1
	}
	steps := readJob(t, "ci.yml", "desktop").Steps
	at := audit("ci.yml", "desktop")
	if at < 0 {
		t.Fatal("ci.yml job desktop does not run make desktop-audit")
	}
	if !strings.Contains(steps[at].If, "matrix.os == 'ubuntu-latest'") {
		t.Errorf("the audit runs with if: %q: it must be the Linux job's only", steps[at].If)
	}
	if audit("macos.yml", "macos") >= 0 || audit("ci.yml", "desktop-mac") >= 0 {
		t.Error("the desktop audit runs on a Mac: it is one step, on Linux")
	}

	ver := makeVar(t, "CARGO_AUDIT_VERSION")
	archive := "cargo-audit-x86_64-unknown-linux-gnu-v" + ver + ".tgz"
	install := -1
	for i, st := range steps {
		if strings.Contains(st.Run, archive) && strings.Contains(st.Run, "rustsec/rustsec/releases/download/cargo-audit/v"+ver) {
			install = i
			if !strings.Contains(st.Run, "sha256sum -c") {
				t.Errorf("the step that installs cargo-audit does not check the archive's SHA-256: %q", st.Run)
			}
			if !regexp.MustCompile(`[0-9a-f]{64}  ` + regexp.QuoteMeta(archive)).MatchString(st.Run) {
				t.Errorf("the step that installs cargo-audit has no SHA-256 of %s to check it against", archive)
			}
		}
	}
	switch {
	case install < 0:
		t.Errorf("ci.yml job desktop does not install cargo-audit %s from the rustsec release: cargo install builds it from source", ver)
	case install > at:
		t.Errorf("the step that installs cargo-audit (%d) runs after the audit (%d)", install, at)
	}
	// The audit runs after a failed test (!cancelled()), so the tool must too:
	// without it the audit builds cargo-audit from source, the cost this avoids.
	if install >= 0 && !strings.Contains(steps[install].If, "!cancelled()") {
		t.Errorf("the step that installs cargo-audit runs only if the tests passed (if: %q), and the audit after a failed test then builds it from source", steps[install].If)
	}
	for name, j := range readWorkflow(t, "ci.yml").Jobs {
		for _, st := range j.Steps {
			if strings.Contains(st.Run, "cargo install") {
				t.Errorf("ci.yml job %s runs cargo install: the audit's tool is the release binary, not built from source here", name)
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

// TestDesktopMacTestsRunEachNight: every step of desktop-mac (ci.yml) runs in a
// macOS job of nightly.yml too. A pull request runs desktop-mac only when it
// changes the desktop app, and a push starts no Mac job of ci.yml, so the
// nightly is the one run of the app's Mac tests that reaches main, and the
// release gate reads it. The steps must match: a change to one of them has to
// change the other.
func TestDesktopMacTestsRunEachNight(t *testing.T) {
	var steps []string
	for _, st := range readJob(t, "ci.yml", "desktop-mac").Steps {
		if run := strings.TrimSpace(st.Run); run != "" {
			steps = append(steps, run)
		}
	}
	if len(steps) == 0 {
		t.Fatal("ci.yml job desktop-mac runs no step")
	}
	ran := map[string]bool{}
	for _, j := range readWorkflow(t, "nightly.yml").Jobs {
		if !onMacRunner(t, j) {
			continue
		}
		for _, st := range j.Steps {
			ran[strings.TrimSpace(st.Run)] = true
		}
	}
	for _, run := range steps {
		if !ran[run] {
			t.Errorf("ci.yml job desktop-mac runs %q, and no macOS job of nightly.yml does: the desktop app's Mac tests would run only on a pull request that changes the app", run)
		}
	}
}

// TestPushTestsTheGoReleasesBuildWith: the push run of ci.yml is the one the
// release gate reads. A pull request pins the patch CI ran with, to save the
// download; a push takes the newest 1.26 patch, so its tests see the newest
// patch. Every setup-go step of ci.yml and macos.yml follows that. The releases
// pin one patch instead (TestPromotedToolchainIsPinned).
func TestPushTestsTheGoReleasesBuildWith(t *testing.T) {
	for _, file := range []string{"ci.yml", "macos.yml"} {
		for name, j := range readWorkflow(t, file).Jobs {
			for _, st := range j.Steps {
				if !strings.HasPrefix(st.Uses, "actions/setup-go") {
					continue
				}
				v, latest := fmt.Sprint(st.With["go-version"]), fmt.Sprint(st.With["check-latest"])
				if strings.Contains(v, "1.26.12") && !strings.Contains(v, "pull_request") {
					t.Errorf("%s job %q pins 1.26.12 on every run: only a pull request may pin it, a push must test the newest patch the releases build with", file, name)
				}
				if !strings.Contains(latest, "pull_request") && latest != "true" {
					t.Errorf("%s job %q has check-latest %q: a push must take the newest 1.26 patch, as release.yml does", file, name, latest)
				}
			}
		}
	}
}

// TestPromotedToolchainIsPinned: a promotion ships the binaries that build-main.yml
// built at the push, and the tag's gate runs govulncheck with the toolchain of
// its own run. Both take one exact 1.26 patch, so the check is of the toolchain
// that ships, and a newer patch is a commit. The Dockerfile's Go base image
// names the same patch, as the server image is built from the same toolchain.
func TestPromotedToolchainIsPinned(t *testing.T) {
	patch := regexp.MustCompile(`^1\.26\.\d+$`)
	versions := map[string]bool{}
	for _, file := range []string{"build-main.yml", "release.yml", "release-desktop.yml"} {
		for name, j := range readWorkflow(t, file).Jobs {
			for _, st := range j.Steps {
				if !strings.HasPrefix(st.Uses, "actions/setup-go") {
					continue
				}
				v := fmt.Sprint(st.With["go-version"])
				if !patch.MatchString(v) {
					t.Errorf("%s job %q sets up Go %q: pin one exact 1.26 patch", file, name, v)
				}
				if latest := fmt.Sprint(st.With["check-latest"]); latest == "true" {
					t.Errorf("%s job %q takes the newest patch (check-latest): a promotion must not change toolchain", file, name)
				}
				versions[v] = true
			}
		}
	}
	if len(versions) != 1 {
		t.Fatalf("the release workflows set up Go %v: one patch for all of them", slices.Sorted(maps.Keys(versions)))
	}
	pinned := slices.Sorted(maps.Keys(versions))[0]
	dockerfile, err := os.ReadFile(filepath.Join(repoRoot(t), "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), "golang:"+pinned+"-bookworm") {
		t.Errorf("the Dockerfile's Go base image is not golang:%s-bookworm: the image would be built with another toolchain", pinned)
	}
}

// checkedInCIAndPreflight fails unless CI's vet job and make preflight both
// run the make target.
func checkedInCIAndPreflight(t *testing.T, target string) {
	t.Helper()
	requireGate(t, "ci.yml", "vet", "make "+target, "make "+target)
	if !slices.Contains(prerequisites(t, "preflight"), target) {
		t.Errorf("make preflight does not run %s", target)
	}
}

// TestMacPRTestsRunInTheMacJobs: every test of MAC_PR_TESTS runs in a Mac job of
// the pull request. Each job that runs make test-darwin names its packages
// (PKGS=), and the package of each listed test must be one of them: a test in
// a package no job names would not run on a Mac before the merge.
func TestMacPRTestsRunInTheMacJobs(t *testing.T) {
	covered := map[string]bool{}
	jobs := 0
	pkgs := regexp.MustCompile(`make test-darwin PKGS=(?:'([^']*)'|(\S+))`)
	for name, j := range readWorkflow(t, "ci.yml").Jobs {
		for _, st := range j.Steps {
			m := pkgs.FindStringSubmatch(st.Run)
			if m == nil {
				continue
			}
			jobs++
			if !strings.Contains(fmt.Sprint(j.RunsOn), "macos") {
				t.Errorf("ci.yml job %s runs the Mac tests on %v", name, j.RunsOn)
			}
			list := m[1] + m[2]
			for _, p := range strings.Fields(list) {
				covered[strings.TrimPrefix(p, "./")] = true
			}
		}
	}
	if jobs == 0 {
		t.Fatal("no ci.yml job runs make test-darwin")
	}
	for name, file := range testFuncs(t, "", testDirs...) {
		if !slices.Contains(strings.Split(makeVar(t, "MAC_PR_TESTS"), "|"), name) {
			continue
		}
		if dir := filepath.ToSlash(filepath.Dir(file)); !covered[dir] {
			t.Errorf("%s (%s) is in MAC_PR_TESTS, and no Mac job of the pull request tests %s", name, file, dir)
		}
	}
}

// TestPROnlyJobsFitTheRunnerCap: the account runs 20 jobs at once, and a pull
// request's jobs that run at the same time must fit: each job of ci.yml that
// runs on a pull request, with its matrix, is one. This test counts the Linux
// and Windows jobs against those 20, and the Mac jobs against their own five
// (TestMacJobsAreFew). That is an assumption, not a measurement: that the macOS
// jobs take no slot of the 20. GitHub's limits page does not say
// (docs/wiki/open-questions.md). If they do, the most a pull request starts is
// 20 (the 17 Linux and Windows jobs, and the three Mac jobs of ci.yml, which a
// change to ci.yml and to the release-keys files starts together): the cap
// itself, so none waits. The changes job (seconds) and pr-gate (last, needs them
// all) are not counted. A job that waits for a runner waits for a whole job's
// time, and that is the path of the pull request.
func TestPROnlyJobsFitTheRunnerCap(t *testing.T) {
	const cap = 20
	runners := 0
	for name, j := range readWorkflow(t, "ci.yml").Jobs {
		cond := norm(j.If)
		if strings.Contains(cond, "github.event_name=='push'") && !strings.Contains(cond, "pull_request") {
			continue // main only
		}
		if name == "changes" || name == "pr-gate" || onMacRunner(t, j) {
			continue
		}
		n := matrixSize(t, readJob(t, "ci.yml", name))
		runners += n
	}
	if runners > cap {
		t.Errorf("a pull request runs %d Linux and Windows jobs at once, the account runs %d: a job waits for a runner, and the pull request waits with it", runners, cap)
	}
}

// TestEveryGateIsWired: a job whose if: reads a gate (needs.changes.outputs.X)
// runs only when the changes job outputs X from the step that scripts/ci-changes.sh
// runs, and the script computes X for a pull request. A gate missing from either
// is never true there, so its job never runs.
func TestEveryGateIsWired(t *testing.T) {
	w := readWorkflow(t, "ci.yml")
	changes, ok := w.Jobs["changes"]
	if !ok {
		t.Fatal("ci.yml has no changes job")
	}
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "ci-changes.sh"))
	if err != nil {
		t.Fatal(err)
	}
	gate := regexp.MustCompile(`needs\.changes\.outputs\.(\w+)`)
	for name, j := range w.Jobs {
		for _, m := range gate.FindAllStringSubmatch(j.If, -1) {
			want := "${{ steps.gates.outputs." + m[1] + " }}"
			if changes.Outputs[m[1]] != want {
				t.Errorf("ci.yml job %s reads the gate %s, and the changes job's output %s is %q, want %q", name, m[1], m[1], changes.Outputs[m[1]], want)
			}
			// The push branch prints literals (echo "keys=false"); only the line
			// that computes the gate from the pull request's files makes it true,
			// so that is the line the check looks for.
			if !strings.Contains(string(script), `echo "`+m[1]+`=$(flag `) {
				t.Errorf("ci.yml job %s reads the gate %s, and scripts/ci-changes.sh does not compute %s from the pull request's files (no line echo \"%s=$(flag ...)\"): the gate is never true on a pull request", name, m[1], m[1], m[1])
			}
		}
	}
}

// TestMinisignIsInstalledWhereTheKeysRun: the release-keys tests need minisign,
// and the job that runs them on a Mac installs it (darwin-keys). The darwin
// gate's other Mac jobs run no test that uses it, so they install none: brew
// would run on every Mac job of a pull request for nothing.
func TestMinisignIsInstalledWhereTheKeysRun(t *testing.T) {
	for _, job := range []string{"darwin"} {
		for _, st := range readJob(t, "ci.yml", job).Steps {
			if strings.Contains(st.Run, "minisign") {
				t.Errorf("ci.yml job %s runs minisign, and no release-keys test is in it: %q", job, st.Run)
			}
		}
	}
}

// matrixSize is the number of jobs a job's matrix makes: the product of its
// lists (include adds to them, and a job with no matrix is one job).
func matrixSize(t *testing.T, j job) int {
	t.Helper()
	b, err := yaml.Marshal(j.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Matrix map[string]any `yaml:"matrix"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	n := 1
	for k, v := range s.Matrix {
		if list, ok := v.([]any); ok && k != "include" && k != "exclude" {
			n *= len(list)
		}
	}
	return n
}
