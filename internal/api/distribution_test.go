package api

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestValidDesktopAssetRegex(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		// macOS — Apple Silicon only since 2026-05-09.
		{"hopssh-macos-aarch64.dmg", true},

		// Windows — MSI + NSIS installers.
		{"hopssh-windows-x86_64.msi", true},
		{"hopssh-windows-aarch64.msi", true},
		{"hopssh-windows-x86_64-setup.exe", true},
		{"hopssh-windows-aarch64-setup.exe", true},

		// Linux — AppImage + .deb + .rpm. Both x86_64 + aarch64 (added
		// 2026-05-09 after a real ARM64 user hit "Exec format error"
		// trying to run the x86_64 AppImage on UTM Ubuntu 25.10).
		{"hopssh-linux-x86_64.AppImage", true},
		{"hopssh-linux-x86_64.deb", true},
		{"hopssh-linux-x86_64.rpm", true},
		{"hopssh-linux-aarch64.AppImage", true},
		{"hopssh-linux-aarch64.deb", true},
		{"hopssh-linux-aarch64.rpm", true},

		// macOS Intel was dropped — must now be rejected.
		{"hopssh-macos-x86_64.dmg", false},

		// Path-traversal + injection attempts must be rejected.
		{"../../etc/passwd", false},
		{"hopssh-macos-aarch64.dmg/../foo", false},
		{"hopssh-macos-aarch64.exe", false},      // wrong ext for macos
		{"hopssh-windows-x86_64.dmg", false},     // wrong ext for windows
		{"hopssh-darwin-aarch64.dmg", false},     // wrong os name
		{"hopssh-macos-amd64.dmg", false},        // wrong arch encoding
		{"hopssh-macos-aarch64.dmg.sig", false},  // unsupported ext
		{"HOPSSH-MACOS-AARCH64.DMG", false},      // wrong case
		// (hopssh-linux-aarch64.* is now BUILT — moved from rejected to accepted above.)
		{"", false},
		{"hopssh.dmg", false},
	}
	for _, c := range cases {
		got := validDesktopAsset.MatchString(c.name)
		if got != c.ok {
			t.Errorf("validDesktopAsset(%q) = %v, want %v", c.name, got, c.ok)
		}
	}
}

// Tripwire: the macOS installer must SIGKILL any running hopssh-desktop
// before replacing /Applications/hopssh.app, AND must flush
// SystemUIServer + ControlCenter afterward to clear the dead process's
// NSStatusItem ghost. Without the flush, the new install registers a
// fresh tray icon while the killed process's icon still sits in the
// SystemUIServer cache — user sees TWO icons, both opening the same
// window. Verified on user's Mac mini after a curl-install reproduced
// the duplicate-icon issue we previously fixed at the Tauri level.
//
// The flush MUST be conditional on a prior install existing — a clean
// first install has no stale registration to flush, and restarting
// SystemUIServer/ControlCenter blanks the user's whole menubar for ~3s
// (every other tray icon flashes) which is unjustified noise on a
// fresh-install run.
func TestMacInstallScript_FlushesGhostsOnReinstall(t *testing.T) {
	s := generateMacInstallScript("https://hopssh.com")

	if !strings.Contains(s, "killall hopssh-desktop") {
		t.Errorf("install script must SIGKILL any running hopssh-desktop before replacing /Applications/hopssh.app: %s", s)
	}
	if !strings.Contains(s, "killall SystemUIServer") {
		t.Errorf("install script must flush SystemUIServer to clear the killed hopssh-desktop's NSStatusItem ghost: %s", s)
	}
	if !strings.Contains(s, "killall ControlCenter") {
		t.Errorf("install script must flush ControlCenter alongside SystemUIServer (both cache status items): %s", s)
	}
	// The flush must be guarded behind a prior-install check so a
	// clean first install doesn't blank the menubar unnecessarily.
	if !strings.Contains(s, "HAD_PRIOR_INSTALL") {
		t.Errorf("install script must guard the menubar flush behind HAD_PRIOR_INSTALL — first install has no ghost to clear: %s", s)
	}

	// Order matters: kill hopssh-desktop FIRST (creates the ghost),
	// then replace the .app, then flush SystemUIServer (reaps the
	// ghost). A reordering would either fail to clear the ghost or
	// flush before the kill (no-op).
	killIdx := strings.Index(s, "killall hopssh-desktop")
	flushIdx := strings.Index(s, "killall SystemUIServer")
	if killIdx == -1 || flushIdx == -1 || flushIdx <= killIdx {
		t.Errorf("flush must come AFTER killall hopssh-desktop. killIdx=%d flushIdx=%d", killIdx, flushIdx)
	}
}

