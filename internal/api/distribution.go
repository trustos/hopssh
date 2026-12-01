package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/trustos/hopssh/internal/buildinfo"
)

const (
	githubRepo       = "trustos/hopssh"
	githubReleasesURL = "https://api.github.com/repos/" + githubRepo + "/releases/latest"
	githubDownloadURL = "https://github.com/" + githubRepo + "/releases/download"
	// versionCacheTTL — Phase CC (v0.10.95): reduced from 5min to 60s.
	// GitHub's unauthenticated API rate limit is 60/h; one call/min stays
	// well within budget while keeping `Latest available:` fresh for
	// users hitting Check-for-updates moments after a release ships.
	versionCacheTTL = 60 * time.Second
)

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
var validDesktopAsset = regexp.MustCompile(`^hopssh-(?:macos-aarch64\.dmg|windows-(?:x86_64|aarch64)(?:\.msi|-setup\.exe)|linux-(?:x86_64|aarch64)\.(?:AppImage|deb|rpm))$`)

// DistributionHandler serves install scripts, binary downloads, and version info.
type DistributionHandler struct {
	Endpoint string // Public URL of this control plane

	mu            sync.RWMutex
	cachedVersion string
	cachedAt      time.Time
}

// LatestVersion returns the latest release version (cached, refreshed hourly).
func (h *DistributionHandler) LatestVersion() string {
	h.mu.RLock()
	if h.cachedVersion != "" && time.Since(h.cachedAt) < versionCacheTTL {
		v := h.cachedVersion
		h.mu.RUnlock()
		return v
	}
	h.mu.RUnlock()

	// Fetch from GitHub API.
	version := h.fetchLatestVersion()

	h.mu.Lock()
	h.cachedVersion = version
	h.cachedAt = time.Now()
	h.mu.Unlock()

	return version
}

func (h *DistributionHandler) fetchLatestVersion() string {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(githubReleasesURL)
	if err != nil {
		log.Printf("[dist] failed to fetch latest release: %v", err)
		return buildinfo.Version // fall back to own version
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		log.Printf("[dist] GitHub API returned %d: %s", resp.StatusCode, string(body))
		return buildinfo.Version
	}

	var release struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		log.Printf("[dist] failed to parse release response: %v", err)
		return buildinfo.Version
	}

	if release.TagName != "" {
		return release.TagName
	}
	return buildinfo.Version
}

// Version returns the latest available version as JSON.
// GET /version — public, no auth.
//
// Phase CC (v0.10.95): the `version` field is now max(current, fetched)
// rather than just `fetched`. Rationale: if THIS container is running
// tag X, then X has been built AND published as a Docker image — so X
// is by definition a valid "latest" available. This eliminates the
// confusing "Latest available: v0.10.93" while running v0.10.94 window
// (~8 minutes after a tag bump while GitHub's /releases/latest catches
// up + our 60s cache expires). Without this, users see "Latest
// available" appear to regress for a few minutes after each release.
func (h *DistributionHandler) Version(w http.ResponseWriter, r *http.Request) {
	fetched := h.LatestVersion()
	current := buildinfo.Version
	latest := pickNewerVersion(current, fetched)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"version": latest,
		"current": current,
	})
}

// pickNewerVersion returns whichever of the two versions parses as
// semver-newer. Falls back to `a` when either side fails to parse —
// preserves the user's running version as a safe default.
//
// Strips leading `v` and any `-suffix` (e.g. `-dirty`, `-rc1`) before
// comparing the numeric components. So `v0.10.94-dirty` compares as
// `0.10.94` against `v0.10.93` → returns `v0.10.94-dirty` (the
// suffix is preserved on the returned string, only the comparison
// strips it).
//
// Returns `a` on tie. Returns `a` on parse failure of either side.
func pickNewerVersion(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	pa, okA := parseSemverComponents(a)
	pb, okB := parseSemverComponents(b)
	if !okA || !okB {
		return a
	}
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return a
		}
		if pa[i] < pb[i] {
			return b
		}
	}
	return a // exact tie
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
// of the latest release or of the one ?version= names.
// GET /download/{binary} — public, no auth.
func (h *DistributionHandler) Download(w http.ResponseWriter, r *http.Request) {
	binary := chi.URLParam(r, "binary")

	if !validBinaryName.MatchString(binary) {
		http.Error(w, "Invalid binary name. Expected: hop-{agent|server}-{linux|darwin|windows}-{amd64|arm64}", http.StatusBadRequest)
		return
	}

	version, ok := h.requestedVersion(r)
	if !ok {
		http.Error(w, invalidVersion, http.StatusBadRequest)
		return
	}
	url := fmt.Sprintf("%s/%s/%s", githubDownloadURL, version, binary)
	http.Redirect(w, r, url, http.StatusFound)
}

