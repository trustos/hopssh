package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/trustos/hopssh/internal/buildinfo"
	"github.com/trustos/hopssh/internal/selfupdate"
)

// A download goes to the newest release that has the file, never to one
// that lacks it. Until December 2026 every download went to the release
// GitHub calls latest, and a release is latest from its first upload on:
// on 2026-12-01 the Go binaries of v0.11.34 waited 43 minutes for a rerun
// while its desktop files were up, and every agent download and installer
// answered 404; v0.11.30 never had the Linux x86_64 desktop files.

// goFiles is what release.yml uploads: the binaries, their checksums and
// the standalone install script.
func goFiles() []string {
	var out []string
	for _, c := range []string{"agent", "server"} {
		for _, o := range []string{"linux", "darwin", "windows"} {
			for _, a := range []string{"amd64", "arm64"} {
				ext := ""
				if o == "windows" {
					ext = ".exe"
				}
				out = append(out, "hop-"+c+"-"+o+"-"+a+ext)
			}
		}
	}
	return append(out, "SHA256SUMS", "SHA256SUMS.minisig", "install.sh")
}

// desktopFiles is what release-desktop.yml uploads under stable names.
func desktopFiles() []string {
	return []string{
		"hopssh-macos-aarch64.dmg", "hopssh-macos-aarch64.dmg.sha256",
		"hopssh-windows-x86_64.msi", "hopssh-windows-x86_64-setup.exe",
		"hopssh-windows-aarch64.msi", "hopssh-windows-aarch64-setup.exe",
		"hopssh-linux-x86_64.AppImage", "hopssh-linux-x86_64.deb", "hopssh-linux-x86_64.rpm",
		"hopssh-linux-aarch64.deb", "hopssh-linux-aarch64.rpm",
	}
}

func allFiles() []string { return append(goFiles(), desktopFiles()...) }

func without(files []string, drop ...string) []string {
	var out []string
	for _, f := range files {
		if !slices.Contains(drop, f) {
			out = append(out, f)
		}
	}
	return out
}

// fakeRelease is one entry of GitHub's list. A file in uploading has an
// asset whose upload has not finished (state "open").
type fakeRelease struct {
	tag        string
	draft, pre bool
	files      []string
	uploading  []string
}

// fakeGitHub answers GET /repos/trustos/hopssh/releases as api.github.com
// does, with an ETag and 304 for a matching If-None-Match.
type fakeGitHub struct {
	srv *httptest.Server

	mu       sync.Mutex
	releases []fakeRelease
	version  int    // bumped on every change; the ETag
	status   int    // when not 0, every request gets it
	body     string // when not "", every request gets it with 200
	delay    time.Duration
	requests int
	lastINM  string // If-None-Match of the last request

	// Files of releases, as github.com/<repo>/releases/download serves them
	// (here under /dl/<tag>/<name>), and how often each was asked for.
	assets    map[string]string
	assetGets map[string]int
	holds     map[string]*assetHold
}

// assetHold keeps the answer for one file until release is closed; arrived is
// closed when it is asked for.
type assetHold struct {
	arrived, release chan struct{}
	once             sync.Once
}

func (f *fakeGitHub) holdAsset(name string) *assetHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := &assetHold{arrived: make(chan struct{}), release: make(chan struct{})}
	if f.holds == nil {
		f.holds = map[string]*assetHold{}
	}
	f.holds[name] = h
	return h
}

