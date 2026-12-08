package mesh

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/slackhq/nebula"
	"github.com/slackhq/nebula/config"
	"github.com/slackhq/nebula/logging"
	"github.com/slackhq/nebula/overlay"
	"github.com/slackhq/nebula/service"
	"github.com/trustos/hopssh/internal/blocklist"
	"github.com/trustos/hopssh/internal/db"
	"github.com/trustos/hopssh/internal/nebulacfg"
)

const (
	baseLighthousePort = 42001
	baseDNSPort        = 15300 // DNS port = baseDNSPort + (lighthousePort - baseLighthousePort)
	agentAPIPort       = 41820
)

// NetworkInstance represents a running Nebula lighthouse+relay for a single network.
type NetworkInstance struct {
	NetworkID string
	Slug      string
	UDPPort   int
	DNSDomain string

	svc  *service.Service
	ctrl *nebula.Control // cached for peer advertise_addrs lookup (see PeerEndpoints)
	dns  *MeshDNS

	// The config Nebula runs, reloaded in place when the network's
	// blocklist changes (RefreshBlocklist).
	cfg       *config.C
	network   *db.Network
	blockMu   sync.Mutex
	blocked   []string    // the fingerprints in pki.blocklist now
	closed    bool        // under blockMu: no reload once Close has begun
	reloading atomic.Bool // a reload has not returned; no second one meanwhile
}

// Dial opens a TCP connection to a node's agent API through the mesh.
func (ni *NetworkInstance) Dial(ctx context.Context, nebulaIP string) (net.Conn, error) {
	addr := fmt.Sprintf("%s:%d", nebulaIP, agentAPIPort)
	return ni.svc.DialContext(ctx, "tcp", addr)
}

// DialPort opens a TCP connection to an arbitrary port on a mesh IP.
func (ni *NetworkInstance) DialPort(ctx context.Context, nebulaIP string, port int) (net.Conn, error) {
	addr := fmt.Sprintf("%s:%d", nebulaIP, port)
	return ni.svc.DialContext(ctx, "tcp", addr)
}

// HTTPClient returns an http.Client that dials through the mesh to a specific node.
func (ni *NetworkInstance) HTTPClient(nebulaIP string) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return ni.Dial(ctx, nebulaIP)
			},
			DisableKeepAlives: true, // callers use a client for one request
		},
	}
}

// Close shuts down the Nebula instance gracefully.
func (ni *NetworkInstance) Close() {
	log.Printf("[mesh] stopping lighthouse for network %s (port %d)", ni.Slug, ni.UDPPort)
	ni.blockMu.Lock() // waits for a RefreshBlocklist under way, at most its 10 s limit
	ni.closed = true
	ni.blockMu.Unlock()
	if ni.dns != nil {
		ni.dns.Stop()
	}
	ni.svc.Close()
}

// DNS returns the mesh DNS server for this network (for record updates).
func (ni *NetworkInstance) DNS() *MeshDNS {
	return ni.dns
}

// PeerEndpoints returns the currently-known UDP endpoints for a peer
// mesh IP (`vpnAddr`), as seen by this lighthouse instance. Combines
// "reported" addresses (advertised by the peer via HostUpdateNotification,
// including NAT-PMP-discovered public endpoints from patch 11) and
// "learned" addresses (observed by the lighthouse as the source of
// recent packets from this peer). De-duplicated, order: reported first.
//
// Used by the HTTPS heartbeat handler to return peer endpoints in-band
// so agents unable to reach the UDP lighthouse (e.g. carrier-filtered
// cellular) can still pre-populate their Nebula hostmap via patch 20's
// AddStaticHostMap and establish direct tunnels to the peer's home
// router public endpoint.
//
// Returns nil if the lighthouse has no info for vpnAddr.
func (ni *NetworkInstance) PeerEndpoints(vpnAddr netip.Addr) []netip.AddrPort {
	if ni == nil || ni.ctrl == nil || !vpnAddr.IsValid() {
		return nil
	}
	cache := ni.ctrl.QueryLighthouse(vpnAddr)
	if cache == nil {
		return nil
	}
	seen := make(map[netip.AddrPort]struct{})
	out := make([]netip.AddrPort, 0, 4)
	// Reported endpoints — what the peer explicitly advertised (including
	// NAT-PMP mappings via patch 11). Preferred over learned (which is
	// just observed source IPs, may be stale).
	for _, c := range *cache {
		if c == nil {
			continue
		}
		for _, ep := range c.Reported {
			if !ep.IsValid() {
				continue
			}
			if _, ok := seen[ep]; ok {
				continue
			}
			seen[ep] = struct{}{}
			out = append(out, ep)
		}
	}
	for _, c := range *cache {
		if c == nil {
			continue
		}
		for _, ep := range c.Learned {
			if !ep.IsValid() {
				continue
			}
			if _, ok := seen[ep]; ok {
				continue
			}
			seen[ep] = struct{}{}
			out = append(out, ep)
		}
	}
	return out
}

