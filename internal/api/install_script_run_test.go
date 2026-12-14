//go:build !windows

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// These tests run the install scripts for real, against a server that
// answers like a control plane, with "sudo" and "install" (or "hdiutil")
// replaced by files that only write down that they were called. What they
// guard: nothing is installed unless the download was checked against a
// published checksum. Before November 2026 install.sh carried on when
// SHA256SUMS was missing, had no line for the file, or no tool to hash
// with (and then printed "Checksum verified."), and install-mac.sh checked
// nothing at all.

type sumMode int

const (
	sumOK         sumMode = iota
	sumMissing            // 404
	sumOtherFiles         // no line for this file
	sumWrong              // a line with another hash
	sumLongerName         // the right hash, on a line for "<name>.exe"
	sumCRLF               // right, with Windows line endings
	sumBinaryMode         // right, as "sha256sum -b" writes it: "<hash> *<name>"
)

func (m sumMode) good() bool { return m == sumOK || m == sumCRLF || m == sumBinaryMode }

var allSumModes = []sumMode{sumOK, sumMissing, sumOtherFiles, sumWrong, sumLongerName, sumCRLF, sumBinaryMode}

func (m sumMode) String() string {
	return [...]string{"ok", "missing", "no line", "wrong hash", "longer name only", "crlf", "binary mode"}[m]
}

var installPayload = []byte("#!/bin/sh\necho not a real binary\n")

func sumsBody(mode sumMode, name string) (string, bool) {
	h := sha256.Sum256(installPayload)
	right := hex.EncodeToString(h[:])
	wrong := strings.Repeat("0", 64)
	switch mode {
	case sumOK:
		return wrong + "  some-other-file\n" + right + "  " + name + "\n", true
	case sumOtherFiles:
		return wrong + "  some-other-file\n", true
	case sumWrong:
		return wrong + "  " + name + "\n", true
	case sumLongerName:
		return right + "  " + name + ".exe\n", true
	case sumCRLF:
		return wrong + "  some-other-file\r\n" + right + "  " + name + "\r\n", true
	case sumBinaryMode:
		return wrong + " *some-other-file\n" + right + " *" + name + "\n", true
	}
	return "", false
}