func newFakeGitHub(t *testing.T, rels ...fakeRelease) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{releases: rels, version: 1}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests++
	f.lastINM = r.Header.Get("If-None-Match")
	status, body, delay, etag := f.status, f.body, f.delay, fmt.Sprintf(`W/"v%d"`, f.version)
	type asset struct {
		Name  string `json:"name"`
		State string `json:"state"`
		Size  int    `json:"size"`
	}
	type release struct {
		TagName    string  `json:"tag_name"`
		Draft      bool    `json:"draft"`
		Prerelease bool    `json:"prerelease"`
		Assets     []asset `json:"assets"`
	}
	var list []release
	for _, fr := range f.releases {
		rel := release{TagName: fr.tag, Draft: fr.draft, Prerelease: fr.pre, Assets: []asset{}}
		for _, n := range fr.files {
			rel.Assets = append(rel.Assets, asset{n, "uploaded", 1})
		}
		for _, n := range fr.uploading {
			rel.Assets = append(rel.Assets, asset{n, "open", 0})
		}
		list = append(list, rel)
	}
	f.mu.Unlock()

	time.Sleep(delay)
	if name, ok := strings.CutPrefix(r.URL.Path, "/dl/"); ok {
		f.mu.Lock()
		body, have := f.assets[name]
		if f.assetGets == nil {
			f.assetGets = map[string]int{}
		}
		f.assetGets[name]++
		hold := f.holds[name]
		f.mu.Unlock()
		if hold != nil {
			hold.once.Do(func() { close(hold.arrived) })
			<-hold.release
		}
		if !have {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
		return
	}
	if r.URL.Path != "/repos/trustos/hopssh/releases" {
		http.NotFound(w, r)
		return
	}
	if status != 0 {
		http.Error(w, `{"message":"API rate limit exceeded"}`, status)
		return
	}
	if body != "" {
		fmt.Fprint(w, body)
		return
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}

func (f *fakeGitHub) set(rels ...fakeRelease) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases = rels
	f.version++
}

func (f *fakeGitHub) fail(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
}

func (f *fakeGitHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

// distRouter routes the distribution endpoints of h as router.go does.
func distRouter(h *DistributionHandler) http.Handler {
	r := chi.NewRouter()
	r.Get("/version", h.Version)
	r.Get("/download/SHA256SUMS", h.DownloadChecksums)
	r.Get("/download/SHA256SUMS.minisig", h.DownloadSignature)
	r.Get("/download/desktop/{asset}", h.DownloadDesktop)
	r.Get("/desktop/update", h.DesktopUpdate)
	r.Get("/download/{binary}", h.Download)
	return r
}

func handlerFor(f *fakeGitHub) *DistributionHandler {
	return &DistributionHandler{releasesURL: f.srv.URL + "/repos/trustos/hopssh/releases?per_page=10"}
}

// handlerWith returns a handler whose list is one release, tag, with every
// file, and that does not ask GitHub during a test.
func handlerWith(tag string) *DistributionHandler {
	files := map[string]bool{}
	for _, f := range allFiles() {
		files[f] = true
	}
	v, ok := parseSemverComponents(tag)
	if !ok {
		panic("not a release tag: " + tag)
	}
	return &DistributionHandler{
		releases:  []publishedRelease{{tag: tag, version: v, files: files}},
		fetchedAt: time.Now().Add(time.Hour),
	}
}

// expire makes the next request fetch the list again.
func expire(h *DistributionHandler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fetchedAt = time.Now().Add(-2 * versionCacheTTL)
}

// get returns the status and the release tag a download redirects to
// ("" when it does not redirect).
func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	loc := w.Header().Get("Location")
	if w.Code != http.StatusFound {
		if loc != "" {
			t.Errorf("GET %s: status %d with a Location %q", path, w.Code, loc)
		}
		return w.Code, ""
	}
	rest, ok := strings.CutPrefix(loc, githubDownloadURL+"/")
	tag, file, ok2 := strings.Cut(rest, "/")
	want := path[strings.LastIndexByte(path, '/')+1:]
	want, _, _ = strings.Cut(want, "?")
	if !ok || !ok2 || file != want {
		t.Fatalf("GET %s redirects to %q, want %s/<tag>/%s", path, loc, githubDownloadURL, want)
	}
	return w.Code, tag
}

func latestOf(t *testing.T, h http.Handler) (version, current string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/version", nil))
	var v struct{ Version, Current string }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
		t.Fatalf("GET /version: %d %q", w.Code, w.Body.String())
	}
	return v.Version, v.Current
}

func wantRedirects(t *testing.T, h http.Handler, want map[string]string) {
	t.Helper()
	for path, tag := range want {
		code, got := get(t, h, path)
		if code != http.StatusFound || got != tag {
			t.Errorf("GET %s: %d to %q, want a redirect to the file in %s", path, code, got, tag)
		}
	}
}

