package client

import (
	"net/netip"
	"reflect"
	"sort"
	"testing"
	"time"
)

// peerInfoEntry + updatePeerInfoCache + enrichPeersWithInfo together
// implement the peer-name + DNS plumbing surfaced via /local/peers
// (commit 1892725). The contract is: server pushes peer-name + DNS map
// in the heartbeat response, agent caches it keyed by mesh IP, and the
// local API enriches each PeerDetail with the cached entry. These
// tests pin the cache lifecycle (replace + evict) and the enrichment
// behavior (cache-hit and cache-miss).

func TestUpdatePeerInfoCache_StoresFreshEntries(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.5": {Name: "mac-mini", DnsHostname: "mac-mini.home"},
		"10.42.1.6": {Name: "macbook-pro", DnsHostname: "macbook-pro.home", CustomDnsNames: []string{"laptop.home"}},
	})

	v, ok := inst.peerInfoCache.Load("10.42.1.5")
	if !ok {
		t.Fatalf("expected 10.42.1.5 to be in cache")
	}
	got := v.(peerInfoEntry)
	if got.Name != "mac-mini" || got.DnsHostname != "mac-mini.home" {
		t.Errorf("10.42.1.5: got %+v", got)
	}

	v, ok = inst.peerInfoCache.Load("10.42.1.6")
	if !ok {
		t.Fatalf("expected 10.42.1.6 to be in cache")
	}
	got = v.(peerInfoEntry)
	if !reflect.DeepEqual(got.CustomDnsNames, []string{"laptop.home"}) {
		t.Errorf("10.42.1.6 CustomDnsNames: got %v", got.CustomDnsNames)
	}
}

func TestUpdatePeerInfoCache_EvictsRemovedPeers(t *testing.T) {
	// Tripwire: when the server stops reporting a peer (because the
	// node was removed from the network), the agent's cache must drop
	// the stale entry. Otherwise /local/peers continues to surface a
	// hostname for a peer that no longer exists.
	inst := newMeshInstance(&Enrollment{Name: "home"})
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.5": {Name: "mac-mini"},
		"10.42.1.6": {Name: "macbook-pro"},
	})
	// Second update: laptop removed from network.
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.5": {Name: "mac-mini"},
	})

	if _, ok := inst.peerInfoCache.Load("10.42.1.6"); ok {
		t.Errorf("10.42.1.6 should have been evicted after second update")
	}
	if _, ok := inst.peerInfoCache.Load("10.42.1.5"); !ok {
		t.Errorf("10.42.1.5 should still be present after second update")
	}
}

func TestUpdatePeerInfoCache_NilInstanceNoop(t *testing.T) {
	// Defensive: race between heartbeat response and instance shutdown
	// (close()-then-leave) can null out inst. Must not panic.
	updatePeerInfoCache(nil, map[string]peerInfoEntry{
		"10.42.1.5": {Name: "x"},
	})
}

func TestEnrichPeersWithInfo_AddsCachedHostnameAndDNS(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.5": {Name: "mac-mini", DnsHostname: "mac-mini.home", CustomDnsNames: []string{"jellyfin.home"}},
	})
	out := enrichPeersWithInfo(
		[]PeerDetail{{VpnAddr: "10.42.1.5", Direct: true}},
		inst, nil,
	)
	if len(out) != 1 {
		t.Fatalf("expected 1 enriched peer, got %d", len(out))
	}
	if out[0].Name != "mac-mini" {
		t.Errorf("Name: got %q", out[0].Name)
	}
	if out[0].DnsHostname != "mac-mini.home" {
		t.Errorf("DnsHostname: got %q", out[0].DnsHostname)
	}
	if !reflect.DeepEqual(out[0].CustomDnsNames, []string{"jellyfin.home"}) {
		t.Errorf("CustomDnsNames: got %v", out[0].CustomDnsNames)
	}
	if !out[0].Direct {
		t.Errorf("Direct flag must round-trip from PeerDetail")
	}
}

func TestEnrichPeersWithInfo_CacheMissLeavesEmptyFields(t *testing.T) {
	// Critical for fresh enrollments before the first heartbeat
	// response arrives — the peers list must render with IP-only
	// rather than panicking or omitting the row.
	inst := newMeshInstance(&Enrollment{Name: "home"})
	out := enrichPeersWithInfo(
		[]PeerDetail{{VpnAddr: "10.42.1.5", Direct: true}},
		inst, nil,
	)
	if len(out) != 1 {
		t.Fatalf("expected 1 peer even on cache miss, got %d", len(out))
	}
	if out[0].Name != "" || out[0].DnsHostname != "" || out[0].CustomDnsNames != nil {
		t.Errorf("cache-miss peer should have empty info fields, got %+v", out[0])
	}
	// PeerDetail itself must round-trip unchanged.
	if out[0].VpnAddr != "10.42.1.5" {
		t.Errorf("VpnAddr lost: got %q", out[0].VpnAddr)
	}
}

func TestEnrichPeersWithInfo_PreservesOrder(t *testing.T) {
	// /local/peers callers expect peers in the order returned by
	// collectPeerState. Enrichment must not reorder.
	inst := newMeshInstance(&Enrollment{Name: "home"})
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.5": {Name: "mac-mini"},
		"10.42.1.6": {Name: "macbook"},
	})
	out := enrichPeersWithInfo(
		[]PeerDetail{
			{VpnAddr: "10.42.1.6"},
			{VpnAddr: "10.42.1.5"},
		},
		inst, nil,
	)
	got := []string{out[0].VpnAddr, out[1].VpnAddr}
	want := []string{"10.42.1.6", "10.42.1.5"}
	if !reflect.DeepEqual(got, want) {
		// Sort both ways to confirm it's an order issue not a content issue.
		sortedGot := append([]string{}, got...)
		sort.Strings(sortedGot)
		t.Errorf("enrichment changed order: got %v, want %v (content match: %v)",
			got, want, reflect.DeepEqual(sortedGot, []string{"10.42.1.5", "10.42.1.6"}))
	}
}

