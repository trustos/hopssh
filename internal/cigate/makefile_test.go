package cigate

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The gates of `make preflight`. CI runs each one, and a release needs CI's
// result, so each must stop make when it fails.
var preflightGates = []string{"patch-check", "vet", "sqlc-check", "swagger-check", "vulncheck", "test", "test-race"}

func makefile(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(b), "\n")
}

// prerequisites returns what a make target depends on.
func prerequisites(t *testing.T, target string) []string {
	t.Helper()
	for _, l := range makefile(t) {
		if rest, ok := strings.CutPrefix(l, target+":"); ok && !strings.HasPrefix(rest, "=") {
			return strings.Fields(rest)
		}
	}
	t.Fatalf("Makefile has no target %s", target)
	return nil
}

// recipe returns the command lines of a make target.
func recipe(t *testing.T, target string) []string {
	t.Helper()
	lines := makefile(t)
	for i, l := range lines {
		if !strings.HasPrefix(l, target+":") || strings.HasPrefix(l, target+":=") {
			continue
		}
		var cmds []string
		for _, c := range lines[i+1:] {
			if c != "" && !strings.HasPrefix(c, "\t") && !strings.HasPrefix(c, "#") {
				break
			}
			if strings.HasPrefix(c, "\t") {
				cmds = append(cmds, c[1:])
			}
		}
		return cmds
	}
	t.Fatalf("Makefile has no target %s", target)
	return nil
}

// fakeGo stands in for go and, once `go install`ed, for govulncheck: it logs
// each call as "<name> <first argument> <GOOS>" and exits 3 for CIGATE_FAIL,
// which is "all" or one GOOS.
const fakeGo = `#!/bin/sh
if [ "$1" = install ]; then mkdir -p "$GOBIN" && cp "$0" "$GOBIN/govulncheck"; exit; fi
echo "$(basename "$0") $1 ${GOOS:-host}" >> "$CIGATE_LOG"
case "$CIGATE_FAIL" in all|"${GOOS:-host}") exit 3;; esac
exit 0
`

// runMake runs a make target with fakeGo first on PATH. It returns the GOOS of
// each call of tool ("go vet", "govulncheck ./..."), make's output and its error.
func runMake(t *testing.T, target, fail, tool string) ([]string, string, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in go is a shell script: CI runs this on Linux and macOS")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls.log")
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("make", "-C", root, target)
	cmd.Env = append(ownMakeEnv(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CIGATE_LOG="+log, "CIGATE_FAIL="+fail, "GOOS=", "GOBIN=")
	out, runErr := cmd.CombinedOutput()
	b, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var systems []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[0]+" "+f[1] == tool {
			systems = append(systems, f[2])
		}
	}
	return systems, string(out), runErr
}

// vet and govulncheck look at the files of one GOOS: Windows-only and
// macOS-only code is built nowhere else in Linux CI. vet missed test files
// Windows cannot compile (found 2026-11-28); govulncheck scanned only Linux
// until the review of 2026-12-02 (479 packages for Windows, 486 for macOS,
// 467 for Linux).
func TestVetAndVulncheckCoverEverySystem(t *testing.T) {
	for _, c := range []struct{ target, tool string }{
		{"vet", "go vet"},
		{"vulncheck", "govulncheck ./..."},
	} {
		systems, out, err := runMake(t, c.target, "", c.tool)
		if err != nil {
			t.Fatalf("make %s with a go that passes: %v\n%s", c.target, err, out)
		}
		slices.Sort(systems)
		if want := []string{"darwin", "linux", "windows"}; !slices.Equal(systems, want) {
			t.Errorf("make %s runs %q for %v, want %v\n%s", c.target, c.tool, systems, want, out)
		}
		for _, goos := range []string{"darwin", "linux", "windows"} {
			systems, out, err := runMake(t, c.target, goos, c.tool)
			if !slices.Contains(systems, goos) {
				t.Errorf("make %s did not run %q for %s\n%s", c.target, c.tool, goos, out)
			} else if err == nil {
				t.Errorf("make %s passed although %q failed for %s\n%s", c.target, c.tool, goos, out)
			}
		}
	}
}

// The Mac job of the release-keys tests (ci.yml, darwin-keys) runs exactly the
// tests MAC_KEYS_TESTS names, and in ./internal/api.
func TestMacKeysTargetRunsItsTests(t *testing.T) {
	out, err := makeOut(t, "-n", "test-darwin-keys")
	if err != nil {
		t.Fatalf("make -n test-darwin-keys: %v\n%s", err, out)
	}
	want := "-run '^(" + makeVar(t, "MAC_KEYS_TESTS") + ")$'"
	if !strings.Contains(out, want) || !strings.HasSuffix(out, "./internal/api") {
		t.Errorf("make test-darwin-keys runs %q: want go test with %s and ./internal/api", out, want)
	}
}

// make release makes a patch release and deploys it, unless the caller asks
// otherwise: those are the defaults of BUMP and DEPLOY.
func TestReleaseDefaultsToPatchAndDeploy(t *testing.T) {
	if got := makeVar(t, "BUMP"); got != "patch" {
		t.Errorf("BUMP defaults to %q, want patch", got)
	}
	if got := makeVar(t, "DEPLOY"); got != "yes" {
		t.Errorf("DEPLOY defaults to %q, want yes", got)
	}
}

// Every gate of make preflight stops make when it fails: a '-' before a
// command, or `|| true` after it, would let CI pass, and a release tag, a
// commit whose gate failed. The ones that call go are run with a go that
// fails. The desktop's audit, which CI and the desktop release run, the same.
func TestEveryGateFailsWhenItsToolFails(t *testing.T) {
	pre := prerequisites(t, "preflight")
	for _, g := range append(slices.Clone(preflightGates), "desktop-audit") {
		if g != "desktop-audit" && !slices.Contains(pre, g) {
			t.Errorf("make preflight does not run %s", g)
		}
		for _, c := range recipe(t, g) {
			if strings.HasPrefix(strings.TrimLeft(c, "@+"), "-") || strings.Contains(c, "|| true") {
				t.Errorf("make %s ignores a failure: %q", g, c)
			}
		}
	}
	for _, c := range []struct{ target, tool string }{
		{"vet", "go vet"},
		{"vulncheck", "govulncheck ./..."},
		{"sqlc-check", "go run"},
		{"swagger-check", "go run"},
		{"test", "go test"},
		{"test-race", "go test"},
	} {
		systems, out, err := runMake(t, c.target, "all", c.tool)
		if len(systems) == 0 {
			t.Errorf("make %s never ran %q\n%s", c.target, c.tool, out)
		} else if err == nil {
			t.Errorf("make %s passed although %q failed\n%s", c.target, c.tool, out)
		}
	}
}
