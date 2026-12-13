package client

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/cert"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/overlay"
	"github.com/slackhq/nebula/service"
	"github.com/trustos/hopssh/internal/nebulacfg"
	"gopkg.in/yaml.v3"
)

// meshService abstracts the Nebula mesh connection.
// Two implementations: userspace (gvisor netstack) and kernel TUN (OS interface).
type meshService interface {
	Listen(network, address string) (net.Listener, error)
	// Close shuts down the Nebula instance.
	//
	// CONTRACT: Close MUST release the underlying UDP listen socket and
	// (for kernel TUN mode) the TUN device either synchronously before
	// returning, OR within ~2 s of returning. Cert-reload recovery in
	// reloadNebula closes the old svc, polls for UDP port availability
	// for up to 2 s via waitForUDPPortFree, then starts a new svc on
	// the same port. An implementation that holds the UDP port for >2s
	// after Close() returns will trigger spurious "address already in
	// use" failures during cert renewal — the same class of bug
	// v0.10.33 was shipped to fix.
	//
	// Validated by: cmd/agent/renew_reload_invariants_test.go (I1, I5).
	Close()
	NebulaControl() *nebula.Control
	// DevName returns the OS-level interface name for kernel TUN mode
	// (e.g. "utun10" on macOS, "hop-home" on Linux). Returns "" for
	// userspace mode (gvisor has no OS interface). watchNetworkChanges
	// uses this to detect when the local tunnel has dropped its UP flag.
	DevName() string
}

// Per-instance Nebula state (currentNebula, heartbeatTrigger,
// onNebulaRestart, activeDNSConfig) used to live here as package-level
// globals back when one agent process held one enrollment. Multi-
// network-per-agent (roadmap #29) promoted all of that to fields on
// meshInstance — see instance.go. Keep this note so future readers
// don't go looking for the old globals.

// --- Userspace mode (gvisor netstack) ---

// userspaceMeshService wraps an embedded Nebula userspace instance.
type userspaceMeshService struct {
	svc  *service.Service
	ctrl *nebula.Control // kept so NebulaControl() can expose peer state
	conf *loadedConfig
}

// loadNebulaConfig reads a nebula.yaml into the config Nebula is started
// with, and keeps it with its text so the firewall can be reloaded in place
// later (firewall_apply.go). While the device blocks incoming on this
// network (firewall_block.go), the firewall it loads is the blocked one; the
// certificates of the network's deleted devices that still need blocking go
// in as pki.blocklist (blocklist.go), and what exit nodes need
// (exit_config.go): with a system interface (kernel) all of it, without one
// only the mark of Nebula's socket.
func loadNebulaConfig(configPath string, kernel bool) (*loadedConfig, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("load nebula config %s: %w", configPath, err)
	}
	dir := filepath.Dir(configPath)
	text, blocked := string(raw), incomingBlocked(dir)
	fps := activeBlocklist(dir, loadBlocklist(dir))
	exit := exitOverlayFor(dir, kernel)
	if blocked || len(fps) > 0 || exit != (exitOverlay{}) {
		if text, err = withOverlays(raw, blocked, fps, exit); err != nil {
			return nil, fmt.Errorf("load nebula config %s: %w", configPath, err)
		}
	}
	cfg := new(config.C)
	if err := cfg.LoadString(text); err != nil {
		return nil, fmt.Errorf("load nebula config %s: %w", configPath, err)
	}
	return &loadedConfig{cfg: cfg, text: text, blocked: blocked}, nil
}

// startNebula starts an embedded Nebula instance in userspace mode.
// The agent joins the mesh as a regular node (not lighthouse).
func startNebula(configPath string) (*userspaceMeshService, error) {
	conf, err := loadNebulaConfig(configPath, false)
	if err != nil {
		return nil, err
	}

	logger, err := nebulacfg.Logger(conf.cfg)
	if err != nil {
		return nil, fmt.Errorf("nebula logging config: %w", err)
	}

	ctrl, err := nebula.Main(conf.cfg, false, "hop-agent", logger, overlay.NewUserDeviceFromConfig)
	if err != nil {
		return nil, fmt.Errorf("start nebula: %w", err)
	}

	svc, err := service.New(ctrl)
	if err != nil {
		return nil, fmt.Errorf("create nebula service: %w", err)
	}

	return &userspaceMeshService{svc: svc, ctrl: ctrl, conf: conf}, nil
}

