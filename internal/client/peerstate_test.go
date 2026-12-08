package client

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/slackhq/nebula"
)

// mkHost builds a nebula.ControlHostInfo for classifyHostInfos, the
// part of collectPeerState that needs no *nebula.Control.

func mkHost(vpn string, remote netip.AddrPort, relays []netip.Addr) nebula.ControlHostInfo {
	return nebula.ControlHostInfo{
		VpnAddrs:          []netip.Addr{netip.MustParseAddr(vpn)},
		CurrentRemote:     remote,
		CurrentRelaysToMe: relays,
	}
}

func TestClassify_SingleDirectPeer(t *testing.T) {
	addr := netip.MustParseAddrPort("203.0.113.5:4242")
	d, r, p := classifyHostInfos([]nebula.ControlHostInfo{
		mkHost("10.42.1.7", addr, nil),
	}, nil, maxPeersPerReport)
	if d != 1 || r != 0 {
		t.Errorf("counts: direct=%d relayed=%d, want 1/0", d, r)
	}
	if len(p) != 1 || !p[0].Direct || p[0].RemoteAddr != addr.String() {
		t.Errorf("peer: %+v", p)
	}
}

func TestClassify_SingleRelayedPeer(t *testing.T) {
	relay := netip.MustParseAddr("10.42.1.1")
	d, r, p := classifyHostInfos([]nebula.ControlHostInfo{
		mkHost("10.42.1.7", netip.AddrPort{}, []netip.Addr{relay}),
	}, nil, maxPeersPerReport)
	if d != 0 || r != 1 {
		t.Errorf("counts: direct=%d relayed=%d, want 0/1", d, r)
	}
	if len(p) != 1 || p[0].Direct {
		t.Errorf("peer: %+v", p)
	}
}

// THE bug fix: same VpnAddr appears twice in the hostmap (one direct
// session + one relay session lingering during transition). Pre-fix
// reported "1 direct, 1 relayed" for the same peer; post-fix reports
// "1 direct, 0 relayed" — the active path wins.
func TestClassify_DedupesPreferringDirect(t *testing.T) {
	relay := netip.MustParseAddr("10.42.1.1")
	direct := netip.MustParseAddrPort("203.0.113.5:4242")

	d, r, p := classifyHostInfos([]nebula.ControlHostInfo{
		mkHost("10.42.1.7", netip.AddrPort{}, []netip.Addr{relay}), // old relay session
		mkHost("10.42.1.7", direct, nil),                           // new direct session
	}, nil, maxPeersPerReport)
	if d != 1 || r != 0 {
		t.Errorf("counts: got %d/%d, want 1/0", d, r)
	}
	if len(p) != 1 {
		t.Fatalf("len(peers) = %d, want 1", len(p))
	}
	if !p[0].Direct {
		t.Errorf("dedup chose relay over direct")
	}
	if p[0].RemoteAddr != direct.String() {
		t.Errorf("RemoteAddr = %q, want %q", p[0].RemoteAddr, direct.String())
	}
}

// Inverse ordering of the entries above — the result must be identical
// (we can't rely on hostmap iteration order, so the dedup must work
// regardless of which session is encountered first).
func TestClassify_DedupesOrderIndependent(t *testing.T) {
	relay := netip.MustParseAddr("10.42.1.1")
	direct := netip.MustParseAddrPort("203.0.113.5:4242")

	d, r, _ := classifyHostInfos([]nebula.ControlHostInfo{
		mkHost("10.42.1.7", direct, nil),                           // direct first
		mkHost("10.42.1.7", netip.AddrPort{}, []netip.Addr{relay}), // relay second
	}, nil, maxPeersPerReport)
	if d != 1 || r != 0 {
		t.Errorf("got %d/%d, want 1/0", d, r)
	}
}

