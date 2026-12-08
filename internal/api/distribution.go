package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/trustos/hopssh/internal/buildinfo"
)

const (
	githubRepo = "trustos/hopssh"
	// githubReleasesURL lists the newest releases with their files (ten
	// are about 0.7 MB). A download goes to the newest release that has the
	// file, not to the one GitHub calls latest: a release is latest from
	// the first file any job uploads, and the others follow minutes later,
	// or, when a build is cancelled, after it is run again.
	githubReleasesURL = "https://api.github.com/repos/" + githubRepo + "/releases?per_page=10"
	githubDownloadURL = "https://github.com/" + githubRepo + "/releases/download"
	// versionCacheTTL — Phase CC (v0.10.95): reduced from 5min to 60s.
	// GitHub's unauthenticated API rate limit is 60/h; one call/min stays
	// well within budget while keeping `Latest available:` fresh for
	// users hitting Check-for-updates moments after a release ships.
	// After it the list is asked for again with its ETag; a 304 saves the
	// 0.7 MB but, unauthenticated, still counts against the limit. When
	// GitHub refuses, the last list stays in use.
	versionCacheTTL = 60 * time.Second
	// maxReleasesBody bounds the answer read from GitHub.
	maxReleasesBody = 16 << 20
	// checksumsFile is what every Go binary of a release is checked
	// against. release.yml uploads it after the binaries, so a release
	// that has it has them all.
	checksumsFile = "SHA256SUMS"
	// signatureFile is checksumsFile signed with the release key
	// (docs/wiki/decisions/update-signing.md). Releases up to v0.11.35 have
	// none.
	signatureFile = "SHA256SUMS.minisig"
	// macDMG and its checksum file are fetched together by install-mac.sh,
	// so they are served from one release.
	macDMG = "hopssh-macos-aarch64.dmg"
)

// desktopPlatforms lists, per platform of the desktop app, every installer
// release-desktop.yml uploads for it (what /download offers). The keys are
// what the app calls its platform: "<os>-<arch>" of Rust's
// std::env::consts. An update is offered for a platform only from a release
// that has all of them, since the app cannot tell which one its user
// picked.
var desktopPlatforms = map[string][]string{
	"macos-aarch64":   {macDMG, macDMG + ".sha256"},
	"windows-x86_64":  {"hopssh-windows-x86_64.msi", "hopssh-windows-x86_64-setup.exe"},
	"windows-aarch64": {"hopssh-windows-aarch64.msi", "hopssh-windows-aarch64-setup.exe"},
	"linux-x86_64":    {"hopssh-linux-x86_64.AppImage", "hopssh-linux-x86_64.deb", "hopssh-linux-x86_64.rpm"},
	"linux-aarch64":   {"hopssh-linux-aarch64.deb", "hopssh-linux-aarch64.rpm"},
}

// validBinaryName matches hop-agent-linux-amd64, hop-server-darwin-arm64, etc.
var validBinaryName = regexp.MustCompile(`^hop-(agent|server)-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$`)

// validDesktopAsset matches stable per-platform desktop filenames.
// We ship one file per (os, arch) and the os dictates the file extension:
//   macos   -> .dmg
//   windows -> .exe
//   linux   -> .AppImage
// validDesktopAsset accepts the desktop bundles served by /download/desktop/{asset}.
// macOS dropped Intel (x86_64) on 2026-05-09 — Apple Silicon only.
// Windows MSI + Linux .deb/.rpm/AppImage land here once the build-windows /
// build-linux jobs in release-desktop.yml emit them with these stable names.
// hopssh-macos-aarch64.app.tar.gz is what the app's updater installs on a
// Mac (desktopUpdateFiles).
var validDesktopAsset = regexp.MustCompile(`^hopssh-(?:macos-aarch64\.(?:dmg|app\.tar\.gz)|windows-(?:x86_64|aarch64)(?:\.msi|-setup\.exe)|linux-(?:x86_64|aarch64)\.(?:AppImage|deb|rpm))$`)

// DistributionHandler serves install scripts, binary downloads, and version info.
type DistributionHandler struct {
	Endpoint string // Public URL of this control plane

	// releasesURL stands in for githubReleasesURL in tests.
	releasesURL string
	// downloadsURL stands in for githubDownloadURL in tests, where the
	// signatures of desktop updates are read.
	downloadsURL string

	sigMu sync.Mutex
	sigs  map[string]cachedSig // by "<tag>/<file>"

	fetchMu   sync.Mutex // one request to GitHub at a time
	mu        sync.RWMutex
	releases  []publishedRelease // newest first; nil until GitHub answered with one
	etag      string             // of releases
	fetchedAt time.Time          // of the last attempt, failed or not
}

// publishedRelease is a release a download may point at: published, not a
// prerelease, tagged vX.Y.Z. files holds the files whose upload finished.
type publishedRelease struct {
	tag     string
	version [3]int
	files   map[string]bool
}

// releaseList returns the published releases, newest first, asking GitHub
// at most once per versionCacheTTL. A failed request keeps the last list;
// ok is false only when GitHub has never answered with one.
func (h *DistributionHandler) releaseList() (rels []publishedRelease, ok bool) {
	if rels, fresh := h.cachedReleases(); fresh {
		return rels, rels != nil
	}
	h.fetchMu.Lock()
	defer h.fetchMu.Unlock()
	// Another request may have fetched it while this one waited.
	if rels, fresh := h.cachedReleases(); fresh {
		return rels, rels != nil
	}

	h.mu.RLock()
	etag := h.etag
	h.mu.RUnlock()
	url := h.releasesURL
	if url == "" {
		url = githubReleasesURL
	}
	fetched, notModified, newETag, err := fetchReleases(url, etag)

	h.mu.Lock()
	defer h.mu.Unlock()
	h.fetchedAt = time.Now()
	switch {
	case err != nil:
		if h.releases != nil {
			log.Printf("[dist] cannot list releases, keeping the list from before: %v", err)
		} else {
			log.Printf("[dist] cannot list releases, downloads name %s: %v", buildinfo.Version, err)
		}
	case !notModified:
		h.releases, h.etag = fetched, newETag
	}
	return h.releases, h.releases != nil
}