// Tripwire: install-mac.sh must request sudo UP FRONT so failures
// happen before the script has downloaded a 25 MB DMG and SIGKILL'd
// the running .app. Field evidence (May 2026): users repeatedly ran
// install-mac.sh without realizing sudo prompted mid-script (Touch
// ID timed out, terminal lost focus, etc.) — install silently
// aborted, the bundle stayed at the old version, and "Check for
// updates" kept reporting stale.
func TestMacInstallScript_PromptsSudoUpFront(t *testing.T) {
	s := generateMacInstallScript("https://hopssh.com")

	if !strings.Contains(s, "sudo -v") {
		t.Errorf("install script must call `sudo -v` up front to validate admin password BEFORE downloading the DMG. Without this, sudo prompts mid-script and silent failures abort the install: %s", s)
	}
	// The prompt must come before the download — otherwise we waste
	// the user's bandwidth / time on an install that can't complete.
	sudoIdx := strings.Index(s, "sudo -v")
	dlIdx := strings.Index(s, "==> Downloading")
	if sudoIdx == -1 || dlIdx == -1 || sudoIdx >= dlIdx {
		t.Errorf("sudo -v must come BEFORE the download. sudoIdx=%d dlIdx=%d", sudoIdx, dlIdx)
	}
}

// Tripwire (Phase J): install-mac.sh must refresh /usr/local/bin/hop-agent
// for system-mode users. The .app bundle's child binary gets
// replaced by `ditto`, but the LaunchDaemon at
// /Library/LaunchDaemons/com.hopssh.agent.plist runs the standalone
// /usr/local/bin/hop-agent which the .app updater doesn't touch.
// Without this step, system-mode users keep seeing the OLD agent
// version in Settings → Updates even after a successful install —
// a real bug observed on user's MBP at v0.10.66 across 6 release
// installs.
func TestMacInstallScript_RefreshesSystemAgentOnLaunchDaemon(t *testing.T) {
	s := generateMacInstallScript("https://hopssh.com")

	// Detection: must check for the LaunchDaemon plist before
	// touching /usr/local/bin/hop-agent (skip cleanly on bundled-mode
	// users who never enabled background mode).
	if !strings.Contains(s, "com.hopssh.agent.plist") {
		t.Errorf("install script must detect the system-mode LaunchDaemon before refreshing /usr/local/bin/hop-agent: %s", s)
	}
	// Refresh: copy the bundled binary to /usr/local/bin/hop-agent.
	if !strings.Contains(s, "/usr/local/bin/hop-agent") {
		t.Errorf("install script must refresh /usr/local/bin/hop-agent for system-mode users: %s", s)
	}
	// Reload: bouncing the LaunchDaemon makes the new binary
	// effective without a reboot.
	if !strings.Contains(s, "launchctl kickstart -k system/com.hopssh.agent") {
		t.Errorf("install script must kickstart the LaunchDaemon after replacing the binary so the new version is effective: %s", s)
	}
}

// Phase CC (v0.10.95) — pickNewerVersion is the helper used by /version
// to return max(current, fetched-from-GitHub). Eliminates the confusing
// "Latest available: v0.10.93" while running v0.10.94 window right
// after a tag bump.
func TestPickNewerVersion(t *testing.T) {
	cases := []struct {
		a, b, want string
		desc       string
	}{
		{"v0.10.94", "v0.10.93", "v0.10.94", "current newer than fetched"},
		{"v0.10.93", "v0.10.94", "v0.10.94", "fetched newer than current"},
		{"v0.10.94", "v0.10.94", "v0.10.94", "exact tie returns first"},
		{"v0.10.94-dirty", "v0.10.93", "v0.10.94-dirty", "dirty suffix preserved on returned string but stripped for compare"},
		{"v0.10.94-dirty", "v0.10.94", "v0.10.94-dirty", "tie on stripped components returns first arg"},
		{"v1.0.0", "v0.99.99", "v1.0.0", "major version dominance"},
		{"v0.10.10", "v0.10.9", "v0.10.10", "patch numeric not lexical"},
		// Parse-failure paths fall back to a (preserving caller's intent).
		{"v0.10.94", "garbage", "v0.10.94", "fetched parse failure → keep current"},
		{"garbage", "v0.10.93", "garbage", "current parse failure → return current as-is (don't fabricate newer)"},
		{"", "v0.10.93", "v0.10.93", "empty current → return fetched"},
		{"v0.10.94", "", "v0.10.94", "empty fetched → return current"},
	}
	for _, c := range cases {
		got := pickNewerVersion(c.a, c.b)
		if got != c.want {
			t.Errorf("%s: pickNewerVersion(%q, %q) = %q, want %q",
				c.desc, c.a, c.b, got, c.want)
		}
	}
}