func (u *userspaceMeshService) loaded() *loadedConfig { return u.conf }

// Listen creates a TCP listener on the Nebula mesh's userspace network stack.
func (u *userspaceMeshService) Listen(network, address string) (net.Listener, error) {
	return u.svc.Listen(network, address)
}

// NebulaControl exposes the underlying Nebula control for read-only
// inspection (peer state, host map). The returned *Control is the same
// one service.Service wraps; safe to call concurrently with normal
// mesh traffic.
func (u *userspaceMeshService) NebulaControl() *nebula.Control { return u.ctrl }

// DialContext dials a mesh peer through the userspace network stack. In this
// mode the OS has no route to mesh addresses, so a plain net.Dial can't.
func (u *userspaceMeshService) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return u.svc.DialContext(ctx, network, address)
}

// DevName returns empty — userspace mode has no OS interface.
func (u *userspaceMeshService) DevName() string { return "" }

// Close shuts down the Nebula instance gracefully.
func (u *userspaceMeshService) Close() {
	log.Printf("[agent] stopping Nebula mesh connection (userspace)")
	u.svc.Close()
}

// --- Kernel TUN mode (real OS network interface) ---

// kernelTunMeshService wraps Nebula with a kernel TUN device.
// The mesh IP is routable at the OS level (utun on macOS, tun on Linux).
type kernelTunMeshService struct {
	ctrl    *nebula.Control
	meshIP  string
	devName string // OS interface name (e.g. "utun10", "hop-home")
	conf    *loadedConfig
}

// startNebulaKernelTun starts Nebula with a kernel TUN device.
// This creates a real network interface with the mesh IP assigned.
func startNebulaKernelTun(configPath string) (*kernelTunMeshService, error) {
	conf, err := loadNebulaConfig(configPath, true)
	if err != nil {
		return nil, err
	}

	logger, err := nebulacfg.Logger(conf.cfg)
	if err != nil {
		return nil, fmt.Errorf("nebula logging config: %w", err)
	}

	ctrl, err := nebula.Main(conf.cfg, false, "hop-agent", logger, overlay.NewDeviceFromConfig)
	if err != nil {
		return nil, fmt.Errorf("start nebula (kernel TUN): %w", err)
	}

	ctrl.Start()

	meshIP, err := readMeshIPFromCert(configPath)
	if err != nil {
		ctrl.Stop()
		return nil, fmt.Errorf("read mesh IP from cert: %w", err)
	}

	// Discover the OS-level interface name by finding which interface
	// got the mesh IP assigned. On macOS the kernel auto-assigns utunN
	// (the tun.dev field in nebula.yaml is ignored), so we can't
	// predict the name — we have to look it up.
	devName := findInterfaceByIP(meshIP)
	if devName == "" {
		log.Printf("[agent] kernel TUN interface created (mesh IP: %s, name: unknown)", meshIP)
	} else {
		log.Printf("[agent] kernel TUN interface created (mesh IP: %s, name: %s)", meshIP, devName)
	}
	return &kernelTunMeshService{ctrl: ctrl, meshIP: meshIP, devName: devName, conf: conf}, nil
}

func (k *kernelTunMeshService) loaded() *loadedConfig { return k.conf }

// Listen creates a TCP listener on the OS network stack bound to the mesh IP.
func (k *kernelTunMeshService) Listen(network, address string) (net.Listener, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("parse address %q: %w", address, err)
	}
	addr := net.JoinHostPort(k.meshIP, port)
	return net.Listen(network, addr)
}

func (k *kernelTunMeshService) NebulaControl() *nebula.Control { return k.ctrl }

// DevName returns the OS-level interface name (e.g. "utun10") owned
// by this kernel-TUN service. Empty if discovery failed at startup.
func (k *kernelTunMeshService) DevName() string { return k.devName }

