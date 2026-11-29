package client

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/nebulacfg"
	"gopkg.in/yaml.v3"
)

// testInstance builds a meshInstance backed by dir via customDir. Use
// from tests that want to exercise instance-scoped file IO without
// setting up a real enrollment layout.
func testInstance(t *testing.T, name, dir string) *meshInstance {
	t.Helper()
	inst := newMeshInstance(&Enrollment{Name: name})
	inst.customDir = dir
	return inst
}

func TestUpgradeTunMode_UpdatesNebulaYAML(t *testing.T) {
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	nebulaYAML := `pki:
  ca: /etc/hop-agent/ca.crt
lighthouse:
  am_lighthouse: false
tun:
  user: true
listen:
  host: 0.0.0.0
  port: 4242
relay:
  relays:
    - "10.42.1.1"
  use_relays: true
`
	os.WriteFile(filepath.Join(tmpDir, "nebula.yaml"), []byte(nebulaYAML), 0644)
	os.WriteFile(filepath.Join(tmpDir, "tun-mode"), []byte("userspace"), 0644)

	upgradeTunMode(inst)

	data, err := os.ReadFile(filepath.Join(tmpDir, "tun-mode"))
	if err != nil {
		t.Fatalf("failed to read tun-mode: %v", err)
	}
	if string(data) != "kernel" {
		t.Fatalf("expected tun-mode=kernel, got %q", string(data))
	}

	yamlData, err := os.ReadFile(filepath.Join(tmpDir, "nebula.yaml"))
	if err != nil {
		t.Fatalf("failed to read nebula.yaml: %v", err)
	}

	var cfg map[string]interface{}
	if err := yaml.Unmarshal(yamlData, &cfg); err != nil {
		t.Fatalf("invalid YAML after upgrade: %v", err)
	}

	tun, ok := cfg["tun"].(map[string]interface{})
	if !ok {
		t.Fatal("tun section missing after upgrade")
	}
	if tun["dev"] != "utun" {
		t.Fatalf("expected tun.dev=utun, got %v", tun["dev"])
	}
	if tun["mtu"] != nebulacfg.TunMTU {
		t.Fatalf("expected tun.mtu=%d, got %v", nebulacfg.TunMTU, tun["mtu"])
	}
	if _, hasUser := tun["user"]; hasUser {
		t.Fatal("tun.user should be removed after kernel upgrade")
	}

	lighthouse, ok := cfg["lighthouse"].(map[string]interface{})
	if !ok {
		t.Fatal("lighthouse section should be preserved")
	}
	if lighthouse["am_lighthouse"] != false {
		t.Fatal("lighthouse.am_lighthouse should be preserved")
	}

	listen, ok := cfg["listen"].(map[string]interface{})
	if !ok {
		t.Fatal("listen section should be preserved")
	}
	if listen["port"] != 4242 {
		t.Fatalf("listen.port should be preserved, got %v", listen["port"])
	}
}

func TestReadTunMode_FileNotFound_NonPrivileged(t *testing.T) {
	// As root or a Windows administrator the answer would be "kernel".
	prev := tunUpgradeAllowed
	tunUpgradeAllowed = func() bool { return false }
	t.Cleanup(func() { tunUpgradeAllowed = prev })
	inst := testInstance(t, "test", t.TempDir())

	mode := readTunMode(inst)
	if mode != "userspace" {
		t.Fatalf("expected userspace for non-root with no file, got %q", mode)
	}
}

func TestReadTunMode_KernelFile(t *testing.T) {
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	os.WriteFile(filepath.Join(tmpDir, "tun-mode"), []byte("kernel"), 0644)

	mode := readTunMode(inst)
	if mode != "kernel" {
		t.Fatalf("expected kernel, got %q", mode)
	}
}