// 2026-12-01: v0.11.34 had its desktop files and none of the Go ones.
func TestDownloads_GoFilesComeFromTheNewestReleaseThatHasThem(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v0.11.34", files: desktopFiles()},
		fakeRelease{tag: "v0.11.33", files: allFiles()},
	)
	h := handlerFor(f)
	r := distRouter(h)
	wantRedirects(t, r, map[string]string{
		"/download/hop-agent-linux-amd64":                   "v0.11.33",
		"/download/hop-agent-windows-arm64.exe":             "v0.11.33",
		"/download/hop-server-darwin-arm64":                 "v0.11.33",
		"/download/SHA256SUMS":                              "v0.11.33",
		"/download/desktop/hopssh-macos-aarch64.dmg":        "v0.11.34",
		"/download/desktop/hopssh-macos-aarch64.dmg.sha256": "v0.11.34",
		"/download/desktop/hopssh-windows-x86_64.msi":       "v0.11.34",
	})
	// hop-agent update installs what /version names: it must be a release
	// whose binaries can be downloaded.
	if v, cur := latestOf(t, r); v != "v0.11.33" || cur != buildinfo.Version {
		t.Errorf("/version = %q (current %q), want v0.11.33 (current %q)", v, cur, buildinfo.Version)
	}

	// The rerun uploads them: from the next refresh on, v0.11.34.
	f.set(fakeRelease{tag: "v0.11.34", files: allFiles()}, fakeRelease{tag: "v0.11.33", files: allFiles()})
	expire(h)
	wantRedirects(t, r, map[string]string{
		"/download/hop-agent-linux-amd64": "v0.11.34",
		"/download/SHA256SUMS":            "v0.11.34",
	})
	if v, _ := latestOf(t, r); v != "v0.11.34" {
		t.Errorf("/version = %q after the upload, want v0.11.34", v)
	}
}

// versionBody is the answer of /version.
type versionBody struct {
	Version, Current string
	Desktop          map[string]string
}

func versionOf(t *testing.T, h http.Handler) versionBody {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/version", nil))
	var v versionBody
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
		t.Fatalf("GET /version: %d %q", w.Code, w.Body.String())
	}
	if v.Desktop == nil {
		t.Fatalf("GET /version: no \"desktop\" object in %s", w.Body.String())
	}
	return v
}

// The desktop app's update check reads "desktop" for its own platform: the
// newest release with every installer /download offers for it. "version"
// is the one hop-agent update gets. While only part of a release is up
// they differ; read from "version", the Mac app offered v0.11.35 and its
// Install put v0.11.34 back, and a Windows or Linux app offered a release
// whose installer for it was never built.
func TestVersion_NamesEachDesktopPlatformSeparately(t *testing.T) {
	every := func(tag string) map[string]string {
		return map[string]string{"macos-aarch64": tag, "windows-x86_64": tag, "windows-aarch64": tag, "linux-x86_64": tag, "linux-aarch64": tag}
	}
	with := func(m map[string]string, platform, tag string) map[string]string {
		m[platform] = tag
		return m
	}
	for _, tc := range []struct {
		name        string
		rels        []fakeRelease
		wantGo      string
		wantDesktop map[string]string
	}{
		{"Go files first", []fakeRelease{
			{tag: "v0.11.35", files: goFiles()},
			{tag: "v0.11.34", files: allFiles()},
		}, "v0.11.35", every("v0.11.34")},
		{"desktop files first", []fakeRelease{
			{tag: "v0.11.35", files: desktopFiles()},
			{tag: "v0.11.34", files: allFiles()},
		}, "v0.11.34", every("v0.11.35")},
		{"DMG without its checksum", []fakeRelease{
			{tag: "v0.11.35", files: without(allFiles(), "hopssh-macos-aarch64.dmg.sha256")},
			{tag: "v0.11.34", files: allFiles()},
		}, "v0.11.35", with(every("v0.11.35"), "macos-aarch64", "v0.11.34")},
		// One installer of a platform is enough to hold it back: the app
		// cannot tell which one its user picked.
		{"one installer of two platforms missing", []fakeRelease{
			{tag: "v0.11.35", files: without(allFiles(), "hopssh-windows-aarch64-setup.exe", "hopssh-linux-x86_64.rpm")},
			{tag: "v0.11.34", files: allFiles()},
		}, "v0.11.35", with(with(every("v0.11.35"), "windows-aarch64", "v0.11.34"), "linux-x86_64", "v0.11.34")},
		{"a platform never built", []fakeRelease{
			{tag: "v0.11.35", files: without(allFiles(), "hopssh-linux-aarch64.deb", "hopssh-linux-aarch64.rpm")},
		}, "v0.11.35", map[string]string{"macos-aarch64": "v0.11.35", "windows-x86_64": "v0.11.35", "windows-aarch64": "v0.11.35", "linux-x86_64": "v0.11.35"}},
		{"no desktop files in any release", []fakeRelease{
			{tag: "v0.11.35", files: goFiles()},
		}, "v0.11.35", map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := versionOf(t, distRouter(handlerFor(newFakeGitHub(t, tc.rels...))))
			if v.Version != tc.wantGo || !maps.Equal(v.Desktop, tc.wantDesktop) {
				t.Errorf("/version = version %q, desktop %v; want %q, %v", v.Version, v.Desktop, tc.wantGo, tc.wantDesktop)
			}
		})
	}
}