func fakeControlPlane(t *testing.T, mode sumMode) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/version":
			fmt.Fprint(w, `{"version":"v9.9.9"}`)
		case p == "/repos/trustos/hopssh/releases/latest":
			// As api.github.com writes it: indented, a space after each colon.
			fmt.Fprint(w, "{\n  \"url\": \"https://api.github.com/repos/trustos/hopssh/releases/1\",\n  \"tag_name\": \"v9.9.9\",\n  \"name\": \"v9.9.9\"\n}\n")
		case p == "/download/SHA256SUMS":
			body, ok := sumsBody(mode, "hop-agent-"+runtime.GOOS+"-"+runtime.GOARCH)
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, body)
		case strings.HasSuffix(p, ".sha256"):
			// One line, as "shasum -a 256 file > file.sha256" writes it.
			body, ok := sumsBody(mode, strings.TrimSuffix(filepath.Base(p), ".sha256"))
			if !ok {
				http.NotFound(w, r)
				return
			}
			lines := strings.SplitAfter(body, "\n")
			fmt.Fprint(w, lines[len(lines)-2])
		case strings.HasPrefix(p, "/download/"):
			w.Write(installPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// shimDir returns a directory with the given fake commands; each appends
// its name and arguments to the file "calls" in that directory.
func shimDir(t *testing.T, shims map[string]string) (dir, calls string) {
	t.Helper()
	dir = t.TempDir()
	calls = filepath.Join(dir, "calls")
	for name, body := range shims {
		script := "#!/bin/sh\necho " + name + " \"$@\" >> '" + calls + "'\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, calls
}

func runScript(t *testing.T, shell, script, path string) (string, error) {
	t.Helper()
	sh, err := exec.LookPath(shell)
	if err != nil {
		t.Skipf("%s not found", shell)
	}
	cmd := exec.Command(sh)
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "PATH="+path)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

func readCalls(t *testing.T, calls string) string {
	t.Helper()
	b, err := os.ReadFile(calls)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func skipUnlessScriptPlatform(t *testing.T) {
	t.Helper()
	if (runtime.GOOS != "linux" && runtime.GOOS != "darwin") || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Skip("install.sh supports linux and darwin on amd64 and arm64")
	}
}

var installShims = map[string]string{
	"sudo":    `exec "$@"`,
	"install": `exit 0`,
}

// The dashboard and the docs say "curl … | bash"; people type "| sh" too,
// so the script is run by sh as well as by bash.
func TestInstallScript_InstallsOnlyWhatItCouldCheck(t *testing.T) {
	skipUnlessScriptPlatform(t)
	for _, shell := range []string{"sh", "bash"} {
		// The script starts with "set -euo pipefail", which an older dash
		// (the sh of Debian and Ubuntu) refuses. Known, see
		// docs/wiki/open-questions.md; where sh cannot run the script at
		// all there is nothing to check with it.
		if exec.Command(shell, "-c", "set -o pipefail").Run() != nil {
			t.Logf("%s on this machine cannot run install.sh (no pipefail); checked with the other shell only", shell)
			continue
		}
		for _, mode := range allSumModes {
			t.Run(shell+"/"+mode.String(), func(t *testing.T) {
				srv := fakeControlPlane(t, mode)
				checkInstallRun(t, mode, shell, generateInstallScript(srv.URL))
			})
		}
	}
}

func checkInstallRun(t *testing.T, mode sumMode, shell, script string) {
	t.Helper()
	dir, calls := shimDir(t, installShims)
	out, err := runScript(t, shell, script, dir+":"+os.Getenv("PATH"))
	installed := strings.Contains(readCalls(t, calls), "install -m 755")
	if mode.good() {
		if err != nil || !installed || !strings.Contains(out, "Checksum verified.") {
			t.Fatalf("a download that matches its checksum must be installed: err=%v installed=%v\n%s", err, installed, out)
		}
		return
	}
	if err == nil || installed {
		t.Fatalf("installed without a matching checksum: err=%v installed=%v\n%s", err, installed, out)
	}
	if strings.Contains(out, "Checksum verified.") || !(strings.Contains(out, "not installed.") || strings.Contains(out, "Nothing was installed.")) {
		t.Fatalf("the refusal must say that it was not installed, and must not say verified:\n%s", out)
	}
}

// A hash tool that is there but fails must not get the file installed,
// and must not leave the download behind without a word.
func TestInstallScript_RefusesWhenTheHashToolFails(t *testing.T) {
	skipUnlessScriptPlatform(t)
	srv := fakeControlPlane(t, sumOK)
	shims := map[string]string{"sudo": `exec "$@"`, "install": "exit 0", "sha256sum": "exit 1", "shasum": "exit 1"}
	dir, calls := shimDir(t, shims)
	out, err := runScript(t, "bash", generateInstallScript(srv.URL), dir+":"+os.Getenv("PATH"))
	if err == nil || strings.Contains(readCalls(t, calls), "install -m 755") || !strings.Contains(out, "not installed.") {
		t.Fatalf("want a refusal with a message: err=%v\n%s", err, out)
	}
}

// SHA256SUMS has no line for the file and the hash tools are there but
// fail, so the expected hash and the actual one are both empty. Only the
// check for a missing line stops the install; without it the two match.
func TestInstallScript_RefusesWithoutALineWhenTheHashToolFails(t *testing.T) {
	skipUnlessScriptPlatform(t)
	srv := fakeControlPlane(t, sumOtherFiles)
	shims := map[string]string{"sudo": `exec "$@"`, "install": "exit 0", "sha256sum": "exit 1", "shasum": "exit 1"}
	dir, calls := shimDir(t, shims)
	out, err := runScript(t, "bash", generateInstallScript(srv.URL), dir+":"+os.Getenv("PATH"))
	if err == nil || strings.Contains(readCalls(t, calls), "install -m 755") {
		t.Fatalf("installed although SHA256SUMS has no line for the file: err=%v\n%s", err, out)
	}
	if strings.Contains(out, "Checksum verified.") || !strings.Contains(out, "has no checksum for") || !strings.Contains(out, "not installed.") {
		t.Fatalf("want a refusal that says SHA256SUMS has no checksum for the file, and not that it was verified:\n%s", out)
	}
}

// On a machine with neither sha256sum nor shasum the script used to skip
// the comparison and print "Checksum verified.".
func TestInstallScript_RefusesWithoutAToolToHashWith(t *testing.T) {
	skipUnlessScriptPlatform(t)
	srv := fakeControlPlane(t, sumOK)
	dir, calls := shimDir(t, installShims)
	for _, tool := range []string{"curl", "uname", "tr", "grep", "cut", "id", "mktemp", "rm", "awk", "cat"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not found", tool)
		}
		if err := os.Symlink(p, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runScript(t, "bash", generateInstallScript(srv.URL), dir)
	if err == nil || strings.Contains(readCalls(t, calls), "install -m 755") {
		t.Fatalf("installed although nothing could hash the download: err=%v\n%s", err, out)
	}
	if !strings.Contains(out, "sha256sum") || !strings.Contains(out, "not installed.") || strings.Contains(out, "Checksum verified.") {
		t.Fatalf("want a refusal that names the missing tool:\n%s", out)
	}
}

func withoutComments(script string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(script, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			b.WriteString(line)
		}
	}
	return b.String()
}

func shellFunc(t *testing.T, script, name string) string {
	t.Helper()
	start := strings.Index(script, "\n"+name+"() {\n")
	if start < 0 {
		t.Fatalf("no function %s", name)
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatalf("function %s does not end", name)
	}
	return script[start : start+end+3]
}

// scripts/install.sh is the copy attached to every GitHub release. It
// downloads from GitHub and cannot be pointed at a test server, so it is
// held to the tested script: the same check, word for word, and no way
// round it.
func TestStandaloneInstallScript_UsesTheTestedCheck(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	standalone := string(b)
	want := shellFunc(t, generateInstallScript("https://mesh.example"), "verify_checksum")
	if got := shellFunc(t, standalone, "verify_checksum"); got != want {
		t.Fatalf("verify_checksum in scripts/install.sh differs from the one the server sends.\nscripts/install.sh:%s\nserver:%s", got, want)
	}
	for _, line := range strings.Split(standalone, "\n") {
		if strings.Contains(line, "SHA256SUMS") && strings.Contains(line, "|| true") {
			t.Errorf("a failed download of SHA256SUMS must stop the install: %q", line)
		}
	}
	body := shellFunc(t, standalone, "install_binary")
	check, inst := strings.Index(body, "verify_checksum "), strings.Index(body, "$SUDO install ")
	if check < 0 || inst < 0 || check > inst {
		t.Errorf("install_binary must call verify_checksum before it installs (check=%d install=%d)", check, inst)
	}
	if strings.Contains(body, "if [ -n \"$CHECKSUMS\" ]") {
		t.Errorf("the check must not depend on SHA256SUMS having arrived")
	}

	// And run it: the one line that names GitHub points at the test
	// server instead, the rest is the file as released.
	skipUnlessScriptPlatform(t)
	const base = `DOWNLOAD_BASE="https://github.com/${GITHUB_REPO}/releases/download/${VERSION}"`
	if strings.Count(standalone, base) != 1 {
		t.Fatalf("scripts/install.sh no longer has the line %q", base)
	}
	for _, mode := range allSumModes {
		t.Run(mode.String(), func(t *testing.T) {
			srv := fakeControlPlane(t, mode)
			script := strings.Replace(standalone, base, `DOWNLOAD_BASE="`+srv.URL+`/download"`, 1)
			script = strings.Replace(script, `VERSION=""`, `VERSION="v9.9.9"`, 1)
			checkInstallRun(t, mode, "bash", script)
		})
	}
}

// macInstallShims stand in for the commands install-mac.sh runs. Their
// presence and flags differ between systems, so the macOS run and the Linux
// CI run take the same path:
//   - uname reports Apple Silicon, the only machine the script accepts;
//   - mktemp makes a file, or with -d a directory, and prints its path;
//   - shasum hashes the file the script downloaded (through openssl), it does
//     not answer a fixed hash;
//   - sudo, killall and open only note the call, sleep waits 0.2 s, and
//     hdiutil fails, so no step after the mount runs and nothing on the
//     machine changes.
var macInstallShims = map[string]string{
	"uname":   `if [ "$1" = -m ]; then echo arm64; else echo Darwin; fi`,
	"mktemp":  `case " $* " in *" -d "*) mkdir "${0%/*}/mount.$$" && echo "${0%/*}/mount.$$" ;; *) : > "${0%/*}/dmg.$$" && echo "${0%/*}/dmg.$$" ;; esac`,
	"shasum":  `if [ "$1" = -a ]; then shift 2; fi; openssl dgst -sha256 -r "$1"`,
	"sudo":    `exit 0`,
	"sleep":   `exec /bin/sleep 0.2`,
	"hdiutil": `exit 1`,
	"killall": `exit 0`,
	"open":    `exit 0`,
}

// install-mac.sh: the DMG is mounted (and then copied into /Applications
// as root) only after it matched its published checksum. "hdiutil" is a
// fake that fails, so the script stops at the mount in the good case too;
// nothing on this machine is touched. It runs on Linux too, with
// macInstallShims in place of the Mac's own commands.
func TestMacInstallScript_MountsOnlyWhatItCouldCheck(t *testing.T) {
	skipUnlessScriptPlatform(t)
	for _, mode := range []sumMode{sumOK, sumMissing, sumWrong} {
		t.Run(mode.String(), func(t *testing.T) {
			srv := fakeControlPlane(t, mode)
			dir, calls := shimDir(t, macInstallShims)
			out, err := runScript(t, "bash", generateMacInstallScript(srv.URL), dir+":"+os.Getenv("PATH"))
			if strings.Contains(withoutComments(generateMacInstallScript(srv.URL)), "/Volumes/") {
				t.Fatal("the app must be copied from the mount point the script made, not from a fixed /Volumes path: another volume of that name may be mounted there")
			}
			mounted := strings.Contains(readCalls(t, calls), "hdiutil attach")
			if mounted && !strings.Contains(readCalls(t, calls), "-mountpoint ") {
				t.Fatalf("the DMG must be mounted at a mount point of the script's own:\n%s", readCalls(t, calls))
			}
			if err == nil {
				t.Fatalf("the fake hdiutil fails, so the script must fail:\n%s", out)
			}
			if mode == sumOK {
				if !mounted || !strings.Contains(out, "Checksum verified.") {
					t.Fatalf("a DMG that matches its checksum must be mounted: mounted=%v\n%s", mounted, out)
				}
				return
			}
			if mounted || !strings.Contains(out, "Nothing was installed.") {
				t.Fatalf("mounted a DMG without a matching checksum: mounted=%v\n%s", mounted, out)
			}
		})
	}
}

// A .sha256 that arrives empty must not pass. When the hash tool prints
// nothing too, both values are "" and equal, so the comparison alone would
// let the DMG through; the "-z" test is what refuses it.
func TestMacInstallScript_RefusesAnEmptyChecksum(t *testing.T) {
	skipUnlessScriptPlatform(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			return // 200 with an empty body
		}
		w.Write(installPayload)
	}))
	t.Cleanup(srv.Close)
	shims := map[string]string{}
	for name, body := range macInstallShims {
		shims[name] = body
	}
	shims["shasum"] = `exit 0` // prints nothing
	dir, calls := shimDir(t, shims)
	out, err := runScript(t, "bash", generateMacInstallScript(srv.URL), dir+":"+os.Getenv("PATH"))
	if err == nil {
		t.Fatalf("an empty checksum must stop the script:\n%s", out)
	}
	if c := readCalls(t, calls); strings.Contains(c, "hdiutil attach") || strings.Contains(c, "/usr/bin/ditto") {
		t.Fatalf("mounted or copied the DMG without a checksum:\n%s", c)
	}
	if strings.Contains(out, "Checksum verified.") || !strings.Contains(out, "Nothing was installed.") {
		t.Fatalf("the refusal must say that nothing was installed, and must not say verified:\n%s", out)
	}
}