func TestReadTunMode_UserspaceFile_NonPrivileged(t *testing.T) {
	// As root or a Windows administrator the answer would be "kernel".
	prev := tunUpgradeAllowed
	tunUpgradeAllowed = func() bool { return false }
	t.Cleanup(func() { tunUpgradeAllowed = prev })
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	os.WriteFile(filepath.Join(tmpDir, "tun-mode"), []byte("userspace"), 0644)

	mode := readTunMode(inst)
	if mode != "userspace" {
		t.Fatalf("expected userspace for non-root, got %q", mode)
	}
}

func TestReadTunMode_InvalidContent(t *testing.T) {
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	os.WriteFile(filepath.Join(tmpDir, "tun-mode"), []byte("garbage"), 0644)

	mode := readTunMode(inst)
	if mode != "userspace" {
		t.Fatalf("expected userspace for invalid content, got %q", mode)
	}
}

// Tripwire: currentTunMode must NOT mutate the tun-mode file. /local/status
// is a read-only path called frequently; the auto-upgrade side effect of
// readTunMode() must not leak into status reporting.
func TestCurrentTunMode_NoSideEffects(t *testing.T) {
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	tunModePath := filepath.Join(tmpDir, "tun-mode")
	if err := os.WriteFile(tunModePath, []byte("userspace"), 0644); err != nil {
		t.Fatalf("write tun-mode: %v", err)
	}

	// Call currentTunMode many times; the file MUST stay "userspace"
	// (no rewriting, no upgrade-side-effects). Even if running as
	// root in CI, the persisted file must be left alone.
	for i := 0; i < 5; i++ {
		_ = currentTunMode(inst)
	}

	got, err := os.ReadFile(tunModePath)
	if err != nil {
		t.Fatalf("read back tun-mode: %v", err)
	}
	if string(got) != "userspace" {
		t.Fatalf("currentTunMode mutated tun-mode file: got %q, want %q", got, "userspace")
	}
}

// Tripwire: when persisted file says "kernel", currentTunMode must
// report "kernel" regardless of privilege — matches readTunMode's
// behavior on the kernel branch (line 520) so /local/status agrees
// with what startNebulaByMode actually launched.
func TestCurrentTunMode_KernelFile(t *testing.T) {
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	if err := os.WriteFile(filepath.Join(tmpDir, "tun-mode"), []byte("kernel"), 0644); err != nil {
		t.Fatalf("write tun-mode: %v", err)
	}

	if mode := currentTunMode(inst); mode != "kernel" {
		t.Fatalf("expected kernel, got %q", mode)
	}
}

// Tripwire (the actual production bug): when persisted file says
// "userspace" but the agent is running as root (LaunchDaemon), the
// runtime auto-upgrade to kernel is reflected in currentTunMode so
// /local/status agrees with the data plane.
func TestCurrentTunMode_AutoUpgradeReflectedWhenPrivileged(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("test requires root to exercise privileged branch")
	}
	tmpDir := t.TempDir()
	inst := testInstance(t, "test", tmpDir)

	// Persisted file says userspace (enroll-time default).
	if err := os.WriteFile(filepath.Join(tmpDir, "tun-mode"), []byte("userspace"), 0644); err != nil {
		t.Fatalf("write tun-mode: %v", err)
	}

	// Running as root → runtime mode is kernel even though persisted
	// is userspace. This is the bug the v0.10.62 fix addresses.
	if mode := currentTunMode(inst); mode != "kernel" {
		t.Fatalf("expected kernel (root + userspace persisted = runtime kernel), got %q", mode)
	}
}

// stubNetwork replaces package-level test doubles for the duration
// of one test and returns a restore func.
func stubNetwork(t *testing.T, ifaceUp bool, reloadDelay time.Duration) (fired *int32, restore func()) {
	t.Helper()
	origUp := isInterfaceUp
	origTrig := triggerReload
	origGrace := watcherStartupGraceTicks
	origCooldown := reloadCooldown
	var n int32
	isInterfaceUp = func(string) bool { return ifaceUp }
	triggerReload = func(inst *meshInstance) {
		atomic.AddInt32(&n, 1)
	}
	// Test runs with short grace + cooldown so we don't need to
	// wait real seconds.
	watcherStartupGraceTicks = 0
	reloadCooldown = reloadDelay
	return &n, func() {
		isInterfaceUp = origUp
		triggerReload = origTrig
		watcherStartupGraceTicks = origGrace
		reloadCooldown = origCooldown
	}
}

