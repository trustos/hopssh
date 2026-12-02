package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// install.ps1, run. The tests in distribution_test.go read the script's
// text; this one runs it under Windows PowerShell the way the dashboard tells
// users to, "irm <endpoint>/install.ps1 | iex", against a server that answers
// like a control plane.
//
// Four things of the machine are stood in for, so that a run changes neither
// the machine's PATH nor a real service: Program Files (ProgramW6432 points
// at a temporary folder), the machine's environment key (Get-Item,
// Get-ItemProperty and Set-ItemProperty are sent to a key under HKCU; any
// other registry key fails the run), the hop-agent service (Get-CimInstance
// answers what the case says), and its restart, start and stop, which are
// written down. Move-Item fails when a case asks. Everything else is the
// script as served, files and checksums included. The one write it still
// makes to the machine clears HOPSSH_INSTALL_REFRESH, a variable that does
// not exist, to tell programs that the environment changed; it goes through
// .NET, which no function can stand in for, so the test does not run where
// that variable is set. The machine's Path must be the same after the test.
//
// Each of these was planted back into the script and failed here for its own
// reason (2026-12-02); nine of them pass every text test: the processor taken
// from the process instead of the machine, temporary files left, a made-up
// checksum list, an .old file in use not noticed, a free .old not removed (the
// next update then refuses), a service of another file restarted, the running
// .exe overwritten instead of renamed, the folder added to the PATH twice, and
// the PATH's REG_EXPAND_SZ kind lost.
//
// The script never runs hop-agent.exe. The stand-in is a program only so
// that a case can run it and hold its file the way a running agent does:
// Windows renames a running .exe but does not replace or delete it.

const ps1Window = `# The window of a user who pasted the line from the dashboard.
$env:ProgramW6432 = $env:HOP_TEST_PROGRAM_FILES
$machineKey = 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment'
function testKey([string]$p) {
  if ($p -eq $machineKey) { return $env:HOP_TEST_ENV_KEY }
  if ($p -like 'HK*' -or $p -like '*Registry::*') { throw ('test: install.ps1 used the registry key ' + $p) }
  return $p
}
function Get-Item { [CmdletBinding()] param([Parameter(Position = 0)][string]$Path)
  Microsoft.PowerShell.Management\Get-Item -LiteralPath (testKey $Path)
}
function Get-ItemProperty { [CmdletBinding()] param([Parameter(Position = 0)][string]$Path)
  Microsoft.PowerShell.Management\Get-ItemProperty -LiteralPath (testKey $Path)
}
function Set-ItemProperty { [CmdletBinding()] param([string]$Path, [string]$Name, $Value, $Type)
  $p = testKey $Path
  if ($env:HOP_TEST_PATH_FAILS) { throw 'test: the registry refused the write' }
  Microsoft.PowerShell.Management\Set-ItemProperty -LiteralPath $p -Name $Name -Value $Value -Type $Type
}
function Get-CimInstance { [CmdletBinding()] param([Parameter(Position = 0)][string]$ClassName, [string]$Filter)
  if ($ClassName -ne 'Win32_Service' -or $Filter -ne "Name='hop-agent'") { throw ('test: unexpected query ' + $ClassName + ' ' + $Filter) }
  $exe = Join-Path $env:HOP_TEST_PROGRAM_FILES 'hopssh\hop-agent.exe'
  switch ($env:HOP_TEST_SERVICE) {
    'running' { [pscustomobject]@{ State = 'Running'; PathName = '"' + $exe + '" serve --config-dir "C:\ProgramData\hopssh"' } }
    'stopped' { [pscustomobject]@{ State = 'Stopped'; PathName = '"' + $exe + '" serve --config-dir "C:\ProgramData\hopssh"' } }
    'other'   { [pscustomobject]@{ State = 'Running'; PathName = '"C:\Tools\hop-agent.exe" serve' } }
  }
}
function Restart-Service { [CmdletBinding()] param([Parameter(Position = 0)][string]$Name)
  Add-Content -LiteralPath $env:HOP_TEST_CALLS -Value ('Restart-Service ' + $Name)
  if ($env:HOP_TEST_RESTART_FAILS) { throw 'test: the service did not start' }
}
function Start-Service { [CmdletBinding()] param([Parameter(Position = 0)][string]$Name)
  Add-Content -LiteralPath $env:HOP_TEST_CALLS -Value ('Start-Service ' + $Name)
}
function Stop-Service { [CmdletBinding()] param([Parameter(Position = 0)][string]$Name)
  Add-Content -LiteralPath $env:HOP_TEST_CALLS -Value ('Stop-Service ' + $Name)
}
function Move-Item { [CmdletBinding()] param([string]$Path, [string]$Destination, [switch]$Force)
  if ($env:HOP_TEST_MOVE_FAILS) { throw 'test: the file could not be moved' }
  Microsoft.PowerShell.Management\Move-Item -Path $Path -Destination $Destination -Force:$Force
}
irm "$env:HOP_TEST_URL/install.ps1" | iex
'hop-test: the window is still open'
`