func (h *DistributionHandler) cachedReleases() (rels []publishedRelease, fresh bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.releases, !h.fetchedAt.IsZero() && time.Since(h.fetchedAt) < versionCacheTTL
}

// fetchReleases asks GitHub for its list of releases, with If-None-Match
// when etag is set. An answer that names no release to download from is an
// error: it must not empty the list.
func fetchReleases(url, etag string) (rels []publishedRelease, notModified bool, newETag string, err error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, false, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, true, etag, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, false, "", fmt.Errorf("GitHub API returned %d: %s", resp.StatusCode, body)
	}

	var list []struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReleasesBody)).Decode(&list); err != nil {
		return nil, false, "", fmt.Errorf("cannot read the list of releases: %w", err)
	}
	for _, r := range list {
		if r.Draft || r.Prerelease || !releaseTag.MatchString(r.TagName) {
			continue
		}
		v, _ := parseSemverComponents(r.TagName)
		files := make(map[string]bool, len(r.Assets))
		for _, a := range r.Assets {
			// "open" while the upload runs.
			if a.State == "uploaded" {
				files[a.Name] = true
			}
		}
		rels = append(rels, publishedRelease{tag: r.TagName, version: v, files: files})
	}
	if len(rels) == 0 {
		return nil, false, "", fmt.Errorf("GitHub listed no published release (%d entries)", len(list))
	}
	slices.SortFunc(rels, func(a, b publishedRelease) int {
		return slices.Compare(b.version[:], a.version[:])
	})
	return rels, false, resp.Header.Get("ETag"), nil
}

// newestWith returns the newest release that has every one of files. With
// no list from GitHub it returns this server's own version, as downloads
// always did; with a list that has no such release, ok is false.
func (h *DistributionHandler) newestWith(files ...string) (tag string, ok bool) {
	rels, have := h.releaseList()
	if !have {
		return buildinfo.Version, true
	}
	for _, r := range rels {
		if hasAll(r, files) {
			return r.tag, true
		}
	}
	return "", false
}

func hasAll(r publishedRelease, files []string) bool {
	for _, f := range files {
		if !r.files[f] {
			return false
		}
	}
	return true
}

// Version returns the latest available version as JSON.
// GET /version — public, no auth.
//
// "version" is the newest release whose binaries can be downloaded:
// hop-agent update and hop-server update install what it names, from
// /download/. Until December 2026 it was max(this server's version,
// GitHub's latest) (Phase CC); but the Docker image is built without
// waiting for the binaries, and GitHub's latest can lack them, so it
// named releases that update could not download.
//
// "desktop" names, per platform of the desktop app (desktopPlatforms), the
// newest release with every installer for it: on a Mac what Install gets
// through install-mac.sh, elsewhere what /download offers. They differ
// from "version" while only part of a release is up, and from each other
// when one platform's build failed. A platform no listed release has is
// left out.
//
// Before any list from GitHub "version" names this server's own version,
// as downloads do then, and "desktop" names no platform: nothing says
// which installers that release has, and an offer whose Install finds no
// file is worse than none. "version" also names this server's own version
// when the list has no release with SHA256SUMS; downloads of binaries then
// answer 404, and an update fails with that.
func (h *DistributionHandler) Version(w http.ResponseWriter, r *http.Request) {
	latest, ok := h.newestWith(checksumsFile)
	if !ok {
		latest = buildinfo.Version
	}
	desktop := map[string]string{}
	if _, have := h.releaseList(); have {
		for platform, files := range desktopPlatforms {
			if tag, ok := h.newestWith(files...); ok {
				desktop[platform] = tag
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"version": latest,
		"current": buildinfo.Version,
		"desktop": desktop,
	})
}

// parseSemverComponents extracts the [major, minor, patch] integer
// triple from a tag string like `v0.10.94-dirty`. Returns (triple,
// true) on success, ([0,0,0], false) on parse failure.
func parseSemverComponents(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexByte(s, '-'); i >= 0 {
		s = s[:i]
	}
	parts := strings.SplitN(s, ".", 4)
	if len(parts) < 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		n, err := parseUint(parts[i])
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// parseUint is fmt.Sscanf-free; just digits.
func parseUint(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("non-digit %q", c)
		}
		n = n*10 + int(c-'0')
	}
	return n, nil
}

// Download redirects to the GitHub Release asset for the requested binary,
// of the one ?version= names or else of the newest release that has it and
// its checksums.
// GET /download/{binary} — public, no auth.
func (h *DistributionHandler) Download(w http.ResponseWriter, r *http.Request) {
	binary := chi.URLParam(r, "binary")

	if !validBinaryName.MatchString(binary) {
		http.Error(w, "Invalid binary name. Expected: hop-{agent|server}-{linux|darwin|windows}-{amd64|arm64}", http.StatusBadRequest)
		return
	}
	h.redirect(w, r, binary, binary, checksumsFile)
}

// DownloadChecksums redirects to the SHA256SUMS file of the release
// ?version= names, or else of the newest release that has one.
// GET /download/SHA256SUMS — public, no auth.
func (h *DistributionHandler) DownloadChecksums(w http.ResponseWriter, r *http.Request) {
	h.redirect(w, r, checksumsFile, checksumsFile)
}

