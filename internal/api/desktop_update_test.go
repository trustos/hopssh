package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The desktop app's updater (tauri-plugin-updater) asks
// GET /desktop/update?target=&arch=&bundle=&current= with its platform, its
// kind of install and its version (docs/wiki/decisions/update-signing.md).
// The answer is 204 when there is nothing newer, else the newest release that
// has the platform's updater file and its signature: the version, where to
// download the file (through this control plane), and the signature itself,
// which the app checks against its compiled-in key before it installs.

// desktopSig is a .sig as the release has it: the base64 of a minisign
// signature file. The control plane does not verify it (the app does).
func desktopSig(file, version string) string {
	return base64.StdEncoding.EncodeToString([]byte("untrusted comment: signature from minisign secret key\n" +
		"RURSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUkpSUg==\n" +
		"trusted comment: timestamp:1765000000\tfile:" + file + "\tversion:" + version + "\n" +
		"QUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQQ==\n"))
}

// desktopUpdateFixtures: every file the updater installs, by the platform the
// plugin reports. The release workflow makes exactly these
// (TestReleaseWorkflows_DesktopUpdaterFilesSigned).
var desktopUpdateFixtures = map[string]string{
	"target=darwin&arch=aarch64&bundle=app":    "hopssh-macos-aarch64.app.tar.gz",
	"target=windows&arch=x86_64&bundle=nsis":   "hopssh-windows-x86_64-setup.exe",
	"target=windows&arch=x86_64&bundle=msi":    "hopssh-windows-x86_64.msi",
	"target=windows&arch=aarch64&bundle=nsis":  "hopssh-windows-aarch64-setup.exe",
	"target=windows&arch=aarch64&bundle=msi":   "hopssh-windows-aarch64.msi",
	"target=linux&arch=x86_64&bundle=appimage": "hopssh-linux-x86_64.AppImage",
	"target=linux&arch=x86_64&bundle=deb":      "hopssh-linux-x86_64.deb",
	"target=linux&arch=x86_64&bundle=rpm":      "hopssh-linux-x86_64.rpm",
	"target=linux&arch=aarch64&bundle=deb":     "hopssh-linux-aarch64.deb",
	"target=linux&arch=aarch64&bundle=rpm":     "hopssh-linux-aarch64.rpm",
}

// wrap breaks base64 into lines of 64, as base64(1) does without -w0.
func wrap(s string) string {
	var b strings.Builder
	for len(s) > 64 {
		b.WriteString(s[:64] + "\n")
		s = s[64:]
	}
	b.WriteString(s)
	return b.String()
}

// updaterFiles is every updater file and its signature.
func updaterFiles() []string {
	var out []string
	for _, f := range desktopUpdateFixtures {
		out = append(out, f, f+".sig")
	}
	return out
}

type desktopOffer struct {
	Version, URL, Signature string
}

// askUpdate returns the status of GET /desktop/update?<query> and, on 200,
// what it offers.
func askUpdate(t *testing.T, h http.Handler, query string) (int, desktopOffer) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/desktop/update?"+query, nil))
	var o desktopOffer
	if w.Code == http.StatusOK {
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("GET /desktop/update?%s: Content-Type %q", query, ct)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &o); err != nil {
			t.Fatalf("GET /desktop/update?%s: %v: %q", query, err, w.Body.String())
		}
	} else if w.Code == http.StatusNoContent && w.Body.Len() > 0 {
		t.Errorf("GET /desktop/update?%s: 204 with a body %q", query, w.Body.String())
	}
	return w.Code, o
}

// desktopHandler is a handler on the fake GitHub, at endpoint, whose
// release files are served by the fake too.
func desktopHandler(f *fakeGitHub, endpoint string) *DistributionHandler {
	h := handlerFor(f)
	h.Endpoint = endpoint
	h.downloadsURL = f.srv.URL + "/dl"
	return h
}

// withSigs gives every updater file of tag a signature in the fake's files.
func withSigs(f *fakeGitHub, tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.assets == nil {
		f.assets = map[string]string{}
	}
	for _, file := range desktopUpdateFixtures {
		f.assets[tag+"/"+file+".sig"] = desktopSig(file, strings.TrimPrefix(tag, "v"))
	}
}

func TestDesktopUpdate_OffersEachPlatformItsFile(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	r := distRouter(desktopHandler(f, "https://hop.example.org/"))
	for query, file := range desktopUpdateFixtures {
		code, o := askUpdate(t, r, query+"&current=0.11.39")
		if code != http.StatusOK {
			t.Errorf("%s: %d, want 200", query, code)
			continue
		}
		want := desktopOffer{
			Version:   "v0.11.40",
			URL:       "https://hop.example.org/download/desktop/" + file + "?version=v0.11.40",
			Signature: desktopSig(file, "0.11.40"),
		}
		if o != want {
			t.Errorf("%s: offers %+v\nwant %+v", query, o, want)
		}
	}
}