const ps1StillOpen = "hop-test: the window is still open"

// ps1Host returns Windows PowerShell, or skips: the script needs an elevated
// window, and so does this test. In CI neither may be missing.
func ps1Host(t *testing.T) string {
	t.Helper()
	ps, err := exec.LookPath("powershell.exe")
	if err == nil && !windows.GetCurrentProcessToken().IsElevated() {
		err = fmt.Errorf("this process is not elevated, and install.ps1 stops without that")
	}
	if err != nil {
		ps1CannotRun(t, err)
	}
	return ps
}

// ps1CannotRun skips the test, or fails it in CI, which must run it.
func ps1CannotRun(t *testing.T, err error) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatalf("CI must run install.ps1: %v", err)
	}
	t.Skip(err)
}

// ps1StandIn builds a program that runs until its standard input closes: when
// the test stops it, and also when the test is killed.
func ps1StandIn(t *testing.T) []byte {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		ps1CannotRun(t, err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nimport (\n\t\"io\"\n\t\"os\"\n)\n\nfunc main() { io.Copy(io.Discard, os.Stdin) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "standin.exe")
	cmd := exec.Command(gobin, "build", "-o", out, src)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "CGO_ENABLED=0", "GO111MODULE=on")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the stand-in: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ps1Machine is one machine: its Program Files, its environment key, and a
// server that serves install.ps1, the build and SHA256SUMS.
type ps1Machine struct {
	t       *testing.T
	ps      string
	root    string // the case's folder
	files   string // stands in for C:\Program Files
	keyPath string // under HKCU, stands in for the machine's environment key

	mu       sync.Mutex
	bin      []byte // served as the build; nil: 404
	sums     string // served as SHA256SUMS; "": 404
	requests []string
	url      string
}

func newPS1Machine(t *testing.T, ps, parentKey, arch string) *ps1Machine {
	t.Helper()
	m := &ps1Machine{t: t, ps: ps, root: t.TempDir()}
	m.files = filepath.Join(m.root, "Program Files")
	if err := os.MkdirAll(m.files, 0o755); err != nil {
		t.Fatal(err)
	}
	m.keyPath = parentKey + `\` + strings.NewReplacer("/", "-", " ", "-").Replace(t.Name())
	k, _, err := registry.CreateKey(registry.CURRENT_USER, m.keyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, m.keyPath) })
	if err := k.SetStringValue("PROCESSOR_ARCHITECTURE", arch); err != nil {
		t.Fatal(err)
	}

	r := http.NewServeMux()
	r.HandleFunc("/install.ps1", func(w http.ResponseWriter, req *http.Request) {
		m.mu.Lock()
		endpoint := m.url
		m.mu.Unlock()
		(&DistributionHandler{Endpoint: endpoint}).InstallWindowsScript(w, req)
	})
	r.HandleFunc("/download/", func(w http.ResponseWriter, req *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.requests = append(m.requests, req.URL.Path)
		name := strings.TrimPrefix(req.URL.Path, "/download/")
		switch {
		case name == "SHA256SUMS" && m.sums != "":
			fmt.Fprint(w, m.sums)
		case strings.HasPrefix(name, "hop-agent-windows-") && m.bin != nil:
			w.Write(m.bin)
		default:
			http.NotFound(w, req)
		}
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	m.mu.Lock()
	m.url = srv.URL
	m.mu.Unlock()
	return m
}

// setPath sets the machine's Path as it is stored; kind 0 removes it.
func (m *ps1Machine) setPath(kind uint32, v string) {
	m.t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, m.keyPath, registry.SET_VALUE)
	if err != nil {
		m.t.Fatal(err)
	}
	defer k.Close()
	switch kind {
	case 0:
		err = k.DeleteValue("Path")
	case registry.EXPAND_SZ:
		err = k.SetExpandStringValue("Path", v)
	default:
		err = k.SetStringValue("Path", v)
	}
	if err != nil {
		m.t.Fatal(err)
	}
}

// machinePath returns the Path as stored, unexpanded, and its kind; kind 0:
// there is none.
func (m *ps1Machine) machinePath() (string, uint32) {
	m.t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, m.keyPath, registry.QUERY_VALUE)
	if err != nil {
		m.t.Fatal(err)
	}
	defer k.Close()
	v, kind, err := k.GetStringValue("Path")
	if err == registry.ErrNotExist {
		return "", 0
	}
	if err != nil {
		m.t.Fatal(err)
	}
	return v, kind
}

func (m *ps1Machine) dir() string { return filepath.Join(m.files, "hopssh") }
func (m *ps1Machine) exe() string { return filepath.Join(m.dir(), "hop-agent.exe") }

// installed returns the file in place, or nil.
func (m *ps1Machine) installed(name string) []byte {
	m.t.Helper()
	b, err := os.ReadFile(filepath.Join(m.dir(), name))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		m.t.Fatal(err)
	}
	return b
}

// leftovers lists the files of the folder other than hop-agent.exe and
// hop-agent.exe.old.
func (m *ps1Machine) leftovers() []string {
	m.t.Helper()
	ents, err := os.ReadDir(m.dir())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		m.t.Fatal(err)
	}
	var left []string
	for _, e := range ents {
		if n := e.Name(); n != "hop-agent.exe" && n != "hop-agent.exe.old" {
			left = append(left, n)
		}
	}
	return left
}

type ps1Run struct {
	out      string   // what the window shows
	calls    []string // the service calls the script made
	requests []string // what it asked the server for
}

// run opens a window and pastes the line. env: HOP_TEST_SERVICE=running |
// stopped | other, HOP_TEST_PATH_FAILS=1, HOP_TEST_RESTART_FAILS=1,
// HOP_TEST_MOVE_FAILS=1.
func (m *ps1Machine) run(env ...string) ps1Run {
	m.t.Helper()
	m.mu.Lock()
	m.requests = nil
	m.mu.Unlock()
	window := filepath.Join(m.root, "window.ps1")
	if err := os.WriteFile(window, []byte(ps1Window), 0o644); err != nil {
		m.t.Fatal(err)
	}
	calls := filepath.Join(m.root, "calls.txt")
	os.Remove(calls)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", window)
	cmd.Env = append(os.Environ(),
		"HOP_TEST_URL="+m.url,
		"HOP_TEST_PROGRAM_FILES="+m.files,
		`HOP_TEST_ENV_KEY=HKCU:\`+m.keyPath,
		"HOP_TEST_CALLS="+calls,
	)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if !strings.Contains(string(out), ps1StillOpen) {
		m.t.Fatalf("the script closed the window (%v): under iex an exit ends the user's PowerShell\n%s", err, out)
	}
	if err != nil {
		m.t.Fatalf("powershell: %v\n%s", err, out)
	}
	var r ps1Run
	r.out = string(out)
	if b, err := os.ReadFile(calls); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			r.calls = append(r.calls, strings.Replace(strings.TrimSpace(line), " ", ":", 1))
		}
	}
	m.mu.Lock()
	r.requests = slices.Clone(m.requests)
	m.mu.Unlock()
	return r
}

func (r ps1Run) shows(t *testing.T, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(r.out, w) {
			t.Errorf("the window does not show %q:\n%s", w, r.out)
		}
	}
}

// runStandIn starts the stand-in from path, as a running agent; it is stopped
// when the test ends.
func runStandIn(t *testing.T, path string) {
	t.Helper()
	cmd := exec.Command(path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		cmd.Process.Kill()
		cmd.Wait()
	})
}

func sumsLine(b []byte, name string) string {
	return fmt.Sprintf("%x  %s\n", sha256.Sum256(b), name)
}

func TestWindowsInstallScript_Runs(t *testing.T) {
	ps := ps1Host(t)
	standIn := ps1StandIn(t)
	// The same program with bytes after its end: it still runs, and its hash
	// tells it from the old one.
	build := append(slices.Clone(standIn), "\x00hop-agent, the new build\x00"...)

	// The machine's own environment key, read only: the Path must be the
	// same when the test ends (else a stand-in let a write through), and the
	// script would delete HOPSSH_INSTALL_REFRESH if it were set.
	envKey, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := envKey.GetStringValue("HOPSSH_INSTALL_REFRESH"); err == nil {
		envKey.Close()
		ps1CannotRun(t, fmt.Errorf("HOPSSH_INSTALL_REFRESH is set on this machine, and install.ps1 deletes it"))
	}
	pathBefore, _, errBefore := envKey.GetStringValue("Path")
	t.Cleanup(func() {
		defer envKey.Close()
		if after, _, err := envKey.GetStringValue("Path"); after != pathBefore || (err == nil) != (errBefore == nil) {
			t.Errorf("the machine's Path changed: a stand-in let the script's write through\nbefore %q (%v)\nafter  %q (%v)", pathBefore, errBefore, after, err)
		}
	})

	parentKey := fmt.Sprintf(`Software\hopssh-install-test-%d`, os.Getpid())
	t.Cleanup(func() { registry.DeleteKey(registry.CURRENT_USER, parentKey) })

	const arm = "hop-agent-windows-arm64.exe"
	goodSums := sumsLine(build, "hop-agent-linux-arm64") + sumsLine(build, "hop-agent-windows-amd64.exe") + sumsLine(build, arm)
	const machinePath = `%SystemRoot%\system32;%SystemRoot%;C:\Tools`

	machine := func(t *testing.T, arch string) *ps1Machine {
		m := newPS1Machine(t, ps, parentKey, arch)
		m.bin = build
		m.sums = goodSums
		m.setPath(registry.EXPAND_SZ, machinePath)
		return m
	}
	// nothingInstalled: no hop-agent.exe, nothing left in its folder, the
	// Path as it was.
	nothingInstalled := func(t *testing.T, m *ps1Machine) {
		t.Helper()
		if b := m.installed("hop-agent.exe"); b != nil {
			t.Errorf("hop-agent.exe was installed")
		}
		if left := m.leftovers(); len(left) > 0 {
			t.Errorf("files were left in %s: %v", m.dir(), left)
		}
		if p, kind := m.machinePath(); p != machinePath || kind != registry.EXPAND_SZ {
			t.Errorf("the Path changed to %q (kind %d)", p, kind)
		}
	}

	t.Run("fresh install", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "ARM64")
		r := m.run()
		r.shows(t, "Checksum verified.", "Installed: "+m.exe(), "==> hop-agent installed.",
			"hop-agent enroll --endpoint "+m.url)
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe is not the build that was served")
		}
		if want := []string{"/download/" + arm, "/download/SHA256SUMS"}; !slices.Equal(r.requests, want) {
			t.Errorf("the script asked for %v, want %v: the machine is ARM64", r.requests, want)
		}
		if left := m.leftovers(); len(left) > 0 {
			t.Errorf("files were left in %s: %v", m.dir(), left)
		}
		// Stored as it was, unexpanded and of the same kind, with the folder
		// added once.
		want := machinePath + ";" + m.dir()
		if p, kind := m.machinePath(); p != want || kind != registry.EXPAND_SZ {
			t.Errorf("Path = %q (kind %d), want %q (kind %d)", p, kind, want, registry.EXPAND_SZ)
		}
		if len(r.calls) > 0 {
			t.Errorf("with no service the script called %v", r.calls)
		}

		// Again: the folder is in the Path already.
		r = m.run()
		r.shows(t, "Installed: ")
		if p, _ := m.machinePath(); p != want {
			t.Errorf("a second run changed the Path to %q", p)
		}
	})

	t.Run("x64 machine", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "AMD64")
		r := m.run()
		r.shows(t, "Checksum verified.", "==> hop-agent installed.")
		if strings.Contains(r.out, "Error:") {
			t.Errorf("the window shows an error:\n%s", r.out)
		}
		if want := []string{"/download/hop-agent-windows-amd64.exe", "/download/SHA256SUMS"}; !slices.Equal(r.requests, want) {
			t.Errorf("the script asked for %v, want %v", r.requests, want)
		}
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe is not the build that was served")
		}
	})

	t.Run("unsupported processor", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "x86")
		r := m.run()
		r.shows(t, "Unsupported processor: x86")
		if len(r.requests) > 0 {
			t.Errorf("the script downloaded %v", r.requests)
		}
		nothingInstalled(t, m)
	})

	for _, c := range []struct {
		name string
		sums string // "": no SHA256SUMS
		bin  bool
		says string
	}{
		{"wrong checksum", sumsLine([]byte("another file"), arm), true, "Checksum mismatch for " + arm},
		{"no line for the file", sumsLine(build, "hop-agent-windows-amd64.exe"), true, "No checksum for " + arm},
		{"the name in other letter case", sumsLine(build, strings.ToUpper(arm)), true, "No checksum for " + arm},
		// The right hash twice: only the count stops it.
		{"two lines for the file", sumsLine(build, arm) + sumsLine(build, arm), true, "has 2 lines for " + arm},
		{"no SHA256SUMS", "", true, "Could not download the checksums"},
		{"no build", goodSums, false, "/download/" + arm + " ("},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := machine(t, "ARM64")
			m.sums = c.sums
			if !c.bin {
				m.bin = nil
			}
			r := m.run()
			r.shows(t, c.says, "Nothing was installed.")
			nothingInstalled(t, m)
		})
	}

	t.Run("a line in binary mode", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "ARM64")
		m.sums = fmt.Sprintf("%x *%s\n", sha256.Sum256(build), arm)
		r := m.run()
		r.shows(t, "Checksum verified.", "==> hop-agent installed.")
		if strings.Contains(r.out, "Error:") {
			t.Errorf("the window shows an error:\n%s", r.out)
		}
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe is not the build that was served")
		}
	})

	// The service: restarted when it runs this file, left alone otherwise.
	old := append(slices.Clone(standIn), "\x00hop-agent, the old build\x00"...)
	for _, c := range []struct {
		service, restartFails string
		restarted             bool
		says                  string
	}{
		{"running", "", true, "==> hop-agent updated and its service restarted."},
		{"stopped", "", false, "The service is still Stopped, so it was not restarted."},
		{"other", "", false, "the hop-agent service of this machine runs another file"},
		{"running", "1", true, "but its service did not restart"},
	} {
		name := "service " + c.service
		if c.restartFails != "" {
			name += ", restart fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := machine(t, "ARM64")
			if err := os.MkdirAll(m.dir(), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(m.exe(), old, 0o755); err != nil {
				t.Fatal(err)
			}
			r := m.run("HOP_TEST_SERVICE="+c.service, "HOP_TEST_RESTART_FAILS="+c.restartFails)
			r.shows(t, c.says)
			if c.restarted != slices.Equal(r.calls, []string{"Restart-Service:hop-agent"}) {
				t.Errorf("restarted = %v, want %v (calls: %v)", !c.restarted, c.restarted, r.calls)
			}
			if !c.restarted && len(r.calls) > 0 {
				t.Errorf("the script called %v", r.calls)
			}
			if !bytes.Equal(m.installed("hop-agent.exe"), build) {
				t.Errorf("hop-agent.exe is not the new build")
			}
			if !bytes.Equal(m.installed("hop-agent.exe.old"), old) {
				t.Errorf("hop-agent.exe.old is not the previous file")
			}
		})
	}

	// A failed PATH write keeps the install, warns, and the service step
	// still runs.
	t.Run("PATH write fails", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "ARM64")
		r := m.run("HOP_TEST_SERVICE=running", "HOP_TEST_PATH_FAILS=1")
		r.shows(t, "Warning: hop-agent.exe is installed in "+m.dir()+", but that folder was not added to the PATH",
			"==> hop-agent updated and its service restarted.")
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe was not kept")
		}
		if !slices.Equal(r.calls, []string{"Restart-Service:hop-agent"}) {
			t.Errorf("the service step did not run: calls %v", r.calls)
		}
		if p, _ := m.machinePath(); p != machinePath {
			t.Errorf("Path = %q", p)
		}
		if strings.Contains(r.out, "Error:") {
			t.Errorf("a failed PATH write ended the run:\n%s", r.out)
		}
	})

	// No Path gives the folder alone, of the kind Windows uses for it; an
	// empty one gives the folder alone and keeps its kind.
	for _, c := range []struct {
		name       string
		kind, want uint32
	}{
		{"no Path", 0, registry.EXPAND_SZ},
		{"empty Path", registry.SZ, registry.SZ},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := machine(t, "ARM64")
			m.setPath(c.kind, "")
			m.run().shows(t, "Installed: ")
			if p, kind := m.machinePath(); p != m.dir() || kind != c.want {
				t.Errorf("Path = %q (kind %d), want %q (kind %d)", p, kind, m.dir(), c.want)
			}
		})
	}

	// Windows renames a running .exe but does not delete it. The update moves
	// the running agent aside; a second update while that one still runs
	// stops before it changes anything.
	t.Run("update while the agent runs", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "ARM64")
		if err := os.MkdirAll(m.dir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.exe(), old, 0o755); err != nil {
			t.Fatal(err)
		}
		runStandIn(t, m.exe())

		m.run().shows(t, "Installed: "+m.exe())
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe is not the new build")
		}
		if !bytes.Equal(m.installed("hop-agent.exe.old"), old) {
			t.Errorf("hop-agent.exe.old is not the running agent")
		}

		newer := append(slices.Clone(build), "newer"...)
		m.mu.Lock()
		m.bin = newer
		m.sums = sumsLine(newer, arm)
		m.mu.Unlock()
		m.run().shows(t, "hop-agent.exe.old is still in use", "Nothing was installed.")
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe changed")
		}
		if left := m.leftovers(); len(left) > 0 {
			t.Errorf("files were left in %s: %v", m.dir(), left)
		}
	})

	// A .old left by an earlier update, no longer in use, is removed and
	// takes the previous file.
	t.Run("a free .old from an earlier update", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "ARM64")
		if err := os.MkdirAll(m.dir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.exe(), old, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.exe()+".old", []byte("an earlier build"), 0o755); err != nil {
			t.Fatal(err)
		}
		m.run().shows(t, "Installed: "+m.exe())
		if !bytes.Equal(m.installed("hop-agent.exe"), build) {
			t.Errorf("hop-agent.exe is not the new build")
		}
		if !bytes.Equal(m.installed("hop-agent.exe.old"), old) {
			t.Errorf("hop-agent.exe.old is not the previous file")
		}
	})

	// A failed swap puts the previous file back.
	t.Run("swap fails", func(t *testing.T) {
		t.Parallel()
		m := machine(t, "ARM64")
		if err := os.MkdirAll(m.dir(), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.exe(), old, 0o755); err != nil {
			t.Fatal(err)
		}
		m.run("HOP_TEST_MOVE_FAILS=1").shows(t, "Could not put the new hop-agent.exe in place", "Nothing was changed.")
		if !bytes.Equal(m.installed("hop-agent.exe"), old) {
			t.Errorf("the previous hop-agent.exe was not put back")
		}
		if b := m.installed("hop-agent.exe.old"); b != nil {
			t.Errorf("hop-agent.exe.old is left")
		}
		if left := m.leftovers(); len(left) > 0 {
			t.Errorf("files were left in %s: %v", m.dir(), left)
		}
	})
}