// Phase CC — versionCacheTTL was reduced from 5min to 60s. Tripwire:
// no future "let's tune this" should silently bump it back to a value
// that defeats the freshness goal of Phase CC.
func TestVersionCacheTTLIsTight(t *testing.T) {
	// Anything > 5min is suspicious — that was the pre-Phase-CC value.
	if versionCacheTTL > 2*60*1_000_000_000 { // 2 minutes in nanoseconds
		t.Errorf("versionCacheTTL is %v, expected <= 2min for fresh /version responses post-tag-bump", versionCacheTTL)
	}
}

// The Windows installer runs under "irm … | iex": there `exit` closes
// the user's window, so the script must never leave with it. That covers
// any letter case, a ';' or '}' after the keyword, and the other calls that
// end the host: Environment.Exit, SetShouldExit, Environment.FailFast,
// Stop-Process, Process.Kill, the aliases kill and spps, and taskkill. A call
// that names $PID ends the window itself.
func TestWindowsInstallScript_NeverExits(t *testing.T) {
	s := generateWindowsInstallScript("https://hopssh.com")
	ends := regexp.MustCompile(`(?i)\bexit\b|SetShouldExit|FailFast|Stop-Process|\.Kill\(|\bkill\b|\bspps\b|taskkill`)
	for _, line := range strings.Split(s, "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "#") {
			continue
		}
		if ends.MatchString(code) {
			t.Errorf("install.ps1 must not end the host (it closes the window under iex): %q", line)
		}
	}
}

// Nothing is installed without a checksum that matches: a missing
// SHA256SUMS, a missing line for the file and a wrong hash all stop it,
// and the check comes before the file is put in place.
func TestWindowsInstallScript_RefusesWithoutChecksum(t *testing.T) {
	s := generateWindowsInstallScript("https://hopssh.com")
	for _, needle := range []string{
		"$endpoint/download/SHA256SUMS",
		"Get-FileHash",
		`throw "No checksum for`,
		`throw "Checksum mismatch`,
	} {
		if !strings.Contains(s, needle) {
			t.Errorf("install.ps1 must contain %q", needle)
		}
	}
	hash := strings.Index(s, "Get-FileHash")
	place := strings.Index(s, "Move-Item")
	if hash == -1 || place == -1 || place < hash {
		t.Errorf("the checksum must be checked before the file is put in place. hash=%d place=%d", hash, place)
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "Invoke-WebRequest") && strings.Contains(line, "SilentlyContinue") {
			t.Errorf("a download must not fail quietly: %q", line)
		}
	}
}

func TestWindowsInstallScript_Basics(t *testing.T) {
	s := generateWindowsInstallScript("https://mesh.example")
	for _, needle := range []string{
		"irm https://mesh.example/install.ps1 | iex", // usage
		"Administrator",               // says how to open the right window
		"hop-agent-windows-$arch.exe", // picks the build
		`Session Manager\Environment`, // the machine's architecture, not the process's
		"Tls12",                       // Windows PowerShell 5.1 on older systems
		"$endpoint = 'https://mesh.example'",
		"hop-agent enroll --endpoint $endpoint",
	} {
		if !strings.Contains(s, needle) {
			t.Errorf("install.ps1 must contain %q", needle)
		}
	}
}

// install.sh run from Git Bash or WSL-less shells on Windows must point
// to the PowerShell installer, not say Windows is unsupported.
func TestInstallScript_PointsWindowsToPowerShell(t *testing.T) {
	s := generateInstallScript("https://hopssh.com")
	if !strings.Contains(s, "mingw*|msys*|cygwin*") {
		t.Errorf("install.sh must recognise a Windows shell")
	}
	if !strings.Contains(s, "irm ${ENDPOINT}/install.ps1 | iex") {
		t.Errorf("install.sh must give Windows users the PowerShell line")
	}
	if strings.Contains(s, "hopssh supports Linux and macOS.") {
		t.Errorf("install.sh must not say that only Linux and macOS are supported")
	}
}

