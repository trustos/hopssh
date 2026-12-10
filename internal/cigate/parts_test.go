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
	"strings"
	"testing"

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
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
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
	j := readJob(t, file, name)
	var s struct {
		Matrix struct {
			Part []int `yaml:"part"`
		} `yaml:"matrix"`
	}
	b, err := yaml.Marshal(j.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatalf("%s job %q: strategy: %v", file, name, err)
	}
	if got := s.Matrix.Part; !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("%s job %q runs parts %v, want [1 2 3]: the tests of a part left out would run nowhere", file, name, got)
	}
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

// TestMacJobsAreFew: GitHub's Mac runners are short, each job of macos.yml
// waits for one of its own, and a release waits for all of them. On 2026-12-09
// the race detector, then a job of its own, got no runner twice and the release
// waited 45 minutes; it runs in the macos job since. A new Mac test goes into
// one of the two jobs, not a third.
func TestMacJobsAreFew(t *testing.T) {
	var mac []string
	for name, j := range readWorkflow(t, "macos.yml").Jobs {
		if on, err := yaml.Marshal(j.RunsOn); err != nil {
			t.Fatal(err)
		} else if strings.Contains(string(on), "macos") {
			mac = append(mac, name)
		}
	}
	slices.Sort(mac)
	if want := []string{"desktop", "macos"}; !slices.Equal(mac, want) {
		t.Errorf("macos.yml runs %v on Mac runners, want %v: each job needs a Mac runner of its own, which a release waits for", mac, want)
	}
}