// DownloadSignature redirects to the signature of SHA256SUMS. hop-agent
// update asks for it with ?version= (the release whose SHA256SUMS it checks);
// without, it comes from the newest release that has both.
// GET /download/SHA256SUMS.minisig — public, no auth.
func (h *DistributionHandler) DownloadSignature(w http.ResponseWriter, r *http.Request) {
	h.redirect(w, r, signatureFile, checksumsFile, signatureFile)
}

var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

const invalidVersion = "Invalid version. Expected a release tag such as v0.11.33."

// redirect sends the client to file in the release ?version= names
// (install.sh --version), or else in the newest release that has all of
// needed. A ?version= that is not a release tag, an empty one included, is
// refused rather than replaced by the newest: the script would install
// something it was not asked for.
func (h *DistributionHandler) redirect(w http.ResponseWriter, r *http.Request, file string, needed ...string) {
	q := r.URL.Query()
	version := q.Get("version")
	if q.Has("version") {
		if !releaseTag.MatchString(version) {
			http.Error(w, invalidVersion, http.StatusBadRequest)
			return
		}
	} else {
		tag, ok := h.newestWith(needed...)
		if !ok {
			http.Error(w, file+" is not in any of the recent releases.", http.StatusNotFound)
			return
		}
		version = tag
	}
	http.Redirect(w, r, fmt.Sprintf("%s/%s/%s", githubDownloadURL, version, file), http.StatusFound)
}

// DownloadDesktop redirects to the desktop client asset (DMG, exe, AppImage)
// for the requested platform in the release ?version= names (what
// /desktop/update offers), or else in the newest release that has it.
// GET /download/desktop/{asset} — public, no auth.
//
// asset is one of: hopssh-macos-aarch64.dmg, hopssh-macos-aarch64.dmg.sha256,
// hopssh-macos-aarch64.app.tar.gz,
// hopssh-windows-{x86_64|aarch64}.msi, hopssh-windows-{x86_64|aarch64}-setup.exe,
// hopssh-linux-{x86_64|aarch64}.{AppImage|deb|rpm}.
func (h *DistributionHandler) DownloadDesktop(w http.ResponseWriter, r *http.Request) {
	asset := chi.URLParam(r, "asset")
	if !validDesktopAsset.MatchString(asset) && !validDesktopChecksum(asset) {
		http.Error(w, "Invalid desktop asset name. Expected one of: hopssh-macos-aarch64.dmg, hopssh-macos-aarch64.dmg.sha256, hopssh-macos-aarch64.app.tar.gz, hopssh-windows-{x86_64|aarch64}.msi, hopssh-windows-{x86_64|aarch64}-setup.exe, hopssh-linux-{x86_64|aarch64}.{AppImage|deb|rpm}", http.StatusBadRequest)
		return
	}
	needed := []string{asset}
	if asset == macDMG || asset == macDMG+".sha256" {
		needed = []string{macDMG, macDMG + ".sha256"}
	}
	h.redirect(w, r, asset, needed...)
}

// validDesktopChecksum reports whether asset names the checksum file that
// release-desktop.yml publishes next to the macOS DMG; install-mac.sh
// refuses to install without it.
func validDesktopChecksum(asset string) bool {
	return asset == "hopssh-macos-aarch64.dmg.sha256"
}

// desktopUpdateFiles maps what the desktop app's updater (tauri-plugin-
// updater) reports, "<target>-<arch>-<bundle type>", to the file it
// installs. release-desktop.yml signs each one, and uploads the signature
// as <file>.sig after the file (docs/wiki/decisions/update-signing.md).
var desktopUpdateFiles = map[string]string{
	"darwin-aarch64-app":    "hopssh-macos-aarch64.app.tar.gz",
	"windows-x86_64-nsis":   "hopssh-windows-x86_64-setup.exe",
	"windows-x86_64-msi":    "hopssh-windows-x86_64.msi",
	"windows-aarch64-nsis":  "hopssh-windows-aarch64-setup.exe",
	"windows-aarch64-msi":   "hopssh-windows-aarch64.msi",
	"linux-x86_64-appimage": "hopssh-linux-x86_64.AppImage",
	"linux-x86_64-deb":      "hopssh-linux-x86_64.deb",
	"linux-x86_64-rpm":      "hopssh-linux-x86_64.rpm",
	"linux-aarch64-deb":     "hopssh-linux-aarch64.deb",
	"linux-aarch64-rpm":     "hopssh-linux-aarch64.rpm",
}

// appVersion is the version the desktop app reports: what its Cargo
// and Tauri configuration say, with or without a "v".
var appVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// maxDesktopSig bounds a .sig read from a release. One is about 400
// bytes: the base64 of a minisign signature with a short trusted comment.
const maxDesktopSig = 4 << 10

// cachedSig is a .sig read from a release, or why it could not be.
type cachedSig struct {
	sig string
	err error
	at  time.Time
}

// DesktopUpdate tells the desktop app's updater whether there is a newer
// release for its platform, and where it is.
// GET /desktop/update?target=&arch=&bundle=&current= — public, no auth.
//
// 204: nothing newer, or no list from GitHub yet. 200: the newest release
// that has the platform's file and its signature, as JSON: the version, the
// file's URL here (with ?version=, so a release uploaded in between does
// not replace it), and the signature, which the app checks against its
// compiled-in key before it installs anything. 404: a platform no release
// builds an update for (the app keeps /download). 502: the signature
// cannot be read, or is not one: the app would download the file only to
// refuse it.
func (h *DistributionHandler) DesktopUpdate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	file, ok := desktopUpdateFiles[q.Get("target")+"-"+q.Get("arch")+"-"+q.Get("bundle")]
	if !ok {
		http.Error(w, "No update is built for this platform; see /download.", http.StatusNotFound)
		return
	}
	current := q.Get("current")
	if !appVersion.MatchString(current) {
		http.Error(w, "Invalid current version. Expected one such as 0.11.40.", http.StatusBadRequest)
		return
	}
	rels, have := h.releaseList()
	if !have {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	i := slices.IndexFunc(rels, func(r publishedRelease) bool { return hasAll(r, []string{file, file + ".sig"}) })
	if i < 0 || !newerThan(rels[i].version, current) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	tag := rels[i].tag
	sig, err := h.desktopSignature(tag, file)
	if err != nil {
		log.Printf("[dist] desktop update %s %s: %v", tag, file, err)
		http.Error(w, "Cannot read the signature of the update.", http.StatusBadGateway)
		return
	}
	url := fmt.Sprintf("%s/%s/%s", githubDownloadURL, tag, file)
	if h.Endpoint != "" {
		url = strings.TrimRight(h.Endpoint, "/") + "/download/desktop/" + file + "?version=" + tag
	}
	writeJSON(w, map[string]string{"version": tag, "url": url, "signature": sig})
}