// The endpoint can come from the Host header (a server configured with
// a localhost endpoint). A quote in it must not end the string it is
// written into.
func TestWindowsInstallScript_QuoteInHostStaysInsideTheString(t *testing.T) {
	h := &DistributionHandler{Endpoint: "http://localhost:9473"}
	req := httptest.NewRequest("GET", "/install.ps1", nil)
	req.Host = "x';calc;'"
	rec := httptest.NewRecorder()
	h.InstallWindowsScript(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "$endpoint = 'http://x'';calc;'''\n") {
		t.Errorf("a quote in the Host header must be doubled inside the PowerShell string:\n%s", body[:300])
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", ct)
	}
}

// The script adds its folder to the PATH of the machine. It must write
// the value back as it is stored, and a failed swap must put the
// previous hop-agent.exe back.
func TestWindowsInstallScript_PathAndRollback(t *testing.T) {
	s := generateWindowsInstallScript("https://hopssh.com")
	for _, needle := range []string{
		"DoNotExpandEnvironmentNames",
		"GetValueKind('Path')",
		`Rename-Item -Path "$exe.old" -NewName 'hop-agent.exe'`,
		"did not restart",
		"runs another file",
	} {
		if !strings.Contains(s, needle) {
			t.Errorf("install.ps1 must contain %q", needle)
		}
	}
	if strings.Contains(s, "SetEnvironmentVariable('Path'") {
		t.Errorf("install.ps1 must not write Path through SetEnvironmentVariable: it stores the expanded value")
	}
}

// SHA256SUMS is matched exactly, and a file named on two lines stops the
// install: the last line must not decide which hash is trusted.
func TestWindowsInstallScript_ChecksumLineMustBeExactlyOne(t *testing.T) {
	s := generateWindowsInstallScript("https://hopssh.com")
	for _, needle := range []string{
		"TrimStart('*') -ceq $bin",
		"$found.Count -gt 1",
		`throw "$endpoint/download/SHA256SUMS has`,
	} {
		if !strings.Contains(s, needle) {
			t.Errorf("install.ps1 must contain %q", needle)
		}
	}
	if strings.Contains(s, "TrimStart('*') -eq $bin") {
		t.Errorf("install.ps1 must compare the file name with -ceq: -eq ignores case")
	}
	// Each matching line is added to $found. The count is checked, and the
	// hash read, only after that: a plain assignment keeps the last line.
	add := regexp.MustCompile(`\$found\s*\+=\s*\$parts\[0\]`).FindStringIndex(s)
	count := regexp.MustCompile(`\$found\.Count\s+-gt\s+1`).FindStringIndex(s)
	read := regexp.MustCompile(`\$expected\s*=\s*\$found\[0\]`).FindStringIndex(s)
	if add == nil {
		t.Errorf("install.ps1 must add every matching line to $found with +=, not assign it")
	} else if count == nil || read == nil || !(add[0] < count[0] && count[0] < read[0]) {
		t.Errorf("install.ps1 must read the hash from $found only after the count of $found is checked: add=%v count=%v read=%v", add, count, read)
	}
	// Nothing leaves the loop early: a break or return after the first match
	// keeps that hash and makes the count check unreachable.
	loop := regexp.MustCompile(`foreach\s*\(\s*\$\w+\s+in\s+Get-Content\b`).FindStringIndex(s)
	zero := regexp.MustCompile(`\$found\.Count\s+-eq\s+0\b`).FindStringIndex(s)
	if loop == nil || zero == nil || loop[0] > zero[0] {
		t.Fatalf("install.ps1 must read SHA256SUMS in a foreach loop, before the check for no match: loop=%v zero=%v", loop, zero)
	}
	if brk := regexp.MustCompile(`(?i)\b(break|return)\b`).FindStringIndex(s[loop[0]:zero[0]]); brk != nil {
		t.Errorf("install.ps1 must read every line of SHA256SUMS, but %q in the loop stops at the first match", s[loop[0]+brk[0]:loop[0]+brk[1]])
	}
}