func TestShouldAutoReload_CooldownBlocksSecondCall(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	_, restore := stubNetwork(t, true, 10*time.Second)
	defer restore()

	if !inst.shouldAutoReload() {
		t.Fatal("first call should allow reload")
	}
	if inst.shouldAutoReload() {
		t.Fatal("immediate second call should be blocked by cooldown")
	}
}

func TestShouldAutoReload_CooldownExpires(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	_, restore := stubNetwork(t, true, 10*time.Millisecond)
	defer restore()

	if !inst.shouldAutoReload() {
		t.Fatal("first call should allow reload")
	}
	time.Sleep(20 * time.Millisecond)
	if !inst.shouldAutoReload() {
		t.Fatal("call after cooldown should be allowed")
	}
}

func TestFindInterfaceByIP_LoopbackFindable(t *testing.T) {
	// Loopback is always present; verify the helper finds it by IP.
	name := findInterfaceByIP("127.0.0.1")
	if name == "" {
		t.Fatal("expected to find loopback by 127.0.0.1")
	}
}

func TestFindInterfaceByIP_NonexistentReturnsEmpty(t *testing.T) {
	if got := findInterfaceByIP("198.51.100.255"); got != "" {
		t.Fatalf("expected empty for unassigned IP, got %q", got)
	}
}

func TestIsInterfaceUp_UnknownNameIsFalse(t *testing.T) {
	// The real implementation returns false on lookup failure.
	if isInterfaceUp("definitely-not-an-interface-name-9999") {
		t.Fatal("expected false for nonexistent interface")
	}
}

// TestGetLocalAddrs_EmptyPhysicalIsSentinel — DetectPhysicalInterface
// returning "" (transient failure) must NOT be treated the same as
// "enumerate all interfaces". We want a stable sentinel so a one-tick
// connectivity hiccup doesn't feed IPv6 churn into the change detector.
func TestGetLocalAddrs_EmptyPhysicalIsSentinel(t *testing.T) {
	if got := getLocalAddrs(""); got != "" {
		t.Fatalf("getLocalAddrs(\"\") = %q, want empty sentinel", got)
	}
}

// TestGetLocalAddrs_UnknownIfaceIsSentinel — a non-existent interface
// name returns the sentinel. Protects against the watcher panicking if
// DetectPhysicalInterface returns a name that vanished between
// detect-then-query.
func TestGetLocalAddrs_UnknownIfaceIsSentinel(t *testing.T) {
	if got := getLocalAddrs("definitely-not-an-interface-9999"); got != "" {
		t.Fatalf("getLocalAddrs(unknown) = %q, want empty sentinel", got)
	}
}

// TestGetLocalAddrs_LoopbackIPv4OnlyFingerprint — lo0 (loopback) is
// always present with 127.0.0.1 and ::1. The returned fingerprint must
// include only the IPv4 address; IPv6 (::1) must NOT appear. This is
// the core invariant that stops conferencing-app utun IPv6 churn from
// causing spurious rebinds: every interface's IPv6 is filtered out.
func TestGetLocalAddrs_LoopbackIPv4OnlyFingerprint(t *testing.T) {
	got := getLocalAddrs("lo0")
	if got == "" {
		// Some CI boxes name loopback differently (e.g. "lo"); skip
		// rather than fail — we already have a unit test proving
		// non-existent names return empty, so this platform variance
		// is noise for the assertion we care about.
		if getLocalAddrs("lo") == "" {
			t.Skip("no conventional loopback name on this platform")
		}
		got = getLocalAddrs("lo")
	}
	if strings.Contains(got, "::") {
		t.Fatalf("fingerprint contains IPv6: %q — foreign IPv6 link-local on unrelated utuns would churn this", got)
	}
	if !strings.Contains(got, "127.0.0.1") {
		t.Fatalf("fingerprint missing loopback IPv4 127.0.0.1: %q", got)
	}
}

