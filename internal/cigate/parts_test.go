package cigate

import (
	"go/build"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Since 2026-12-02 CI runs the Go tests, the race detector, the root run,
// Windows and the network lab in three parts, each on its own machine: on one
// machine the Go tests took 13 minutes and the lab 20, most of it waiting.
// What a part leaves out, no other part may: the parts are a list of names,
// a second list without the first, and everything else (Makefile,
// part-flags).

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// makeOut runs make in the repository and returns what it printed.
func makeOut(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("reads make's output: CI runs this on Linux and macOS")
	}
	cmd := exec.Command("make", append([]string{"-s", "-C", repoRoot(t)}, args...)...)
	cmd.Env = ownMakeEnv()
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// ownMakeEnv is the environment without the flags of a make that runs these
// tests: CI runs them under `make test SHARD=N`, and a make started here would
// take SHARD=N from MAKEFLAGS and print that shard's flags, whatever it is asked.
func ownMakeEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES", "SHARD", "PART":
			continue
		}
		env = append(env, kv)
	}
	return env
}

// makeVar returns the value of a variable set in the Makefile, with = or with
// ?= (a default that the environment may override).
func makeVar(t *testing.T, name string) string {
	t.Helper()
	for _, l := range makefile(t) {
		if v, ok := strings.CutPrefix(l, name+" = "); ok {
			return v
		}
		if v, ok := strings.CutPrefix(l, name+" ?= "); ok {
			return v
		}
	}
	t.Fatalf("Makefile does not set %s", name)
	return ""
}

// requireAllParts fails unless the job runs once for each part, 1 to 3.
func requireAllParts(t *testing.T, file, name string) {
	t.Helper()
	requireMatrix(t, file, name, "part", 1, 2, 3)
}

// testNames returns the names of the top-level tests in the _test.go files
// under dirs.
func testNames(t *testing.T, dirs ...string) map[string]bool {
	t.Helper()
	re := regexp.MustCompile(`(?m)^func (Test\w*)\(t \*testing\.T\)`)
	names := map[string]bool{}
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(repoRoot(t), d), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				names[m[1]] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// The three parts of each suite are the whole suite: the flags each part
// gets, and nothing else; a name in both lists, or one no test has (a rename),
// only moves time from one part to another, but says the lists are stale.
func TestPartsAreTheWholeSuite(t *testing.T) {
	for _, c := range []struct {
		lists  [2]string // the Makefile's variables
		prefix string    // of the flags
		dirs   []string  // where the tests are
		flags  func(part string) (string, error)
	}{
		{[2]string{"TEST_PART1", "TEST_PART2"}, "-", []string{"cmd", "internal"}, func(part string) (string, error) {
			return makeOut(t, "test-flags", "PART="+part)
		}},
		{[2]string{"NETLAB_PART1", "NETLAB_PART2"}, "-test.", []string{"internal/netlab"}, func(part string) (string, error) {
			out, err := makeOut(t, "-n", "netlab", "PART="+part)
			if err != nil {
				return out, err
			}
			if part == "" {
				return strings.TrimSpace(strings.TrimPrefix(out, "scripts/netlab.sh")), err
			}
			// The flags are quoted for the shell here, and -test.v first.
			out = strings.ReplaceAll(out, "'", "")
			rest, ok := strings.CutPrefix(out, "scripts/netlab.sh -test.v ")
			if !ok {
				t.Errorf("make netlab PART=%s runs %q: want scripts/netlab.sh -test.v and the part's flags", part, out)
			}
			return rest, err
		}},
	} {
		a, b := makeVar(t, c.lists[0]), makeVar(t, c.lists[1])
		p := c.prefix
		want := map[string]string{
			"":  "",
			"1": p + "run ^(" + a + ")$",
			"2": p + "run ^(" + b + ")$ " + p + "skip ^(" + a + ")$",
			"3": p + "skip ^(" + a + "|" + b + ")$",
		}
		for _, part := range []string{"", "1", "2", "3"} {
			got, err := c.flags(part)
			if err != nil {
				t.Fatalf("make, PART=%q: %v\n%s", part, err, got)
			}
			if got != want[part] {
				t.Errorf("%s, PART=%q: flags %q, want %q", c.lists[0], part, got, want[part])
			}
		}
		for _, part := range []string{"0", "4", "x"} {
			if out, err := c.flags(part); err == nil {
				t.Errorf("%s, PART=%s: make passed (%q): a part that does not exist must stop CI", c.lists[0], part, out)
			}
		}

		names := testNames(t, c.dirs...)
		seen := map[string]string{}
		for _, list := range c.lists {
			for _, n := range strings.Split(makeVar(t, list), "|") {
				if !names[n] {
					t.Errorf("%s names %q, which is no test in %v", list, n, c.dirs)
				}
				if seen[n] != "" {
					t.Errorf("%q is in %s and %s", n, seen[n], list)
				}
				seen[n] = list
			}
		}
	}
}

// ghPathMatches reports whether a path filter of a workflow (*, ** and
// literal text) takes path.
func ghPathMatches(pattern, path string) bool {
	var re strings.Builder
	re.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			re.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "**"):
			re.WriteString(".*")
			i++
		case pattern[i] == '*':
			re.WriteString("[^/]*")
		default:
			re.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(path)
}