// A stopped service stays stopped. Restart-Service runs only in the branch
// for a running service, and the other branch says the service was not
// restarted. The script starts no service itself: no command line starts
// Start-Service, Start-Process, sc start or net start. Its messages may tell
// the user to, and that text is not a command.
func TestWindowsInstallScript_RestartOnlyWhenRunning(t *testing.T) {
	s := generateWindowsInstallScript("https://hopssh.com")
	restartRe := regexp.MustCompile(`Restart-Service\s+-Name\s+(?:'hop-agent'|"hop-agent"|hop-agent)`)
	running := regexp.MustCompile(`\$svc\.State\s*-eq\s*['"]Running['"]`).FindStringIndex(s)
	restart := restartRe.FindStringIndex(s)
	stays := strings.Index(s, "so it was not restarted")
	if running == nil || restart == nil || stays == -1 {
		t.Fatalf("install.ps1 must check the service state and say when it did not restart: running=%v restart=%v not-restarted=%d", running, restart, stays)
	}
	if !(running[0] < restart[0] && restart[0] < stays) {
		t.Errorf("Restart-Service must sit in the branch for a running service only: running=%d restart=%d not-restarted=%d", running[0], restart[0], stays)
	}
	// The branch of the running check ends at the next "} elseif" or "} else".
	next := regexp.MustCompile(`\}\s*(?:elseif|else)\b`).FindStringIndex(s[running[0]:])
	if next == nil {
		t.Fatalf("install.ps1 must have another branch after the running check")
	}
	if end := running[0] + next[0]; restart[0] > end {
		t.Errorf("Restart-Service must sit in the branch for a running service only, before that branch ends: restart=%d branch ends=%d", restart[0], end)
	}
	if n := len(restartRe.FindAllStringIndex(s, -1)); n != 1 {
		t.Errorf("install.ps1 must restart the service in exactly one place, found %d", n)
	}
	// A command starts a line, or follows { ; | or (, optionally with & before
	// it. The messages name Start-Service after a colon, so they do not match.
	start := regexp.MustCompile(`(?im)(^|[{;|(])\s*(&\s*)?(Start-Service|Start-Process|sc(\.exe)?\s+start|net\s+start)\b`)
	if start.MatchString(s) {
		t.Errorf("install.ps1 must not start the service: a stopped service stays stopped")
	}
}

// The PATH step has its own catch. When the registry write fails, the
// installed file stays, a warning says so, and the service step still runs.
// An absent or empty Path gives the folder alone.
func TestWindowsInstallScript_PathFailureKeepsTheInstall(t *testing.T) {
	s := generateWindowsInstallScript("https://hopssh.com")
	installed := strings.Index(s, `Write-Host "    Installed: $exe"`)
	pathTry := -1
	if loc := regexp.MustCompile(`try\s*\{\s*\$key\s*=\s*Get-Item\s+\$envKey`).FindStringIndex(s); loc != nil {
		pathTry = loc[0]
	}
	warning := strings.Index(s, "Warning: hop-agent.exe is installed")
	service := strings.Index(s, "Get-CimInstance Win32_Service")
	if installed == -1 || pathTry == -1 || warning == -1 || service == -1 {
		t.Fatalf("install.ps1 must guard the PATH step: installed=%d try=%d warning=%d service=%d", installed, pathTry, warning, service)
	}
	if !(installed < pathTry && pathTry < warning && warning < service) {
		t.Errorf("the PATH step must sit between the install line and the service step, with its warning: installed=%d try=%d warning=%d service=%d", installed, pathTry, warning, service)
	}
	// Nothing in the PATH catch ends the run: a throw, or a Write-Error under
	// $ErrorActionPreference = 'Stop', goes to the outer catch, and the service
	// step after the warning would be skipped.
	catches := regexp.MustCompile(`\}\s*catch\s*\{`).FindAllStringIndex(s[:warning], -1)
	if len(catches) == 0 || catches[len(catches)-1][0] > service {
		t.Fatalf("the warning must sit in the catch of the PATH step")
	}
	if regexp.MustCompile(`(?i)\bthrow\b|Write-Error|ThrowTerminatingError`).MatchString(s[catches[len(catches)-1][0]:service]) {
		t.Errorf("the PATH catch must not throw or Write-Error: under $ErrorActionPreference = 'Stop' both end the run, and the service step after the warning would be skipped")
	}
	// The folder is joined to the Path with ';' only inside a check that the
	// Path is not empty. Otherwise an empty Path starts with ';'.
	guard := regexp.MustCompile(`if\s*\([^{}]*-ne\s*(''|"")\s*\)\s*\{\s*\$newPath\s*=\s*\$machinePath\.TrimEnd\(\s*';'\s*\)\s*\+\s*';'\s*\+\s*\$dir\s*\}`)
	if !guard.MatchString(s) {
		t.Errorf("install.ps1 must join the folder to the Path only when the Path is not empty")
	}
	// That join is the only one: a second, unguarded one would overwrite the
	// guarded value and put back the leading ';' for an empty Path.
	if n := len(regexp.MustCompile(`\$newPath\s*=\s*\$machinePath`).FindAllStringIndex(s, -1)); n != 1 {
		t.Errorf("install.ps1 must join the folder to the Path in exactly one place, inside the guard; found %d", n)
	}
	if !strings.Contains(s, "$newPath = $dir") {
		t.Errorf("install.ps1 must start the new Path value as the folder alone")
	}
}