// What the app installs must be a release that has both the file and its
// signature: the builds upload the files, a later job the signatures.
func TestDesktopUpdate_TheNewestReleaseWithTheFileAndItsSignature(t *testing.T) {
	mac := "hopssh-macos-aarch64.app.tar.gz"
	f := newFakeGitHub(t,
		fakeRelease{tag: "v0.11.42", files: without(append(allFiles(), updaterFiles()...), mac+".sig"), uploading: []string{mac + ".sig"}},
		fakeRelease{tag: "v0.11.41", files: without(append(allFiles(), updaterFiles()...), mac)},
		fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)},
	)
	for _, tag := range []string{"v0.11.42", "v0.11.41", "v0.11.40"} {
		withSigs(f, tag)
	}
	r := distRouter(desktopHandler(f, "https://hop.example.org"))
	code, o := askUpdate(t, r, "target=darwin&arch=aarch64&bundle=app&current=0.11.39")
	if code != http.StatusOK || o.Version != "v0.11.40" || o.Signature != desktopSig(mac, "0.11.40") {
		t.Errorf("macOS: %d %+v, want v0.11.40 (v0.11.42 has no signature yet, v0.11.41 no file)", code, o)
	}
	// Linux has both in every release.
	if code, o := askUpdate(t, r, "target=linux&arch=x86_64&bundle=deb&current=0.11.39"); code != http.StatusOK || o.Version != "v0.11.42" {
		t.Errorf("Linux: %d %+v, want v0.11.42", code, o)
	}
}

func TestDesktopUpdate_NothingNewer(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	r := distRouter(desktopHandler(f, "https://hop.example.org"))
	// Build metadata (%2B is "+") does not make a version older: semver does
	// not count it.
	for _, current := range []string{"0.11.40", "v0.11.40", "0.11.41", "0.12.0", "1.0.0", "0.11.40%2Bb", "0.11.41%2Bb"} {
		if code, o := askUpdate(t, r, "target=darwin&arch=aarch64&bundle=app&current="+current); code != http.StatusNoContent {
			t.Errorf("current %s: %d %+v, want 204", current, code, o)
		}
	}
	// A development build (0.1.0, or a pre-release) is older than any release.
	for _, current := range []string{"0.1.0", "0.11.40-rc1", "0.11.40-rc1%2Bb"} {
		if code, o := askUpdate(t, r, "target=darwin&arch=aarch64&bundle=app&current="+current); code != http.StatusOK || o.Version != "v0.11.40" {
			t.Errorf("current %s: %d %+v, want v0.11.40", current, code, o)
		}
	}
	// No release has the file: nothing to offer, not an error.
	g := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: allFiles()})
	if code, _ := askUpdate(t, distRouter(desktopHandler(g, "https://hop.example.org")), "target=darwin&arch=aarch64&bundle=app&current=0.11.39"); code != http.StatusNoContent {
		t.Errorf("no release with an updater file: %d, want 204", code)
	}
}

// Before GitHub ever answered, the control plane does not know which files a
// release has: it offers nothing rather than a file that may not be there.
func TestDesktopUpdate_NoListFromGitHub(t *testing.T) {
	f := newFakeGitHub(t)
	f.fail(http.StatusForbidden)
	if code, o := askUpdate(t, distRouter(desktopHandler(f, "https://hop.example.org")), "target=darwin&arch=aarch64&bundle=app&current=0.1.0"); code != http.StatusNoContent {
		t.Errorf("%d %+v, want 204", code, o)
	}
}

func TestDesktopUpdate_RefusesWhatItCannotServe(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	r := distRouter(desktopHandler(f, "https://hop.example.org"))
	for query, want := range map[string]int{
		// Platforms no release builds for: the app keeps /download.
		"target=darwin&arch=x86_64&bundle=app&current=0.11.39":      http.StatusNotFound,
		"target=linux&arch=aarch64&bundle=appimage&current=0.11.39": http.StatusNotFound,
		"target=windows&arch=x86_64&bundle=app&current=0.11.39":     http.StatusNotFound,
		"target=linux&arch=x86_64&bundle=unknown&current=0.11.39":   http.StatusNotFound,
		"arch=aarch64&bundle=app&current=0.11.39":                   http.StatusNotFound,
		// A version it cannot compare.
		"target=darwin&arch=aarch64&bundle=app":                http.StatusBadRequest,
		"target=darwin&arch=aarch64&bundle=app&current=":       http.StatusBadRequest,
		"target=darwin&arch=aarch64&bundle=app&current=latest": http.StatusBadRequest,
		"target=darwin&arch=aarch64&bundle=app&current=0.11":   http.StatusBadRequest,
	} {
		if code, o := askUpdate(t, r, query); code != want {
			t.Errorf("%s: %d %+v, want %d", query, code, o, want)
		}
	}
}

