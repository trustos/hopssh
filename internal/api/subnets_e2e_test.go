//go:build !windows

package api_test

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/slackhq/nebula/cert"

	"github.com/trustos/hopssh/internal/e2etest"
)

// subnetsBeat is the subnets part of a heartbeat answer.
type subnetsBeat struct {
	Subnets *struct {
		Serve  []string
		Routes []struct{ Route, Via, Name string }
	}
	Renew  bool
	Routes any // the field of the first, broken design: never sent again
}

// TestE2E_SubnetRoutes: an admin approves a subnet route for a node
// (docs/wiki/decisions/subnet-routes.md). The node is told to renew, and
// its new cert carries the route, beside 0.0.0.0/0 when it is also an exit;
// only then are the other nodes told to route the range through it.
func TestE2E_SubnetRoutes(t *testing.T) {
	h := newHousehold(t)
	gw, laptop, other := h.owner.Enroll(h.net.ID, "gateway"), h.owner.Enroll(h.net.ID, "laptop"), h.owner.Enroll(h.net.ID, "other")
	as := func(e e2etest.Enrollment) *e2etest.Client { c := h.s.Anonymous(); c.Token = e.AgentToken; return c }
	beat := func(e e2etest.Enrollment, report any) subnetsBeat {
		t.Helper()
		body := M{"nodeId": e.NodeID}
		if report != nil {
			body["exit"] = report
		}
		var out subnetsBeat
		as(e).Want(200, "POST", "/api/heartbeat", body, &out)
		if out.Routes != nil {
			t.Errorf("the answer still has the old routes field: %v", out.Routes)
		}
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
	routes := func(e e2etest.Enrollment, want int, rs ...string) {
		t.Helper()
		h.admin.Want(want, "PUT", h.url("/nodes/%s/routes", e.NodeID), M{"routes": rs}, nil)
	}
	gwIP := strings.TrimSuffix(gw.NebulaIP, "/24")
	mesh := netip.MustParsePrefix(gw.NebulaIP).Masked().String()
	lan := "192.168.77.0/24"

	// No routes: an empty answer, no renewal.
	if b := beat(gw, nil); b.Subnets == nil || len(b.Subnets.Serve) != 0 || len(b.Subnets.Routes) != 0 || b.Renew {
		t.Fatalf("before any route: %+v", b)
	}

	// Only an admin approves, and only a range that is a subnet route.
	h.member.Want(403, "PUT", h.url("/nodes/%s/routes", gw.NodeID), M{"routes": []string{lan}}, nil)
	for _, bad := range [][]string{
		{"0.0.0.0/0"}, {"127.0.0.0/8"}, {"169.254.0.0/16"}, {"224.0.0.0/4"}, {"not-a-cidr"}, {"10.0.0.0"},
		{"fd00::/64"}, {mesh}, {"10.0.0.0/8"}, // IPv6; the network's own range, and one that holds it
		{"192.168.77.0/24", "192.168.0.0/16"}, // overlapping each other
		{lan, "0.0.0.0/0"},                    // one bad range refuses the list
	} {
		routes(gw, 400, bad...)
	}
	many := make([]string, 33)
	for i := range many {
		many[i] = netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 16, byte(i), 0}), 24).String()
	}
	routes(gw, 400, many...)
	// The lighthouse is no node of the list, and cannot be a gateway.
	h.admin.Want(404, "PUT", h.url("/nodes/lighthouse-%s/routes", h.net.ID), M{"routes": []string{lan}}, nil)

	// Approved, written canonical: pending until the gateway has renewed.
	var put struct {
		Routes, Pending []string
	}
	h.admin.Want(200, "PUT", h.url("/nodes/%s/routes", gw.NodeID), M{"routes": []string{"192.168.77.9/24", lan}}, &put)
	if !slices.Equal(put.Routes, []string{lan}) || !slices.Equal(put.Pending, []string{lan}) {
		t.Fatalf("approved: %+v, want %s, pending", put, lan)
	}
	if s := h.member.Nodes(h.net.ID)[gw.NodeID].Subnets; s == nil || !slices.Equal(s.Routes, []string{lan}) || !slices.Equal(s.Pending, []string{lan}) {
		t.Errorf("the node list shows %+v, want %s pending", s, lan)
	}
	// One gateway per range: another node may not route an overlapping one.
	routes(other, 409, "192.168.77.128/25")

	// The others are not told before the gateway's cert carries the route.
	if b := beat(laptop, nil); b.Subnets == nil || len(b.Subnets.Routes) != 0 {
		t.Errorf("a route the gateway's cert does not carry was sent: %+v", b.Subnets)
	}
	b := beat(gw, nil)
	if !b.Renew || b.Subnets == nil || len(b.Subnets.Serve) != 0 {
		t.Fatalf("route approved, cert not renewed: %+v, want renew and nothing to serve yet", b)
	}
	if u := renew(gw); !slices.Equal(u, []netip.Prefix{netip.MustParsePrefix(lan)}) {
		t.Fatalf("the gateway's renewed cert carries %v, want %s", u, lan)
	}
	b = beat(gw, M{"serving": false, "subnets": M{"serving": true}})
	if b.Renew || b.Subnets == nil || !slices.Equal(b.Subnets.Serve, []string{lan}) {
		t.Fatalf("renewed gateway: %+v, want no renew and %s to serve", b, lan)
	}
	b = beat(laptop, nil)
	if b.Subnets == nil || len(b.Subnets.Routes) != 1 {
		t.Fatalf("the laptop is not told of the route: %+v", b.Subnets)
	}
	if r := b.Subnets.Routes[0]; r.Route != lan || r.Via != gwIP || r.Name != "gateway" {
		t.Errorf("the laptop's route: %+v, want %s via %s (gateway)", r, lan, gwIP)
	}
	if s := h.member.Nodes(h.net.ID)[gw.NodeID].Subnets; s == nil || len(s.Pending) != 0 || !s.Serving {
		t.Errorf("the node list shows %+v, want serving, nothing pending", s)
	}
	// A gateway that says why it does not forward: the dashboard shows why.
	beat(gw, M{"serving": false, "subnets": M{"serving": false, "reason": "userspace"}})
	if s := h.member.Nodes(h.net.ID)[gw.NodeID].Subnets; s == nil || s.Serving || s.Reason != "userspace" {
		t.Errorf("the node list shows %+v, want not serving, userspace", s)
	}

	// The gateway offered as an exit too: one cert carries both.
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node", gw.NodeID), M{"offer": true}, nil)
	if b := beat(gw, nil); !b.Renew {
		t.Errorf("offered as an exit: no renewal asked")
	}
	both := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix(lan)}
	if u := renew(gw); !slices.Equal(u, both) {
		t.Fatalf("the cert of a gateway that is also an exit carries %v, want %v", u, both)
	}
	if b := beat(laptop, nil); b.Subnets == nil || len(b.Subnets.Routes) != 1 {
		t.Errorf("the route was lost when the gateway became an exit: %+v", b.Subnets)
	}
	h.admin.Want(200, "PUT", h.url("/nodes/%s/exit-node", gw.NodeID), M{"offer": false}, nil)
	renew(gw)

	// Routes removed: the others are told at once, the gateway renews.
	routes(gw, 200)
	if b := beat(laptop, nil); b.Subnets == nil || len(b.Subnets.Routes) != 0 {
		t.Errorf("routes removed, the laptop still has %+v", b.Subnets.Routes)
	}
	if b := beat(gw, nil); !b.Renew || len(b.Subnets.Serve) != 0 {
		t.Errorf("routes removed: %+v, want renew and nothing to serve", b)
	}
	if u := renew(gw); len(u) != 0 {
		t.Errorf("the cert still carries %v", u)
	}
	if s := h.member.Nodes(h.net.ID)[gw.NodeID].Subnets; s != nil {
		t.Errorf("the node list still shows routes: %+v", s)
	}
	// Now another node may route the range.
	routes(other, 200, "192.168.77.128/25")
}