// newerThan reports whether release v is newer than the app's version
// current (appVersion): a higher X.Y.Z, or the same one when current is a
// pre-release. Build metadata ("+…") does not count.
func newerThan(v [3]int, current string) bool {
	core, _, _ := strings.Cut(current, "+")
	c, _ := parseSemverComponents(core)
	if d := slices.Compare(v[:], c[:]); d != 0 {
		return d > 0
	}
	return strings.Contains(core, "-")
}

// desktopSignature returns the .sig of file in release tag, read from the
// release at most once per versionCacheTTL (every app asks at every launch).
// Read again after that, a release whose files were uploaded again is
// offered with its new signature. When a read fails, the signature read
// before is kept: it is the release's, and the app checks it. Without one,
// the failure is kept, so that apps asking while GitHub cannot be reached do
// not each wait for it. GitHub is asked without the lock held: one slow read
// holds up only the apps that need it.
func (h *DistributionHandler) desktopSignature(tag, file string) (string, error) {
	key := tag + "/" + file
	h.sigMu.Lock()
	before, ok := h.sigs[key]
	h.sigMu.Unlock()
	if ok && time.Since(before.at) < versionCacheTTL {
		return before.sig, before.err
	}
	base := h.downloadsURL
	if base == "" {
		base = githubDownloadURL
	}
	sig, err := fetchDesktopSignature(base + "/" + key + ".sig")
	next := cachedSig{sig: sig, err: err, at: time.Now()}
	if err != nil && ok && before.err == nil {
		log.Printf("[dist] desktop update %s: %v; keeping the signature read before", key, err)
		next = cachedSig{sig: before.sig, at: next.at}
	}
	h.sigMu.Lock()
	if h.sigs == nil {
		h.sigs = map[string]cachedSig{}
	}
	h.sigs[key] = next
	h.sigMu.Unlock()
	return next.sig, next.err
}

// fetchDesktopSignature reads a .sig and checks that it is one: the base64
// of a minisign signature file. Whether it is valid the app decides.
func fetchDesktopSignature(url string) (string, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDesktopSig+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxDesktopSig {
		return "", fmt.Errorf("%s: larger than %d bytes", url, maxDesktopSig)
	}
	sig := strings.TrimSpace(string(body))
	// Go's base64 skips line ends; the app's does not, and would refuse the
	// update only after downloading it.
	if strings.ContainsAny(sig, " \t\r\n") {
		return "", fmt.Errorf("%s: not one line of base64", url)
	}
	decoded, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return "", fmt.Errorf("%s: not base64: %v", url, err)
	}
	if !strings.HasPrefix(string(decoded), "untrusted comment: ") || !strings.Contains(string(decoded), "\ntrusted comment: ") {
		return "", fmt.Errorf("%s: not a minisign signature", url)
	}
	return sig, nil
}

// InstallDesktopScript serves a curl-pipeable shell installer for the
// macOS .app. Bypasses the Gatekeeper notarization wall on macOS
// Sequoia: files downloaded via curl never get the com.apple.quarantine
// xattr (only browsers set it), so an ad-hoc-signed .app installed
// this way launches without the "Apple could not verify..." dialog.
//
// GET /install-mac.sh — public, no auth.
//
// Usage from the user's terminal:
//
//	curl -fsSL https://hopssh.com/install-mac.sh | bash
func (h *DistributionHandler) InstallDesktopScript(w http.ResponseWriter, r *http.Request) {
	endpoint := h.Endpoint
	if strings.Contains(endpoint, "localhost") || strings.Contains(endpoint, "127.0.0.1") {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		} else if TrustedProxy && r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		endpoint = fmt.Sprintf("%s://%s", scheme, r.Host)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, generateMacInstallScript(endpoint))
}

