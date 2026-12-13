//go:build !windows

package api_test

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/slackhq/nebula/cert"

	"github.com/trustos/hopssh/internal/e2etest"
)

// exitBeat is the exit part of a heartbeat answer.
type exitBeat struct {
	Exit *struct {
		Offer bool
		Use   *struct {
			Via   string
			SetAt int64
			State string
			VpnIP string
			Name  string
		}
	}
	Renew    bool
	PeerInfo map[string]struct {
		NodeID string
		Exit   string
	}
}

// TestE2E_ExitNodes: an admin offers a node as an exit node and chooses it
// for another (docs/wiki/decisions/exit-nodes.md). The exit is told to
// renew, and its new cert carries 0.0.0.0/0; once it reports that it
// forwards, the other node is told to send its traffic to it. A choice made
// on the device wins when it is later, but a device clock ahead of the
// server's counts as the server's now.
func TestE2E_ExitNodes(t *testing.T) {
	h := newHousehold(t)
	exit, laptop, plain := h.owner.Enroll(h.net.ID, "exit-box"), h.owner.Enroll(h.net.ID, "laptop"), h.owner.Enroll(h.net.ID, "plain")
	as := func(e e2etest.Enrollment) *e2etest.Client { c := h.s.Anonymous(); c.Token = e.AgentToken; return c }
	beat := func(e e2etest.Enrollment, report any) exitBeat {
		t.Helper()
		body := M{"nodeId": e.NodeID}
		if report != nil {
			body["exit"] = report
		}
		var out exitBeat
		as(e).Want(200, "POST", "/api/heartbeat", body, &out)
		return out
	}
	renew := func(e e2etest.Enrollment) []netip.Prefix {
		t.Helper()
		var out struct{ NodeCert string }
		as(e).Want(200, "POST", "/api/renew", M{"nodeId": e.NodeID}, &out)
		c, _, err := cert.UnmarshalCertificateFromPEM([]byte(out.NodeCert))
		if err != nil {
			t.Fatal(err)
		}
		return c.UnsafeNetworks()
	}
	exitIP := strings.TrimSuffix(exit.NebulaIP, "/24")
	whole := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}

	// Nothing offered: the answer says so, and asks for no renewal.
	if b := beat(exit, nil); b.Exit == nil || b.Exit.Offer || b.Exit.Use != nil || b.Renew {
		t.Fatalf("before any offer: %+v", b)
	}
	if u := renew(laptop); len(u) != 0 {
		t.Errorf("a node that is no exit got unsafe networks %v", u)
	}

	// Only an exit may be chosen, and only by an admin.
	h.admin.Want(400, "PUT", h.url("/nodes/%s/exit-node-use", laptop.NodeID), M{"via": exit.NodeID}, nil)
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node", exit.NodeID), M{"offer": true}, nil)
	h.member.Want(403, "PUT", h.url("/nodes/%s/exit-node-use", laptop.NodeID), M{"via": exit.NodeID}, nil)
	h.admin.Want(400, "PUT", h.url("/nodes/%s/exit-node-use", laptop.NodeID), M{"via": laptop.NodeID}, nil)
	h.admin.Want(400, "PUT", h.url("/nodes/%s/exit-node-use", exit.NodeID), M{"via": exit.NodeID}, nil)
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node-use", laptop.NodeID), M{"via": exit.NodeID}, nil)
	// A node that uses an exit is not offered as one: no chains.
	h.admin.Want(409, "PUT", h.url("/nodes/%s/exit-node", laptop.NodeID), M{"offer": true}, nil)

	// The exit's cert does not carry the internet yet: renew.
	b := beat(exit, M{"serving": false, "reason": "failed"})
	if b.Exit == nil || !b.Exit.Offer || !b.Renew {
		t.Fatalf("offered, cert not renewed: %+v, want offer and renew", b)
	}
	if b := beat(laptop, nil); b.Exit == nil || b.Exit.Use == nil || b.Exit.Use.Via != exit.NodeID || b.Exit.Use.State != "offline" || b.Exit.Use.VpnIP != "" {
		t.Errorf("exit not forwarding yet: %+v, want state offline and no address", b.Exit)
	}
	if u := renew(exit); !slices.Equal(u, whole) {
		t.Fatalf("the exit's renewed cert carries %v, want %v", u, whole)
	}
	if b := beat(exit, M{"serving": true}); b.Renew {
		t.Errorf("renewed exit is asked to renew again")
	}

	// Once the exit is online and forwards, the laptop sends to it.
	var lb exitBeat
	e2etest.Within(t, 20*time.Second, "the laptop is told its exit is ready", func() bool {
		beat(exit, M{"serving": true})
		lb = beat(laptop, nil)
		return lb.Exit != nil && lb.Exit.Use != nil && lb.Exit.Use.State == "ready"
	})
	if u := lb.Exit.Use; u.Via != exit.NodeID || u.VpnIP != exitIP || u.Name != "exit-box" {
		t.Errorf("ready: %+v, want via %s at %s", u, exit.NodeID, exitIP)
	}
	if p := lb.PeerInfo[exitIP]; p.Exit != "ready" {
		t.Errorf("the laptop's peer list shows the exit as %q, want ready", p.Exit)
	}
	if p := lb.PeerInfo[strings.TrimSuffix(plain.NebulaIP, "/24")]; p.Exit != "" {
		t.Errorf("a node that is no exit is listed as one: %q", p.Exit)
	}
	nodes := h.member.Nodes(h.net.ID)
	if e := nodes[exit.NodeID].Exit; e == nil || !e.Offer || !e.Ready {
		t.Errorf("the node list shows the exit as %+v", e)
	}
	if e := nodes[laptop.NodeID].Exit; e == nil || e.Via != exit.NodeID || e.State != "ready" {
		t.Errorf("the node list shows the laptop's exit as %+v", e)
	}

	// The device turns it off, with a clock an hour ahead: applied, at the
	// server's now, so the dashboard's next choice still wins.
	ahead := time.Now().Add(time.Hour).UnixMilli()
	b = beat(laptop, M{"use": M{"via": "", "setAt": ahead}})
	if b.Exit.Use == nil || b.Exit.Use.Via != "" || b.Exit.Use.State != "none" || b.Exit.Use.SetAt >= ahead {
		t.Fatalf("device turned it off: %+v, want via \"\", state none, setAt not in the future", b.Exit.Use)
	}
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node-use", laptop.NodeID), M{"via": exit.NodeID}, nil)
	// A device's choice older than the stored one is ignored.
	b = beat(laptop, M{"use": M{"via": "", "setAt": 1}})
	if b.Exit.Use == nil || b.Exit.Use.Via != exit.NodeID {
		t.Fatalf("an older device choice won: %+v", b.Exit.Use)
	}
	// A device may not choose a node that is no exit.
	b = beat(laptop, M{"use": M{"via": plain.NodeID, "setAt": time.Now().UnixMilli()}})
	if b.Exit.Use == nil || b.Exit.Use.Via != exit.NodeID {
		t.Fatalf("device chose a node that is no exit: %+v", b.Exit.Use)
	}

	// The offer withdrawn: the laptop's exit is gone, and the exit renews
	// to a cert without the internet.
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node", exit.NodeID), M{"offer": false}, nil)
	if b := beat(laptop, nil); b.Exit.Use == nil || b.Exit.Use.State != "gone" {
		t.Errorf("offer withdrawn: %+v, want gone", b.Exit.Use)
	}
	if b := beat(exit, nil); b.Exit.Offer || !b.Renew {
		t.Errorf("offer withdrawn: %+v, want no offer and renew", b)
	}
	if u := renew(exit); len(u) != 0 {
		t.Errorf("the withdrawn exit's cert still carries %v", u)
	}

	// An exit that is deleted is gone too.
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node", plain.NodeID), M{"offer": true}, nil)
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node-use", laptop.NodeID), M{"via": plain.NodeID}, nil)
	h.owner.Want(204, "DELETE", h.url("/nodes/%s", plain.NodeID), nil, nil)
	if b := beat(laptop, nil); b.Exit.Use == nil || b.Exit.Use.State != "gone" {
		t.Errorf("exit deleted: %+v, want gone", b.Exit.Use)
	}
}
