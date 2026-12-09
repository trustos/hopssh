package selfupdate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/trustos/hopssh/internal/buildinfo"
)

const (
	githubRepo        = "trustos/hopssh"
	githubReleasesURL = "https://api.github.com/repos/" + githubRepo + "/releases/latest"
	githubDownloadURL = "https://github.com/" + githubRepo + "/releases/download"
)

// githubDownloads is githubDownloadURL; tests point it elsewhere.
var githubDownloads = githubDownloadURL

// Release describes an available update.
type Release struct {
	Version string
	Source  string // "control-plane" or "github"
}

// Check queries the control plane (or GitHub as fallback) for the latest version.
// Returns nil if already up to date.
func Check(component, endpoint string) (*Release, error) {
	// Try control plane first.
	if endpoint != "" {
		release, err := checkControlPlane(endpoint)
		if err == nil {
			if !isUpdate(release.Version, buildinfo.Version) {
				return nil, nil
			}
			return release, nil
		}
		// Fall through to GitHub.
	}

	release, err := checkGitHub()
	if err != nil {
		if endpoint != "" {
			return nil, fmt.Errorf("cannot reach control plane at %s and GitHub API also failed: %w\nCheck network connectivity", endpoint, err)
		}
		return nil, fmt.Errorf("cannot reach GitHub API: %w\nIf rate limited, set GITHUB_TOKEN env var or try again later.\nCurrent version: %s", err, buildinfo.Version)
	}
	if !isUpdate(release.Version, buildinfo.Version) {
		return nil, nil
	}
	return release, nil
}

// isUpdate reports whether offered is an update for current: a higher
// version number when both are versions (a suffix such as -dirty does not
// count), and any other name otherwise, as before. A control plane names
// the newest release whose binaries are all up, which can be older than
// this binary: the agent of a desktop app whose DMG was up first, or a
// build of main. Installing that would be a downgrade; --force or
// --version still do it.
func isUpdate(offered, current string) bool {
	if offered == "" {
		return false
	}
	o, okO := versionNumbers(offered)
	c, okC := versionNumbers(current)
	if okO && okC {
		for i := range o {
			if o[i] != c[i] {
				return o[i] > c[i]
			}
		}
		return false
	}
	return offered != current
}

// versionNumbers reads vX.Y.Z, ignoring anything after a '-'.
func versionNumbers(v string) ([3]int, bool) {
	var out [3]int
	v, _, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		// Digits only (Atoi takes "+3"); a leading zero is allowed, as in
		// the server's parseSemverComponents.
		n, err := strconv.Atoi(p)
		if err != nil || strings.Trim(p, "0123456789") != "" {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func checkControlPlane(endpoint string) (*Release, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(endpoint + "/version")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return nil, err
	}
	return &Release{Version: v.Version, Source: "control-plane"}, nil
}

func checkGitHub() (*Release, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	req, _ := http.NewRequest("GET", githubReleasesURL, nil)
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		req.Header.Set("Authorization", "token "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 403 {
		return nil, fmt.Errorf("GitHub API rate limited (HTTP 403)")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub API returned HTTP %d", resp.StatusCode)
	}
	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, err
	}
	return &Release{Version: release.TagName, Source: "github"}, nil
}

// Apply downloads and installs the update. The current binary is atomically
// replaced, and only by a binary of a release whose SHA256SUMS is signed with
// a release key (minisign.go).
func Apply(component string, release *Release, endpoint string) error {
	// Only a release is signed, so nothing else can be checked.
	if !releaseTag.MatchString(release.Version) {
		return fmt.Errorf("%q is not a release (vX.Y.Z), so it cannot be checked. Nothing was installed", release.Version)
	}
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	binaryName := fmt.Sprintf("hop-%s-%s-%s%s", component, goos, goarch, ext)

	binaryURL, checksumsURL, signatureURLs := downloadURLs(release, endpoint, binaryName)

	// Find current binary path.
	currentPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot determine current binary path: %w", err)
	}
	currentPath, err = filepath.EvalSymlinks(currentPath)
	if err != nil {
		return fmt.Errorf("cannot resolve binary path: %w", err)
	}

	// Download to temp file in same directory (for atomic rename).
	dir := filepath.Dir(currentPath)
	tmpFile, err := os.CreateTemp(dir, "hop-update-*")
	if err != nil {
		return fmt.Errorf("cannot write to %s: %w\nRun with sudo: sudo hop-%s update", dir, err, component)
	}
	tmpPath := tmpFile.Name()
	// Closed first: Windows does not remove an open file, and a download
	// that was refused left its temp file next to the program.
	defer func() { tmpFile.Close(); os.Remove(tmpPath) }()

	fmt.Printf("==> Downloading %s %s...\n", component, release.Version)
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(binaryURL)
	if err != nil {
		return fmt.Errorf("download failed: %w\nCheck that the version %s exists", err, release.Version)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download failed (HTTP %d) from %s\nCheck that the version %s exists", resp.StatusCode, binaryURL, release.Version)
	}

	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		tmpFile.Close()
		return fmt.Errorf("download interrupted: %w", err)
	}
	tmpFile.Close()

	if err := verifyRelease(tmpPath, binaryName, release.Version, checksumsURL, signatureURLs, client); err != nil {
		return err
	}

	// Set executable permissions.
	if err := os.Chmod(tmpPath, 0755); err != nil {
		return fmt.Errorf("chmod failed: %w", err)
	}

	if err := replaceBinary(tmpPath, currentPath, runtime.GOOS == "windows"); err != nil {
		return fmt.Errorf("%w\nRun with sudo: sudo hop-%s update", err, component)
	}

	// The rename leaves the file's signature as the download's. On macOS
	// an ad-hoc re-sign keeps AMFI happy when a service spawns the binary
	// (the 2026-12-10 MBP incident: cp/ditto copies dropped the signature
	// validity and launchd killed the agent at every start). Best-effort:
	// a failure warns, it does not fail the update.
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("codesign", "--force", "--sign", "-", currentPath).CombinedOutput(); err != nil {
			fmt.Printf("    Warning: re-sign failed (%v): %s\n", err, strings.TrimSpace(string(out)))
		}
	}

	fmt.Printf("==> Updated hop-%s: %s → %s\n", component, buildinfo.Version, release.Version)

	// Restart service if running as systemd/launchd.
	restartService(component)
	return nil
}