// NetworkManager manages persistent Nebula lighthouse+relay instances, one per network.
type NetworkManager struct {
	networks   *db.NetworkStore
	nodes      *db.NodeStore
	dnsRecords *db.DNSRecordStore

	mu        sync.RWMutex
	instances map[string]*NetworkInstance // keyed by network ID
	startErrs map[string]string           // why a lighthouse last failed to start, until one starts
}

// The states of a network's lighthouse, for the dashboard (LighthouseState).
const (
	LighthouseRunning  = "running"
	LighthouseStarting = "starting"
	LighthouseIdle     = "idle" // stopped for lack of use; the next heartbeat starts it
	LighthouseFailed   = "failed"
)

// LighthouseState says whether a network's lighthouse runs here, without
// starting it; for a failed one, also why it failed last.
func (nm *NetworkManager) LighthouseState(networkID string) (state, lastErr string) {
	nm.mu.RLock()
	defer nm.mu.RUnlock()
	inst, ok := nm.instances[networkID]
	switch {
	case ok && inst != nil:
		return LighthouseRunning, ""
	case ok:
		return LighthouseStarting, ""
	case nm.startErrs[networkID] != "":
		return LighthouseFailed, nm.startErrs[networkID]
	}
	return LighthouseIdle, ""
}

// noteStart keeps why a start failed, and forgets it when one succeeds.
func (nm *NetworkManager) noteStart(networkID string, err error) {
	nm.mu.Lock()
	defer nm.mu.Unlock()
	if err == nil {
		delete(nm.startErrs, networkID)
		return
	}
	if nm.startErrs == nil {
		nm.startErrs = map[string]string{}
	}
	nm.startErrs[networkID] = err.Error()
}

// NewNetworkManager creates a NetworkManager and starts lighthouse instances for all existing networks.
func NewNetworkManager(networks *db.NetworkStore, nodes *db.NodeStore, dnsRecords *db.DNSRecordStore) (*NetworkManager, error) {
	nm := &NetworkManager{
		networks:   networks,
		nodes:      nodes,
		dnsRecords: dnsRecords,
		instances:  make(map[string]*NetworkInstance),
	}

	// Start lighthouses for all existing networks.
	allNetworks, err := networks.ListAll()
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}

	for _, n := range allNetworks {
		if n.LighthousePort == nil {
			log.Printf("[mesh] network %s (%s) has no lighthouse port, skipping", n.Slug, n.ID)
			continue
		}
		if err := nm.startInstance(n); err != nil {
			log.Printf("[mesh] failed to start lighthouse for network %s: %v", n.Slug, err)
			continue
		}
		// Load DNS records for this network.
		nm.RefreshDNS(n.ID)
	}

	log.Printf("[mesh] NetworkManager started with %d lighthouse instances", len(nm.instances))
	return nm, nil
}

// StartNetwork starts a lighthouse instance for a network. Called when a network is created.
func (nm *NetworkManager) StartNetwork(n *db.Network) error {
	nm.mu.Lock()
	if _, exists := nm.instances[n.ID]; exists {
		nm.mu.Unlock()
		return fmt.Errorf("lighthouse for network %s already running", n.Slug)
	}
	// Insert a nil sentinel to prevent concurrent StartNetwork for the same ID.
	nm.instances[n.ID] = nil
	nm.mu.Unlock()

	err := nm.startInstance(n)
	if err != nil {
		// Remove sentinel on failure.
		nm.mu.Lock()
		if nm.instances[n.ID] == nil {
			delete(nm.instances, n.ID)
		}
		nm.mu.Unlock()
	}
	return err
}