// With "Run in the background" on, install-mac.sh copies the app's hop-agent
// over the service's, /usr/local/bin/hop-agent. hop-agent update can put the
// service ahead of the newest DMG: while a release's macOS build is still
// uploading, or after it failed, /download/desktop serves the release
// before, and the copy took the service back to it (review of 2026-12-03).
// The script runs for real, with its fixed paths pointed into a directory of
// the test's own; a "sudo" for anything outside it fails.
func TestMacInstallScript_NeverTakesTheServiceBack(t *testing.T) {
	skipUnlessScriptPlatform(t)
	for _, c := range []struct {
		name, service, app string
		replaced           bool
	}{
		{"app older", "v0.11.35", "v0.11.34", false},
		{"app older by number, not by text", "v0.11.10", "v0.11.9", false},
		{"app older by major", "v1.0.0", "v0.99.99", false},
		{"same release", "v0.11.35", "v0.11.35", true},
		{"app newer", "v0.11.34", "v0.11.35", true},
		{"app newer by number, not by text", "v0.11.9", "v0.11.10", true},
		{"service is a dev build", "dev", "v0.11.35", true},
		{"app is not a release", "v0.11.35", "dev", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := fakeControlPlane(t, sumOK)
			root := t.TempDir()
			// The paths go into the script unquoted, as the real ones are:
			// a space would split one and send a write outside root.
			if strings.ContainsAny(root, " \t\n'\"$`\\;&|()<>*?[]{}!#~") {
				t.Fatalf("the test's directory %q has a space or a character the shell reads; point TMPDIR at a path without them", root)
			}
			agent := func(v string) []byte { return []byte("#!/bin/sh\necho \"hop-agent " + v + " (abc)\"\n") }
			service := filepath.Join(root, "usr", "local", "bin", "hop-agent")
			plist := filepath.Join(root, "Library", "LaunchDaemons", "com.hopssh.agent.plist")
			for _, f := range []struct {
				path string
				body []byte
			}{{service, agent(c.service)}, {plist, nil}} {
				if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f.path, f.body, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			script := strings.NewReplacer(
				"/Applications/hopssh.app", root+"/Applications/hopssh.app",
				"/Library/LaunchDaemons/", root+"/Library/LaunchDaemons/",
				"/usr/local/bin/hop-agent", root+"/usr/local/bin/hop-agent",
				"/usr/bin/ditto", "ditto",
			).Replace(generateMacInstallScript(srv.URL))
			code := withoutComments(script)
			for _, p := range []string{"/Applications/", "/Library/", "/usr/local/"} {
				if strings.Count(code, p) != strings.Count(code, root+p) {
					t.Fatalf("the script names %s outside the test's directory; point it in before running", p)
				}
			}
			if strings.Contains(code, "/usr/bin/ditto") {
				t.Fatal("the script calls /usr/bin/ditto; point it at the stand-in before running")
			}

			shims := map[string]string{}
			for name, body := range macInstallShims {
				shims[name] = body
			}
			shims["sudo"] = `case "$1" in -v|-n|launchctl) exit 0 ;; esac
case "$*" in *'` + root + `'*) exec "$@" ;; esac
echo "sudo outside the test's directory: $*" >&2; exit 1`
			// "Mounts" the DMG: the app it holds, with a hop-agent of c.app.
			shims["hdiutil"] = `[ "$1" = attach ] || exit 0
for a; do mnt=$a; done
mkdir -p "$mnt/hopssh.app/Contents/Resources/binaries"
printf '#!/bin/sh\necho "hop-agent %s (abc)"\n' '` + c.app + `' > "$mnt/hopssh.app/Contents/Resources/binaries/hop-agent"
chmod 755 "$mnt/hopssh.app/Contents/Resources/binaries/hop-agent"`
			shims["ditto"] = `shift; mkdir -p "${2%/*}" && cp -R "$1" "$2"`
			shims["xattr"] = `exit 0`
			shims["launchctl"] = `exit 0`
			// macOS's codesign, which the test's system may not have: the
			// stand-in agent is a script, there is nothing to sign.
			shims["codesign"] = `exit 0`
			dir, calls := shimDir(t, shims)

			out, err := runScript(t, "bash", script, dir+":"+os.Getenv("PATH"))
			if err != nil {
				t.Fatalf("the install failed: %v\n%s", err, out)
			}
			if _, err := os.Stat(filepath.Join(root, "Applications", "hopssh.app", "Contents", "Resources", "binaries", "hop-agent")); err != nil {
				t.Fatalf("the app was not installed: %v\n%s", err, out)
			}
			b, err := os.ReadFile(service)
			if err != nil {
				t.Fatal(err)
			}
			now := strings.TrimPrefix(strings.Fields(string(b))[3], `"`)
			kicked := strings.Contains(readCalls(t, calls), "launchctl kickstart")
			if c.replaced {
				if now != c.app || !kicked {
					t.Fatalf("the service must get the app's %s and be restarted: has %s, restarted=%v\n%s", c.app, now, kicked, out)
				}
				return
			}
			if now != c.service || kicked {
				t.Fatalf("the service at %s was replaced by the app's older %s (now %s, restarted=%v)\n%s", c.service, c.app, now, kicked, out)
			}
			if !strings.Contains(out, c.service) || !strings.Contains(out, c.app) {
				t.Errorf("the output must say why the service was kept (both versions):\n%s", out)
			}
		})
	}
}

