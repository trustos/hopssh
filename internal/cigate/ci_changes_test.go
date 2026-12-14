package cigate

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// shellGlobs returns the single-quoted words of the array name in a shell
// script (name=( 'a' 'b' )), in order.
func shellGlobs(t *testing.T, script, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), script))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?ms)^` + name + `=\(\n(.*?)\n\)`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s has no array %s", script, name)
	}
	var out []string
	for _, w := range regexp.MustCompile(`'([^']*)'`).FindAllSubmatch(m[1], -1) {
		out = append(out, string(w[1]))
	}
	if len(out) == 0 {
		t.Fatalf("%s: array %s is empty", script, name)
	}
	return out
}

// shGlobMatches reports whether a bash case pattern takes path: * matches any
// text, / included (bash's case does not stop at a slash).
func shGlobMatches(glob, path string) bool {
	var re strings.Builder
	re.WriteString("^")
	for _, r := range glob {
		switch r {
		case '*':
			re.WriteString(".*")
		case '?':
			re.WriteString(".")
		default:
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(path)
}

// parseGates reads the gates scripts/ci-changes.sh prints, "name=true" lines.
func parseGates(out []byte) map[string]string {
	got := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		k, v, _ := strings.Cut(l, "=")
		got[k] = v
	}
	return got
}

// pushGates returns the gates scripts/ci-changes.sh prints for a push: a push
// reads no diff, so it needs no repository of its own.
func pushGates(t *testing.T) map[string]string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("runs a shell script: CI runs this on Linux and macOS")
	}
	cmd := exec.Command("bash", filepath.Join(repoRoot(t), "scripts", "ci-changes.sh"))
	cmd.Env = append(os.Environ(), "GITHUB_EVENT_NAME=push")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ci-changes.sh for a push: %v", err)
	}
	return parseGates(out)
}