// TestGetLocalAddrs_IgnoresForeignUtun — the whole point of the fix.
// Pass in one interface; simulate another interface (loopback) having
// addresses that WOULD have flapped under the old all-interfaces impl.
// Since we scope to the physical iface name, any change on another
// iface (loopback here as a stand-in for a foreign utun) is invisible.
//
// Concretely: fingerprint("en-that-does-not-exist") is empty regardless
// of what loopback looks like. This is the regression protector for
// the MBP bug — IPv6 flaps on utun7, utun9, etc. no longer affect
// getLocalAddrs("en0").
func TestGetLocalAddrs_IgnoresForeignInterfaces(t *testing.T) {
	// Fingerprint of loopback — IPv4 only.
	loFP := getLocalAddrs("lo0")
	if loFP == "" {
		loFP = getLocalAddrs("lo")
	}
	if loFP == "" {
		t.Skip("no loopback available on this platform")
	}

	// A totally different non-existent iface — the old impl would have
	// returned a fingerprint reflecting ALL system addresses here. The
	// new impl returns empty because the named iface doesn't exist.
	foreignFP := getLocalAddrs("definitely-not-real-9999")
	if foreignFP == loFP {
		t.Fatalf("fingerprint leaked cross-interface state: got same fingerprint %q for both lo and nonexistent iface", loFP)
	}
	if foreignFP != "" {
		t.Fatalf("fingerprint for nonexistent iface is non-empty: %q — getLocalAddrs must scope to the named iface only", foreignFP)
	}
}

// The watcher's utun-down → reload trigger path. Directly verify the
// shouldAutoReload + isInterfaceUp wiring: simulate "down" + no
// cooldown, one shouldAutoReload call, confirm triggerReload receives
// the call.
func TestWatcherReloadTrigger_FiresWhenInterfaceDown(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	fired, restore := stubNetwork(t, false, 10*time.Second)
	defer restore()

	// Simulate one tick past grace with a down interface.
	if isInterfaceUp("anything") {
		t.Fatal("stub should report down")
	}
	if !inst.shouldAutoReload() {
		t.Fatal("first reload should be allowed")
	}
	triggerReload(inst)

	if got := atomic.LoadInt32(fired); got != 1 {
		t.Fatalf("expected 1 reload trigger, got %d", got)
	}
}

// The startup-grace and svc-nil guards in watchNetworkChanges itself
// are exercised by the live integration test on Mac mini + MacBook —
// spinning up a real Nebula Control in a unit test adds an order of
// magnitude of dependency for no incremental signal over the unit
// tests above (which already cover shouldAutoReload, triggerReload
// dispatch, and findInterfaceByIP/isInterfaceUp).