// Every file release-desktop.yml uploads belongs to exactly one platform
// of /version's "desktop", and /download/desktop/ serves it. A new
// installer that is not added there would never hold its platform's
// update back; a file listed there that no build uploads would hold it
// back for good. The list is read from the workflow, so renaming or
// adding an upload there is seen here; desktopFiles, which the other
// tests put in their releases, must be the same list.
func TestVersion_EveryDesktopFileHasItsPlatform(t *testing.T) {
	// The Mac's update is not an installer (TestReleaseWorkflows_DesktopUpdatesSignedApart).
	uploaded := without(workflowDesktopFiles(t), selfupdate.DesktopUpdateFiles["darwin-aarch64-app"])
	if len(uploaded) < len(desktopPlatforms) {
		t.Fatalf("release-desktop.yml uploads %v: fewer files than platforms", uploaded)
	}
	if listed := slices.Sorted(slices.Values(desktopFiles())); !slices.Equal(listed, uploaded) {
		t.Errorf("desktopFiles() = %v, release-desktop.yml uploads %v", listed, uploaded)
	}
	owner := map[string]string{}
	for platform, files := range desktopPlatforms {
		for _, f := range files {
			if prev, dup := owner[f]; dup {
				t.Errorf("%s is in both %s and %s", f, prev, platform)
			}
			owner[f] = platform
			if !strings.HasPrefix(f, "hopssh-"+platform+".") && !strings.HasPrefix(f, "hopssh-"+platform+"-") {
				t.Errorf("%s is listed under %s", f, platform)
			}
			if !validDesktopAsset.MatchString(f) && !validDesktopChecksum(f) {
				t.Errorf("%s (platform %s) is not served by /download/desktop/", f, platform)
			}
		}
	}
	for _, f := range uploaded {
		if _, ok := owner[f]; !ok {
			t.Errorf("%s has no platform in desktopPlatforms", f)
		}
	}
	for f, platform := range owner {
		if !slices.Contains(uploaded, f) {
			t.Errorf("%s (platform %s) is not uploaded by release-desktop.yml", f, platform)
		}
	}
}

// The other way round: the Go files are up and a desktop build is not.
// v0.11.30 never had the Linux x86_64 desktop files.
func TestDownloads_DesktopFilesComeFromTheNewestReleaseThatHasThem(t *testing.T) {
	linux := []string{"hopssh-linux-x86_64.AppImage", "hopssh-linux-x86_64.deb", "hopssh-linux-x86_64.rpm"}
	f := newFakeGitHub(t,
		fakeRelease{tag: "v0.11.30", files: without(allFiles(), linux...)},
		fakeRelease{tag: "v0.11.29", files: allFiles()},
	)
	r := distRouter(handlerFor(f))
	wantRedirects(t, r, map[string]string{
		"/download/desktop/hopssh-linux-x86_64.AppImage": "v0.11.29",
		"/download/desktop/hopssh-linux-x86_64.deb":      "v0.11.29",
		"/download/desktop/hopssh-linux-aarch64.deb":     "v0.11.30",
		"/download/desktop/hopssh-macos-aarch64.dmg":     "v0.11.30",
		"/download/hop-agent-linux-amd64":                "v0.11.30",
	})
}