// generateMacInstallScript builds a bash one-liner that downloads the
// DMG, mounts it, copies hopssh.app into /Applications, ejects the
// DMG, strips quarantine, and launches the app. Because the script
// runs from the user's terminal (curl-fetched), the DMG download
// itself goes via curl too — no quarantine xattr ever gets set.
func generateMacInstallScript(endpoint string) string {
	return `#!/usr/bin/env bash
# hopssh macOS installer — bypasses Gatekeeper notarization gate by
# downloading + installing via curl (which doesn't set quarantine
# xattrs the way browsers do).
#
# Usage:  curl -fsSL ` + endpoint + `/install-mac.sh | bash
set -euo pipefail

OS=$(uname -s)
if [ "$OS" != "Darwin" ]; then
  echo "Error: this installer is macOS-only." >&2
  exit 1
fi

ARCH=$(uname -m)
case "$ARCH" in
  arm64)  ASSET="hopssh-macos-aarch64.dmg" ;;
  x86_64)
    cat <<'EOF' >&2
Error: hopssh dropped Intel macOS support on 2026-05-09.
The desktop client now ships Apple Silicon only.

If you have an Intel Mac, the CLI agent still works:
  curl -fsSL ` + endpoint + `/install.sh | sudo bash

Run the dashboard from any browser. We'll consider re-adding the
Intel desktop build if there's verifiable demand — file an issue at
https://github.com/trustos/hopssh/issues with your use case.
EOF
    exit 1 ;;
  *) echo "Error: unsupported arch $ARCH" >&2; exit 1 ;;
esac

# Prompt for the admin password UP FRONT so failures are loud and
# happen before we've downloaded a 25 MB DMG. Without this, the first
# sudo call lands at the rm/ditto step mid-script — if the user has
# wandered away from the terminal, sudo's 5s default Touch ID timeout
# silently fails, the script aborts, and prior installs never see the
# new bundle. We've watched this fail repeatedly in the field.
echo "==> Requesting admin password (needed to write to /Applications)..."
if ! sudo -v; then
  echo "Error: admin password required to install into /Applications. Aborting." >&2
  exit 1
fi

TMPDMG=$(mktemp -t hopssh-XXXXXX.dmg)
# A mount point of our own: a "hopssh" volume that is already mounted
# (an older DMG opened by hand) would push ours to "/Volumes/hopssh 1",
# and the copy below would then take the app from the old one.
MNT=$(mktemp -d -t hopssh-mount)

# Keep sudo's credential cache warm for the duration of the script
# (default 5 min timeout otherwise). Background job — killed on EXIT.
# disown removes the job from bash's job table so the eventual
# kill-on-EXIT does NOT print a "Terminated: 15" notice to the
# user's Terminal — cosmetic noise from job control that looks
# like an install failure to non-technical users. Nothing between
# its start and the trap may fail: the script would end and leave
# it running.
( while true; do sudo -n true 2>/dev/null; sleep 30; done ) &
SUDO_KEEPALIVE_PID=$!
disown $SUDO_KEEPALIVE_PID 2>/dev/null || true
trap "kill $SUDO_KEEPALIVE_PID 2>/dev/null || true; rm -f $TMPDMG; hdiutil detach $MNT 2>/dev/null || true; rmdir $MNT 2>/dev/null || true" EXIT

echo "==> Downloading $ASSET..."
if ! curl -fsSL "` + endpoint + `/download/desktop/$ASSET" -o "$TMPDMG"; then
  echo "Error: failed to download $ASSET from ` + endpoint + `" >&2
  exit 1
fi

# The DMG is copied into /Applications as root, so it has to match the
# checksum published with the release first.
echo "==> Verifying checksum..."
if ! EXPECTED=$(curl -fsSL "` + endpoint + `/download/desktop/$ASSET.sha256"); then
  echo "Error: failed to download the checksum of $ASSET from ` + endpoint + `, so it cannot be checked. Nothing was installed." >&2
  exit 1
fi
EXPECTED=$(printf '%s\n' "$EXPECTED" | awk 'NR == 1 { print $1 }')
ACTUAL=$(shasum -a 256 "$TMPDMG" | awk '{print $1}')
if [ -z "$EXPECTED" ] || [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "Error: checksum verification failed for $ASSET (expected: ${EXPECTED:-none}, got: $ACTUAL). Nothing was installed." >&2
  exit 1
fi
echo "    Checksum verified."

echo "==> Mounting DMG..."
if ! hdiutil attach "$TMPDMG" -nobrowse -quiet -mountpoint "$MNT"; then
  echo "Error: failed to mount DMG" >&2
  exit 1
fi

echo "==> Installing to /Applications..."
HAD_PRIOR_INSTALL=0
if [ -d /Applications/hopssh.app ]; then
  HAD_PRIOR_INSTALL=1
  killall hopssh-desktop 2>/dev/null || true
  sleep 1
  if ! sudo rm -rf /Applications/hopssh.app; then
    echo "Error: failed to remove existing /Applications/hopssh.app — install aborted" >&2
    exit 1
  fi
fi
if ! sudo /usr/bin/ditto --noextattr "$MNT/hopssh.app" /Applications/hopssh.app; then
  echo "Error: failed to copy hopssh.app into /Applications" >&2
  exit 1
fi

# Phase J: when the user previously enabled "Run in the background"
# (Settings → Preferences), a LaunchDaemon at /Library/LaunchDaemons/
# com.hopssh.agent.plist runs /usr/local/bin/hop-agent as root. The
# .app updater only refreshes the bundle's child binary — the system
# binary stays at whatever version the user converted at. Without
# this step, system-mode users keep seeing the OLD agent version in
# Settings → Updates even after a fresh install. Refresh both.
#
# But never take it back: hop-agent update can put it ahead of the app.
# While a release's macOS build is still uploading, or after it failed,
# the DMG is the release before.
agent_version() {
  { "$1" version 2>/dev/null || true; } | awk 'NR == 1 { print $2 }'
}
# older A B: A and B are release tags (vX.Y.Z) and A is the older one.
# Anything else, a dev build included, is not compared.
older() {
  local a b i
  [[ $1 =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] || return 1
  a=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}")
  [[ $2 =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] || return 1
  b=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}")
  for i in 0 1 2; do
    if (( 10#${a[i]} < 10#${b[i]} )); then return 0; fi
    if (( 10#${a[i]} > 10#${b[i]} )); then return 1; fi
  done
  return 1
}
if [ -f /Library/LaunchDaemons/com.hopssh.agent.plist ]; then
  SERVICE_VERSION=$(agent_version /usr/local/bin/hop-agent)
  APP_VERSION=$(agent_version /Applications/hopssh.app/Contents/Resources/binaries/hop-agent)
  if older "$APP_VERSION" "$SERVICE_VERSION"; then
    echo "==> Keeping system-mode hop-agent $SERVICE_VERSION: this app brings $APP_VERSION, an older release."
  else
    echo "==> Refreshing system-mode hop-agent (LaunchDaemon detected)..."
    if ! sudo cp /Applications/hopssh.app/Contents/Resources/binaries/hop-agent /usr/local/bin/hop-agent; then
      echo "Warning: failed to refresh /usr/local/bin/hop-agent — system mode may report stale version" >&2
    else
      sudo launchctl kickstart -k system/com.hopssh.agent 2>/dev/null || true
    fi
  fi
fi

echo "==> Ejecting DMG..."
hdiutil detach "$MNT" -quiet

echo "==> Removing any quarantine xattr (defense-in-depth)..."
sudo xattr -cr /Applications/hopssh.app 2>/dev/null || true

# When replacing an existing install we just SIGKILL'd the running .app
# above. macOS's SystemUIServer doesn't always reap the dead process's
# NSStatusItem; the ghost survives until logout/reboot, and the new
# .app's tray icon registers alongside it — user sees TWO icons. Flush
# the cache by restarting SystemUIServer + ControlCenter (both daemons
# auto-restart via launchd in <5s with a fresh menubar that contains
# only currently-registered status items).
#
# Skipped on first install (HAD_PRIOR_INSTALL=0) because there's no
# stale registration to flush and the restart blanks the user's whole
# menubar for ~3s — not worth it for the no-ghost case.
if [ "$HAD_PRIOR_INSTALL" = 1 ]; then
  echo "==> Flushing menubar (clears the prior install's tray ghost)..."
  killall SystemUIServer 2>/dev/null || true
  killall ControlCenter 2>/dev/null || true
  sleep 2
fi

echo "==> Launching hopssh..."
open /Applications/hopssh.app

echo ""
echo "Done. hopssh is now running. Click the menubar icon to get started."
`
}