var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// A release's checksums and their signature (minisign.go).
const (
	checksumsFile = "SHA256SUMS"
	signatureFile = "SHA256SUMS.minisig"
)

// downloadURLs returns where Apply fetches the binary and its checksums.
// From a control plane both ask for release.Version, so that they come
// from the release Check reported or --version named, not from whichever
// release the control plane finds newest at that moment. A version that is
// not a release tag ("dev", "v1.2.3-dirty") is not sent: a control plane
// refuses it. One older than v0.11.34 ignores the question and serves its
// newest, as before.
func downloadURLs(release *Release, endpoint, binaryName string) (binaryURL, checksumsURL string, signatureURLs []string) {
	github := func(file string) string { return fmt.Sprintf("%s/%s/%s", githubDownloads, release.Version, file) }
	if release.Source == "control-plane" && endpoint != "" {
		query := ""
		if releaseTag.MatchString(release.Version) {
			query = "?version=" + release.Version
		}
		signatureURLs = []string{endpoint + "/download/" + signatureFile + query}
		if query != "" {
			signatureURLs = append(signatureURLs, github(signatureFile))
		}
		return endpoint + "/download/" + binaryName + query, endpoint + "/download/SHA256SUMS" + query, signatureURLs
	}
	return github(binaryName), github("SHA256SUMS"), []string{github(signatureFile)}
}

// replaceBinary puts the downloaded file at currentPath.
//
// Windows can't overwrite a running .exe (ERROR_SHARING_VIOLATION), but
// renaming a running .exe to a sibling name IS allowed: the running process
// keeps its open handle, and the original path becomes free for the new
// binary. Any <exe>.old from a prior update is removed first so the rename
// doesn't collide. If the new binary then cannot be put in place the old one
// is moved back: until 2026-11-29 it was not, and the path was left empty.
func replaceBinary(tmpPath, currentPath string, aside bool) error {
	oldPath := currentPath + ".old"
	if aside {
		_ = os.Remove(oldPath) // best-effort; old file might not exist
		if err := os.Rename(currentPath, oldPath); err != nil {
			return fmt.Errorf("cannot move running binary aside: %w", err)
		}
	}
	if err := os.Rename(tmpPath, currentPath); err != nil {
		if aside {
			if back := os.Rename(oldPath, currentPath); back != nil {
				return fmt.Errorf("cannot replace binary at %s: %w; the old one is at %s (%v)", currentPath, err, oldPath, back)
			}
		}
		return fmt.Errorf("cannot replace binary at %s: %w", currentPath, err)
	}
	return nil
}

// The most Apply reads of SHA256SUMS and of its signature.
const (
	maxChecksums = 1 << 20
	maxSignature = 64 << 10
)