// GetInstance returns the running NetworkInstance for a network.
// If the instance was reaped due to inactivity, it is lazily restarted.
// Uses a nil-sentinel pattern (same as StartNetwork) to prevent concurrent restarts.
func (nm *NetworkManager) GetInstance(networkID string) (*NetworkInstance, error) {
	nm.mu.RLock()
	inst, ok := nm.instances[networkID]
	nm.mu.RUnlock()

	if ok && inst != nil {
		return inst, nil
	}

	// Acquire write lock and double-check — another goroutine may have started it.
	nm.mu.Lock()
	inst, ok = nm.instances[networkID]
	if ok && inst != nil {
		nm.mu.Unlock()
		return inst, nil
	}
	if ok {
		// nil sentinel: another goroutine is already starting this instance.
		nm.mu.Unlock()
		return nil, fmt.Errorf("lighthouse for network %s is starting, retry shortly", networkID)
	}

	// Lazy restart: fetch network from DB.
	n, err := nm.networks.Get(networkID)
	if err != nil || n == nil || n.LighthousePort == nil {
		nm.mu.Unlock()
		return nil, fmt.Errorf("no lighthouse running for network %s", networkID)
	}

	// Plant nil sentinel to block concurrent restarts.
	nm.instances[networkID] = nil
	nm.mu.Unlock()

	log.Printf("[mesh] lazy-restarting lighthouse for network %s (was reaped)", n.Slug)
	if err := nm.startInstance(n); err != nil {
		// Clean up sentinel on failure.
		nm.mu.Lock()
		if nm.instances[networkID] == nil {
			delete(nm.instances, networkID)
		}
		nm.mu.Unlock()
		return nil, fmt.Errorf("failed to restart lighthouse: %w", err)
	}
	nm.RefreshDNS(networkID)

	nm.mu.RLock()
	inst = nm.instances[networkID]
	nm.mu.RUnlock()
	if inst == nil {
		return nil, fmt.Errorf("lighthouse failed to start for network %s", networkID)
	}
	return inst, nil
}

// StopNetwork stops and removes a lighthouse instance. Called when a network is deleted.
func (nm *NetworkManager) StopNetwork(networkID string) {
	nm.mu.Lock()
	inst, ok := nm.instances[networkID]
	if ok {
		delete(nm.instances, networkID)
	}
	nm.mu.Unlock()

	if ok && inst != nil {
		inst.Close()
	}
}

// Stop shuts down all lighthouse instances.
func (nm *NetworkManager) Stop() {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	for id, inst := range nm.instances {
		if inst != nil {
			inst.Close()
		}
		delete(nm.instances, id)
	}
	log.Printf("[mesh] NetworkManager stopped")
}

// StartIdleReaper runs a background goroutine that stops Nebula instances
// for networks with no recent activity, freeing ~25-35MB per idle network.
// Instances are lazily restarted by GetInstance when needed.
func (nm *NetworkManager) StartIdleReaper(ctx context.Context, interval, idleThreshold time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				nm.reapIdleInstances(idleThreshold)
			}
		}
	}()
	log.Printf("[mesh] idle reaper started (check every %s, threshold %s)", interval, idleThreshold)
}

// StartMeshKeepalive runs a background goroutine that periodically dials each
// online agent through the mesh. This generates real Nebula tunnel traffic,
// keeping NAT mappings alive and preventing tunnels from going "dead" when
// there is no application traffic (e.g., idle terminal sessions).
func (nm *NetworkManager) StartMeshKeepalive(ctx context.Context, nodes *db.NodeStore, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				nm.keepaliveOnlineNodes(ctx, nodes)
			}
		}
	}()
	log.Printf("[mesh] keepalive started (every %s)", interval)
}

func (nm *NetworkManager) keepaliveOnlineNodes(ctx context.Context, nodes *db.NodeStore) {
	nm.mu.RLock()
	var networkIDs []string
	for id, inst := range nm.instances {
		if inst != nil {
			networkIDs = append(networkIDs, id)
		}
	}
	nm.mu.RUnlock()

	cutoff := time.Now().Unix() - 600 // only ping nodes seen in last 10 minutes

	for _, networkID := range networkIDs {
		inst, err := nm.GetInstance(networkID)
		if err != nil {
			continue
		}

		nodeList, err := nodes.ListForNetwork(networkID)
		if err != nil {
			continue
		}

		for _, node := range nodeList {
			if node.Status == "pending" || node.NebulaIP == "" {
				continue
			}
			if node.LastSeenAt == nil || *node.LastSeenAt < cutoff {
				continue
			}

			ip := parseNodeIPForDNS(node.NebulaIP)
			if ip == nil {
				continue
			}

			// TCP dial through the mesh and immediately close.
			// This sends real packets that keep the NAT mapping alive.
			dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			conn, err := inst.Dial(dialCtx, ip.String())
			cancel()
			if err != nil {
				continue // non-fatal: node may have just gone offline
			}
			conn.Close()
		}
	}
}

