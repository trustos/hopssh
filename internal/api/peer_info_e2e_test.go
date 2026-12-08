//go:build !windows

package api_test

import (
	"strings"
	"testing"
	"time"
)

// TestE2E_PeerInfoRoster: the heartbeat's answer describes every device of
// the network, the offline ones too, with what the desktop app shows and
// sorts its list by: status, last seen, when it joined, OS, architecture and
// agent version. Up to v0.11.35 a device silent for 10 minutes was left out,
// so the app could list only devices it had a tunnel to, and knew nothing
// to sort them by but a name.
func TestE2E_PeerInfoRoster(t *testing.T) {
	h := newHousehold(t)
	box, nas, tv := h.owner.Enroll(h.net.ID, "box"), h.owner.Enroll(h.net.ID, "nas"), h.owner.Enroll(h.net.ID, "tv")
	now := time.Now().Unix()
	lastSeen := now - 3*3600
	h.s.Exec(`UPDATE nodes SET status = 'online', last_seen_at = ?, os = 'linux', arch = 'arm64', agent_version = 'v0.11.36' WHERE id = ?`, now, nas.NodeID)
	h.s.Exec(`UPDATE nodes SET status = 'online', last_seen_at = ?, os = 'windows', arch = 'amd64', agent_version = 'v0.11.30' WHERE id = ?`, lastSeen, tv.NodeID)
	h.s.Exec(`UPDATE nodes SET created_at = 1700000100 WHERE id = ?`, nas.NodeID)
	h.s.Exec(`UPDATE nodes SET created_at = 1700000200 WHERE id = ?`, tv.NodeID)

	type entry struct {
		Name, OS, Arch, Version, NodeID, Status string
		LastSeenAt, CreatedAt                   int64
	}
	c := h.s.Anonymous()
	c.Token = box.AgentToken
	var out struct {
		PeerInfo map[string]entry
		Peers    []string // the devices to open tunnels to
	}
	c.Want(200, "POST", "/api/heartbeat", M{"nodeId": box.NodeID}, &out)

	ip := func(cidr string) string { return strings.TrimSuffix(cidr, "/24") }
	if _, ok := out.PeerInfo[ip(box.NebulaIP)]; ok {
		t.Errorf("the device that asked is in its own list")
	}
	want := map[string]entry{
		ip(nas.NebulaIP): {Name: "nas", OS: "linux", Arch: "arm64", Version: "v0.11.36", NodeID: nas.NodeID, Status: "online", LastSeenAt: now, CreatedAt: 1700000100},
		// Its row still says online; it has been silent for 3 hours.
		ip(tv.NebulaIP): {Name: "tv", OS: "windows", Arch: "amd64", Version: "v0.11.30", NodeID: tv.NodeID, Status: "offline", LastSeenAt: lastSeen, CreatedAt: 1700000200},
	}
	for addr, w := range want {
		got, ok := out.PeerInfo[addr]
		if !ok {
			t.Errorf("%s (%s) is not in the answer", w.Name, addr)
			continue
		}
		if got != w {
			t.Errorf("%s:\n got %+v\nwant %+v", w.Name, got, w)
		}
	}
	if len(out.PeerInfo) != len(want) {
		t.Errorf("answer has %d devices, want %d: %+v", len(out.PeerInfo), len(want), out.PeerInfo)
	}
	if strings.Join(out.Peers, " ") != ip(nas.NebulaIP) {
		t.Errorf("devices to open tunnels to = %v, want only the nas: the tv has been silent for 3 hours", out.Peers)
	}
}