// install-mac.sh checks the DMG against its .sha256: with one list from
// GitHub both name one release, also while one of them is still being
// uploaded. (The script asks twice; when the list is refreshed in between
// and a newer release got both files, they differ, the check fails and the
// script stops. Left open, like install.sh's binary and SHA256SUMS.)
func TestDownloads_TheDMGAndItsChecksumComeFromOneRelease(t *testing.T) {
	for name, newest := range map[string]fakeRelease{
		"checksum not uploaded yet": {tag: "v2.0.0", files: without(allFiles(), "hopssh-macos-aarch64.dmg.sha256")},
		"checksum still uploading": {tag: "v2.0.0", files: without(allFiles(), "hopssh-macos-aarch64.dmg.sha256"),
			uploading: []string{"hopssh-macos-aarch64.dmg.sha256"}},
		"DMG still uploading": {tag: "v2.0.0", files: without(allFiles(), "hopssh-macos-aarch64.dmg"),
			uploading: []string{"hopssh-macos-aarch64.dmg"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGitHub(t, newest, fakeRelease{tag: "v1.9.0", files: allFiles()})
			wantRedirects(t, distRouter(handlerFor(f)), map[string]string{
				"/download/desktop/hopssh-macos-aarch64.dmg":        "v1.9.0",
				"/download/desktop/hopssh-macos-aarch64.dmg.sha256": "v1.9.0",
			})
		})
	}
}

// A binary is checked against SHA256SUMS: a release whose checksums are not
// up yet is not one to download a binary from. release.yml uploads
// SHA256SUMS after the binaries, so a release with SHA256SUMS has them all.
func TestDownloads_ABinaryWaitsForItsChecksums(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v2.0.0", files: without(goFiles(), "SHA256SUMS"), uploading: []string{"SHA256SUMS"}},
		fakeRelease{tag: "v1.9.0", files: allFiles()},
	)
	r := distRouter(handlerFor(f))
	wantRedirects(t, r, map[string]string{
		"/download/hop-agent-linux-amd64": "v1.9.0",
		"/download/SHA256SUMS":            "v1.9.0",
	})
	if v, _ := latestOf(t, r); v != "v1.9.0" {
		t.Errorf("/version = %q, want v1.9.0", v)
	}
}

// hop-agent update checks SHA256SUMS against its signature
// (internal/selfupdate), so both must be of one release. It asks with
// ?version=; without it the signature comes from the newest release that has
// both: v0.11.38's signature is up and its SHA256SUMS is not yet. Releases
// before v0.11.37 have none.
func TestDownloads_TheSignatureOfTheChecksums(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v0.11.38", files: without(goFiles(), "SHA256SUMS"), uploading: []string{"SHA256SUMS"}},
		fakeRelease{tag: "v0.11.37", files: allFiles()},
		fakeRelease{tag: "v0.11.36", files: without(allFiles(), "SHA256SUMS.minisig")},
	)
	r := distRouter(handlerFor(f))
	wantRedirects(t, r, map[string]string{
		"/download/SHA256SUMS.minisig":                  "v0.11.37",
		"/download/SHA256SUMS.minisig?version=v0.11.38": "v0.11.38",
		"/download/SHA256SUMS.minisig?version=v0.11.36": "v0.11.36",
	})
	for _, q := range []string{"dev", "v0.11.37-rc1", "v0.11.37%26x=1", ""} {
		if code, _ := get(t, r, "/download/SHA256SUMS.minisig?version="+q); code != http.StatusBadRequest {
			t.Errorf("?version=%s: %d, want 400", q, code)
		}
	}

	f.set(fakeRelease{tag: "v0.11.36", files: without(allFiles(), "SHA256SUMS.minisig")})
	r = distRouter(handlerFor(f))
	if code, tag := get(t, r, "/download/SHA256SUMS.minisig"); code != http.StatusNotFound {
		t.Errorf("no signed release: %d to %q, want 404", code, tag)
	}
}

// Drafts, prereleases and tags that are not vX.Y.Z are not releases to
// download from; "newest" is by version number, not by the order of the list.
func TestDownloads_OnlyPublishedReleasesNewestByNumber(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v3.0.0", draft: true, files: allFiles()},
		fakeRelease{tag: "v2.5.0", pre: true, files: allFiles()},
		fakeRelease{tag: "nightly", files: allFiles()},
		fakeRelease{tag: "v2.0.0-rc1", files: allFiles()},
		fakeRelease{tag: "v1.9.0", files: allFiles()},
		fakeRelease{tag: "v1.10.0", files: allFiles()},
		fakeRelease{tag: "v1.2.0", files: allFiles()},
	)
	r := distRouter(handlerFor(f))
	wantRedirects(t, r, map[string]string{
		"/download/hop-agent-linux-amd64":            "v1.10.0",
		"/download/SHA256SUMS":                       "v1.10.0",
		"/download/desktop/hopssh-macos-aarch64.dmg": "v1.10.0",
	})
	if v, _ := latestOf(t, r); v != "v1.10.0" {
		t.Errorf("/version = %q, want v1.10.0", v)
	}
}