// TestCIChangesFollowTheFiles runs scripts/ci-changes.sh in a git repository
// with a commit that changes the given files, as GitHub's merge commit of a
// pull request does (HEAD^1 is the base). A deletion is written "-path". A push
// to main starts no Mac job of ci.yml, whatever it changes (TestPushStartsNoMacJob).
func TestCIChangesFollowTheFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs a shell script and git: CI runs this on Linux and macOS")
	}
	script := filepath.Join(repoRoot(t), "scripts", "ci-changes.sh")
	gates := func(event string, changed ...string) map[string]string {
		t.Helper()
		dir := t.TempDir()
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-c", "user.name=cigate", "-c", "user.email=cigate@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		git("init", "-q")
		write := func(p string) {
			full := filepath.Join(dir, p)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// The base holds every file that a case deletes, and README.md.
		write("README.md")
		write("internal/client/exit_darwin.go")
		git("add", "-A")
		git("commit", "-q", "-m", "base")
		for _, c := range changed {
			if p, ok := strings.CutPrefix(c, "-"); ok {
				git("rm", "-q", p)
			} else {
				write(c)
				git("add", c)
			}
		}
		git("commit", "-q", "-m", "change", "--allow-empty")
		cmd := exec.Command("bash", script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GITHUB_EVENT_NAME="+event)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("ci-changes.sh: %v", err)
		}
		return parseGates(out)
	}
	for _, c := range []struct {
		name    string
		event   string
		changed []string
		want    map[string]string // gate: "true" or "false"
	}{
		{"the local API a desktop test reads", "pull_request", []string{"internal/client/local_api.go"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "true", "netlab": "true"}},
		// The desktop app runs on its own job: a change to it runs no Go test on a Mac.
		{"the desktop app", "pull_request", []string{"clients/desktop/src/main.ts"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "true", "netlab": "false"}},
		// No Mac test of a pull request reads the desktop key (the release-keys
		// tests read a copy in their own checkout), so only the desktop job runs.
		{"the desktop key", "pull_request", []string{"clients/desktop/src-tauri/updater.pub"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "true", "netlab": "false"}},
		// The release-keys tests run the script under /bin/bash, on their own job.
		{"the script the release-keys tests run", "pull_request", []string{"scripts/release-keys.sh"},
			map[string]string{"mac": "false", "keys": "true", "desktop": "false", "netlab": "false"}},
		{"the release-keys tests", "pull_request", []string{"internal/api/release_keys_test.go"},
			map[string]string{"mac": "false", "keys": "true", "desktop": "false", "netlab": "false"}},
		// The release-keys tests drive a pty with the pinned creack/pty, so a
		// module bump runs them on a Mac, as it did when they were in the darwin job.
		{"a module bump", "pull_request", []string{"go.mod", "go.sum"},
			map[string]string{"mac": "true", "keys": "true", "desktop": "false", "netlab": "true"}},
		// The Makefile names the release-keys tests too, but a change to it does
		// not pay for the keys job: Linux shard 5 runs all 14 on every pull
		// request, and nightly.yml runs them on a Mac.
		{"the Makefile's test and lab lists", "pull_request", []string{"Makefile"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "true"}},
		{"the macOS install script", "pull_request", []string{"scripts/install.sh"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "false"}},
		{"the macOS install script's tests", "pull_request", []string{"internal/api/install_script_run_test.go"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "false"}},
		{"a darwin file in a subdirectory", "pull_request", []string{"internal/x/y/z_darwin.go"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "false"}},
		{"a darwin patch", "pull_request", []string{"patches/darwin-udp.patch"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "true"}},
		{"the renewal code the lab tests", "pull_request", []string{"internal/api/renew.go"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "false", "netlab": "true"}},
		{"a darwin file deleted", "pull_request", []string{"-internal/client/exit_darwin.go"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "true"}},
		// The end-to-end test of the Mac job's list is in this file: a change to
		// it alone must start the darwin jobs, or the test runs on a Mac only
		// after the merge (TestMacPRTestFilesTakeTheDarwinGate).
		{"the file of the Mac job's end-to-end test", "pull_request", []string{"internal/client/path_question_test.go"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "false", "netlab": "true"}},
		{"a file nothing gates", "pull_request", []string{"docs/notes.md"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "false", "netlab": "false"}},
		// The workflow names the keys job and runs it, but the keys job is not in
		// the gate for a change to the workflow (see the Makefile above).
		{"the workflow itself", "pull_request", []string{".github/workflows/ci.yml"},
			map[string]string{"mac": "true", "keys": "false", "desktop": "true", "netlab": "true"}},
		// A push reads no diff: the Mac gates are off, whatever it changes. The
		// full Mac suite runs by hand (macos.yml) and each night (nightly.yml).
		{"a push to main starts no Mac job, and runs the lab", "push", []string{"docs/notes.md"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "false", "netlab": "true"}},
		{"a push to main that changes a Mac file", "push", []string{"patches/darwin-udp.patch"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "false", "netlab": "true"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := gates(c.event, c.changed...)
			for k, v := range c.want {
				if got[k] != v {
					t.Errorf("%s=%q, want %q (changed %v)", k, got[k], v, c.changed)
				}
			}
		})
	}
}

// TestPushStartsNoMacJob: a push to main starts no job of ci.yml on a Mac. The
// release gate reads that push run and needs every job to pass or be skipped.
// On 2026-12-14 the darwin job of the first push run never got a Mac runner,
// ran no step, was cancelled, and failed the run on a commit whose tests had
// passed. The full Mac suite runs by hand (macos.yml) and each night
// (nightly.yml); a pull request runs its path-gated Mac jobs before the merge.
// build-main.yml's Mac job is not in ci.yml: TestMacJobsAreFew counts it.
// Each Mac job of ci.yml names its gate, and the script's answer for a push
// must be false for it.
func TestPushStartsNoMacJob(t *testing.T) {
	gates := pushGates(t)
	for _, g := range []string{"mac", "keys", "desktop"} {
		if gates[g] != "false" {
			t.Errorf("a push to main has %s=%q: the Mac jobs of that gate would start on the push", g, gates[g])
		}
	}
	if gates["netlab"] != "true" {
		t.Errorf("a push to main has netlab=%q: the lab's parts run on each push, and the release gate reads them", gates["netlab"])
	}
	gateOf := regexp.MustCompile(`needs\.changes\.outputs\.(\w+)`)
	var started []string
	for name, j := range readWorkflow(t, "ci.yml").Jobs {
		if !onMacRunner(t, j) {
			continue
		}
		if m := gateOf.FindStringSubmatch(j.If); m == nil || gates[m[1]] != "false" {
			started = append(started, name)
		}
	}
	slices.Sort(started)
	if len(started) != 0 {
		t.Errorf("ci.yml starts %v on a Mac on a push to main, want none: a Mac runner that never came fails the release's run", started)
	}
}