// Close shuts down the Nebula instance and destroys the TUN interface.
func (k *kernelTunMeshService) Close() {
	log.Printf("[agent] stopping Nebula mesh connection (kernel TUN)")
	k.ctrl.Stop()
}

// --- Network Change Detection ---

// watchNetworkChanges polls local network interfaces and triggers a Nebula
// rebind when the active interface or IP changes. This handles WiFi↔cellular
// switches — without it, Nebula stays on a stale relay tunnel until the
// connection times out (minutes).
//
// Scoped to one meshInstance — each instance runs its own watcher
// against its own Control, pokes its own heartbeat channel. Exits
// when ctx is cancelled so `hop-agent leave` and cert-renewal reloads
// don't leak the goroutine or keep it calling methods on a stopped
// Nebula Control.
func watchNetworkChanges(ctx context.Context, inst *meshInstance, ctrl *nebula.Control) {
	// Fix D (v0.10.26): observability + crash safety. Pre-fix, this
	// goroutine could die silently on early-return (empty endpoint) or
	// panic (e.g., calling methods on a closed Nebula control after a
	// race), and the only way to discover the death was waiting for a
	// sleep/wake that never logged. Now we log on every entry, exit,
	// and panic so operators can verify the watcher is actually running.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[agent %s] CRITICAL: network-change watcher PANICKED: %v (goroutine exited; sleep recovery and network-change rebind disabled until next reload)", inst.name(), r)
		}
	}()

	host := extractHost(inst.endpoint())
	if host == "" {
		log.Printf("[agent %s] network-change watcher exiting: empty endpoint (cannot detect physical interface)", inst.name())
		return
	}

	lastIface, _ := physicalInterface(host)
	lastAddrs := getLocalAddrs(lastIface)
	lastTick := time.Now()
	lastAliveLog := lastTick

	log.Printf("[agent %s] network-change watcher started (iface: %s, endpoint: %s)", inst.name(), lastIface, host)

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	tickCount := 0

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		tickCount++
		now := time.Now()

		// Phase DD (v0.10.96): stamp at the TOP of the tick body so the
		// watcher watchdog can detect a wedge inside the rebind block
		// below. Stamps are guarded by activityMu (~ns lock); the cost
		// is negligible compared to the 5s tick cadence.
		inst.markWatcherActivity()

		// Detect sleep/wake: if the ticker fires and the gap since the
		// last tick is >15s (3× the 5s interval), the process was suspended
		// — almost certainly a macOS/Windows sleep cycle. Force a rebind
		// even if the network fingerprint hasn't changed, because the
		// underlying UDP sockets are stale (NAT mappings expired, lighthouse
		// handshakes will fail on the old socket).
		tickGap := now.Sub(lastTick)
		sleptAndWoke := tickGap > 15*time.Second
		lastTick = now

		// Bug A1 (v0.10.29): periodic liveness log every 60s of WALL-CLOCK
		// (replaced the previous 200-tick interval, which was ~16 min and
		// too coarse to debug post-sleep watcher silence).
		//
		// Includes the tickGap measurement so post-sleep diagnosis is
		// possible from the log alone. If a tick fires after a long sleep,
		// the alive log shows the ACTUAL gap (e.g. "lastGap=16m32s") even
		// if sleptAndWoke also triggers a separate rebind log.
		//
		// Why time-based not tick-based: under macOS App Nap or other
		// scheduler suspensions, ticks may not fire at the expected 5s
		// cadence. Time-based ensures we always log within 60s of REAL
		// time, never longer than 200×actual-tick-interval (which could
		// be hours under suspension).
		if time.Since(lastAliveLog) >= 60*time.Second {
			log.Printf("[agent %s] watcher alive (ticks: %d, iface: %s, lastGap: %v)",
				inst.name(), tickCount, lastIface, tickGap.Round(time.Second))
			lastAliveLog = now
		}

		currentIface, _ := physicalInterface(host)
		currentAddrs := getLocalAddrs(currentIface)

		addrChanged := currentIface != lastIface || currentAddrs != lastAddrs

		if addrChanged || sleptAndWoke {
			reason := "network change"
			if sleptAndWoke && !addrChanged {
				reason = fmt.Sprintf("sleep/wake detected (tick gap %v)", tickGap.Round(time.Second))
			}
			log.Printf("[agent %s] %s detected (iface: %s→%s), rebinding Nebula", inst.name(), reason, lastIface, currentIface)
			// Phase DD (v0.10.96): hard timeouts on vendor Nebula calls.
			// In production a wedge in CloseAllTunnels (likely contending
			// with an in-flight handshake's HostMap lock) hung the watcher
			// for 3.5+ hours, breaking lighthouse selfEndpoint refresh and
			// stranding a peer (mini ⇄ MBP). Bounding to 5s converts the
			// failure mode from "watcher dies, mesh dead until reboot" to
			// "watcher logs WARN, continues normally".
			// While an exit is used, Nebula's sockets are bound to the
			// physical interface (exit_darwin.go): the new one, before
			// the rebind.
			exitInterfaceChanged()
			runWithTimeout(inst.name(), "RebindUDPServer", 5*time.Second, ctrl.RebindUDPServer)
			var closed int
			runWithTimeout(inst.name(), "CloseAllTunnels", 5*time.Second, func() { closed = ctrl.CloseAllTunnels(true) })
			if closed > 0 {
				log.Printf("[agent %s] closed %d tunnels to force re-handshake on new network", inst.name(), closed)
			}
			// Re-run the portmap probe. A network change may mean:
			//   (a) we moved to a router that supports a different
			//       mapping protocol, so the current winner is dead;
			//   (b) our old router reassigned our external IP;
			//   (c) we're now on cellular with no portmap at all.
			// In all three cases holding the stale mapping produces a
			// lighthouse advertise_addr that peers can't reach.
			if pm := inst.portmap.Load(); pm != nil {
				pm.ReProbe()
			}
			// Poke the heartbeat goroutine so the dashboard learns the
			// node's real state within seconds instead of waiting up to
			// one full heartbeat interval.
			inst.signalHeartbeat()
			lastIface = currentIface
			lastAddrs = currentAddrs
		}

		// Independent of addrChanged: detect when OUR OWN kernel-TUN
		// device has dropped its UP flag. Rebind + CloseAllTunnels
		// above can't recover this — the TUN device itself needs to
		// be recreated, which only reloadNebula does.
		//
		// Skipped during startup grace (Nebula's TUN bring-up is not
		// instantaneous) and in userspace mode (no OS interface).
		if tickCount > watcherStartupGraceTicks {
			svc := inst.currentSvc()
			if svc != nil {
				if devName := svc.DevName(); devName != "" && !isInterfaceUp(devName) {
					if inst.shouldAutoReload() {
						log.Printf("[agent %s] kernel TUN %s has lost UP flag; reloading Nebula to recover", inst.name(), devName)
						triggerReload(inst)
						// Our watcher's ctx will be cancelled by the reload
						// (stopWatcher). Exit now; the new watcher reloadNebula
						// spawns will take over against the fresh ctrl.
						return
					}
					log.Printf("[agent %s] kernel TUN %s is DOWN but within reload cooldown; skipping", inst.name(), devName)
				}
			}
		}
	}
}

