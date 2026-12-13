package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/trustos/hopssh/internal/db"
)

// Subnet routes (docs/wiki/decisions/subnet-routes.md): what a cert
// carries, what each node is told, what an admin may approve.

func TestCertUnsafe(t *testing.T) {
	for _, tc := range []struct {
		e    *db.Exit
		want string
	}{
		{nil, ""},
		{&db.Exit{}, ""},
		{&db.Exit{Offer: true}, "0.0.0.0/0"},
		{&db.Exit{Routes: []string{"192.168.1.0/24", "10.1.0.0/16"}}, "10.1.0.0/16,192.168.1.0/24"},
		{&db.Exit{Offer: true, Routes: []string{"192.168.1.0/24"}}, "0.0.0.0/0,192.168.1.0/24"},
		{&db.Exit{Routes: []string{"10.1.0.0/16", "10.1.0.0/24", "10.1.0.0/16", "junk"}}, "10.1.0.0/16,10.1.0.0/24"},
	} {
		if got := unsafeString(certUnsafe(tc.e)); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.e, got, tc.want)
		}
	}
	// An exit's cert from before subnet routes ("0.0.0.0/0") is still
	// what it should carry: no exit renews because of the upgrade.
	if got := unsafeString(certUnsafe(&db.Exit{Offer: true})); got != unsafeString(exitUnsafeNetworks) {
		t.Errorf("an exit's cert: %q", got)
	}
}

func TestCertCovers(t *testing.T) {
	for _, tc := range []struct {
		recorded, n string
		want        bool
	}{
		{"", "0.0.0.0/0", false},
		{"0.0.0.0/0", "0.0.0.0/0", true},
		{"0.0.0.0/0,192.168.1.0/24", "192.168.1.0/24", true},
		{"0.0.0.0/0,192.168.1.0/24", "0.0.0.0/0", true},
		{"192.168.1.0/24", "192.168.1.0/25", false}, // a string, not a containment
	} {
		if got := certCovers(tc.recorded, tc.n); got != tc.want {
			t.Errorf("%q covers %q: %v, want %v", tc.recorded, tc.n, got, tc.want)
		}
	}
}

// subnetNetwork: gw routes two ranges and its cert carries one; old
// carries its route; laptop routes nothing.
func subnetNetwork() (map[string]*db.Node, map[string]*db.Exit) {
	nodes := map[string]*db.Node{
		"gw":     {ID: "gw", Hostname: "gateway", NebulaIP: "10.42.1.2/24"},
		"old":    {ID: "old", Hostname: "old-box", NebulaIP: "10.42.1.3/24"},
		"laptop": {ID: "laptop", Hostname: "laptop", NebulaIP: "10.42.1.4/24"},
	}
	exits := map[string]*db.Exit{
		"gw":     {NodeID: "gw", Routes: []string{"192.168.1.0/24", "192.168.2.0/24"}, CertUnsafe: "192.168.1.0/24"},
		"old":    {NodeID: "old", Routes: []string{"172.16.0.0/16"}, CertUnsafe: "172.16.0.0/16"},
		"laptop": {NodeID: "laptop"},
		"gone":   {NodeID: "gone", Routes: []string{"10.9.0.0/16"}, CertUnsafe: "10.9.0.0/16"}, // no node
	}
	return nodes, exits
}

func TestSubnetsFor(t *testing.T) {
	nodes, exits := subnetNetwork()
	got := subnetsFor(nodes["laptop"], nodes, exits)
	want := subnetsAnswer{Serve: []string{}, Routes: []subnetRoute{
		{Route: "172.16.0.0/16", Via: "10.42.1.3", Name: "old-box"},
		{Route: "192.168.1.0/24", Via: "10.42.1.2", Name: "gateway"}, // not 192.168.2.0/24: the cert does not carry it yet
	}}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("laptop: %s, want %s", g, w)
	}
	got = subnetsFor(nodes["gw"], nodes, exits)
	if !slices.Equal(got.Serve, []string{"192.168.1.0/24"}) || len(got.Routes) != 1 {
		t.Errorf("gateway: %+v, want to serve 192.168.1.0/24 and route 172.16.0.0/16", got)
	}
	// Empty lists, never null: null would read as "keep what you have".
	if b, _ := json.Marshal(subnetsFor(nodes["laptop"], nodes, map[string]*db.Exit{})); string(b) != `{"serve":[],"routes":[]}` {
		t.Errorf("no routes: %s", b)
	}
}

func TestNodeSubnets(t *testing.T) {
	_, exits := subnetNetwork()
	if got := nodeSubnets(exits["laptop"]); got != nil {
		t.Errorf("no routes: %+v, want nil", got)
	}
	exits["gw"].Report = `{"serving":false,"subnets":{"serving":true}}`
	got := nodeSubnets(exits["gw"])
	if got == nil || !slices.Equal(got.Pending, []string{"192.168.2.0/24"}) || !got.Serving {
		t.Errorf("gateway: %+v, want 192.168.2.0/24 pending, serving", got)
	}
}

func TestParseExitReport_Subnets(t *testing.T) {
	for raw, want := range map[string]subnetsReport{
		`{"subnets":{"serving":true,"reason":"userspace"}}`: {Serving: true},
		`{"subnets":{"serving":false,"reason":"windows"}}`:  {Reason: "windows"},
		`{"subnets":{"serving":false,"reason":"<b>"}}`:      {Reason: "other"},
	} {
		got := parseExitReport(json.RawMessage(raw))
		if got == nil || got.Subnets == nil || *got.Subnets != want {
			t.Errorf("%s: %+v, want %+v", raw, got, want)
		}
	}
}

func TestCleanRoutes(t *testing.T) {
	nodes, exits := subnetNetwork()
	laptop := nodes["laptop"]
	for _, tc := range []struct {
		raw    []string
		want   []string
		status int
	}{
		{nil, []string{}, 0},
		{[]string{" 192.168.9.7/24 ", "192.168.9.0/24", "", "10.20.0.0/16"}, []string{"10.20.0.0/16", "192.168.9.0/24"}, 0},
		{[]string{"192.168.1.128/25"}, nil, http.StatusConflict}, // gw routes 192.168.1.0/24
		{[]string{"192.168.0.0/16"}, nil, http.StatusConflict},   // holds gw's ranges
		{[]string{"10.42.0.0/16"}, nil, http.StatusBadRequest},   // holds the mesh
		{[]string{"10.42.1.0/26"}, nil, http.StatusBadRequest},   // inside the mesh
		{[]string{"0.0.0.0/0"}, nil, http.StatusBadRequest},
		{[]string{"::/0"}, nil, http.StatusBadRequest},
		{[]string{"192.168.9.0/24", "192.168.9.0/25"}, nil, http.StatusBadRequest},
	} {
		got, why, status := cleanRoutes(tc.raw, laptop, nodes, exits)
		if status != tc.status || (status == 0 && !slices.Equal(got, tc.want)) {
			t.Errorf("%q: %v %q %d, want %v %d", tc.raw, got, why, status, tc.want, tc.status)
		}
	}
	// A node may change its own routes, overlapping what it had.
	if _, why, _ := cleanRoutes([]string{"192.168.0.0/16"}, nodes["gw"], nodes, exits); why != "" {
		t.Errorf("gateway widens its own range: %s", why)
	}
}