// The macOS workflow runs on every commit of main, which a release needs, and
// weekly; for a pull request, when it changes code only a Mac builds. A file
// whose build constraint takes darwin and not linux, missing from the paths,
// would reach main with no test before the merge.
func TestMacJobsRunForMacOnlyCode(t *testing.T) {
	on := readWorkflow(t, "macos.yml").On
	if _, ok := on["schedule"]; !ok {
		t.Error("macos.yml has no schedule: a new macOS image or Go would wait for the next commit")
	}
	push, _ := on["push"].(map[string]any)
	if branches, _ := push["branches"].([]any); !slices.Contains(branches, any("main")) {
		t.Errorf("macos.yml does not run on a push to main (%v): no release could pass scripts/ci-passed.sh", push)
	}
	if _, ok := push["paths"]; ok {
		t.Error("macos.yml runs on a push to main only for some paths: a release of any other commit would find no run")
	}
	paths := triggerPaths(on, "pull_request")
	for _, p := range []string{"patches/darwin-*", "patches/read-loop.patch", "clients/desktop/**", "go.mod", "go.sum", ".github/workflows/macos.yml"} {
		if !slices.Contains(paths, p) {
			t.Errorf("macos.yml pull_request paths do not have %q", p)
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
		if !slices.ContainsFunc(paths, func(p string) bool { return ghPathMatches(p, f) }) {
			t.Errorf("%s builds only on a Mac, and macOS.yml's pull_request paths do not take it: a change to it would not run the Mac jobs before the merge", f)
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
// on a pull request: the files the desktop app's tests read outside the app,
// and what the Go tests that ask for darwin test there. Found by the review of
// 2026-12-02: a change to local_api.go, which an app test reads, or to the
// darwin branch of install.sh was green on the pull request and red on main.
func TestMacJobsRunForWhatOnlyAMacTests(t *testing.T) {
	paths := triggerPaths(readWorkflow(t, "macos.yml").On, "pull_request")
	root := repoRoot(t)
	need := map[string]string{}

	reads := rustReads(t, root)
	for _, f := range []string{"internal/api/distribution.go", "internal/client/local_api.go"} {
		if !slices.Contains(reads, f) {
			t.Fatalf("the desktop app's tests read %v outside the app, without %s: the search missed a read", reads, f)
		}
	}
	for _, f := range reads {
		need[f] = "the desktop app's tests, which run only on a Mac, read it"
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
			t.Errorf("%s asks whether it runs on darwin: say in macOnlyTests what it tests only there, and put that in macos.yml's pull_request paths", f)
			continue
		}
		if files != nil {
			need[f] = "it tests something only on a Mac"
		}
		for _, g := range files {
			need[g] = f + " tests it only on a Mac"
		}
	}
	for f := range macOnlyTests {
		if !found[f] {
			t.Errorf("macOnlyTests has %s, which no longer asks for darwin", f)
		}
	}

	for f, why := range need {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if !slices.ContainsFunc(paths, func(p string) bool { return ghPathMatches(p, f) }) {
			t.Errorf("%s is not in macos.yml's pull_request paths, and %s: a change to it would be tested on a Mac only after the merge", f, why)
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
// or fails when there is no such file.
const fakeGH = `#!/bin/sh
case "$2" in */workflows/ci.yml/*) f=ci.yml;; */workflows/macos.yml/*) f=macos.yml;; *) echo "unexpected: $*" >&2; exit 9;; esac
case "$2" in *head_sha=abc123*branch=main*) ;; *) echo "wrong query: $2" >&2; exit 9;; esac
cat "$CIGATE_RUNS/$f" 2>/dev/null || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
`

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
	run := func(event, status, conclusion, created string) string {
		return `{"event":"` + event + `","status":"` + status + `","conclusion":"` + conclusion +
			`","created_at":"` + created + `","html_url":"https://example.invalid/` + created + `"}`
	}
	ok := run("push", "completed", "success", "2026-12-02T10:00:00Z")
	// A reply that is not the runs API's JSON (a proxy's page): written as is.
	const notJSON = "<html>"
	for _, c := range []struct {
		name      string
		ci, macos []string // nil: the workflow does not exist
		pass      bool
		says      string
	}{
		{"both passed", []string{ok}, []string{ok}, true, "macos.yml: passed"},
		{"ci failed", []string{run("push", "completed", "failure", "2026-12-02T10:00:00Z")}, []string{ok}, false, "ci.yml: failure"},
		{"mac cancelled", []string{ok}, []string{run("push", "completed", "cancelled", "2026-12-02T10:00:00Z")}, false, "macos.yml: cancelled"},
		{"mac still running", []string{ok}, []string{run("push", "in_progress", "", "2026-12-02T10:00:00Z")}, false, "still running"},
		{"no mac run", []string{ok}, []string{}, false, "macos.yml: no run on main"},
		{"no mac workflow", []string{ok}, nil, false, "macos.yml: could not read"},
		{"only a pull request's run", []string{ok}, []string{run("pull_request", "completed", "success", "2026-12-02T10:00:00Z")}, false, "macos.yml: no run on main"},
		{"the newest run failed", []string{ok, run("workflow_dispatch", "completed", "failure", "2026-12-02T11:00:00Z")}, []string{ok}, false, "ci.yml: failure"},
		{"failed, then passed when run again", []string{run("push", "completed", "failure", "2026-12-02T09:00:00Z"), ok}, []string{ok}, true, "ci.yml: passed"},
		{"a newer pull request run does not count", []string{run("pull_request", "completed", "failure", "2026-12-02T11:00:00Z"), ok}, []string{ok}, true, "ci.yml: passed"},
		// Refused, and the next workflow is still checked.
		{"ci's reply is not JSON", []string{notJSON}, []string{ok}, false, "macos.yml: passed"},
		{"the Mac's reply is not JSON", []string{ok}, []string{notJSON}, false, "macos.yml: could not read its runs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeGH), 0o755); err != nil {
				t.Fatal(err)
			}
			for f, runs := range map[string][]string{"ci.yml": c.ci, "macos.yml": c.macos} {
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
			if !strings.Contains(string(out), c.says) {
				t.Errorf("output does not say %q:\n%s", c.says, out)
			}
		})
	}
}