func (nm *NetworkManager) reapIdleInstances(threshold time.Duration) {
	nm.mu.RLock()
	var candidates []string
	for id, inst := range nm.instances {
		if inst != nil {
			candidates = append(candidates, id)
		}
	}
	nm.mu.RUnlock()

	now := time.Now().Unix()
	cutoff := now - int64(threshold.Seconds())

	for _, networkID := range candidates {
		// Check if there are any non-pending nodes.
		count, err := nm.nodes.CountNonPendingForNetwork(networkID)
		if err != nil {
			continue
		}
		if count == 0 {
			// No non-pending nodes, but if any nodes exist at all
			// (pending/enrolled), keep the lighthouse so they can connect.
			total, err := nm.nodes.CountForNetwork(networkID)
			if err != nil {
				continue
			}
			if total > 0 {
				continue
			}
			log.Printf("[mesh] reaping idle network %s (no nodes at all)", networkID)
			nm.StopNetwork(networkID)
			continue
		}

		// Check last activity.
		lastSeen, err := nm.nodes.MaxLastSeenForNetwork(networkID)
		if err != nil {
			continue
		}
		if lastSeen == nil || *lastSeen < cutoff {
			log.Printf("[mesh] reaping idle network %s (last activity: %v)", networkID, lastSeen)
			nm.StopNetwork(networkID)
		}
	}
}

// RefreshDNS reloads DNS records for a network from the database.
// Called after enrollment, node deletion, or DNS record changes.
func (nm *NetworkManager) RefreshDNS(networkID string) {
	nm.mu.RLock()
	inst := nm.instances[networkID]
	nm.mu.RUnlock()
	if inst == nil || inst.dns == nil { // nil while the network is starting
		return
	}

	var records []DNSRecord

	// Auto-records from nodes (hostname → VPN IP).
	if nm.nodes != nil {
		nodes, err := nm.nodes.ListForNetwork(networkID)
		if err == nil {
			for _, n := range nodes {
				if n.NebulaIP == "" || n.Status == "pending" {
					continue
				}
				ip := parseNodeIPForDNS(n.NebulaIP)
				if ip == nil {
					continue
				}
				// Use dns_name if set, otherwise hostname.
				name := ""
				if n.DNSName != nil && *n.DNSName != "" {
					name = *n.DNSName
				} else if n.Hostname != "" {
					name = n.Hostname
				}
				if name != "" {
					records = append(records, DNSRecord{Name: name, IP: ip})
				}
			}
		}
	}

	// Custom DNS records from the dns_records table.
	if nm.dnsRecords != nil {
		customRecords, err := nm.dnsRecords.ListForNetwork(networkID)
		if err == nil {
			for _, r := range customRecords {
				ip := parseNodeIPForDNS(r.NebulaIP)
				if ip != nil {
					records = append(records, DNSRecord{Name: r.Name, IP: ip})
				}
			}
		}
	}

	inst.dns.SetRecords(records)
	log.Printf("[dns] refreshed %d records for .%s", len(records), inst.DNSDomain)
}

func parseNodeIPForDNS(nebulaIP string) net.IP {
	// Strip CIDR mask if present: "10.42.1.3/24" → "10.42.1.3"
	ipStr := nebulaIP
	if idx := strings.Index(nebulaIP, "/"); idx >= 0 {
		ipStr = nebulaIP[:idx]
	}
	return net.ParseIP(ipStr)
}

// AllocatePort returns the next available lighthouse UDP port.
// Uses gap-filling: reuses ports from deleted networks before allocating new ones.
func (nm *NetworkManager) AllocatePort() (int, error) {
	port, err := nm.networks.FirstAvailableLighthousePort()
	if err != nil {
		return 0, fmt.Errorf("query available lighthouse port: %w", err)
	}
	if port > 65535 {
		return 0, fmt.Errorf("no available UDP ports (max 65535)")
	}
	return port, nil
}