// A failure after "sudo -v" must not leave behind the loop that keeps sudo's
// credentials fresh. Until 2026-12-03 the temporary files were made after
// the loop started and before the trap that ends it, so a failed mktemp left
// it running for good, outside the script (review of PR 26). The script runs
// in its own process group, which the test kills when it ends.
func TestMacInstallScript_LeavesNoSudoLoopBehind(t *testing.T) {
	skipUnlessScriptPlatform(t)
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	shims := map[string]string{}
	for name, body := range macInstallShims {
		shims[name] = body
	}
	shims["mktemp"] = `exit 1`
	dir, calls := shimDir(t, shims)
	// A file, not a pipe: a loop left running would hold a pipe open, and
	// Wait would not return.
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command(sh)
	cmd.Stdin = strings.NewReader(generateMacInstallScript("http://127.0.0.1:1"))
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	if err := cmd.Wait(); err == nil {
		t.Fatal("mktemp fails, so the script must fail")
	}
	before := strings.Count(readCalls(t, calls), "sudo -n true")
	// The stand-in sleep waits 0.2 s, so a loop left running calls sudo
	// about five times in a second.
	time.Sleep(time.Second)
	if after := strings.Count(readCalls(t, calls), "sudo -n true"); after != before {
		b, _ := os.ReadFile(out.Name())
		t.Fatalf("the loop that keeps sudo's credentials fresh still runs after the script failed (%d calls, then %d a second later)\n%s", before, after, b)
	}
}