// A file no listed release has is a 404 from hopssh.com, not a redirect to
// GitHub's 404.
func TestDownloads_AFileNoReleaseHasIsA404(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v1.0.0", files: allFiles()})
	r := distRouter(handlerFor(f))
	for _, path := range []string{
		"/download/desktop/hopssh-linux-aarch64.AppImage", // never built
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
			t.Errorf("GET %s: %d to %q, want 404", path, w.Code, w.Header().Get("Location"))
		}
		if !strings.Contains(w.Body.String(), "hopssh-linux-aarch64.AppImage") {
			t.Errorf("GET %s: the 404 does not name the file: %q", path, w.Body.String())
		}
	}
	f.set(fakeRelease{tag: "v1.0.0", files: desktopFiles()})
	h := handlerFor(f)
	r = distRouter(h)
	for _, path := range []string{"/download/hop-agent-linux-amd64", "/download/SHA256SUMS"} {
		if code, tag := get(t, r, path); code != http.StatusNotFound {
			t.Errorf("GET %s with no release that has it: %d to %q, want 404", path, code, tag)
		}
	}
	// ?version= is a request for that release: it is redirected as asked.
	wantRedirects(t, r, map[string]string{
		"/download/hop-agent-linux-amd64?version=v0.9.0": "v0.9.0",
		"/download/SHA256SUMS?version=v0.9.0":            "v0.9.0",
	})
}

// GitHub allows 60 unauthenticated requests an hour: the list is fetched
// at most once per versionCacheTTL, then revalidated with its ETag (a 304
// has no body).
func TestReleaseList_FetchedOncePerTTLThenRevalidated(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v1.0.0", files: allFiles()})
	h := handlerFor(f)
	r := distRouter(h)
	for i := 0; i < 5; i++ {
		wantRedirects(t, r, map[string]string{"/download/hop-agent-linux-amd64": "v1.0.0"})
		latestOf(t, r)
	}
	if n := f.count(); n != 1 {
		t.Fatalf("%d requests to GitHub within the TTL, want 1", n)
	}
	expire(h)
	wantRedirects(t, r, map[string]string{"/download/SHA256SUMS": "v1.0.0"})
	f.mu.Lock()
	inm, n := f.lastINM, f.requests
	f.mu.Unlock()
	if n != 2 || inm != `W/"v1"` {
		t.Errorf("after the TTL: %d requests, If-None-Match %q; want 2 and the ETag W/\"v1\"", n, inm)
	}
}

// Requests that find the list stale at the same time wait for one fetch.
func TestReleaseList_OneFetchForRequestsAtOnce(t *testing.T) {
	f := newFakeGitHub(t, fakeRelease{tag: "v1.0.0", files: allFiles()})
	f.delay = 200 * time.Millisecond
	r := distRouter(handlerFor(f))
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/download/hop-agent-linux-amd64", nil))
			if w.Code != http.StatusFound {
				t.Errorf("status %d", w.Code)
			}
		}()
	}
	wg.Wait()
	if n := f.count(); n != 1 {
		t.Errorf("%d requests to GitHub for 20 downloads at once, want 1", n)
	}
}

// A failed refresh (rate limit, outage) keeps the last list: the files it
// names are still there.
func TestReleaseList_AFailedRefreshKeepsTheLastList(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v1.1.0", files: desktopFiles()},
		fakeRelease{tag: "v1.0.0", files: allFiles()},
	)
	h := handlerFor(f)
	r := distRouter(h)
	wantRedirects(t, r, map[string]string{"/download/hop-agent-linux-amd64": "v1.0.0"})
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError} {
		f.fail(status)
		expire(h)
		wantRedirects(t, r, map[string]string{
			"/download/hop-agent-linux-amd64":            "v1.0.0",
			"/download/desktop/hopssh-macos-aarch64.dmg": "v1.1.0",
		})
		if v, _ := latestOf(t, r); v != "v1.0.0" {
			t.Errorf("GitHub answering %d: /version = %q, want the last known v1.0.0", status, v)
		}
	}
	// And it is not asked again on every request while it fails.
	n := f.count()
	for i := 0; i < 5; i++ {
		get(t, r, "/download/SHA256SUMS")
	}
	if f.count() != n {
		t.Errorf("%d more requests to a failing GitHub within the TTL, want 0", f.count()-n)
	}
}