// startInstance starts a Nebula userspace lighthouse+relay for a network.
// Acquires nm.mu internally for the instance map insert. Safe to call without holding the lock.
func (nm *NetworkManager) startInstance(n *db.Network) (err error) {
	defer func() { nm.noteStart(n.ID, err) }()
	if n.LighthousePort == nil {
		return fmt.Errorf("network %s has no lighthouse port", n.Slug)
	}
	port := int(*n.LighthousePort)

	// A deleted node is refused from the start: a restart of the server
	// must not let it back in until the next refresh.
	blocked, err := nm.blockedCerts(n)
	if err != nil {
		log.Printf("[mesh] network %s: blocklist: %v", n.Slug, err)
	}
	cfgStr := lighthouseConfig(n, port, blocked)

	var cfg config.C
	if err := cfg.LoadString(cfgStr); err != nil {
		return fmt.Errorf("load nebula config: %w", err)
	}

	logger := logging.NewLogger(os.Stderr)
	// Phase FF (v0.11.25): default per-network lighthouse log level is now
	// InfoLevel (was WarnLevel). The previous WarnLevel suppressed ALL
	// relay flow logs ("handleCreateRelayRequest", "send CreateRelayResponse",
	// etc.) which are at Info level inside Nebula. Without these we can't
	// diagnose relay-stall incidents (see open-questions.md 2026-05-14).
	// Volume is bounded — lighthouse queries are 1 line per agent per 10s
	// per network. Override via env if it becomes a problem:
	//   HOPSSH_LIGHTHOUSE_LOG_LEVEL=warn   docker run ...
	loggerLevel := slog.LevelInfo
	if lvl := strings.TrimSpace(os.Getenv("HOPSSH_LIGHTHOUSE_LOG_LEVEL")); lvl != "" {
		if parsed, err := logging.ParseLevel(strings.ToLower(lvl)); err == nil {
			loggerLevel = parsed
		} else {
			log.Printf("[mesh %s] invalid HOPSSH_LIGHTHOUSE_LOG_LEVEL %q (%v) — defaulting to info", n.Slug, lvl, err)
		}
	}
	logger.Handler().(*logging.Handler).SetLevel(loggerLevel)

	label := fmt.Sprintf("hopssh-lighthouse-%s", n.Slug)
	ctrl, err := nebula.Main(&cfg, false, label, logger, overlay.NewUserDeviceFromConfig)
	if err != nil {
		return fmt.Errorf("start nebula: %w", err)
	}

	svc, err := service.New(ctrl)
	if err != nil {
		return fmt.Errorf("create nebula service: %w", err)
	}

	// Start DNS server for this network on a per-network port.
	// We bind on 0.0.0.0 because the Nebula VPN IP doesn't exist as an OS
	// interface in userspace mode. Each network gets a unique DNS port.
	var meshDNS *MeshDNS
	if n.DNSDomain != "" {
		dnsPort := baseDNSPort + (port - baseLighthousePort)
		meshDNS = NewMeshDNS(dnsPort, n.DNSDomain)
		if err := meshDNS.Start(); err != nil {
			log.Printf("[mesh] DNS server failed to start for .%s: %v", n.DNSDomain, err)
			meshDNS = nil // non-fatal — lighthouse works without DNS
		}
	}

	inst := &NetworkInstance{
		NetworkID: n.ID,
		Slug:      n.Slug,
		UDPPort:   port,
		DNSDomain: n.DNSDomain,
		svc:       svc,
		ctrl:      ctrl,
		dns:       meshDNS,
		cfg:       &cfg,
		network:   n,
		blocked:   blocked,
	}

	nm.mu.Lock()
	nm.instances[n.ID] = inst
	nm.mu.Unlock()
	log.Printf("[mesh] lighthouse started for network %s (%s) on UDP :%d, DNS domain: .%s",
		n.Slug, n.ID[:8], port, n.DNSDomain)

	return nil
}

// lighthouseConfig is the Nebula config of a network's lighthouse+relay,
// refusing the certificates in blocked.
func lighthouseConfig(n *db.Network, port int, blocked []string) string {
	return fmt.Sprintf(`
tun:
  user: true
cipher: %s
pki:
  ca: |
%s
  cert: |
%s
  key: |
%s
%slisten:
  host: 0.0.0.0
  port: %d
routines: %d
handshakes:
  try_interval: %s
  retries: %d
lighthouse:
  am_lighthouse: true
relay:
  am_relay: true
punchy:
  punch: true
  respond: true
  punch_back: %t
  delay: %s
  respond_delay: %s
  target_all_remotes: true
firewall:
  outbound:
    - port: any
      proto: any
      host: any
  inbound:
    - port: any
      proto: any
      host: any
`,
		nebulacfg.Cipher,
		indentPEM(string(n.NebulaCACert), 4),
		indentPEM(string(n.ServerCert), 4),
		indentPEM(string(n.ServerKey), 4),
		blocklistYAML(blocked),
		port,
		nebulacfg.Routines,
		nebulacfg.HandshakeTryInterval, nebulacfg.HandshakeRetries,
		nebulacfg.PunchBack, nebulacfg.PunchDelay, nebulacfg.RespondDelay,
	)
}