// InstallWindowsScript serves the PowerShell installer of hop-agent.
// GET /install.ps1 — public, no auth.
//
//	irm https://hopssh.com/install.ps1 | iex
func (h *DistributionHandler) InstallWindowsScript(w http.ResponseWriter, r *http.Request) {
	endpoint := h.Endpoint
	if strings.Contains(endpoint, "localhost") || strings.Contains(endpoint, "127.0.0.1") {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		} else if TrustedProxy && r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		endpoint = fmt.Sprintf("%s://%s", scheme, r.Host)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, generateWindowsInstallScript(endpoint))
}

// generateWindowsInstallScript builds the script behind "irm … | iex".
// Under iex an "exit" closes the user's window, so every stop is a throw
// caught at the end. The script has no backtick: this is a Go raw string.
func generateWindowsInstallScript(endpoint string) string {
	return `# hopssh installer for Windows (hop-agent)
# Usage, in PowerShell opened as Administrator:
#   irm ` + endpoint + `/install.ps1 | iex
& {
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue'
  $endpoint = '` + strings.ReplaceAll(endpoint, "'", "''") + `'
  try {
    $me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
    if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
      throw 'This window is not elevated. Open the Start menu, type PowerShell, choose "Run as Administrator", and run the line again.'
    }

    # Windows PowerShell 5.1 on older systems does not offer TLS 1.2 by itself.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    # The machine's own architecture. The variables of the process say
    # AMD64 in an emulated x64 PowerShell on an ARM64 machine.
    $envKey = 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment'
    $cpu = (Get-ItemProperty $envKey).PROCESSOR_ARCHITECTURE
    switch ($cpu) {
      'ARM64' { $arch = 'arm64' }
      'AMD64' { $arch = 'amd64' }
      default { throw "Unsupported processor: $cpu. hop-agent is built for x64 and ARM64." }
    }
    $bin = "hop-agent-windows-$arch.exe"

    # A 32-bit PowerShell is shown "Program Files (x86)" as ProgramFiles.
    $programFiles = $env:ProgramW6432
    if (-not $programFiles) { $programFiles = $env:ProgramFiles }
    $dir = Join-Path $programFiles 'hopssh'
    $exe = Join-Path $dir 'hop-agent.exe'
    $new = "$exe.download"
    $sums = "$exe.sums"
    New-Item -ItemType Directory -Force -Path $dir | Out-Null

    Write-Host "==> Downloading $bin"
    try {
      Invoke-WebRequest -UseBasicParsing -Uri "$endpoint/download/$bin" -OutFile $new
    } catch {
      throw "Could not download $endpoint/download/$bin ($($_.Exception.Message)) Nothing was installed."
    }
    try {
      Invoke-WebRequest -UseBasicParsing -Uri "$endpoint/download/SHA256SUMS" -OutFile $sums
    } catch {
      throw "Could not download the checksums from $endpoint/download/SHA256SUMS ($($_.Exception.Message)) Nothing was installed."
    }

    # The file name is compared exactly, and exactly one line may name it.
    $found = @()
    foreach ($line in Get-Content $sums) {
      $parts = $line.Trim() -split '\s+'
      if ($parts.Count -ge 2 -and $parts[1].TrimStart('*') -ceq $bin) { $found += $parts[0] }
    }
    if ($found.Count -eq 0) {
      throw "No checksum for $bin in $endpoint/download/SHA256SUMS. Nothing was installed."
    }
    if ($found.Count -gt 1) {
      throw "$endpoint/download/SHA256SUMS has $($found.Count) lines for $bin. Nothing was installed."
    }
    $expected = $found[0].ToLower()
    $actual = (Get-FileHash -Algorithm SHA256 -Path $new).Hash.ToLower()
    if ($actual -ne $expected) {
      throw "Checksum mismatch for $bin (expected $expected, got $actual). Nothing was installed."
    }
    Write-Host '    Checksum verified.'

    # A running hop-agent.exe cannot be overwritten, but it can be renamed.
    # The agent deletes the .old file when it next starts.
    $hadOne = Test-Path $exe
    if ($hadOne) {
      Remove-Item "$exe.old" -Force -ErrorAction SilentlyContinue
      if (Test-Path "$exe.old") {
        throw "$exe.old is still in use by a hop-agent started before an earlier update. Close it or restart the computer, then run this again. Nothing was installed."
      }
      Rename-Item -Path $exe -NewName 'hop-agent.exe.old'
    }
    try {
      Move-Item -Path $new -Destination $exe
    } catch {
      if ($hadOne) { Rename-Item -Path "$exe.old" -NewName 'hop-agent.exe' }
      throw "Could not put the new hop-agent.exe in place ($($_.Exception.Message)) Nothing was changed."
    }
    Write-Host "    Installed: $exe"

    # The PATH of the machine, read and written as it is stored: entries
    # such as %SystemRoot% stay unexpanded. "hop-agent uninstall" removes
    # the entry again. A failure here keeps the installed file and goes on
    # to the service step; the warning says what to do by hand.
    try {
      $key = Get-Item $envKey
      $machinePath = $key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
      if (($machinePath -split ';') -notcontains $dir) {
        # A missing Path is created as REG_EXPAND_SZ, the kind Windows uses for it.
        $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
        if ($key.GetValueNames() -contains 'Path') { $kind = $key.GetValueKind('Path') }
        $newPath = $dir
        if ($machinePath.Trim(';') -ne '') { $newPath = $machinePath.TrimEnd(';') + ';' + $dir }
        Set-ItemProperty -Path $envKey -Name 'Path' -Value $newPath -Type $kind
        # Clearing a variable that does not exist tells running programs
        # that the environment has changed.
        [Environment]::SetEnvironmentVariable('HOPSSH_INSTALL_REFRESH', $null, 'Machine')
      }
    } catch {
      Write-Host "    Warning: hop-agent.exe is installed in $dir, but that folder was not added to the PATH of the machine ($($_.Exception.Message))." -ForegroundColor Yellow
      Write-Host "    Use the full path $exe, or add $dir to the Path by hand."
    }
    if (($env:Path -split ';') -notcontains $dir) { $env:Path = $env:Path.TrimEnd(';') + ';' + $dir }

    Write-Host ''
    $svc = Get-CimInstance Win32_Service -Filter "Name='hop-agent'" -ErrorAction SilentlyContinue
    if ($svc -and -not $svc.PathName.ToLower().Contains($exe.ToLower())) {
      Write-Host '==> hop-agent installed, but the hop-agent service of this machine runs another file:'
      Write-Host "      $($svc.PathName)"
      Write-Host '    That file was not changed. To update it, run "update" with it, for example:'
      Write-Host '      & "C:\path\to\hop-agent.exe" update'
    } elseif ($svc -and $svc.State -eq 'Running') {
      try {
        Restart-Service -Name 'hop-agent'
      } catch {
        throw "The new hop-agent.exe is in place, but its service did not restart ($($_.Exception.Message)) Start it with: Start-Service hop-agent"
      }
      Write-Host '==> hop-agent updated and its service restarted.'
    } elseif ($svc) {
      # The service is not running. It is left as it was.
      Write-Host "==> hop-agent updated. The service is still $($svc.State), so it was not restarted."
      Write-Host '    To start it: Start-Service hop-agent'
    } else {
      Write-Host '==> hop-agent installed.'
      Write-Host ''
      Write-Host '    Next: join your network from this window:'
      Write-Host "      hop-agent enroll --endpoint $endpoint"
      Write-Host ''
      Write-Host '    Or with a token from the dashboard:'
      Write-Host "      '<token>' | hop-agent enroll --token-stdin --endpoint $endpoint"
    }
  } catch {
    Write-Host ''
    Write-Host "Error: $($_.Exception.Message)" -ForegroundColor Red
  } finally {
    # What is left of a run that stopped half-way.
    foreach ($f in $new, $sums) {
      if ($f) { Remove-Item $f -Force -ErrorAction SilentlyContinue }
    }
  }
}
`
}