// findInterfaceByIP returns the name of the interface that has the
// given IPv4 address assigned, or "" if none. Used to discover the
// macOS-assigned utun name at startup (tun.dev is ignored on macOS).
func findInterfaceByIP(ip string) string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var host string
			switch v := addr.(type) {
			case *net.IPNet:
				host = v.IP.String()
			case *net.IPAddr:
				host = v.IP.String()
			}
			if host == ip {
				return iface.Name
			}
		}
	}
	return ""
}

// isInterfaceUp reports whether the named interface currently has the
// FlagUp bit set. Returns false on lookup error (e.g. interface
// deleted) — the caller treats that the same as "down" for recovery
// purposes.
//
// Exposed as a var so tests can stub this without a real OS interface.
var isInterfaceUp = func(name string) bool {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return false
	}
	return iface.Flags&net.FlagUp != 0
}

// triggerReload kicks off reloadNebula in its own goroutine. Exposed
// as a var so tests can stub the side-effecting reload call without
// having to bring up a real Nebula instance.
//
// Assigned in init() because a self-referential package-var initializer
// (via reloadNebula → startWatcher → watchNetworkChanges → triggerReload)
// would be a Go "initialization cycle" error.
var triggerReload func(inst *meshInstance)

func init() {
	triggerReload = func(inst *meshInstance) {
		go reloadNebula(inst)
	}
}