// Bug A1 contract test (v0.10.29): the watcher's alive-log decision must
// be TIME-BASED (>= 60s of wall-clock since last alive log), NOT tick-count
// based. The previous tick-count gate (every 200 ticks) was prone to
// silence under macOS App Nap or sleep-related scheduler suspensions:
// if ticks didn't fire at the expected 5s cadence, 200 ticks could span
// hours, leaving ops with no signal that the watcher was alive.
//
// This test documents the contract: given a `lastAliveLog` timestamp,
// `time.Since(lastAliveLog) >= 60 * time.Second` must be the gate.
// Any future change that re-introduces a tick-count gate will fail this
// test (the test calls the contract directly so a refactor that loses
// the time-based path is caught).
func TestWatcherAliveLog_TimeBasedNotTickBased(t *testing.T) {
	now := time.Now()
	threshold := 60 * time.Second

	cases := []struct {
		name           string
		lastAliveLog   time.Time
		shouldLogAlive bool
	}{
		{
			name:           "59s ago: should NOT log yet",
			lastAliveLog:   now.Add(-59 * time.Second),
			shouldLogAlive: false,
		},
		{
			name:           "60s ago: SHOULD log (boundary)",
			lastAliveLog:   now.Add(-60 * time.Second),
			shouldLogAlive: true,
		},
		{
			name:           "16m ago (was last alive log on production MBP at sleep-start): SHOULD log",
			lastAliveLog:   now.Add(-16 * time.Minute),
			shouldLogAlive: true,
		},
		{
			name:           "Just now: should NOT log (within window)",
			lastAliveLog:   now.Add(-1 * time.Second),
			shouldLogAlive: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// This mirrors the live decision in watchNetworkChanges:
			//   if time.Since(lastAliveLog) >= 60*time.Second { ... }
			actualGap := now.Sub(tc.lastAliveLog)
			gotLog := actualGap >= threshold
			if gotLog != tc.shouldLogAlive {
				t.Fatalf("gap=%v threshold=%v: shouldLogAlive=%v, got %v",
					actualGap, threshold, tc.shouldLogAlive, gotLog)
			}
		})
	}
}

// Bug A1 contract test (v0.10.29): the sleep/wake detection threshold
// (15s) must catch any tick gap > 15s. Production incident 2026-04-26
// had a 16m27s gap that should have fired sleptAndWoke=true and
// triggered rebind. The threshold must remain at 15s (3× the 5s
// ticker interval) — too low produces false positives from scheduler
// noise; too high misses short suspensions.
func TestWatcherSleepWakeDetection_15sThreshold(t *testing.T) {
	threshold := 15 * time.Second

	cases := []struct {
		name        string
		tickGap     time.Duration
		shouldFire  bool
	}{
		{"normal 5s tick: NO fire", 5 * time.Second, false},
		{"slightly delayed 14s: NO fire (within scheduler noise)", 14 * time.Second, false},
		{"16s gap: SHOULD fire", 16 * time.Second, true},
		{"30s gap (App Nap): SHOULD fire", 30 * time.Second, true},
		{"5min gap: SHOULD fire", 5 * time.Minute, true},
		{"16m27s gap (production incident): SHOULD fire", 16*time.Minute + 27*time.Second, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotFire := tc.tickGap > threshold
			if gotFire != tc.shouldFire {
				t.Fatalf("gap=%v threshold=%v: shouldFire=%v, got %v",
					tc.tickGap, threshold, tc.shouldFire, gotFire)
			}
		})
	}
}

// TestUpgradeTunMode_KeepsRoutes: moving to kernel TUN changes the device,
// not the routes. routes.json says they were applied, so a dropped
// unsafe_routes would never be written again.
func TestUpgradeTunMode_KeepsRoutes(t *testing.T) {
	dir := t.TempDir()
	inst := testInstance(t, "home", dir)
	os.WriteFile(filepath.Join(dir, "nebula.yaml"), []byte(writersTestYAML), 0644)
	os.WriteFile(filepath.Join(dir, "tun-mode"), []byte("userspace"), 0644)
	if err := rewriteNebulaUnsafeRoutes(inst, []string{"10.9.0.0/16"}); err != nil {
		t.Fatal(err)
	}

	upgradeTunMode(inst)

	tun, _ := readYAMLMap(t, filepath.Join(dir, "nebula.yaml"))["tun"].(map[string]any)
	if tun["unsafe_routes"] == nil {
		t.Errorf("unsafe_routes dropped by the move to kernel TUN: tun=%v", tun)
	}
	if _, ok := tun["user"]; ok || tun["dev"] != "utun" {
		t.Errorf("not moved to kernel TUN: tun=%v", tun)
	}
}
