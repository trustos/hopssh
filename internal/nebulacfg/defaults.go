// Package nebulacfg defines shared Nebula configuration defaults used by
// both the agent (config generation at enrollment) and the server (config
// refresh via cert renewal). Centralizing these ensures consistency and
// makes it easy to tune networking behavior in one place.
package nebulacfg

import (
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"
)

// UseRelays controls whether agents can relay through the lighthouse when
// direct P2P hole punching fails. Must be true — with false, Nebula skips
// relay entirely and connections fail behind strict firewalls or symmetric NAT.
// P2P is still preferred when hole punching succeeds (controlled by punchy settings).
const UseRelays = true

// PortmapEnabled controls whether the agent tries UPnP/NAT-PMP/PCP at
// startup to obtain a public port mapping on the home router. Essential
// for direct P2P across asymmetric CGNAT (one peer on home router, one
// on cellular with no port-mapping). Disable only if the router
// misbehaves (sends bad UPnP responses, blacklists our mapping, etc.).
// One switch for the whole process: no nebula.yaml key reads it (the agent
// owns nebula.yaml and rewrites it on renewal, so an edit would not last).
// Var so tests don't ask the developer's router for a mapping.
var PortmapEnabled = true

// PunchBack enables responsive hole punching: when a peer tries to punch
// through to us, we punch back. Improves NAT traversal success rate.
const PunchBack = true

// PunchDelay is the delay before sending punch packets after receiving a
// HostPunchNotification from the lighthouse. A short delay (100ms) ensures
// NAT mappings are created BEFORE the relay handshake completes (~170ms),
// giving direct P2P a chance to win the initial connection race.
const PunchDelay = "100ms"

// RespondDelay is the delay before sending a test packet back to a peer
// that queried the lighthouse about us. This triggers roaming detection
// on the initiator side. Default 5s is too slow — 500ms allows the
// initiator to detect the direct path within the first second.
const RespondDelay = "500ms"

// ListenPort is the default UDP port for the Nebula agent. A fixed port
// (vs port 0 / random) is critical for NAT hole punching — it keeps the
// NAT mapping stable across restarts and makes the port predictable for
// peers. ZeroTier uses 9993 for the same reason.
const ListenPort = 4242