// watcherStartupGraceTicks is the number of ticks the watcher ignores
// the utun-UP check after (re)starting. Gives Nebula a window to bring
// up the kernel TUN without us racing it with a reload. Exposed as a
// var so tests can shrink it.
var watcherStartupGraceTicks = 3

// getLocalAddrs returns a string fingerprint of the physical interface's
// IPv4 state. Intentionally narrow: we want to detect a REAL network
// change (WiFi↔cellular swap, DHCP renewal, Ethernet unplug) and ignore
// irrelevant churn.
//
// Why only the physical interface's IPv4:
//
//   - macOS laptops accumulate transient utun interfaces from
//     conferencing/VPN apps (Zoom, Slack, Teams, work VPN, etc.).
//     Each comes up with an IPv6 link-local (`fe80::.../64`) that can
//     flap whenever the app is backgrounded, a call ends, or the
//     route monitor re-enumerates. Counting those as "network change"
//     caused ~40 spurious rebinds per day on a developer laptop vs
//     ~10 on a desktop — each rebind tears every Nebula tunnel AND
//     triggers macOS `SCDynamicStore` notifications which Chrome's
//     NetworkChangeNotifier reads as a reason to flush its socket
//     pool, manifesting as ERR_NETWORK_CHANGED in the browser.
//   - IPv6 link-local/SLAAC addresses on our primary WiFi/Ethernet
//     interface also churn (temporary privacy addresses rotate),
//     without any real routing change. Drop those too.
//   - We pass the physical interface in as a parameter so the caller
//     can use the same DetectPhysicalInterface result it already
//     computed for the iface-change check — one system call, not two.
func getLocalAddrs(physicalIface string) string {
	if physicalIface == "" {
		// DetectPhysicalInterface failed this tick. Return a sentinel
		// that tracks the failure state rather than "all addresses",
		// so we don't react to IPv6 churn during brief connectivity
		// hiccups. The iface-change branch above already covers the
		// "" → en0 recovery.
		return ""
	}
	iface, err := net.InterfaceByName(physicalIface)
	if err != nil {
		return ""
	}
	if iface.Flags&net.FlagUp == 0 {
		return ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	var s string
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil {
			continue
		}
		s += ip4.String() + "/" + ipNet.Mask.String() + ","
	}
	return s
}

// --- Helpers ---

// readMeshIPFromCert extracts the VPN IP from the node certificate.
func readMeshIPFromCert(nebulaConfigPath string) (string, error) {
	// Derive cert path from config directory (same directory as nebula.yaml).
	dir := filepath.Dir(nebulaConfigPath)
	certPath := filepath.Join(dir, "node.crt")

	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return "", fmt.Errorf("read cert %s: %w", certPath, err)
	}

	c, _, err := cert.UnmarshalCertificateFromPEM(certPEM)
	if err != nil {
		return "", fmt.Errorf("parse cert: %w", err)
	}

	networks := c.Networks()
	if len(networks) == 0 {
		return "", fmt.Errorf("cert has no networks")
	}

	return networks[0].Addr().String(), nil
}

// readMeshSubnetFromCert extracts the full mesh subnet (e.g. 10.42.1.0/24)
// from the node certificate. Caller is responsible for masking via
// `prefix.Masked()` if a canonical network address is required.
func readMeshSubnetFromCert(nebulaConfigPath string) (netip.Prefix, error) {
	dir := filepath.Dir(nebulaConfigPath)
	certPath := filepath.Join(dir, "node.crt")

	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("read cert %s: %w", certPath, err)
	}

	c, _, err := cert.UnmarshalCertificateFromPEM(certPEM)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("parse cert: %w", err)
	}

	networks := c.Networks()
	if len(networks) == 0 {
		return netip.Prefix{}, fmt.Errorf("cert has no networks")
	}

	return networks[0], nil
}

