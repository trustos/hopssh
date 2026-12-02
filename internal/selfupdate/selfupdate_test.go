package selfupdate

import (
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
)

// The update is tried for real: the helper process is a copy of this test
// binary that updates itself. Its component is "e2e", which has no service to
// restart.
func TestMain(m *testing.M) {
	endpoint := os.Getenv("SELFUPDATE_E2E_ENDPOINT")
	if endpoint == "" {
		os.Exit(m.Run())
	}
	release, err := Check("e2e", endpoint)
	if err == nil && release != nil {
		err = Apply("e2e", release, endpoint)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestE2E_Update(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a copy of the test binary")
	}
	const newBinary = "the new version"
	name := fmt.Sprintf("hop-e2e-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	sum := sha256.Sum256([]byte(newBinary))
	good := hex.EncodeToString(sum[:])

	for _, tc := range []struct {
		what    string
		version string
		binary  func(http.ResponseWriter)
		sums    func(http.ResponseWriter)
		updated bool
		failed  bool
	}{
		{what: "verified", sums: text("%s  hop-e2e-other-arch\n%s  %s\n", strings.Repeat("0", 64), good, name), updated: true},
		{what: "already up to date", version: "dev", sums: text("%s  %s\n", good, name)},
		{what: "wrong checksum", sums: text("%s  %s\n", strings.Repeat("0", 64), name), failed: true},
		{what: "no checksums", sums: status(404), failed: true},
		{what: "checksums unavailable", sums: status(502), failed: true},
		{what: "checksums unreachable", sums: hangUp, failed: true},
		{what: "checksums cut off", sums: cutOff, failed: true},
		{what: "not in the checksums", sums: text("%s  hop-e2e-other-arch\n", good), failed: true},
		{what: "a name that only ends alike", sums: text("%s  evil-%s\n", good, name), failed: true},
		{what: "empty checksum", sums: text("  %s\n", name), failed: true},
		{what: "no such binary", binary: status(404), sums: text("%s  %s\n", good, name), failed: true},
		{what: "download cut off", binary: cutOff, sums: text("%s  %s\n", good, name), failed: true},
	} {
		t.Run(tc.what, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
				if tc.version == "" {
					tc.version = "v999.0.0"
				}
				fmt.Fprintf(w, `{"version":%q}`, tc.version)
			})
			mux.HandleFunc("/download/"+name, func(w http.ResponseWriter, _ *http.Request) {
				if tc.binary != nil {
					tc.binary(w)
					return
				}
				fmt.Fprint(w, newBinary)
			})
			mux.HandleFunc("/download/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) { tc.sums(w) })
			server := httptest.NewServer(mux)
			defer server.Close()

			dir := t.TempDir()
			exe := filepath.Join(dir, "hop-e2e")
			if runtime.GOOS == "windows" {
				exe += ".exe"
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			old, err := os.ReadFile(self)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, old, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe)
			cmd.Env = append(os.Environ(), "SELFUPDATE_E2E_ENDPOINT="+server.URL)
			out, err := cmd.CombinedOutput()
			if failed := err != nil; failed != tc.failed {
				t.Errorf("failed %v, want %v\n%s", failed, tc.failed, out)
			}

			now, err := os.ReadFile(exe)
			if err != nil {
				t.Fatal(err)
			}
			if updated := string(now) == newBinary; updated != tc.updated {
				t.Errorf("replaced %v, want %v\n%s", updated, tc.updated, out)
			} else if !updated && string(now) != string(old) {
				t.Error("the program is now neither the old nor the new one")
			}
			if info, err := os.Stat(exe); err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
				t.Errorf("not executable: %v %v", info, err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "hop-update-*")); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// The binary and its checksums come from the release the update is to: the
// one /version named, or the one --version asked for. Without ?version= a
// control plane sends its newest, which hop-agent update --version v0.11.33
// then installed while it said it installed v0.11.33.
func TestDownloadURLs_NameTheRelease(t *testing.T) {
	const cp, bin = "https://cp.example", "hop-agent-linux-arm64"
	const gh = "https://github.com/trustos/hopssh/releases/download"
	for _, tc := range []struct {
		release        Release
		endpoint       string
		binary, checks string
	}{
		{Release{"v0.11.33", "control-plane"}, cp,
			cp + "/download/" + bin + "?version=v0.11.33", cp + "/download/SHA256SUMS?version=v0.11.33"},
		{Release{"v10.20.30", "control-plane"}, cp,
			cp + "/download/" + bin + "?version=v10.20.30", cp + "/download/SHA256SUMS?version=v10.20.30"},
		// Not a release tag: a control plane would refuse it, so it is not sent.
		{Release{"dev", "control-plane"}, cp, cp + "/download/" + bin, cp + "/download/SHA256SUMS"},
		{Release{"v0.11.33-dirty", "control-plane"}, cp, cp + "/download/" + bin, cp + "/download/SHA256SUMS"},
		{Release{"v0.11.33&x=1", "control-plane"}, cp, cp + "/download/" + bin, cp + "/download/SHA256SUMS"},
		{Release{"v0.11.33", "github"}, cp, gh + "/v0.11.33/" + bin, gh + "/v0.11.33/SHA256SUMS"},
		{Release{"v0.11.33", "control-plane"}, "", gh + "/v0.11.33/" + bin, gh + "/v0.11.33/SHA256SUMS"},
	} {
		binary, checks := downloadURLs(&tc.release, tc.endpoint, bin)
		if binary != tc.binary || checks != tc.checks {
			t.Errorf("%+v from %q:\n got %s\n     %s\nwant %s\n     %s", tc.release, tc.endpoint, binary, checks, tc.binary, tc.checks)
		}
	}
}

// An update is a newer version, never an older one: /version names the
// newest release whose binaries are all up, and the agent of a desktop
// app whose DMG came first is newer than that.
func TestIsUpdate(t *testing.T) {
	for _, tc := range []struct {
		offered, current string
		want             bool
	}{
		{"v0.11.34", "v0.11.33", true},
		{"v0.11.33", "v0.11.34", false}, // a downgrade
		{"v0.11.34", "v0.11.34", false},
		{"v0.11.10", "v0.11.9", true}, // by number, not by text
		{"v0.11.9", "v0.11.10", false},
		{"v1.0.0", "v0.99.99", true},
		{"v0.11.35", "v0.11.34-3-gdeadbee-dirty", true},
		{"v0.11.34", "v0.11.34-dirty", false}, // a build of that release
		{"v0.11.33", "v0.11.34-dirty", false},
		// A leading zero is still the number, as the server reads it.
		{"v0.11.09", "v0.11.10", false},
		{"v0.11.10", "v0.11.09", true},
		// Not versions: any other name is an update, as before.
		{"v0.11.34", "dev", true},
		{"dev", "dev", false},
		{"main", "v0.11.34", true},
		{"", "v0.11.34", false},
		{"v0.11", "v0.11.34", true},
		{"v0.11.+3", "v0.11.34", true},
	} {
		if got := isUpdate(tc.offered, tc.current); got != tc.want {
			t.Errorf("isUpdate(%q, %q) = %v, want %v", tc.offered, tc.current, got, tc.want)
		}
	}
}

func text(format string, args ...any) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { fmt.Fprintf(w, format, args...) }
}

func status(code int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { http.Error(w, "test", code) }
}

// hangUp closes the connection without an answer.
func hangUp(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	conn.Close()
}

// cutOff breaks the connection in the middle of the answer.
func cutOff(w http.ResponseWriter) {
	w.Header().Set("Content-Length", "1000")
	fmt.Fprint(w, "half of it")
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}