// InstallScript serves a dynamically generated install script with the endpoint pre-baked.
// GET /install.sh — public, no auth.
func (h *DistributionHandler) InstallScript(w http.ResponseWriter, r *http.Request) {
	endpoint := h.Endpoint

	// Use request host as fallback if endpoint is localhost.
	if strings.Contains(endpoint, "localhost") || strings.Contains(endpoint, "127.0.0.1") {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		} else if TrustedProxy && r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		endpoint = fmt.Sprintf("%s://%s", scheme, r.Host)
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, generateInstallScript(endpoint))
}

func generateInstallScript(endpoint string) string {
	return `#!/usr/bin/env bash
# hopssh install script
# Usage:
#   curl -fsSL ` + endpoint + `/install.sh | bash                  # install hop-agent (default)
#   curl -fsSL ` + endpoint + `/install.sh | bash -s -- --server     # install hop-server
#   curl -fsSL ` + endpoint + `/install.sh | bash -s -- --all        # install both
#   curl -fsSL ` + endpoint + `/install.sh | bash -s -- --version v0.2.0  # specific version
set -euo pipefail

ENDPOINT="` + endpoint + `"
COMPONENT="agent"
VERSION=""
QUERY=""

while [ $# -gt 0 ]; do
  case "$1" in
    --server)  COMPONENT="server"; shift ;;
    --all)     COMPONENT="all"; shift ;;
    --version)
      VERSION="${2:-}"
      if ! printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
        echo "Error: --version takes a release tag such as v0.11.33."
        exit 1
      fi
      shift 2 ;;
    *)         echo "Unknown option: $1"; exit 1 ;;
  esac
done

# Detect OS
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
  linux)  OS="linux" ;;
  darwin) OS="darwin" ;;
  mingw*|msys*|cygwin*)
    echo "Error: this script is for Linux and macOS."
    echo "On Windows, open PowerShell as Administrator and run:"
    echo "  irm ${ENDPOINT}/install.ps1 | iex"
    exit 1 ;;
  *)      echo "Error: Unsupported operating system: $OS"; echo "This script supports Linux and macOS."; exit 1 ;;
esac

# Detect architecture
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64)   ARCH="amd64" ;;
  aarch64|arm64)   ARCH="arm64" ;;
  *)               echo "Error: Unsupported architecture: $ARCH"; echo "hopssh supports x86_64 and ARM64."; exit 1 ;;
esac

# Determine version
if [ -z "$VERSION" ]; then
  VERSION=$(curl -fsSL "${ENDPOINT}/version" 2>/dev/null | grep -o '"version":"[^"]*"' | cut -d'"' -f4) || true
  if [ -z "$VERSION" ]; then
    echo "Error: Could not determine latest version from ${ENDPOINT}/version"
    echo "Try specifying a version: curl ... | bash -s -- --version v0.1.0"
    exit 1
  fi
else
  # The server sends the latest release unless it is asked for another.
  QUERY="?version=${VERSION}"
fi

echo "==> Installing hopssh ${VERSION} (${OS}/${ARCH})"

INSTALL_DIR="/usr/local/bin"
SUDO=""
if [ "$(id -u)" -ne 0 ]; then
  if command -v sudo &>/dev/null; then
    SUDO="sudo"
  else
    echo "Error: Not running as root and sudo is not available."
    echo "Run as root or install sudo."
    exit 1
  fi
fi

# verify_checksum <file> <name> <checksums>
# Stops the install unless <checksums> (the text of SHA256SUMS) has a line
# for <name> and <file> hashes to it.
verify_checksum() {
  local file="$1" name="$2" checksums="$3" expected actual
  expected=$(printf '%s\n' "$checksums" | awk -v n="$name" '{ sub(/\r$/, "") } $2 == n || $2 == "*" n { print $1; exit }')
  if [ -z "$expected" ]; then
    rm -f "$file"
    echo "Error: SHA256SUMS has no checksum for ${name}. It was not installed."
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$file" | awk '{print $1}') || actual=""
  elif command -v shasum >/dev/null 2>&1; then
    actual=$(shasum -a 256 "$file" | awk '{print $1}') || actual=""
  else
    rm -f "$file"
    echo "Error: neither sha256sum nor shasum is installed, so ${name} cannot be checked. It was not installed."
    exit 1
  fi
  if [ "$actual" != "$expected" ]; then
    rm -f "$file"
    echo "Error: Checksum verification failed for ${name}."
    echo "  Expected: ${expected}"
    echo "  Got:      ${actual}"
    echo "The download may be corrupted. It was not installed. Try again."
    exit 1
  fi
  echo "    Checksum verified."
}

install_binary() {
  local name="$1"
  local bin="hop-${name}-${OS}-${ARCH}"
  local url="${ENDPOINT}/download/${bin}${QUERY}"
  local tmpfile
  tmpfile=$(mktemp)

  echo "==> Downloading ${bin}..."
  if ! curl -fsSL "${url}" -o "${tmpfile}"; then
    rm -f "${tmpfile}"
    echo "Error: Failed to download ${bin} from ${url}"
    echo "Check that the control plane is running and the version exists."
    exit 1
  fi

  # Nothing is installed unless it matches its published checksum.
  local checksums
  if ! checksums=$(curl -fsSL "${ENDPOINT}/download/SHA256SUMS${QUERY}"); then
    rm -f "${tmpfile}"
    echo "Error: Failed to download ${ENDPOINT}/download/SHA256SUMS${QUERY}, so ${bin} cannot be checked. It was not installed."
    exit 1
  fi
  verify_checksum "${tmpfile}" "${bin}" "${checksums}"

  $SUDO install -m 755 "${tmpfile}" "${INSTALL_DIR}/hop-${name}"
  rm -f "${tmpfile}"
  echo "    Installed: ${INSTALL_DIR}/hop-${name}"
}

case "$COMPONENT" in
  agent)
    install_binary "agent"
    echo ""
    echo "==> hop-agent installed!"
    # Check if already enrolled — show different message for updates vs first install.
    if [ -f /etc/hop-agent/node.crt ] || [ -f "${HOME}/Library/Application Support/hopssh/node.crt" ] || [ -f "${HOME}/.config/hopssh/node.crt" ]; then
      echo ""
      echo "    Existing enrollment found. Restart the service to use the new version:"
      if command -v launchctl &>/dev/null; then
        echo "      sudo launchctl unload /Library/LaunchDaemons/com.hopssh.agent.plist"
        echo "      sudo launchctl load /Library/LaunchDaemons/com.hopssh.agent.plist"
      else
        echo "      sudo systemctl restart hop-agent"
      fi
    else
      echo ""
      echo "    Next: enroll this device into your network:"
      echo "      sudo hop-agent enroll --endpoint ${ENDPOINT}"
      echo ""
      echo "    Or with a token from the dashboard:"
      echo "      echo '<token>' | sudo hop-agent enroll --token-stdin --endpoint ${ENDPOINT}"
    fi
    ;;
  server)
    install_binary "server"
    echo ""
    echo "==> hop-server installed!"
    echo "    Next steps:"
    echo "      sudo hop-server install --endpoint http://YOUR_PUBLIC_IP:9473"
    ;;
  all)
    install_binary "agent"
    install_binary "server"
    echo ""
    echo "==> hop-agent and hop-server installed!"
    ;;
esac
`
}