// blocklistYAML is the pki.blocklist section for fingerprints, nothing when
// there are none.
func blocklistYAML(fingerprints []string) string {
	if len(fingerprints) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("  blocklist:\n")
	for _, fp := range fingerprints {
		fmt.Fprintf(&b, "    - %q\n", fp)
	}
	return b.String()
}

// blockedCerts is what the network's lighthouse must refuse now: the
// certificates of its deleted nodes (docs/wiki/concepts/deleted-devices.md),
// never its own.
func (nm *NetworkManager) blockedCerts(n *db.Network) ([]string, error) {
	if nm.nodes == nil {
		return nil, nil
	}
	now := time.Now()
	list, err := nm.nodes.Blocklist(n.ID, now)
	if err != nil {
		return nil, err
	}
	own, _, _ := blocklist.Fingerprint(n.ServerCert)
	return blocklist.Active(list, now, own), nil
}

// blocklistReloadLimit bounds a reload of a lighthouse's config. Nebula
// takes its own locks there; a reload that does not return must not hold
// up the refresher for good.
const blocklistReloadLimit = 10 * time.Second

// RefreshBlocklist gives the network's lighthouse the current blocklist,
// by an in-place reload when it changed. Called when nodes are deleted and
// every 30 s by StartBlocklistRefresher, as entries expire.
func (nm *NetworkManager) RefreshBlocklist(networkID string) {
	nm.mu.RLock()
	inst := nm.instances[networkID]
	nm.mu.RUnlock()
	if inst == nil || inst.cfg == nil { // nil while the network is starting
		return
	}
	inst.blockMu.Lock()
	defer inst.blockMu.Unlock()
	if inst.closed {
		return
	}
	if inst.reloading.Load() {
		log.Printf("[mesh] network %s: the last reload with the blocklist has not returned; not starting another", inst.Slug)
		return
	}
	list, err := nm.blockedCerts(inst.network)
	if err != nil {
		log.Printf("[mesh] network %s: blocklist: %v (keeping the %d entries it has)", inst.Slug, err, len(inst.blocked))
		return
	}
	if slices.Equal(list, inst.blocked) {
		return
	}
	done := make(chan error, 1)
	inst.reloading.Store(true)
	go func() {
		defer inst.reloading.Store(false)
		defer func() { // a panic here would end the server
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v", r)
			}
		}()
		done <- inst.cfg.ReloadConfigString(lighthouseConfig(inst.network, inst.UDPPort, list))
	}()
	select {
	case err := <-done:
		if err != nil {
			log.Printf("[mesh] network %s: reload with the blocklist: %v", inst.Slug, err)
			return
		}
	case <-time.After(blocklistReloadLimit):
		log.Printf("[mesh] network %s: the reload with the blocklist did not finish within %v", inst.Slug, blocklistReloadLimit)
		return
	}
	log.Printf("[mesh] network %s: certificates of deleted nodes refused: %d", inst.Slug, len(list))
	inst.blocked = list
}

// StartBlocklistRefresher refreshes every lighthouse's blocklist each
// interval: deletes the API did not report (the server-wide prune, a
// change by hand) and entries that expired.
func (nm *NetworkManager) StartBlocklistRefresher(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				nm.mu.RLock()
				ids := make([]string, 0, len(nm.instances))
				for id, inst := range nm.instances {
					if inst != nil {
						ids = append(ids, id)
					}
				}
				nm.mu.RUnlock()
				for _, id := range ids {
					nm.RefreshBlocklist(id)
				}
			}
		}
	}()
}

func indentPEM(pem string, spaces int) string {
	prefix := ""
	for i := 0; i < spaces; i++ {
		prefix += " "
	}
	lines := ""
	for _, line := range splitLines(pem) {
		lines += prefix + line + "\n"
	}
	return lines
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