// shReads returns the files of the repository that a Go test file reaches
// through filepath.Join("..", "..", ...), relative to the repository: the
// tests of internal/api run the scripts of the repository that way.
func shReads(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), file))
	if err != nil {
		t.Fatal(err)
	}
	join := regexp.MustCompile(`filepath\.Join\(\s*"\.\.",\s*"\.\.",((?:\s*"[^"]*",?)*)\s*\)`)
	seg := regexp.MustCompile(`"([^"]*)"`)
	var out []string
	for _, m := range join.FindAllSubmatch(b, -1) {
		var parts []string
		for _, s := range seg.FindAllSubmatch(m[1], -1) {
			parts = append(parts, string(s[1]))
		}
		out = append(out, path.Join(parts...))
	}
	return out
}

// TestKeysGateFollowsWhatTheKeysTestsRead: the release-keys tests run
// scripts/release-keys.sh from the repository, and nothing else of it (they
// copy the rest into a checkout of their own). A change to the script, to the
// tests, or to the modules they build with (the interrupt tests drive a pty
// with the pinned creack/pty) runs them on a Mac, so the keys gate (keys_globs)
// takes those. The Makefile and the workflow name the tests too, but a change to
// them does not run the job: Linux shard 5 runs the tests on every pull request.
func TestKeysGateFollowsWhatTheKeysTestsRead(t *testing.T) {
	reads := shReads(t, "internal/api/release_keys_test.go")
	if !slices.Contains(reads, "scripts/release-keys.sh") {
		t.Fatalf("the release-keys tests read %v: the search missed scripts/release-keys.sh", reads)
	}
	gate := shellGlobs(t, "scripts/ci-changes.sh", "keys_globs")
	takes := func(f string) bool {
		return slices.ContainsFunc(gate, func(g string) bool { return shGlobMatches(g, f) })
	}
	// The test imports github.com/creack/pty: the module files pin it.
	for _, f := range append(slices.Clone(reads), "internal/api/release_keys_test.go", "go.mod", "go.sum") {
		if !takes(f) {
			t.Errorf("the keys gate (scripts/ci-changes.sh keys_globs) does not take %s: a change to it would not run the release-keys tests on a Mac before the merge", f)
		}
	}
	// The Mac jobs of the darwin gate run none of them: a file only the keys
	// tests need is not in the darwin gate's globs.
	mac := shellGlobs(t, "scripts/ci-changes.sh", "mac_globs")
	for _, f := range []string{"scripts/release-keys.sh", "internal/api/release_keys_test.go"} {
		if slices.ContainsFunc(mac, func(g string) bool { return shGlobMatches(g, f) }) {
			t.Errorf("%s is in the darwin gate's globs (mac_globs): the darwin jobs run no release-keys test, so that change would run them for nothing", f)
		}
	}
}

// TestMacPRTestFilesTakeTheDarwinGate: a test named in MAC_PR_TESTS runs in a
// darwin job of a pull request only when the pull request changes something the
// darwin gate takes, so the file that defines it must match mac_globs. The
// end-to-end test TestE2E_LighthouseAnswers is in internal/client/path_question_test.go,
// which the gate did not take: a pull request that changed only that file
// started no Mac job, and the test ran on a Mac only after the merge.
func TestMacPRTestFilesTakeTheDarwinGate(t *testing.T) {
	gate := shellGlobs(t, "scripts/ci-changes.sh", "mac_globs")
	files := testFuncs(t, "", testDirs...)
	for _, name := range strings.Split(makeVar(t, "MAC_PR_TESTS"), "|") {
		file, ok := files[name]
		if !ok {
			t.Errorf("MAC_PR_TESTS names %s, and no test file defines it", name)
			continue
		}
		if !slices.ContainsFunc(gate, func(g string) bool { return shGlobMatches(g, file) }) {
			t.Errorf("%s (%s) is in MAC_PR_TESTS, and the darwin gate's globs (scripts/ci-changes.sh mac_globs) do not take %s: a pull request that changes only that file starts no Mac job, so the test runs on a Mac only after the merge", name, file, file)
		}
	}
}