// TunMTU is the MTU for the Nebula TUN interface in kernel mode.
//
// History (chronological):
//
//  2026-04-21 — bisection on real cellular (Mac mini ↔ MacBook Pro,
//  Yettel BG, direct-P2P) chose 1420:
//
//    MTU  | DL Mb/s | UL Mb/s | retr DL | macOS HP screen-share
//    -----+---------+---------+---------+----------------------------
//    2800 |    7.8  |    1.5  |    191  | warning + retry → works
//    1440 |   42    |    6.8  |   1052  | starts cleanly, usable
//    1420 |   49    |    8.3  |    321  | warning + retry → works ✓ (was prod)
//    1380 |   41    |    6.8  |   1026  | login screen freezes (back then)
//    1280 |   52    |    9.0  |   9199  | black screen, no warning
//
//  2026-04-23 — re-bisection on home WiFi LAN (Mac mini Ethernet ↔
//  MacBook Pro WiFi) under different conditions, with the
//  v0.10.13+ stack (pipelined listenIn+listenOut, QOS_CLASS_USER_INTERACTIVE).
//  4 × 15 s iperf3 + 500-ping RTT per MTU, hopssh + Tailscale measured
//  in the same window:
//
//    MTU  | h.DL Mb | h.UL Mb | h.RTT mean | h.RTT std
//    -----+---------+---------+------------+----------
//    1280 |   300   |   211   |   29.3 ms  |  37.6 ms
//    1380 |   323   |   249   |   26.3 ms  |  34.3 ms  ← winner across DL, RTT mean, stddev
//    1420 |   192   |   264   |   27.8 ms  |  35.9 ms
//    1500 |   146   |   168   |   41.4 ms  |  67.1 ms  (1500+60 outer fragments)
//    2800 |   233   |   320   |   26.5 ms  |  39.9 ms  (22% packet loss)
//
//  3-way (hopssh@1380 vs Tailscale vs raw LAN) under the bad-WiFi
//  morning that followed: hopssh and Tailscale tied within noise on
//  every metric (DL 33 vs 37, UL 138 vs 139, RTT 30.9 vs 27.8 ms).
//  Manual screen-share test at 1380 reported "looks ok I guess" —
//  hedged confirmation that turned out to be wrong (see below).
//
//  2026-04-24 — empirical A/B with avconferenced log capture at both
//  MTUs (200-line log diff captured during failing-then-working
//  attempts):
//
//    Signature                           |  1380   |  1420
//    ------------------------------------+---------+---------
//    localInterfaceType                  | (null)  | (null)
//    remoteInterfaceType                 | (null)  | (null)
//    "Not setting unexpected transport"  |  4×     |  4×
//    vcMediaStreamRecommendedMTU         |   0     |   0
//    "Last RTCP packet receive time:nan" |  4×     |  4×
//    Screen Sharing → "gets standard"    |  yes    |  yes
//
//  HP MODE DOES NOT ENGAGE AT EITHER MTU. avconferenced classifies
//  our raw userspace utun as "no recognized transport" because we
//  lack the IFXF_IS_VPN xflag + Skywalk/NetworkExtension agents
//  that NEPacketTunnelProvider would set. MTU is irrelevant to that
//  decision — it's not even read (vcMediaStreamRecommendedMTU = 0
//  on both runs). Both runs fall back to Standard mode (RFB over
//  TCP) regardless.
//
//  The real difference between 1380 and 1420 in practice is
//  STANDARD-MODE jitter tolerance: at 1380 each RFB framebuffer
//  chunk fragments into more inner-MTU packets, more chances for
//  TCP to stall on jittery WiFi, the user's screen-share session
//  "doesn't come through." At 1420 the chunks fit in fewer packets,
//  the session works. Throughput co-variate sweep (iperf3, raw UDP,
//  doesn't care about per-packet jitter) chose 1380 — but iperf3
//  was the wrong test for the actual workload.
//
// Why 1420 wins for actual workload:
//   - Standard mode (RFB over TCP) is reliable on jittery WiFi —
//     fewer packets per RFB chunk, fewer chances for one to stall.
//   - Within Tailscale variance on cellular throughput (49 vs ~50
//     Mb/s) — measured in the original 2026-04-21 bisection.
//   - 28× fewer retransmits than 1280 on cellular (per the original
//     bisection table above).
//   - Outer packet at 1420 = 1480 bytes; fits 1500-byte MTU with
//     20 bytes of slack for carrier-side header overhead. Tighter
//     than 1380's 60-byte slack but still safe on every public
//     Internet path measured.
//
// If you hit cellular path issues (very high retransmits, throughput
// plateau, MTU discovery problems on the underlay) you can lower to
// 1300 (Nebula default) which adds another 120 bytes of underlay
// headroom but loses ~10 % WiFi LAN throughput.
//
// The fundamental fix for HP independent of MTU is
// `NEPacketTunnelProvider` (Apple Dev ID, signed app, weeks of work)
// so avconferenced gets explicit VPN classification via the IS_VPN
// xflag + NetworkExtension agents. With raw userspace utun, HP mode
// is structurally not engaged — the best we can do is make Standard
// mode reliable, which 1420 does.
const TunMTU = 1420

// ConnectionAliveIntervalSec is how often Nebula's connection_manager
// probes each tunnel to verify it's still alive (key:
// `timers.connection_alive_interval`, in seconds).
//
// Nebula default: 5 s — too aggressive. With multiple competing source
// paths on the host (LAN + WAN-via-NAT-PMP, common with NAT-PMP-aware
// routers), the kernel can route a probe response via a DIFFERENT
// interface than the one the test packet was sent from, causing the
// probe to time out spuriously. The tunnel gets dead-marked and forced
// re-handshake takes 5-10 s — long enough to break active screen-share
// sessions (AVConference RTCP timeout = 5-10 s).
//
// 10 s halves probe frequency and gives the kernel/NAT more time to
// settle a single flow before the next probe. Mobile-network handoff
// detection latency increases by ~5 s, but watchNetworkChanges already
// triggers a forced rebind on detected changes (5 s polling), so this
// is only a regression for unannounced silent failures (rare).
const ConnectionAliveIntervalSec = 10

// PendingDeletionIntervalSec is how long Nebula waits after a probe
// times out before declaring the tunnel dead (key:
// `timers.pending_deletion_interval`, in seconds).
//
// Nebula default: 10 s. Combined with the 5 s probe interval, the
// total dead-detection time is ~15 s. Bumping to 30 s gives 40 s
// total — well above any transient WiFi MAC contention or NAT
// rebalance event, but still fast enough that genuinely-dead
// connections recover within the user's perceived "wait" window.
const PendingDeletionIntervalSec = 30