// tunUpgradeAllowed is whether this process may move a network from userspace
// to kernel TUN. Production: whenever we are root. The end-to-end path tests
// put their peers on loopback addresses, which only the userspace netstack
// serves, so they refuse the upgrade: as root (CI, and the kernel-TUN run) five
// of them failed on Linux and passed as an ordinary user, because the harness
// asked for userspace and quietly got a real TUN device instead. Pinned by
// TestE2E_RootStaysInUserspace.
var tunUpgradeAllowed = isPrivileged

// readTunMode determines the TUN mode for the current run.
// Auto-upgrades to kernel mode when running as root, even if enrollment
// happened as non-root. Kernel TUN uses a real OS network interface (utun)
// with near-zero per-packet overhead. Userspace mode (gvisor netstack) adds
// ~4ms latency per packet, which degrades VNC/Screen Sharing and similar workloads.
func readTunMode(inst *meshInstance) string {
	data, err := os.ReadFile(filepath.Join(inst.dir(), "tun-mode"))
	if err != nil {
		if tunUpgradeAllowed() {
			return "kernel"
		}
		return "userspace"
	}

	mode := strings.TrimSpace(string(data))

	// Auto-upgrade: if persisted mode is userspace but we're running as root,
	// switch to kernel mode for better performance. This handles the common case
	// where the agent was enrolled as a regular user but later installed as a
	// root system service.
	if mode == "userspace" && tunUpgradeAllowed() {
		log.Printf("[agent %s] upgrading to kernel TUN mode (running as root)", inst.name())
		upgradeTunMode(inst)
		return "kernel"
	}

	if mode == "kernel" {
		return "kernel"
	}
	return "userspace"
}

// currentTunMode returns the runtime TUN mode for a live instance without
// any side effects (no auto-upgrade, no file writes). Use from read-only
// paths like /local/status reporting. The agent auto-upgrades to kernel
// when running as root (see readTunMode), but the upgrade writes only the
// tun-mode file — the enroll-time TunMode in enrollments.json is never
// rewritten. Reading the enrollment field directly therefore lies to
// callers about the actual mode the data plane is using.
func currentTunMode(inst *meshInstance) string {
	data, err := os.ReadFile(filepath.Join(inst.dir(), "tun-mode"))
	if err != nil {
		if tunUpgradeAllowed() {
			return "kernel"
		}
		return "userspace"
	}
	mode := strings.TrimSpace(string(data))
	if mode == "userspace" && tunUpgradeAllowed() {
		return "kernel"
	}
	if mode == "kernel" {
		return "kernel"
	}
	return "userspace"
}

// upgradeTunMode switches the persisted TUN mode from userspace to kernel
// and updates nebula.yaml accordingly. Preserves all other config (including
// which may update nebula.yaml via upgradeTunMode).
func upgradeTunMode(inst *meshInstance) {
	dir := inst.dir()
	// Update the persisted tun-mode file.
	tunModePath := filepath.Join(dir, "tun-mode")
	if err := os.WriteFile(tunModePath, []byte("kernel"), 0644); err != nil {
		log.Printf("[agent %s] WARNING: failed to update tun-mode file: %v", inst.name(), err)
	}

	// Update nebula.yaml: replace tun section only.
	configPath := filepath.Join(dir, "nebula.yaml")
	unlock := lockNebulaYAML(configPath)
	defer unlock()
	data, err := os.ReadFile(configPath)
	if err != nil {
		return
	}

	cfg, err := parseNebulaYAML(data)
	if err != nil {
		return
	}

	// Only the device changes: unsafe_routes and the rest of the tun section
	// stay (TestUpgradeTunMode_KeepsRoutes).
	tun := yamlMap(cfg, "tun")
	delete(tun, "user")
	tun["dev"] = "utun"
	tun["mtu"] = nebulacfg.TunMTU
	cfg["tun"] = tun

	out, err := yaml.Marshal(cfg)
	if err != nil {
		return
	}

	if err := writeNebulaYAML(configPath, out); err != nil {
		log.Printf("[agent] WARNING: failed to update nebula.yaml for kernel TUN: %v", err)
	}
}