func TestGHPathMatches(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"**/*_darwin*.go", "a_darwin.go", true},
		{"**/*_darwin*.go", "internal/client/dns_darwin_test.go", true},
		{"**/*_darwin*.go", "internal/client/dns_linux.go", false},
		{"patches/darwin-*", "patches/darwin-udp.patch", true},
		{"patches/darwin-*", "patches/sub/darwin-udp.patch", false},
		{"clients/desktop/**", "clients/desktop/src-tauri/src/lib.rs", true},
		{"go.mod", "go.sum", false},
	} {
		if got := ghPathMatches(c.pattern, c.path); got != c.want {
			t.Errorf("%q takes %q: %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

// onMacRunner reports whether a job runs on a Mac runner.
func onMacRunner(t *testing.T, j job) bool {
	t.Helper()
	on, err := yaml.Marshal(j.RunsOn)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(on), "macos")
}

// macRunners is the number of Mac jobs a workflow file starts at once: a job
// with a matrix starts one for each of its values.
func macRunners(t *testing.T, file string) int {
	t.Helper()
	n := 0
	for _, j := range readWorkflow(t, file).Jobs {
		if onMacRunner(t, j) {
			n += matrixSize(t, j)
		}
	}
	return n
}

// TestMacJobsAreFew: GitHub's Mac runners are short, each job waits for one of
// its own, and a release or a pull request waits for all of those it needs. On
// 2026-12-09 the race detector, then a job of its own, got no runner twice and a
// release waited 45 minutes; the suite runs in one job since. A pull request
// starts at most three Mac jobs (the darwin gate, the release-keys job and the
// desktop app), a push to main one (the Mac job of build-main.yml, which builds
// each push: ci.yml starts none on a push, TestPushStartsNoMacJob), the nightly
// four: the account runs five at once. macos.yml runs by hand, so it adds to
// none of them.
func TestMacJobsAreFew(t *testing.T) {
	macJobs := func(file string) []string {
		var mac []string
		for name, j := range readWorkflow(t, file).Jobs {
			if onMacRunner(t, j) {
				mac = append(mac, name)
			}
		}
		slices.Sort(mac)
		return mac
	}
	if got, want := macJobs("ci.yml"), []string{"darwin", "darwin-keys", "desktop-mac"}; !slices.Equal(got, want) {
		t.Errorf("ci.yml runs %v on Mac runners, want %v: a pull request starts these three at most", got, want)
	}
	if got, want := macJobs("macos.yml"), []string{"macos"}; !slices.Equal(got, want) {
		t.Errorf("macos.yml runs %v on Mac runners, want %v", got, want)
	}
	if got, want := macJobs("build-main.yml"), []string{"build-mac"}; !slices.Equal(got, want) {
		t.Errorf("build-main.yml runs %v on Mac runners, want %v: a push to main starts that one", got, want)
	}
	if n := macRunners(t, "ci.yml"); n > 3 {
		t.Errorf("ci.yml starts %d Mac jobs on a pull request, want at most 3: the account's Mac runners come one at a time, and each job waits for its own", n)
	}
	if n := macRunners(t, "build-main.yml"); n != 1 {
		t.Errorf("build-main.yml starts %d Mac jobs on a push to main, want 1: the build of main is the only Mac runner a push starts (ci.yml starts none on a push)", n)
	}
	if n := macRunners(t, "macos.yml"); n > 5 {
		t.Errorf("macos.yml starts %d Mac jobs at once (by hand): the account runs five at once", n)
	}
	if n := macRunners(t, "nightly.yml"); n > 4 {
		t.Errorf("nightly.yml starts %d Mac jobs at once: the account runs five at once, and a nightly must leave one free", n)
	}
}

// The darwin gate runs on a pull request only when the pull request changes
// code that only a Mac builds, so a file whose build constraint takes darwin and
// not linux, missing from the gate's globs (scripts/ci-changes.sh), would reach
// main with no Mac test before the merge. TestCIChangesFollowTheFiles checks
// the gate with git; this one checks the Mac-only files.
func TestMacJobsRunForMacOnlyCode(t *testing.T) {
	// macos.yml runs by hand only. A push or a pull request does not wait for a
	// Mac runner for it: nightly.yml runs the whole suite each night and the
	// release gate reads that nightly; a pull request's Mac tests are the darwin
	// gate in ci.yml.
	on := readWorkflow(t, "macos.yml").On
	if _, ok := on["workflow_dispatch"]; !ok {
		t.Error("macos.yml has no workflow_dispatch: by hand is its run")
	}
	for _, trigger := range []string{"push", "pull_request"} {
		if _, ok := on[trigger]; ok {
			t.Errorf("macos.yml runs on %s: the Mac suite runs by hand and nightly, not for each one", trigger)
		}
	}
	for _, c := range []struct{ job, gate string }{{"darwin", "mac"}, {"darwin-keys", "keys"}} {
		if j := readJob(t, "ci.yml", c.job); !strings.Contains(j.If, "needs.changes.outputs."+c.gate) {
			t.Errorf("ci.yml job %s has if: %q: it does not run on the %s gate", c.job, j.If, c.gate)
		}
	}

	// The desktop app and its key are the desktop job's (desktop_globs): no Mac
	// test of a pull request reads the key. The darwin gate takes the Makefile,
	// which holds the Mac and lab lists.
	gate := shellGlobs(t, "scripts/ci-changes.sh", "mac_globs")
	for _, p := range []string{"patches/darwin-*", "patches/read-loop.patch", "Makefile", "go.mod", "go.sum", ".github/workflows/ci.yml"} {
		if !slices.Contains(gate, p) {
			t.Errorf("the darwin gate's globs (scripts/ci-changes.sh mac_globs) do not have %q", p)
		}
	}

	darwin, linux := build.Default, build.Default
	darwin.GOOS, darwin.GOARCH, darwin.CgoEnabled = "darwin", "arm64", true
	linux.GOOS, linux.GOARCH, linux.CgoEnabled = "linux", "amd64", true
	root := repoRoot(t)
	var macOnly []string
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			switch e.Name() {
			case "vendor", "node_modules", ".git", "target", ".claude":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		dir, name := filepath.Split(p)
		onMac, err := darwin.MatchFile(dir, name)
		if err != nil {
			return err
		}
		onLinux, err := linux.MatchFile(dir, name)
		if err != nil {
			return err
		}
		if onMac && !onLinux {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			macOnly = append(macOnly, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(macOnly, "internal/client/dns_darwin.go") {
		t.Fatalf("the files only a Mac builds, %v, do not have internal/client/dns_darwin.go: the walk missed it", macOnly)
	}
	for _, f := range macOnly {
		if !slices.ContainsFunc(gate, func(g string) bool { return shGlobMatches(g, f) }) {
			t.Errorf("%s builds only on a Mac, and the darwin gate's globs do not take it: a change to it would not run the Mac tests before the merge", f)
		}
	}
}

// macOnlyTests are the test files that run something only on a Mac though
// they build everywhere (they ask runtime.GOOS), with the files whose code
// that part tests. nil: the file only relaxes a check on a Mac.
var macOnlyTests = map[string][]string{
	"internal/client/parallel_install_test.go": {"internal/client/local_api.go"},
	"internal/client/uninstall_test.go":        {"internal/client/uninstall.go"},
	// The darwin branch of install.sh, and "| sh" (Ubuntu's dash has no
	// pipefail), run only on a Mac.
	"internal/api/install_script_run_test.go": {"internal/api/distribution.go", "scripts/install.sh"},
	// The re-sign of the installed binary after an update runs codesign,
	// which is macOS-only.
	"internal/selfupdate/resign_test.go": {"internal/selfupdate/selfupdate.go"},
	"cmd/agent/e2e_test.go":              nil,
}

// rustReads returns the files outside clients/desktop that the desktop app's
// tests read, relative to the repository: paths built from
// env!("CARGO_MANIFEST_DIR") with concat! or .join.
func rustReads(t *testing.T, root string) []string {
	t.Helper()
	const manifest = "clients/desktop/src-tauri"
	var (
		env    = `env!("CARGO_MANIFEST_DIR")`
		concat = regexp.MustCompile(`^\s*,\s*"([^"]*)"`)
		join   = regexp.MustCompile(`^\s*\)?\s*\.join\(\s*"([^"]*)"\s*\)`)
		out    []string
	)
	files, err := filepath.Glob(filepath.Join(root, manifest, "src", "*.rs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for i := strings.Index(src, env); i >= 0; i = next(src, env, i) {
			rest := src[i+len(env):]
			segs := []string{manifest}
			if m := concat.FindStringSubmatch(rest); m != nil {
				segs = append(segs, m[1])
			}
			for m := join.FindStringSubmatchIndex(rest); m != nil; m = join.FindStringSubmatchIndex(rest) {
				segs = append(segs, rest[m[2]:m[3]])
				rest = rest[m[1]:]
			}
			if p := path.Join(segs...); !strings.HasPrefix(p, "clients/desktop/") {
				out = append(out, p)
			}
		}
	}
	return out
}

func next(s, sub string, i int) int {
	j := strings.Index(s[i+1:], sub)
	if j < 0 {
		return -1
	}
	return i + 1 + j
}

// What only a Mac tests, though it builds everywhere, also runs the Mac jobs
// on a pull request: the files the desktop app's tests read outside the app
// (the desktop gate) and what the Go tests that ask for darwin test (the darwin
// gate). Found by the review of 2026-12-02: a change to local_api.go, which an
// app test reads, or to the darwin branch of install.sh was green on the pull
// request and red on main.
func TestMacJobsRunForWhatOnlyAMacTests(t *testing.T) {
	root := repoRoot(t)
	mac := shellGlobs(t, "scripts/ci-changes.sh", "mac_globs")
	desktop := shellGlobs(t, "scripts/ci-changes.sh", "desktop_globs")
	matches := func(globs []string, f string) bool {
		return slices.ContainsFunc(globs, func(g string) bool { return shGlobMatches(g, f) })
	}

	reads := rustReads(t, root)
	for _, f := range []string{"internal/api/distribution.go", "internal/client/local_api.go"} {
		if !slices.Contains(reads, f) {
			t.Fatalf("the desktop app's tests read %v outside the app, without %s: the search missed a read", reads, f)
		}
	}
	for _, f := range reads {
		if !matches(desktop, f) {
			t.Errorf("%s is not in the desktop gate's globs (scripts/ci-changes.sh desktop_globs), and the desktop app's tests, which run only on a Mac, read it: a change to it would be tested on a Mac only after the merge", f)
		}
	}

	asks := regexp.MustCompile(`runtime\.GOOS\s*[!=]=\s*"darwin"`)
	found := map[string]bool{}
	for _, d := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, "_test.go") || strings.Contains(p, "internal/cigate") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if asks.Match(b) {
				rel, err := filepath.Rel(root, p)
				if err != nil {
					return err
				}
				found[filepath.ToSlash(rel)] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for f := range found {
		files, ok := macOnlyTests[f]
		if !ok {
			t.Errorf("%s asks whether it runs on darwin: say in macOnlyTests what it tests only there, and put that in the darwin gate's globs", f)
			continue
		}
		if files != nil && !matches(mac, f) {
			t.Errorf("%s is not in the darwin gate's globs, and it tests something only on a Mac", f)
		}
		for _, g := range files {
			if !matches(mac, g) {
				t.Errorf("%s is not in the darwin gate's globs, and %s tests it only on a Mac: a change to it would be tested on a Mac only after the merge", g, f)
			}
		}
	}
	for f := range macOnlyTests {
		if !found[f] {
			t.Errorf("macOnlyTests has %s, which no longer asks for darwin", f)
		}
	}

	for _, f := range append(slices.Clone(reads), "internal/client/local_api.go") {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// make release tags only a commit CI passed, and runs no test of its own
// (decided 2026-12-03). CI on main runs all of make preflight, on Linux,
// Windows and a Mac, with the Go the releases are built with; on the laptop
// it took about 30 minutes, with the laptop's Go.
func TestReleaseNeedsCI(t *testing.T) {
	// make release has no prerequisite: scripts/release waits for CI on
	// origin/main itself. ci-passed stays, for the commit HEAD checked by hand.
	if pre := prerequisites(t, "release"); len(pre) != 0 {
		t.Errorf("make release depends on %v, want nothing: scripts/release waits for CI on origin/main", pre)
	}
	if r := recipe(t, "release"); len(r) != 1 || !strings.Contains(r[0], "./scripts/release") || !strings.Contains(r[0], "-bump=$(BUMP)") || !strings.Contains(r[0], "-deploy=$(DEPLOY)") {
		t.Errorf("make release runs %q, want go run ./scripts/release with -bump and -deploy", r)
	}
	if r := recipe(t, "ci-passed"); len(r) != 1 || !strings.Contains(r[0], "scripts/ci-passed.sh") || !strings.Contains(r[0], "git rev-parse HEAD") {
		t.Errorf("make ci-passed runs %q, want scripts/ci-passed.sh on HEAD", r)
	}
}

// fakeGH stands in for gh api: it prints the runs in $CIGATE_RUNS/<workflow>,
// or fails when there is no such file. It refuses a query for any other
// workflow (a gate that read macos.yml would fail the test).
const fakeGH = `#!/bin/sh
case "$2" in
*/workflows/ci.yml/*) f=ci.yml; case "$2" in *head_sha=abc123*branch=main*) ;; *) echo "wrong query: $2" >&2; exit 9;; esac;;
*/workflows/nightly.yml/*) f=nightly.yml; case "$2" in *branch=main*) ;; *) echo "wrong query: $2" >&2; exit 9;; esac;;
*) echo "unexpected: $*" >&2; exit 9;;
esac
cat "$CIGATE_RUNS/$f" 2>/dev/null || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
`

// TestCIPassed: a release needs ci.yml's push run on the commit to have passed,
// and the nightly's newest run on main to have passed within the last 24 hours.
func TestCIPassed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in gh is a shell script: CI runs this on Linux and macOS")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI must run this, and it needs jq")
		}
		t.Skip("no jq")
	}
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	run := func(event, status, conclusion, when string) string {
		return `{"event":"` + event + `","status":"` + status + `","conclusion":"` + conclusion +
			`","created_at":"` + when + `","updated_at":"` + when + `","html_url":"https://example.invalid/` + when + `"}`
	}
	recent := at(-time.Hour)
	ok := run("push", "completed", "success", at(-3*time.Hour))
	nightly := run("schedule", "completed", "success", recent)
	// A reply that is not the runs API's JSON (a proxy's page): written as is.
	const notJSON = "<html>"
	for _, c := range []struct {
		name    string
		ci      []string // nil: the workflow does not exist
		nightly []string
		pass    bool
		says    []string
	}{
		{"both passed", []string{ok}, []string{nightly}, true, []string{"ci.yml: passed", "nightly.yml: passed"}},
		{"ci failed", []string{run("push", "completed", "failure", at(-2*time.Hour))}, []string{nightly}, false, []string{"ci.yml: failure"}},
		{"ci still running", []string{run("push", "in_progress", "", at(-time.Minute))}, []string{nightly}, false, []string{"ci.yml: still running"}},
		{"no push run on the commit", []string{}, []string{nightly}, false, []string{"ci.yml: no push run on main"}},
		{"only a pull request's run", []string{run("pull_request", "completed", "success", at(-time.Hour))}, []string{nightly}, false, []string{"ci.yml: no push run on main"}},
		{"failed, then passed when run again", []string{run("push", "completed", "failure", at(-5*time.Hour)), ok}, []string{nightly}, true, []string{"ci.yml: passed"}},
		{"the newest push run failed", []string{ok, run("push", "completed", "failure", at(-time.Hour))}, []string{nightly}, false, []string{"ci.yml: failure"}},
		{"a newer pull request run does not count", []string{run("pull_request", "completed", "failure", at(-time.Hour)), ok}, []string{nightly}, true, []string{"ci.yml: passed"}},
		{"ci's reply is not JSON", []string{notJSON}, []string{nightly}, false, []string{"ci.yml: could not read its runs"}},
		{"nightly failed", []string{ok}, []string{run("schedule", "completed", "failure", recent)}, false, []string{"nightly.yml: failure"}},
		{"nightly still running", []string{ok}, []string{run("schedule", "in_progress", "", recent)}, false, []string{"nightly.yml: still running"}},
		{"nightly older than 24 hours", []string{ok}, []string{run("schedule", "completed", "success", at(-25*time.Hour))}, false, []string{"finished more than 24 hours ago"}},
		{"no nightly", []string{ok}, []string{}, false, []string{"nightly.yml: no run on main"}},
		{"no nightly workflow", []string{ok}, nil, false, []string{"nightly.yml: could not read its runs"}},
		{"the nightly's reply is not JSON", []string{ok}, []string{notJSON}, false, []string{"nightly.yml: could not read its runs"}},
		{"a newer failed nightly beats an older passed one", []string{ok}, []string{nightly, run("schedule", "completed", "failure", at(-30*time.Minute))}, false, []string{"nightly.yml: failure"}},
		{"a nightly started by hand counts", []string{ok}, []string{run("workflow_dispatch", "completed", "success", recent)}, true, []string{"nightly.yml: passed"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeGH), 0o755); err != nil {
				t.Fatal(err)
			}
			for f, runs := range map[string][]string{"ci.yml": c.ci, "nightly.yml": c.nightly} {
				if runs == nil {
					continue
				}
				body := `{"workflow_runs":[` + strings.Join(runs, ",") + `]}`
				if len(runs) == 1 && runs[0] == notJSON {
					body = notJSON
				}
				if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(filepath.Join(repoRoot(t), "scripts", "ci-passed.sh"), "abc123")
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"CIGATE_RUNS="+dir, "GITHUB_REPOSITORY=o/r")
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.pass {
				t.Errorf("passed: %v, want %v\n%s", err == nil, c.pass, out)
			}
			for _, say := range c.says {
				if !strings.Contains(string(out), say) {
					t.Errorf("output does not say %q:\n%s", say, out)
				}
			}
		})
	}
}

// TestNetlabPartsFitTheParallelLimit: a lab part runs with -test.parallel N
// (ci.yml, netlab and netlab-part1). A top-level test that calls t.Parallel
// (directly, or through newLab) waits for one of N slots; a subtest that calls
// it takes a slot too, and its parent holds none while the subtests run. The
// guard checks the proxy: each part has at most N top-level tests. It does not
// count subtests, and it cannot see a sequential top-level test with parallel
// subtests: TestLimitedLine runs alone before the parallel tests, about 73 s of
// netlab part 3 of 2026-12-14 (325 s step, its longest test 207 s). That is an
// open question (docs/wiki/open-questions.md), so the guard does not check it.
func TestNetlabPartsFitTheParallelLimit(t *testing.T) {
	re := regexp.MustCompile(`-test\.parallel (\d+)`)
	for _, c := range []struct{ file, job string }{{"ci.yml", "netlab"}, {"ci.yml", "netlab-part1"}} {
		m := re.FindStringSubmatch(readJob(t, c.file, c.job).Steps[len(readJob(t, c.file, c.job).Steps)-1].Run)
		if m == nil {
			t.Fatalf("%s job %s does not pass -test.parallel to the lab", c.file, c.job)
		}
		limit, _ := strconv.Atoi(m[1])
		n := map[int]int{}
		lab := testNames(t, "internal/netlab")
		for name := range lab {
			switch {
			case slices.Contains(strings.Split(makeVar(t, "NETLAB_PART1"), "|"), name):
				n[1]++
			case slices.Contains(strings.Split(makeVar(t, "NETLAB_PART2"), "|"), name):
				n[2]++
			default:
				n[3]++
			}
		}
		for part := 1; part <= 3; part++ {
			if n[part] > limit {
				t.Errorf("netlab part %d has %d top-level tests, and %s runs the lab with -test.parallel %d: the rest wait for a slot and lengthen the part", part, n[part], c.job, limit)
			}
		}
	}
}