// The signature is read from the release once a minute at most: every app
// asks at every launch. After that it is read again, so that a release whose
// files were uploaded again (a run of the workflow again) is offered with its
// new signature, not one that every app would refuse.
func TestDesktopUpdate_TheSignatureIsReadOnceAMinute(t *testing.T) {
	const sigName = "v0.11.40/hopssh-macos-aarch64.app.tar.gz.sig"
	const mac = "target=darwin&arch=aarch64&bundle=app&current=0.11.39"
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	h := desktopHandler(f, "https://hop.example.org")
	r := distRouter(h)
	for range 3 {
		if code, _ := askUpdate(t, r, mac); code != http.StatusOK {
			t.Fatalf("%d, want 200", code)
		}
	}
	f.mu.Lock()
	n := f.assetGets[sigName]
	resigned := desktopSig("hopssh-macos-aarch64.app.tar.gz\tsigned:again", "0.11.40")
	f.assets[sigName] = resigned
	f.mu.Unlock()
	if n != 1 {
		t.Errorf("the signature was fetched %d times, want once", n)
	}
	ageSig(t, h, sigName)
	if code, o := askUpdate(t, r, mac); code != http.StatusOK || o.Signature != resigned {
		t.Errorf("a minute later, after the release was signed again: %d %+v, want the new signature", code, o)
	}
}

// When the signature cannot be read again, the one read before is still
// offered: it is the release's (the list of the release names the .sig), and
// the app checks it.
func TestDesktopUpdate_AFailedReadKeepsTheSignature(t *testing.T) {
	const sigName = "v0.11.40/hopssh-macos-aarch64.app.tar.gz.sig"
	const mac = "target=darwin&arch=aarch64&bundle=app&current=0.11.39"
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	h := desktopHandler(f, "https://hop.example.org")
	r := distRouter(h)
	if code, _ := askUpdate(t, r, mac); code != http.StatusOK {
		t.Fatalf("%d, want 200", code)
	}
	f.mu.Lock()
	delete(f.assets, sigName) // GitHub answers 404
	f.mu.Unlock()
	ageSig(t, h, sigName)
	if code, o := askUpdate(t, r, mac); code != http.StatusOK || o.Signature != desktopSig("hopssh-macos-aarch64.app.tar.gz", "0.11.40") {
		t.Errorf("GitHub failing a minute later: %d %+v, want the signature read before", code, o)
	}
	f.mu.Lock()
	n := f.assetGets[sigName]
	f.mu.Unlock()
	if n != 2 {
		t.Errorf("the signature was fetched %d times, want twice", n)
	}
}

// One signature that GitHub is slow to give does not hold up the answers
// for the others.
func TestDesktopUpdate_ASlowSignatureHoldsUpNoOther(t *testing.T) {
	const slow = "v0.11.40/hopssh-windows-x86_64-setup.exe.sig"
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	r := distRouter(desktopHandler(f, "https://hop.example.org"))
	if code, _ := askUpdate(t, r, "target=darwin&arch=aarch64&bundle=app&current=0.11.39"); code != http.StatusOK {
		t.Fatalf("%d, want 200", code)
	}
	hold := f.holdAsset(slow)
	defer close(hold.release)
	// askUpdate may call t.Fatalf, which only the test's goroutine may.
	status := func(query string) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/desktop/update?"+query, nil))
		return w.Code
	}
	go status("target=windows&arch=x86_64&bundle=nsis&current=0.11.39")
	<-hold.arrived
	done := make(chan int, 1)
	go func() { done <- status("target=darwin&arch=aarch64&bundle=app&current=0.11.39") }()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Errorf("%d, want 200", code)
		}
	case <-time.After(2 * time.Second):
		t.Error("the Mac's signature, read before, waited for the Windows one")
	}
}

// ageSig makes the kept signature of sigName a minute older.
func ageSig(t *testing.T, h *DistributionHandler, sigName string) {
	t.Helper()
	h.sigMu.Lock()
	defer h.sigMu.Unlock()
	key := strings.TrimSuffix(sigName, ".sig")
	c, ok := h.sigs[key]
	if !ok {
		t.Fatalf("nothing kept under %q: %v", key, h.sigs)
	}
	c.at = c.at.Add(-versionCacheTTL)
	h.sigs[key] = c
}