// One peer DIRECT-only, another peer RELAY-only — counts should be
// 1 direct, 1 relayed. (Different VpnAddrs, so dedup doesn't apply.)
func TestClassify_TwoPeersOneDirectOneRelayed(t *testing.T) {
	relay := netip.MustParseAddr("10.42.1.1")
	direct := netip.MustParseAddrPort("203.0.113.5:4242")

	d, r, p := classifyHostInfos([]nebula.ControlHostInfo{
		mkHost("10.42.1.7", direct, nil),
		mkHost("10.42.1.11", netip.AddrPort{}, []netip.Addr{relay}),
	}, nil, maxPeersPerReport)
	if d != 1 || r != 1 {
		t.Errorf("got %d/%d, want 1/1", d, r)
	}
	if len(p) != 2 {
		t.Errorf("len = %d, want 2", len(p))
	}
}

// Pure ghost: HostInfo with no remote AND no relay — must be skipped
// from both counts and peers list.
func TestClassify_SkipsGhosts(t *testing.T) {
	d, r, p := classifyHostInfos([]nebula.ControlHostInfo{
		mkHost("10.42.1.7", netip.AddrPort{}, nil), // no remote, no relay
	}, nil, maxPeersPerReport)
	if d != 0 || r != 0 {
		t.Errorf("ghost shouldn't count: got %d/%d", d, r)
	}
	if len(p) != 0 {
		t.Errorf("ghost shouldn't appear in peers: %+v", p)
	}
}

// HostInfo with empty VpnAddrs — Nebula API allows this; must be
// silently dropped.
func TestClassify_SkipsEmptyVpnAddr(t *testing.T) {
	addr := netip.MustParseAddrPort("203.0.113.5:4242")
	d, _, p := classifyHostInfos([]nebula.ControlHostInfo{
		{CurrentRemote: addr}, // VpnAddrs is nil
	}, nil, maxPeersPerReport)
	if d != 0 || len(p) != 0 {
		t.Errorf("empty VpnAddr leaked: direct=%d peers=%+v", d, p)
	}
}

// Cap test: more than maxPeersPerReport unique peers should truncate
// the per-peer slice but the counts can still reflect the full picture
// (this matches the prior contract — counts are aggregates, peers is
// detail capped for payload size).
func TestClassify_CapsPeersListAtMax(t *testing.T) {
	addr := netip.MustParseAddrPort("203.0.113.5:4242")
	hosts := make([]nebula.ControlHostInfo, 0, maxPeersPerReport+5)
	for i := 0; i < maxPeersPerReport+5; i++ {
		ip := netip.AddrFrom4([4]byte{10, 42, 1, byte(i + 1)})
		hosts = append(hosts, nebula.ControlHostInfo{
			VpnAddrs:      []netip.Addr{ip},
			CurrentRemote: addr,
		})
	}
	_, _, p := classifyHostInfos(hosts, nil, maxPeersPerReport)
	if len(p) != maxPeersPerReport {
		t.Errorf("len(peers) = %d, want %d (cap)", len(p), maxPeersPerReport)
	}
}

// nil ctrl path — collectPeerState (the wrapper, not the inner helper)
// must return ok=false so callers can omit the field from heartbeat.
func TestCollectPeerState_NilCtrlReturnsNotOk(t *testing.T) {
	d, r, p, ok := collectPeerState(nil, nil, nil)
	if ok {
		t.Errorf("expected ok=false on nil ctrl")
	}
	if d != 0 || r != 0 || p != nil {
		t.Errorf("nil ctrl should return zero values: %d/%d/%v", d, r, p)
	}
}