func TestDownloadDesktop_ServesTheChecksumOfTheDMG(t *testing.T) {
	if !validDesktopChecksum("hopssh-macos-aarch64.dmg.sha256") {
		t.Error("the checksum of the macOS DMG must be downloadable")
	}
	for _, bad := range []string{"hopssh-macos-aarch64.dmg.sha256.sha256", "evil.sha256", ".sha256", "hopssh-macos-aarch64.dmg"} {
		if validDesktopChecksum(bad) {
			t.Errorf("%q must not be accepted as a checksum file", bad)
		}
	}
}

// The file install-mac.sh asks for has to exist in the release.
func TestDesktopReleasePublishesTheChecksum(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release-desktop.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "shasum -a 256 hopssh-macos-aarch64.dmg > hopssh-macos-aarch64.dmg.sha256"; !strings.Contains(string(b), want) {
		t.Errorf("release-desktop.yml must create the checksum of the DMG; missing %q", want)
	}
	// The build hands it over and the uploader uploads it; that the two
	// lists agree is TestReleaseWorkflows_DesktopUpdatesSignedApart's.
	if !slices.Contains(workflowDesktopFiles(t), "hopssh-macos-aarch64.dmg.sha256") {
		t.Error("release-desktop.yml must upload the checksum of the DMG")
	}
}

