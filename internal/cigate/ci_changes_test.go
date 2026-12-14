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

// TestCIChangesFollowTheFiles runs scripts/ci-changes.sh in a git repository
// with a commit that changes the given files, as GitHub's merge commit of a
// pull request does (HEAD^1 is the base). A deletion is written "-path". A push
// to main runs every gate.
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
		got := map[string]string{}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			k, v, _ := strings.Cut(l, "=")
			got[k] = v
		}
		return got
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
		{"the Makefile's test and lab lists", "pull_request", []string{"Makefile"},
			map[string]string{"mac": "true", "keys": "true", "desktop": "false", "netlab": "true"}},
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
		{"a file nothing gates", "pull_request", []string{"docs/notes.md"},
			map[string]string{"mac": "false", "keys": "false", "desktop": "false", "netlab": "false"}},
		{"the workflow itself", "pull_request", []string{".github/workflows/ci.yml"},
			map[string]string{"mac": "true", "keys": "true", "desktop": "true", "netlab": "true"}},
		{"a push to main runs every gate", "push", []string{"docs/notes.md"},
			map[string]string{"mac": "true", "keys": "true", "desktop": "true", "netlab": "true"}},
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
// copy the rest into a checkout of their own). A change to the script or to
// the tests runs them on a Mac, so the keys gate (keys_globs) takes both, and
// the Makefile and the workflow, which name the tests and their job.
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
	for _, f := range append(slices.Clone(reads), "internal/api/release_keys_test.go", "go.mod", "go.sum", "Makefile", ".github/workflows/ci.yml") {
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
