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
	"runtime"
	"strings"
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

// "curl … | sh" is what the dashboard and the docs tell people to run, so
// the script is run by sh as well as by bash.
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
	for _, want := range []string{
		"shasum -a 256 hopssh-macos-aarch64.dmg > hopssh-macos-aarch64.dmg.sha256",
		"clients/desktop/src-tauri/target/release/bundle/dmg/hopssh-macos-aarch64.dmg.sha256\n",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("release-desktop.yml must create and upload the checksum of the DMG; missing %q", want)
		}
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
	h := &DistributionHandler{cachedVersion: "v9.9.9", cachedAt: time.Now()}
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
	h := &DistributionHandler{cachedVersion: "v9.9.9", cachedAt: time.Now()}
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