// expandBraces expands the groups of a name: "x-{a|b}.deb" gives "x-a.deb"
// and "x-b.deb".
func expandBraces(s string) []string {
	open := strings.IndexByte(s, '{')
	if open < 0 {
		return []string{s}
	}
	end := open + strings.IndexByte(s[open:], '}')
	var out []string
	for _, alt := range strings.Split(s[open+1:end], "|") {
		out = append(out, expandBraces(s[:open]+alt+s[end+1:])...)
	}
	return out
}

// The 400 lists the names the route accepts and no others. Each candidate
// name the patterns can make is accepted exactly when the message lists it.
func TestDownloadDesktop_RefusalListsExactlyTheAcceptedAssets(t *testing.T) {
	h := handlerWith("v9.9.9")
	r := chi.NewRouter()
	r.Get("/download/desktop/{asset}", h.DownloadDesktop)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/download/desktop/hopssh-nope.dmg", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d for a name that is not an asset, want 400", w.Code)
	}
	_, list, found := strings.Cut(w.Body.String(), "Expected one of: ")
	if !found {
		t.Fatalf("the 400 does not list the accepted names: %q", w.Body.String())
	}
	listed := map[string]bool{}
	for _, item := range strings.Split(strings.TrimSpace(list), ", ") {
		for _, name := range expandBraces(item) {
			listed[name] = true
		}
	}
	for name := range listed {
		if !(validDesktopAsset.MatchString(name) || validDesktopChecksum(name)) {
			t.Errorf("the 400 lists %q, which the route does not accept", name)
		}
	}
	candidates := append(
		expandBraces("hopssh-{macos|windows|linux}-{x86_64|aarch64}.{dmg|msi|exe|AppImage|deb|rpm|dmg.sha256}"),
		expandBraces("hopssh-{macos|windows|linux}-{x86_64|aarch64}-setup.exe")...)
	for _, name := range candidates {
		accepted := validDesktopAsset.MatchString(name) || validDesktopChecksum(name)
		if accepted != listed[name] {
			t.Errorf("%s: accepted=%v but listed=%v in the 400", name, accepted, listed[name])
		}
	}
}

