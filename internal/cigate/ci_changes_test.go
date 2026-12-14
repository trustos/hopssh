package cigate

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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
			map[string]string{"mac": "true", "desktop": "true", "netlab": "true"}},
		// The desktop app runs on its own job: a change to it runs no Go test on a Mac.
		{"the desktop app", "pull_request", []string{"clients/desktop/src/main.ts"},
			map[string]string{"mac": "false", "desktop": "true", "netlab": "false"}},
		{"the key the release-keys tests read", "pull_request", []string{"clients/desktop/src-tauri/updater.pub"},
			map[string]string{"mac": "true", "desktop": "true", "netlab": "false"}},
		{"the Makefile's test and lab lists", "pull_request", []string{"Makefile"},
			map[string]string{"mac": "true", "desktop": "false", "netlab": "true"}},
		{"the macOS install script", "pull_request", []string{"scripts/install.sh"},
			map[string]string{"mac": "true", "desktop": "false", "netlab": "false"}},
		{"a darwin file in a subdirectory", "pull_request", []string{"internal/x/y/z_darwin.go"},
			map[string]string{"mac": "true", "desktop": "false", "netlab": "false"}},
		{"a darwin patch", "pull_request", []string{"patches/darwin-udp.patch"},
			map[string]string{"mac": "true", "desktop": "false", "netlab": "true"}},
		{"the renewal code the lab tests", "pull_request", []string{"internal/api/renew.go"},
			map[string]string{"mac": "false", "desktop": "false", "netlab": "true"}},
		{"a darwin file deleted", "pull_request", []string{"-internal/client/exit_darwin.go"},
			map[string]string{"mac": "true", "desktop": "false", "netlab": "true"}},
		{"a file nothing gates", "pull_request", []string{"docs/notes.md"},
			map[string]string{"mac": "false", "desktop": "false", "netlab": "false"}},
		{"the workflow itself", "pull_request", []string{".github/workflows/ci.yml"},
			map[string]string{"mac": "true", "desktop": "true", "netlab": "true"}},
		{"a push to main runs every gate", "push", []string{"docs/notes.md"},
			map[string]string{"mac": "true", "desktop": "true", "netlab": "true"}},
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
