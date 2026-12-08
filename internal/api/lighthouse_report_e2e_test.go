//go:build !windows

package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// TestE2E_LighthouseWordWrongTypeStillBeats: a word the server cannot read is
// no word, and the beat is still stored with the peer counts it carries. Up to
// this change a string, a fraction or a number in the lighthouse field failed
// the whole heartbeat with 400: the counts and last-seen were lost, and after
// three minutes the device read as offline.
func TestE2E_LighthouseWordWrongTypeStillBeats(t *testing.T) {
	h := newHousehold(t)
	box := h.owner.Enroll(h.net.ID, "box")
	agent := h.s.Anonymous()
	agent.Token = box.AgentToken
	// One beat per flush: beats that share a flush window coalesce, so only the
	// last would be looked at. Each carries its own peer count, which shows it
	// has been stored.
	for i, lh := range []any{
		M{"state": "unreachable", "for": "x"},
		M{"state": "unreachable", "for": 1.5},
		M{"state": "unreachable", "for": 1e30},
		"unreachable",
		7,
		[]any{"unreachable"},
	} {
		direct := int64(10 + i)
		agent.Want(200, "POST", "/api/heartbeat", M{"nodeId": box.NodeID, "peersDirect": direct, "peersRelayed": 1, "lighthouse": lh}, nil)
		e2etest.Within(t, 20*time.Second, fmt.Sprintf("the beat with lighthouse %v to be stored", lh), func() bool {
			n := h.member.Nodes(h.net.ID)[box.NodeID]
			return n.PeersDirect != nil && *n.PeersDirect == direct && n.PeersRelayed != nil && *n.PeersRelayed == 1
		})
		if n := h.member.Nodes(h.net.ID)[box.NodeID]; n.Status != "online" || n.LighthouseSince != nil {
			t.Errorf("lighthouse %v: a word that is not one was kept: %+v", lh, n)
		}
	}
}

// TestE2E_PhysicalIPInHeartbeatAnswer: the answer to a device's heartbeat says
// where each other device of the network last checked in from (physicalIp),
// which the desktop app's device list sorts by. It is left out when the server
// does not know the address.
func TestE2E_PhysicalIPInHeartbeatAnswer(t *testing.T) {
	h := newHousehold(t)
	box, nas, tv := h.owner.Enroll(h.net.ID, "box"), h.owner.Enroll(h.net.ID, "nas"), h.owner.Enroll(h.net.ID, "tv")
	h.s.Exec(`UPDATE nodes SET agent_real_ip = '203.0.113.9' WHERE id = ?`, nas.NodeID)
	h.s.Exec(`UPDATE nodes SET agent_real_ip = NULL WHERE id = ?`, tv.NodeID)

	c := h.s.Anonymous()
	c.Token = box.AgentToken
	var out struct{ PeerInfo map[string]map[string]any }
	c.Want(200, "POST", "/api/heartbeat", M{"nodeId": box.NodeID}, &out)

	ip := func(cidr string) string { return strings.TrimSuffix(cidr, "/24") }
	if got := out.PeerInfo[ip(nas.NebulaIP)]["physicalIp"]; got != "203.0.113.9" {
		t.Errorf("the nas's physicalIp = %v, want 203.0.113.9: %+v", got, out.PeerInfo[ip(nas.NebulaIP)])
	}
	if _, has := out.PeerInfo[ip(tv.NebulaIP)]["physicalIp"]; has {
		t.Errorf("the tv has no address on the server, yet a physicalIp: %+v", out.PeerInfo[ip(tv.NebulaIP)])
	}
}

// TestE2E_NetworkWithoutItsNodesIsAnError: when the devices of a network cannot
// be read, the network's page is an error. Up to this change the header was
// worked out from no devices, and said that none was online while they were.
// The read is broken here by dropping the nodes table: the same statement
// fails on the same query path any other read error would take.
func TestE2E_NetworkWithoutItsNodesIsAnError(t *testing.T) {
	h := newHousehold(t)
	h.owner.Enroll(h.net.ID, "box")
	h.owner.Want(200, "GET", "/api/networks/"+h.net.ID, nil, nil)

	h.s.Exec(`DROP TABLE nodes`)
	h.owner.Want(500, "GET", "/api/networks/"+h.net.ID, nil, nil)
}