// DownloadChecksums redirects to the SHA256SUMS file for the latest release,
// or for the one ?version= names.
// GET /download/SHA256SUMS — public, no auth.
func (h *DistributionHandler) DownloadChecksums(w http.ResponseWriter, r *http.Request) {
	version, ok := h.requestedVersion(r)
	if !ok {
		http.Error(w, invalidVersion, http.StatusBadRequest)
		return
	}
	url := fmt.Sprintf("%s/%s/SHA256SUMS", githubDownloadURL, version)
	http.Redirect(w, r, url, http.StatusFound)
}

var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

const invalidVersion = "Invalid version. Expected a release tag such as v0.11.33."

// requestedVersion returns the release that ?version= names (install.sh
// --version), or the latest when there is no ?version=. ok is false when the
// value is not a release tag, an empty one included: the caller refuses it
// rather than send the latest in its place.
func (h *DistributionHandler) requestedVersion(r *http.Request) (version string, ok bool) {
	q := r.URL.Query()
	if !q.Has("version") {
		return h.LatestVersion(), true
	}
	v := q.Get("version")
	return v, releaseTag.MatchString(v)
}

// DownloadDesktop redirects to the desktop client asset (DMG, exe, AppImage)
// for the requested platform on the latest release.
// GET /download/desktop/{asset} — public, no auth.
//
// asset is one of: hopssh-macos-aarch64.dmg, hopssh-macos-aarch64.dmg.sha256,
// hopssh-windows-{x86_64|aarch64}.msi, hopssh-windows-{x86_64|aarch64}-setup.exe,
// hopssh-linux-{x86_64|aarch64}.{AppImage|deb|rpm}.
func (h *DistributionHandler) DownloadDesktop(w http.ResponseWriter, r *http.Request) {
	asset := chi.URLParam(r, "asset")
	if !validDesktopAsset.MatchString(asset) && !validDesktopChecksum(asset) {
		http.Error(w, "Invalid desktop asset name. Expected one of: hopssh-macos-aarch64.dmg, hopssh-macos-aarch64.dmg.sha256, hopssh-windows-{x86_64|aarch64}.msi, hopssh-windows-{x86_64|aarch64}-setup.exe, hopssh-linux-{x86_64|aarch64}.{AppImage|deb|rpm}", http.StatusBadRequest)
		return
	}
	version := h.LatestVersion()
	url := fmt.Sprintf("%s/%s/%s", githubDownloadURL, version, asset)
	http.Redirect(w, r, url, http.StatusFound)
}

// validDesktopChecksum reports whether asset names the checksum file that
// release-desktop.yml publishes next to the macOS DMG; install-mac.sh
// refuses to install without it.
func validDesktopChecksum(asset string) bool {
	return asset == "hopssh-macos-aarch64.dmg.sha256"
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

# Keep sudo's credential cache warm for the duration of the script
# (default 5 min timeout otherwise). Background job — killed on EXIT.
# disown removes the job from bash's job table so the eventual
# kill-on-EXIT does NOT print a "Terminated: 15" notice to the
# user's Terminal — cosmetic noise from job control that looks
# like an install failure to non-technical users.
( while true; do sudo -n true 2>/dev/null; sleep 30; done ) &
SUDO_KEEPALIVE_PID=$!
disown $SUDO_KEEPALIVE_PID 2>/dev/null || true

TMPDMG=$(mktemp -t hopssh-XXXXXX.dmg)
# A mount point of our own: a "hopssh" volume that is already mounted
# (an older DMG opened by hand) would push ours to "/Volumes/hopssh 1",
# and the copy below would then take the app from the old one.
MNT=$(mktemp -d -t hopssh-mount)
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
if [ -f /Library/LaunchDaemons/com.hopssh.agent.plist ]; then
  echo "==> Refreshing system-mode hop-agent (LaunchDaemon detected)..."
  if ! sudo cp /Applications/hopssh.app/Contents/Resources/binaries/hop-agent /usr/local/bin/hop-agent; then
    echo "Warning: failed to refresh /usr/local/bin/hop-agent — system mode may report stale version" >&2
  else
    sudo launchctl kickstart -k system/com.hopssh.agent 2>/dev/null || true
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