// verifyRelease checks the downloaded binary against its release: SHA256SUMS
// must be signed with a release key, for this version, and must list the
// binary's SHA-256. The signature is taken from the first of signatureURLs
// that serves one.
func verifyRelease(filePath, binaryName, version, checksumsURL string, signatureURLs []string, client *http.Client) error {
	const unchanged = "Aborting update — current binary unchanged"
	body, err := fetch(client, checksumsURL, maxChecksums)
	if err != nil {
		return fmt.Errorf("cannot fetch checksums: %w\n%s", err, unchanged)
	}
	var sig []byte
	var tried []string
	for _, u := range signatureURLs {
		if sig, err = fetch(client, u, maxSignature); err == nil {
			break
		}
		tried = append(tried, err.Error())
	}
	if sig == nil {
		return fmt.Errorf("cannot fetch the signature of the checksums: %s\n%s", strings.Join(tried, "; "), unchanged)
	}
	if err := VerifyChecksums(body, sig, version); err != nil {
		return fmt.Errorf("%v\n%s", err, unchanged)
	}
	fmt.Println("    Signature verified.")

	// Find expected checksum for our binary.
	var expected string
	for _, line := range strings.Split(string(body), "\n") {
		parts := strings.Fields(line)
		if len(parts) == 2 && parts[1] == binaryName {
			expected = parts[0]
			break
		}
	}
	if expected == "" {
		return fmt.Errorf("no checksum for %s in %s\n%s", binaryName, checksumsURL, unchanged)
	}

	// Compute actual checksum.
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("cannot read downloaded file for checksum: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("checksum computation failed: %w", err)
	}
	actual := hex.EncodeToString(h.Sum(nil))

	if actual != expected {
		return fmt.Errorf("checksum verification failed for %s\n  Expected: %s\n  Got:      %s\nThe download may be corrupted. %s", binaryName, expected, actual, unchanged)
	}
	fmt.Println("    Checksum verified.")
	return nil
}

// fetch returns the body of url, which must answer 200 with at most limit bytes.
func fetch(client *http.Client, url string, limit int64) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", url, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, limit)
	}
	return body, nil
}

func restartService(component string) {
	var serviceName string
	switch component {
	case "agent":
		serviceName = "hop-agent"
	case "server":
		serviceName = "hopssh"
	default:
		return
	}

	// Try systemd.
	if _, err := exec.LookPath("systemctl"); err == nil {
		// Check if the service exists and is active.
		if err := exec.Command("systemctl", "is-active", "--quiet", serviceName).Run(); err == nil {
			fmt.Printf("==> Restarting %s service...\n", serviceName)
			if out, err := exec.Command("systemctl", "restart", serviceName).CombinedOutput(); err != nil {
				fmt.Printf("    Warning: Failed to restart service: %v\n%s", err, out)
				fmt.Printf("    Restart manually: sudo systemctl restart %s\n", serviceName)
			} else {
				fmt.Println("    Service restarted.")
			}
			return
		}
	}

	// Try Windows SCM.
	if runtime.GOOS == "windows" {
		if err := exec.Command("sc.exe", "query", serviceName).Run(); err == nil {
			fmt.Printf("==> Restarting %s service...\n", serviceName)
			// sc.exe stop may fail if already stopped — that's fine.
			_ = exec.Command("sc.exe", "stop", serviceName).Run()
			// Poll until stopped; sc.exe start on a pending-stop state fails.
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				out, _ := exec.Command("sc.exe", "query", serviceName).CombinedOutput()
				if bytes.Contains(out, []byte("STATE              : 1")) { // SERVICE_STOPPED
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			if out, err := exec.Command("sc.exe", "start", serviceName).CombinedOutput(); err != nil {
				fmt.Printf("    Warning: Failed to restart service: %v\n%s", err, out)
				fmt.Printf("    Restart manually: sc.exe start %s\n", serviceName)
			} else {
				fmt.Println("    Service restarted.")
			}
			return
		}
	}

	// Try launchd (check both LaunchDaemons and LaunchAgents).
	if _, err := exec.LookPath("launchctl"); err == nil {
		label := "com.hopssh." + component
		if err := exec.Command("launchctl", "list", label).Run(); err == nil {
			// Try LaunchDaemons first (system-level), then LaunchAgents (user-level).
			var plistPath string
			daemonPath := "/Library/LaunchDaemons/com.hopssh." + component + ".plist"
			if _, err := os.Stat(daemonPath); err == nil {
				plistPath = daemonPath
			} else {
				home, _ := os.UserHomeDir()
				agentPath := filepath.Join(home, "Library/LaunchAgents/com.hopssh."+component+".plist")
				if _, err := os.Stat(agentPath); err == nil {
					plistPath = agentPath
				}
			}
			if plistPath != "" {
				exec.Command("launchctl", "unload", plistPath).Run()
				exec.Command("launchctl", "load", plistPath).Run()
				fmt.Println("    Service restarted.")
			}
			return
		}
	}
}