func TestDownloadDesktop_RedirectsToTheChecksum(t *testing.T) {
	h := handlerWith("v9.9.9")
	r := chi.NewRouter()
	r.Get("/download/desktop/{asset}", h.DownloadDesktop)
	for path, want := range map[string]int{
		"/download/desktop/hopssh-macos-aarch64.dmg.sha256": http.StatusFound,
		"/download/desktop/hopssh-macos-aarch64.dmg":        http.StatusFound,
		"/download/desktop/evil.sha256":                     http.StatusBadRequest,
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Errorf("GET %s: status %d, want %d", path, w.Code, want)
		}
		if want == http.StatusFound {
			if loc, tail := w.Header().Get("Location"), "/v9.9.9/"+filepath.Base(path); !strings.HasSuffix(loc, tail) {
				t.Errorf("GET %s redirects to %q, want it to end in %q", path, loc, tail)
			}
		}
	}
}

// scripts/install.sh, run with no --version, has to find the latest
// release itself. Until December 2026 it looked for "tag_name":" and
// GitHub writes "tag_name": " (a space after the colon), so the line the
// README gives for a new control plane always stopped with "Could not
// determine latest version".
func TestStandaloneInstallScript_FindsTheLatestRelease(t *testing.T) {
	skipUnlessScriptPlatform(t)
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const api = `https://api.github.com/repos/${GITHUB_REPO}/releases/latest`
	const base = `DOWNLOAD_BASE="https://github.com/${GITHUB_REPO}/releases/download/${VERSION}"`
	if strings.Count(string(b), api) != 1 || strings.Count(string(b), base) != 1 {
		t.Fatalf("scripts/install.sh no longer has one %q and one %q", api, base)
	}
	srv := fakeControlPlane(t, sumOK)
	script := strings.Replace(string(b), api, srv.URL+"/repos/${GITHUB_REPO}/releases/latest", 1)
	script = strings.Replace(script, base, `DOWNLOAD_BASE="`+srv.URL+`/download"`, 1)
	dir, calls := shimDir(t, installShims)
	out, err := runScript(t, "bash", script, dir+":"+os.Getenv("PATH"))
	if err != nil || !strings.Contains(out, "Installing hopssh v9.9.9") || !strings.Contains(readCalls(t, calls), "install -m 755") {
		t.Fatalf("did not find and install the latest release (err=%v):\n%s", err, out)
	}
}

