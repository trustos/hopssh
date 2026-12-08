package selfupdate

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
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// The update is tried for real: the helper process is a copy of this test
// binary that updates itself. Its component is "e2e", which has no service to
// restart. It trusts the release key SELFUPDATE_E2E_KEY names, or the ones
// compiled in when it names none, and finds GitHub at SELFUPDATE_E2E_GITHUB.
func TestMain(m *testing.M) {
	endpoint := os.Getenv("SELFUPDATE_E2E_ENDPOINT")
	if endpoint == "" {
		os.Exit(m.Run())
	}
	switch line := os.Getenv("SELFUPDATE_E2E_KEY"); line {
	case "":
	case "none": // a build whose keys/ holds no key
		releaseKeys = func() ([]publicKey, error) { return loadKeys(fstest.MapFS{}) }
	default:
		k, err := parsePublicKey(line)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		releaseKeys = func() ([]publicKey, error) { return []publicKey{k}, nil }
	}
	githubDownloads = os.Getenv("SELFUPDATE_E2E_GITHUB")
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
	zeros := strings.Repeat("0", 64)
	sums := fmt.Sprintf("%s  hop-e2e-other-arch\n%s  %s\n", zeros, good, name)

	key, other := newTestKey(t), newTestKey(t)
	signedBy := func(k testKey, comment string) func(string, string) []byte {
		return func(sums, _ string) []byte { return k.sign([]byte(sums), comment, false) }
	}

	for _, tc := range []struct {
		what    string
		version string                            // what /version names; "" is v999.0.0
		binary  func(http.ResponseWriter)         // instead of the new binary
		sums    string                            // SHA256SUMS
		sumsErr func(http.ResponseWriter)         // instead of SHA256SUMS
		sig     func(sums, version string) []byte // nil: the release key signs sums for version
		sigErr  func(http.ResponseWriter)         // instead of the control plane's signature
		github  bool                              // GitHub has the signature
		noKey   bool                              // a build with no key in keys/
		updated bool
		failed  bool
		says    string // in the output of a failed update: why it failed
	}{
		{what: "verified", sums: sums, updated: true},
		{what: "already up to date", version: "dev", sums: sums},
		{what: "wrong checksum", sums: fmt.Sprintf("%s  %s\n", zeros, name), failed: true, says: "checksum verification failed"},
		{what: "no checksums", sumsErr: status(404), failed: true, says: "cannot fetch checksums: HTTP 404"},
		{what: "checksums unavailable", sumsErr: status(502), failed: true, says: "cannot fetch checksums: HTTP 502"},
		{what: "checksums unreachable", sumsErr: hangUp, failed: true, says: "cannot fetch checksums: Get"},
		{what: "checksums cut off", sumsErr: cutOff, failed: true, says: "unexpected EOF"},
		{what: "not in the checksums", sums: fmt.Sprintf("%s  hop-e2e-other-arch\n", good), failed: true, says: "no checksum for"},
		{what: "a name that only ends alike", sums: fmt.Sprintf("%s  evil-%s\n", good, name), failed: true, says: "no checksum for"},
		{what: "empty checksum", sums: fmt.Sprintf("  %s\n", name), failed: true, says: "no checksum for"},
		{what: "no such binary", binary: status(404), sums: sums, failed: true, says: "download failed (HTTP 404)"},
		{what: "download cut off", binary: cutOff, sums: sums, failed: true, says: "download interrupted"},

		// The signature of SHA256SUMS.
		{what: "signed by a key it does not trust", sums: sums, sig: signedBy(other, "hopssh v999.0.0 SHA256SUMS"), failed: true, says: "which this build does not trust"},
		{what: "signed for another release", sums: sums, sig: signedBy(key, "hopssh v998.0.0 SHA256SUMS"), failed: true, says: "signed as \"hopssh v998.0.0 SHA256SUMS\", not \"hopssh v999.0.0 SHA256SUMS\""},
		{what: "signed as another file", sums: sums, sig: signedBy(key, "hopssh v999.0.0 install.sh"), failed: true, says: "signed as \"hopssh v999.0.0 install.sh\""},
		{what: "a signature of other checksums", sums: sums, sig: func(s, v string) []byte {
			return key.sign([]byte(s+"\n"), "hopssh "+v+" SHA256SUMS", false)
		}, failed: true, says: "does not match the file"},
		{what: "the signed version changed afterwards", sums: sums, sig: func(s, _ string) []byte {
			return bytes.Replace(key.sign([]byte(s), "hopssh v998.0.0 SHA256SUMS", false), []byte("v998.0.0"), []byte("v999.0.0"), 1)
		}, failed: true, says: "the trusted comment is not the one key"},
		{what: "the legacy kind", sums: sums, sig: func(s, v string) []byte {
			return key.sign([]byte(s), "hopssh "+v+" SHA256SUMS", true)
		}, failed: true, says: "a signature of the legacy kind"},
		{what: "no signature anywhere", sums: sums, sigErr: status(404), failed: true, says: "cannot fetch the signature of the checksums: HTTP 404"},
		{what: "signature unreachable", sums: sums, sigErr: hangUp, failed: true, says: "cannot fetch the signature of the checksums: Get"},
		{what: "an older control plane, the signature from GitHub", sums: sums, sigErr: status(400), github: true, updated: true},
		{what: "a control plane that is down for it, the signature from GitHub", sums: sums, sigErr: hangUp, github: true, updated: true},
		{what: "not a release", version: "v999.0.0-rc1", sums: sums, failed: true, says: "is not a release (vX.Y.Z)"},
		{what: "a build with no release key", sums: sums, noKey: true, failed: true, says: "this build has no release key"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			if tc.version == "" {
				tc.version = "v999.0.0"
			}
			if tc.sig == nil {
				tc.sig = func(s, v string) []byte { return key.sign([]byte(s), "hopssh "+v+" SHA256SUMS", false) }
			}
			mux := http.NewServeMux()
			mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"version":%q}`, tc.version)
			})
			mux.HandleFunc("/download/"+name, func(w http.ResponseWriter, _ *http.Request) {
				if tc.binary != nil {
					tc.binary(w)
					return
				}
				fmt.Fprint(w, newBinary)
			})
			mux.HandleFunc("/download/SHA256SUMS", func(w http.ResponseWriter, _ *http.Request) {
				if tc.sumsErr != nil {
					tc.sumsErr(w)
					return
				}
				fmt.Fprint(w, tc.sums)
			})
			mux.HandleFunc("/download/SHA256SUMS.minisig", func(w http.ResponseWriter, _ *http.Request) {
				if tc.sigErr != nil {
					tc.sigErr(w)
					return
				}
				w.Write(tc.sig(tc.sums, tc.version))
			})
			mux.HandleFunc("/gh/"+tc.version+"/SHA256SUMS.minisig", func(w http.ResponseWriter, _ *http.Request) {
				if !tc.github {
					http.NotFound(w, nil)
					return
				}
				w.Write(tc.sig(tc.sums, tc.version))
			})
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
			cmd.Env = append(os.Environ(), "SELFUPDATE_E2E_ENDPOINT="+server.URL, "SELFUPDATE_E2E_GITHUB="+server.URL+"/gh")
			if tc.noKey {
				cmd.Env = append(cmd.Env, "SELFUPDATE_E2E_KEY=none")
			} else {
				cmd.Env = append(cmd.Env, "SELFUPDATE_E2E_KEY="+key.pubLine())
			}
			out, err := cmd.CombinedOutput()
			if failed := err != nil; failed != tc.failed {
				t.Errorf("failed %v, want %v\n%s", failed, tc.failed, out)
			}
			// A failure counts only for its own reason: a case that fails for
			// another tests nothing (with a key in keys/, the no-key case
			// failed on "does not trust").
			if tc.failed && (tc.says == "" || !strings.Contains(string(out), tc.says)) {
				t.Errorf("the output does not say %q\n%s", tc.says, out)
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
			t.Logf("%s", out)
		})
	}
}

// The binary, its checksums and their signature come from the release the
// update is to: the one /version named, or the one --version asked for.
// Without ?version= a control plane sends its newest, which hop-agent update
// --version v0.11.33 then installed while it said it installed v0.11.33. The
// signature is also looked for on GitHub, for control planes that do not
// serve it.
func TestDownloadURLs_NameTheRelease(t *testing.T) {
	const cp, bin = "https://cp.example", "hop-agent-linux-arm64"
	const gh = "https://github.com/trustos/hopssh/releases/download"
	for _, tc := range []struct {
		release        Release
		endpoint       string
		binary, checks string
		sigs           []string
	}{
		{Release{"v0.11.33", "control-plane"}, cp,
			cp + "/download/" + bin + "?version=v0.11.33", cp + "/download/SHA256SUMS?version=v0.11.33",
			[]string{cp + "/download/SHA256SUMS.minisig?version=v0.11.33", gh + "/v0.11.33/SHA256SUMS.minisig"}},
		{Release{"v10.20.30", "control-plane"}, cp,
			cp + "/download/" + bin + "?version=v10.20.30", cp + "/download/SHA256SUMS?version=v10.20.30",
			[]string{cp + "/download/SHA256SUMS.minisig?version=v10.20.30", gh + "/v10.20.30/SHA256SUMS.minisig"}},
		// Not a release tag: a control plane would refuse it, so it is not
		// sent. (Apply refuses such a version before it downloads.)
		{Release{"dev", "control-plane"}, cp, cp + "/download/" + bin, cp + "/download/SHA256SUMS",
			[]string{cp + "/download/SHA256SUMS.minisig"}},
		{Release{"v0.11.33-dirty", "control-plane"}, cp, cp + "/download/" + bin, cp + "/download/SHA256SUMS",
			[]string{cp + "/download/SHA256SUMS.minisig"}},
		{Release{"v0.11.33&x=1", "control-plane"}, cp, cp + "/download/" + bin, cp + "/download/SHA256SUMS",
			[]string{cp + "/download/SHA256SUMS.minisig"}},
		{Release{"v0.11.33", "github"}, cp, gh + "/v0.11.33/" + bin, gh + "/v0.11.33/SHA256SUMS",
			[]string{gh + "/v0.11.33/SHA256SUMS.minisig"}},
		{Release{"v0.11.33", "control-plane"}, "", gh + "/v0.11.33/" + bin, gh + "/v0.11.33/SHA256SUMS",
			[]string{gh + "/v0.11.33/SHA256SUMS.minisig"}},
	} {
		binary, checks, sigs := downloadURLs(&tc.release, tc.endpoint, bin)
		if binary != tc.binary || checks != tc.checks || !slices.Equal(sigs, tc.sigs) {
			t.Errorf("%+v from %q:\n got %s\n     %s\n     %s\nwant %s\n     %s\n     %s", tc.release, tc.endpoint, binary, checks, sigs, tc.binary, tc.checks, tc.sigs)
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