// When the signature cannot be read, or is not one, nothing is offered:
// the app would download the file only to refuse it.
func TestDesktopUpdate_ABadSignatureIsNotOffered(t *testing.T) {
	sigName := "v0.11.40/hopssh-macos-aarch64.app.tar.gz.sig"
	for name, sig := range map[string]*string{
		"missing":       nil,
		"empty":         new(""),
		"not base64":    new("untrusted comment: not base64 at all\n"),
		"not minisign":  new(base64.StdEncoding.EncodeToString([]byte("hello"))),
		"too large":     new(desktopSig("hopssh-macos-aarch64.app.tar.gz"+strings.Repeat("x", 4000), "0.11.40")),
		"a gzip binary": new("\x1f\x8b\x08\x00\x00\x00"),
		// Go's base64 skips line ends; the app's does not.
		"wrapped over two lines": new(wrap(desktopSig("hopssh-macos-aarch64.app.tar.gz", "0.11.40"))),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
			withSigs(f, "v0.11.40")
			f.mu.Lock()
			if sig == nil {
				delete(f.assets, sigName)
			} else {
				f.assets[sigName] = *sig
			}
			f.mu.Unlock()
			code, o := askUpdate(t, distRouter(desktopHandler(f, "https://hop.example.org")), "target=darwin&arch=aarch64&bundle=app&current=0.11.39")
			if code != http.StatusBadGateway {
				t.Errorf("%d %+v, want 502", code, o)
			}
		})
	}
}

// A signature that could not be read is asked for again after a minute, not
// at every request in between.
func TestDesktopUpdate_AFailureIsRetriedLater(t *testing.T) {
	sigName := "v0.11.40/hopssh-macos-aarch64.app.tar.gz.sig"
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	h := desktopHandler(f, "https://hop.example.org")
	r := distRouter(h)
	const mac = "target=darwin&arch=aarch64&bundle=app&current=0.11.39"
	for range 2 {
		if code, _ := askUpdate(t, r, mac); code != http.StatusBadGateway {
			t.Fatalf("without a signature: %d, want 502", code)
		}
	}
	withSigs(f, "v0.11.40")
	if code, _ := askUpdate(t, r, mac); code != http.StatusBadGateway {
		t.Errorf("within a minute of the failure: %d, want 502", code)
	}
	f.mu.Lock()
	n := f.assetGets[sigName]
	f.mu.Unlock()
	if n != 1 {
		t.Errorf("the signature was fetched %d times within a minute, want once", n)
	}

	ageSig(t, h, sigName)
	if code, o := askUpdate(t, r, mac); code != http.StatusOK || o.Signature != desktopSig("hopssh-macos-aarch64.app.tar.gz", "0.11.40") {
		t.Errorf("a minute later: %d %+v, want the signature", code, o)
	}
}

// Without a public address of its own, the control plane sends the app to
// GitHub for the file. (The signature decides what is installed, not where
// it came from.)
func TestDesktopUpdate_NoEndpointMeansGitHub(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)})
	withSigs(f, "v0.11.40")
	_, o := askUpdate(t, distRouter(desktopHandler(f, "")), "target=darwin&arch=aarch64&bundle=app&current=0.11.39")
	if want := githubDownloadURL + "/v0.11.40/hopssh-macos-aarch64.app.tar.gz"; o.URL != want {
		t.Errorf("url %q, want %q", o.URL, want)
	}
}

// The URL the app gets names the release it was offered: without ?version=
// a newer release uploaded in between would be downloaded, and the app would
// refuse it (its signature names the other version).
func TestDownloads_DesktopFilesOfANamedRelease(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v0.11.41", files: append(allFiles(), updaterFiles()...)},
		fakeRelease{tag: "v0.11.40", files: append(allFiles(), updaterFiles()...)},
	)
	r := distRouter(handlerFor(f))
	wantRedirects(t, r, map[string]string{
		"/download/desktop/hopssh-macos-aarch64.app.tar.gz":                  "v0.11.41",
		"/download/desktop/hopssh-macos-aarch64.app.tar.gz?version=v0.11.40": "v0.11.40",
		"/download/desktop/hopssh-windows-x86_64-setup.exe?version=v0.11.40": "v0.11.40",
		"/download/desktop/hopssh-macos-aarch64.dmg?version=v0.11.40":        "v0.11.40",
	})
	for _, file := range []string{"hopssh-macos-aarch64.app.tar.gz", "hopssh-macos-aarch64.dmg"} {
		for _, bad := range []string{"dev", "v0.11.40-rc1", "", "v0.11.40%26x=1"} {
			if code, _ := get(t, r, "/download/desktop/"+file+"?version="+bad); code != http.StatusBadRequest {
				t.Errorf("%s?version=%s: %d, want 400", file, bad, code)
			}
		}
	}
}