// ClockSkewTolerance widens cert validity-window evaluation on both
// ends to absorb small local-clock skew. Nebula upstream uses 0
// tolerance, so a 24h cert plus a Pi without RTC, a UTM-suspended
// VM, or a laptop with broken NTP all fail with `certificate is
// expired` even when the cert is in fact valid in real time. We
// widen by 1h via vendor patch 25 — comfortable margin without
// meaningfully weakening the security property of a 24h cert.
//
// Set on the cert package's `ClockSkewTolerance` global at agent
// boot time before any cert is loaded.
const ClockSkewTolerance = time.Hour

// HandshakeTryInterval is the retry interval for Noise handshake attempts.
// Default 100ms wastes time if the lighthouse responds faster. 20ms ensures
// the handshake fires almost immediately after receiving peer addresses,
// reducing cold tunnel setup from 100-200ms to 40-80ms.
const HandshakeTryInterval = "20ms"

// HandshakeRetries is how often one handshake is tried. Try n goes out
// HandshakeTryInterval*n after the one before, so 22 tries last 5.06 s: about
// what Nebula's own settings give (100 ms, 10 tries: 5.5 s). With Nebula's 10
// tries at our 20 ms a handshake was given up after 1.1 s, and a peer whose
// answer took longer (two satellite lines, an overloaded machine) was never
// met. The first ten tries go out at the same times as before.
const HandshakeRetries = 22

// Routines is the number of parallel TUN/UDP processing goroutines.
// Must be 1 — higher values create multiple SO_REUSEPORT sockets on
// macOS but Nebula falls back to 1 reader, leaving sockets unread.
const Routines = 1

// Cipher selects the Noise Protocol cipher. AES-GCM is the default because
// Apple Silicon and modern x86 have dedicated hardware AES instructions,
// making it faster than ChaCha20-Poly1305 (which uses NEON/SSE vector ops).
const Cipher = "aes"

// PreferredRanges are tried first, and kept when a packet also comes in another
// way: two machines of one LAN meet there, not at their router's outside address.
// Nebula reads them at the top level of the config and nowhere else.
var PreferredRanges = []string{"192.168.0.0/16", "172.16.0.0/12", "10.0.0.0/8"}

// PreferredRangesYAML is the config block of PreferredRanges.
var PreferredRangesYAML = "preferred_ranges: [" + strings.Join(PreferredRanges, ", ") + "]\n"

// DetectPhysicalInterface discovers the OS network interface that routes to
// the given remote host. This identifies the real physical interface (WiFi,
// Ethernet) — not overlay/VPN interfaces — because the OS routing table
// selects the interface that reaches the public internet.
//
// Returns the interface name (e.g., "en0" on macOS, "eth0" on Linux,
// "Wi-Fi" on Windows). Used with Nebula's local_allow_list to restrict
// endpoint advertisement to only the physical interface.
//
// Tries IPv4 first, falls back to IPv6 for IPv6-only underlay networks.
func DetectPhysicalInterface(remoteHost string) (string, error) {
	name, err := detectInterfaceForNetwork("udp4", remoteHost)
	if err == nil {
		return name, nil
	}
	name, err6 := detectInterfaceForNetwork("udp6", remoteHost)
	if err6 == nil {
		return name, nil
	}
	return "", fmt.Errorf("detect physical interface: ipv4: %w, ipv6: %v", err, err6)
}

func detectInterfaceForNetwork(network, remoteHost string) (string, error) {
	conn, err := net.Dial(network, net.JoinHostPort(remoteHost, "1"))
	if err != nil {
		return "", err
	}
	defer conn.Close()

	localIP := conn.LocalAddr().(*net.UDPAddr).IP

	ifaces, err := net.Interfaces()
	if err != nil {
		return "", fmt.Errorf("list interfaces: %w", err)
	}

	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if ipNet.IP.Equal(localIP) {
				return iface.Name, nil
			}
		}
	}

	return "", fmt.Errorf("no interface found for IP %s", localIP)
}

// LocalAllowListYAML returns the local_allow_list YAML block that restricts
// Nebula to only advertise endpoints from the given interface. The interface
// name is regex-escaped for safety (Windows names may contain special chars).
// If interfaceName is empty, returns empty string (no filter).
func LocalAllowListYAML(interfaceName string) string {
	if interfaceName == "" {
		return ""
	}
	escaped := regexp.QuoteMeta(interfaceName)
	return fmt.Sprintf("  local_allow_list:\n    interfaces:\n      \"%s\": true\n", escaped)
}