// ListHostmapHosts ranges a Go map, so the hostmap comes in a new order
// on every call. The list must not: the desktop app and the dashboard
// showed it as it came, and the rows moved every few seconds. Mesh
// addresses compare as numbers (.9 before .10).
func TestClassify_OrderedByMeshAddress(t *testing.T) {
	addr := netip.MustParseAddrPort("203.0.113.5:4242")
	relay := []netip.Addr{netip.MustParseAddr("10.42.1.1")}
	want := []string{"10.42.1.2", "10.42.1.9", "10.42.1.10", "10.42.1.200"}
	orders := [][]string{
		{"10.42.1.10", "10.42.1.9", "10.42.1.200", "10.42.1.2"},
		{"10.42.1.200", "10.42.1.2", "10.42.1.10", "10.42.1.9"},
		{"10.42.1.2", "10.42.1.9", "10.42.1.10", "10.42.1.200"},
	}
	for _, order := range orders {
		hosts := make([]nebula.ControlHostInfo, 0, len(order))
		for i, vpn := range order {
			if i%2 == 0 {
				hosts = append(hosts, mkHost(vpn, addr, nil))
			} else {
				hosts = append(hosts, mkHost(vpn, netip.AddrPort{}, relay))
			}
		}
		_, _, p := classifyHostInfos(hosts, nil, maxPeersPerReport)
		got := make([]string, 0, len(p))
		for _, pd := range p {
			got = append(got, pd.VpnAddr)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("hostmap order %v: got %v, want %v", order, got, want)
		}
	}
}

// Past the cap the list is cut, but the counts are of every peer, and
// the list keeps the same peers each time (the lowest addresses), not
// whichever the map gave first.
func TestClassify_CapKeepsCountsAndTheSamePeers(t *testing.T) {
	addr := netip.MustParseAddrPort("203.0.113.5:4242")
	n := maxPeersPerReport + 5
	hosts := make([]nebula.ControlHostInfo, 0, n)
	for i := n; i >= 1; i-- { // highest address first
		ip := netip.AddrFrom4([4]byte{10, 42, 1, byte(i)})
		hosts = append(hosts, nebula.ControlHostInfo{VpnAddrs: []netip.Addr{ip}, CurrentRemote: addr})
	}
	d, _, p := classifyHostInfos(hosts, nil, maxPeersPerReport)
	if d != n {
		t.Errorf("direct = %d, want %d: the count stopped at the cap", d, n)
	}
	if len(p) != maxPeersPerReport {
		t.Fatalf("len(peers) = %d, want %d", len(p), maxPeersPerReport)
	}
	if p[0].VpnAddr != "10.42.1.1" || p[len(p)-1].VpnAddr != fmt.Sprintf("10.42.1.%d", maxPeersPerReport) {
		t.Errorf("kept %s … %s, want 10.42.1.1 … 10.42.1.%d", p[0].VpnAddr, p[len(p)-1].VpnAddr, maxPeersPerReport)
	}
}

// The lighthouse is not one of the user's devices: it is in no count and no
// list, so a device alone in its network has no peers (it read "1 peer,
// direct", and the server's "no peers" could never fire).
func TestClassifyDevices_LighthouseIsNotAPeer(t *testing.T) {
	lh := netip.MustParseAddr("10.42.1.1")
	remote := netip.MustParseAddrPort("203.0.113.1:4242")
	hosts := []nebula.ControlHostInfo{
		mkHost("10.42.1.1", remote, nil),
		mkHost("10.42.1.3", netip.AddrPort{}, []netip.Addr{lh}),
	}
	d, r, p := classifyDevices(hosts, nil, maxPeersPerReport, map[netip.Addr]struct{}{lh: {}})
	if d != 0 || r != 1 || len(p) != 1 || p[0].VpnAddr != "10.42.1.3" {
		t.Fatalf("direct %d relayed %d peers %+v; want 0, 1, [10.42.1.3]", d, r, p)
	}
	d, r, p = classifyDevices(hosts[:1], nil, maxPeersPerReport, map[netip.Addr]struct{}{lh: {}})
	if d != 0 || r != 0 || len(p) != 0 {
		t.Fatalf("only the lighthouse: direct %d relayed %d peers %+v; want none", d, r, p)
	}
}