// recordingControlPlane is fakeControlPlane that also keeps the path and
// query of every request.
func recordingControlPlane(t *testing.T, mode sumMode) (*httptest.Server, func() []string) {
	t.Helper()
	inner := fakeControlPlane(t, mode)
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// "--version v1.2.3" has to download v1.2.3, the file and its checksums
// alike. Until December 2026 the script the server sends printed the
// version and downloaded the latest.
func TestInstallScript_DownloadsTheVersionAskedFor(t *testing.T) {
	skipUnlessScriptPlatform(t)
	bin := "hop-agent-" + runtime.GOOS + "-" + runtime.GOARCH
	for _, tc := range []struct {
		args string
		want []string // requests that must be made
		not  string   // and what no request may contain
	}{
		{"--version v1.2.3", []string{"/download/" + bin + "?version=v1.2.3", "/download/SHA256SUMS?version=v1.2.3"}, "/version"},
		// No --version: the latest, as before. The server's /version may
		// name a build of its own that was never released, so it is shown
		// but not asked for.
		{"", []string{"/version", "/download/" + bin, "/download/SHA256SUMS"}, "version="},
	} {
		for _, shell := range []string{"sh", "bash"} {
			if exec.Command(shell, "-c", "set -o pipefail").Run() != nil {
				t.Logf("%s on this machine cannot run install.sh (no pipefail); checked with the other shell only", shell)
				continue
			}
			t.Run(shell+"/"+tc.args, func(t *testing.T) {
				srv, seen := recordingControlPlane(t, sumOK)
				dir, calls := shimDir(t, installShims)
				script := "set -- " + tc.args + "\n" + generateInstallScript(srv.URL)
				out, err := runScript(t, shell, script, dir+":"+os.Getenv("PATH"))
				if err != nil || !strings.Contains(readCalls(t, calls), "install -m 755") {
					t.Fatalf("install failed (err=%v):\n%s", err, out)
				}
				got := seen()
				for _, w := range tc.want {
					if !slices.Contains(got, w) {
						t.Errorf("no request for %s; requests: %q", w, got)
					}
				}
				for _, g := range got {
					if strings.Contains(g, tc.not) && !slices.Contains(tc.want, g) {
						t.Errorf("request %s should not have been made; requests: %q", g, got)
					}
				}
			})
		}
	}
}

// A --version that is not a release tag stops both scripts before anything
// is downloaded, with the form it wants. The server refuses it too, but the
// script would only say "check that the control plane is running"; and a
// --version with nothing after it stopped bash with "unbound variable".
func TestInstallScripts_RefuseAVersionThatIsNotATag(t *testing.T) {
	skipUnlessScriptPlatform(t)
	standalone, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The standalone script asks the fake server instead of GitHub, so a
	// request it should not make is seen and goes nowhere.
	const base = `DOWNLOAD_BASE="https://github.com/${GITHUB_REPO}/releases/download/${VERSION}"`
	if strings.Count(string(standalone), base) != 1 {
		t.Fatalf("scripts/install.sh no longer has one %q", base)
	}
	for _, args := range []string{"--version 0.11.33", "--version v0.11", "--version 'v1.2.3{a,b}'", "--version"} {
		for name, script := range map[string]func(string) string{
			"served": generateInstallScript,
			"standalone": func(url string) string {
				return strings.Replace(string(standalone), base, `DOWNLOAD_BASE="`+url+`/download"`, 1)
			},
		} {
			t.Run(name+"/"+args, func(t *testing.T) {
				srv, seen := recordingControlPlane(t, sumOK)
				dir, calls := shimDir(t, installShims)
				out, err := runScript(t, "bash", "set -- "+args+"\n"+script(srv.URL), dir+":"+os.Getenv("PATH"))
				if err == nil || strings.Contains(readCalls(t, calls), "install -m 755") {
					t.Fatalf("installed with %s (err=%v):\n%s", args, err, out)
				}
				if !strings.Contains(out, "release tag such as v0.11.33") || len(seen()) > 0 {
					t.Fatalf("with %s: want the expected form named and no request; requests %q:\n%s", args, seen(), out)
				}
			})
		}
	}
}

// What scripts/install.sh tells people to type has to work: "| sh" stops
// at its first line where sh is dash, get.hopssh.com has never resolved,
// and GITHUB_TOKEN helps only if the script sends it.
func TestStandaloneInstallScript_TellsWhatWorks(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if regexp.MustCompile(`\| sh\b`).MatchString(s) || strings.Contains(s, "get.hopssh.com") {
		t.Error(`scripts/install.sh tells people to pipe it to sh, or names get.hopssh.com`)
	}
	if !strings.Contains(s, "/install.ps1 | iex") {
		t.Error("scripts/install.sh, run on Windows, does not name install.ps1")
	}
	if strings.Contains(s, "GITHUB_TOKEN") && !strings.Contains(s, "Authorization: Bearer ${GITHUB_TOKEN}") {
		t.Error("scripts/install.sh mentions GITHUB_TOKEN but never sends it")
	}
}

func TestDownload_RedirectsToTheVersionAskedFor(t *testing.T) {
	h := handlerWith("v9.9.9")
	r := chi.NewRouter()
	r.Get("/download/SHA256SUMS", h.DownloadChecksums)
	r.Get("/download/{binary}", h.Download)
	for path, want := range map[string]string{
		"/download/hop-agent-linux-amd64":                "/v9.9.9/hop-agent-linux-amd64",
		"/download/hop-agent-linux-amd64?version=v1.2.3": "/v1.2.3/hop-agent-linux-amd64",
		"/download/SHA256SUMS":                           "/v9.9.9/SHA256SUMS",
		"/download/SHA256SUMS?version=v1.2.3":            "/v1.2.3/SHA256SUMS",
		"/download/SHA256SUMS?version=v10.20.30":         "/v10.20.30/SHA256SUMS",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if loc := w.Header().Get("Location"); w.Code != http.StatusFound || loc != githubDownloadURL+want {
			t.Errorf("GET %s: %d %q, want a redirect to %q", path, w.Code, loc, githubDownloadURL+want)
		}
	}
	// Anything but a release tag is refused, not quietly replaced by the
	// latest: the script would install something it was not asked for.
	// An empty one too: "?version=$V" with V unset.
	for _, path := range []string{
		"/download/hop-agent-linux-amd64?version=",
		"/download/hop-agent-linux-amd64?version=latest",
		"/download/hop-agent-linux-amd64?version=1.2.3",
		"/download/hop-agent-linux-amd64?version=v1.2",
		"/download/hop-agent-linux-amd64?version=v1.2.3%2F..%2F..%2Fevil",
		"/download/hop-agent-linux-amd64?version=v1.2.3%0A",
		"/download/SHA256SUMS?version=v1.2.3-x",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s: %d %q, want 400", path, w.Code, w.Header().Get("Location"))
		}
	}
}