// buildDevices is the desktop app's list of a network: every device the
// server named in its last answer, the offline ones too, each with the
// path this device has to it (direct, relayed, or none) and its state, in
// mesh-address order. The lighthouse is not one of the user's devices and
// is left out (the app shows it apart). A tunnel to an address the server
// has not named yet (before the first answer) is still listed, without a
// status.
func TestBuildDevices_EveryDeviceWithItsPath(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.10": {Name: "phone", Status: "online", LastSeenAt: 1800000000, CreatedAt: 1700000300, OS: "ios"},
		"10.42.1.4":  {Name: "tv", Status: "offline", LastSeenAt: 1790000000, CreatedAt: 1700000200, OS: "windows", Arch: "amd64", Version: "v0.11.30"},
		"10.42.1.3":  {Name: "nas", Status: "online", LastSeenAt: 1800000000, CreatedAt: 1700000100, OS: "linux", Arch: "arm64", Version: "v0.11.36", NodeID: "n-nas"},
	})
	lighthouses := map[netip.Addr]struct{}{netip.MustParseAddr("10.42.1.1"): {}}
	tunnels := []PeerDetail{
		{VpnAddr: "10.42.1.1", Direct: true, RemoteAddr: "198.51.100.1:42001"},
		{VpnAddr: "10.42.1.3", Direct: true, RemoteAddr: "192.168.1.3:4242", RTTms: 4},
		{VpnAddr: "10.42.1.50", Direct: false},
	}
	want := []deviceEntry{
		{VpnAddr: "10.42.1.3", Name: "nas", OS: "linux", Arch: "arm64", Version: "v0.11.36", NodeID: "n-nas",
			Status: "online", LastSeenAt: 1800000000, CreatedAt: 1700000100, Path: "direct", RemoteAddr: "192.168.1.3:4242", RTTms: 4, State: "connected"},
		{VpnAddr: "10.42.1.4", Name: "tv", OS: "windows", Arch: "amd64", Version: "v0.11.30",
			Status: "offline", LastSeenAt: 1790000000, CreatedAt: 1700000200, Path: "none", State: "offline"},
		// Not tried yet: there is no result of the reach loop.
		{VpnAddr: "10.42.1.10", Name: "phone", OS: "ios", Status: "online", LastSeenAt: 1800000000, CreatedAt: 1700000300, Path: "none", State: "connecting"},
		{VpnAddr: "10.42.1.50", Path: "relayed", State: "connected"},
	}
	// The cache is a map: each call reads it in a new order.
	for range 10 {
		if got := buildDevices(tunnels, inst, lighthouses, nil); !reflect.DeepEqual(got, want) {
			t.Fatalf("devices:\n got %+v\nwant %+v", got, want)
		}
	}
}

// The state of a device without a tunnel comes from the reach loop: tried
// and failed is "unreachable", with why (never connected, or lost) and how
// often it was tried. A tunnel now beats the loop's older word, and the
// server's "offline" beats a failed try. When it was last connected is kept
// in every state.
func TestBuildDevices_StateFromTheReachLoop(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home"})
	updatePeerInfoCache(inst, map[string]peerInfoEntry{
		"10.42.1.3": {Name: "nas", Status: "online"},
		"10.42.1.4": {Name: "tv", Status: "online"},
		"10.42.1.5": {Name: "pi", Status: "offline"},
		// The server says offline, but there is a tunnel: the tunnel is now,
		// the server's word may be minutes old.
		"10.42.1.6": {Name: "laptop", Status: "offline"},
	})
	at := time.Unix(1_800_000_000, 0)
	reach := &reachSnapshot{At: at, Lighthouse: reachReached, Devices: map[netip.Addr]deviceReach{
		netip.MustParseAddr("10.42.1.3"): {State: deviceUnreachable, Reason: reasonLost, Tries: 3, LastConnected: at.Add(-time.Hour)},
		netip.MustParseAddr("10.42.1.4"): {State: deviceUnreachable, Reason: reasonNeverConnected, Tries: 1},
		netip.MustParseAddr("10.42.1.5"): {State: deviceUnreachable, Reason: reasonLost, Tries: 2, LastConnected: at.Add(-2 * time.Hour)},
		netip.MustParseAddr("10.42.1.6"): {State: deviceUnreachable, Reason: reasonNeverConnected, Tries: 4},
	}}
	tunnels := []PeerDetail{{VpnAddr: "10.42.1.6", Direct: true}}
	got := map[string]deviceEntry{}
	for _, d := range buildDevices(tunnels, inst, nil, reach) {
		got[d.Name] = d
	}
	for name, want := range map[string]struct {
		state, reason string
		tries         int
		last          int64
	}{
		"nas":    {deviceUnreachable, reasonLost, 3, at.Add(-time.Hour).Unix()},
		"tv":     {deviceUnreachable, reasonNeverConnected, 1, 0},
		"pi":     {deviceOffline, "", 0, at.Add(-2 * time.Hour).Unix()},
		"laptop": {deviceConnected, "", 0, 0},
	} {
		d := got[name]
		if d.State != want.state || d.Reason != want.reason || d.Tries != want.tries || d.LastConnectedAt != want.last {
			t.Errorf("%s: state %q reason %q tries %d last %d; want %q %q %d %d",
				name, d.State, d.Reason, d.Tries, d.LastConnectedAt, want.state, want.reason, want.tries, want.last)
		}
	}
}