// Before any list (GitHub unreachable since the start, or a self-hosted
// server without Internet), downloads and /version's "version" name this
// server's own version, as they always did. "desktop" names no platform:
// nothing says which installers that release has (the image is built
// without waiting for the desktop builds, and one of them can fail), and
// an offer whose Install finds no file is worse than none until the list
// comes.
func TestReleaseList_WithoutAListUsesTheOwnVersion(t *testing.T) {
	f := newFakeGitHub(t)
	f.fail(http.StatusForbidden)
	r := distRouter(handlerFor(f))
	wantRedirects(t, r, map[string]string{
		"/download/hop-agent-linux-amd64":            buildinfo.Version,
		"/download/SHA256SUMS":                       buildinfo.Version,
		"/download/desktop/hopssh-macos-aarch64.dmg": buildinfo.Version,
	})
	if v, cur := latestOf(t, r); v != buildinfo.Version || cur != buildinfo.Version {
		t.Errorf("/version = %q (current %q), want %q for both", v, cur, buildinfo.Version)
	}
	if d := versionOf(t, r).Desktop; len(d) != 0 {
		t.Errorf("/version desktop = %v without a list, want no platform", d)
	}
}

// An answer that is not a list of releases, or names no release to
// download from, is a failed refresh: not a list that would turn every
// download into a 404.
func TestReleaseList_AnAnswerWithoutReleasesIsAFailedRefresh(t *testing.T) {
	for _, body := range []string{
		`{"message":"Not Found"}`,
		`[]`,
		`[{"tag_name":"v9.0.0","draft":true,"assets":[{"name":"SHA256SUMS","state":"uploaded"}]}]`,
		`[{"tag_name":"v9.0.0","assets":[`,
	} {
		f := newFakeGitHub(t, fakeRelease{tag: "v1.0.0", files: allFiles()})
		h := handlerFor(f)
		r := distRouter(h)
		wantRedirects(t, r, map[string]string{"/download/SHA256SUMS": "v1.0.0"})
		f.mu.Lock()
		f.body = body
		f.mu.Unlock()
		expire(h)
		wantRedirects(t, r, map[string]string{"/download/SHA256SUMS": "v1.0.0"})
		if v, _ := latestOf(t, r); v != "v1.0.0" {
			t.Errorf("after %s: /version = %q, want v1.0.0", body, v)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The other tests give the handler the fake's URL. This one sends the real
// githubReleasesURL to the fake: the list must be GitHub's list of
// releases with several in it, so that a download can fall back to an
// older release while the newest is still uploading. /releases/latest
// names one release; per_page=1 lists one.
func TestReleaseList_AsksGitHubForSeveralReleases(t *testing.T) {
	f := newFakeGitHub(t,
		fakeRelease{tag: "v1.0.1", files: desktopFiles()},
		fakeRelease{tag: "v1.0.0", files: allFiles()})
	fake, err := url.Parse(f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		asked = append(asked, r.URL.String())
		mu.Unlock()
		to := r.Clone(r.Context())
		to.URL.Scheme, to.URL.Host, to.Host = fake.Scheme, fake.Host, ""
		return orig.RoundTrip(to)
	})

	r := distRouter(&DistributionHandler{})
	wantRedirects(t, r, map[string]string{
		"/download/SHA256SUMS":                       "v1.0.0",
		"/download/desktop/hopssh-macos-aarch64.dmg": "v1.0.1",
	})
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("asked GitHub %d times, want once: %q", len(asked), asked)
	}
	u, err := url.Parse(asked[0])
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(u.Query().Get("per_page"))
	if u.Scheme != "https" || u.Host != "api.github.com" || u.Path != "/repos/"+githubRepo+"/releases" ||
		err != nil || n < 2 || n > 100 {
		t.Errorf("asked %s, want https://api.github.com/repos/%s/releases with per_page from 2 to 100 (GitHub's most)", asked[0], githubRepo)
	}
}
