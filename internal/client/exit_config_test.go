package client

import (
	"net/netip"
	"reflect"
	"testing"

	"github.com/slackhq/nebula/config"
	"gopkg.in/yaml.v3"
)

// The public IPv4 space: no excluded address is in it, every other is, and
// the prefixes do not overlap.
func TestPublicIPv4(t *testing.T) {
	pub := publicIPv4()
	in := func(a string) bool {
		ip := netip.MustParseAddr(a)
		for _, p := range pub {
			if p.Contains(ip) {
				return true
			}
		}
		return false
	}
	for _, a := range []string{"1.1.1.1", "8.8.8.8", "9.255.255.255", "11.0.0.0", "100.63.255.255", "100.128.0.0",
		"126.255.255.255", "128.0.0.0", "169.253.0.1", "172.15.255.255", "172.32.0.0", "192.167.1.1", "192.169.0.0",
		"203.0.113.5", "223.255.255.255"} {
		if !in(a) {
			t.Errorf("%s is public, not in %v", a, pub)
		}
	}
	for _, a := range []string{"0.0.0.1", "10.0.0.1", "10.42.0.7", "100.64.0.1", "100.127.255.255", "127.0.0.1",
		"169.254.1.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "224.0.0.1", "239.1.1.1", "255.255.255.255"} {
		if in(a) {
			t.Errorf("%s is not public, but in %v", a, pub)
		}
	}
	for i := range pub {
		for j := i + 1; j < len(pub); j++ {
			if pub[i].Overlaps(pub[j]) {
				t.Errorf("%v overlaps %v", pub[i], pub[j])
			}
		}
	}
	// The fewest prefixes: two neighbours never make one.
	for i := 0; i+1 < len(pub); i++ {
		a, b := pub[i], pub[i+1]
		if a.Bits() == b.Bits() {
			lo, hi := splitPrefix(netip.PrefixFrom(a.Addr(), a.Bits()-1).Masked())
			if lo == a && hi == b {
				t.Errorf("%v and %v make one prefix", a, b)
			}
		}
	}
}

const exitBaseYAML = `pki:
  ca: /x/ca.crt
tun:
  dev: hop-home
firewall:
  outbound:
    - port: any
      proto: any
      host: any
  inbound:
    - port: any
      proto: icmp
      host: any
`

func parseYAMLT(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	cfg, err := parseNebulaYAML([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A user of an exit: the two halves via the exit, in Nebula's table only;
// the mark on Linux; Nebula accepts it.
func TestApplyExitOverlay_User(t *testing.T) {
	cfg := parseYAMLT(t, exitBaseYAML)
	applyExitOverlay(cfg, exitOverlay{Via: netip.MustParseAddr("10.42.1.5"), Mark: 0x6873})
	routes := cfg["tun"].(map[string]interface{})["unsafe_routes"].([]interface{})
	if len(routes) != 2 {
		t.Fatalf("unsafe_routes = %v, want the two halves", routes)
	}
	for i, want := range []string{"0.0.0.0/1", "128.0.0.0/1"} {
		r := routes[i].(map[string]interface{})
		if r["route"] != want || r["via"] != "10.42.1.5" || r["install"] != false {
			t.Errorf("route %d = %v, want %s via 10.42.1.5, not installed", i, r, want)
		}
	}
	if got := cfg["listen"].(map[string]interface{})["so_mark"]; got != 0x6873 {
		t.Errorf("listen.so_mark = %v", got)
	}
	if n := len(cfg["firewall"].(map[string]interface{})["inbound"].([]interface{})); n != 1 {
		t.Errorf("a user's firewall changed: %d inbound rules", n)
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := config.NewC(nil)
	if err := c.LoadString(string(out)); err != nil {
		t.Fatalf("Nebula can't load it: %v", err)
	}
}

// An exit: one rule per public prefix, each with local_cidr, plus DNS on
// its own address; no routes.
func TestApplyExitOverlay_Serve(t *testing.T) {
	cfg := parseYAMLT(t, exitBaseYAML)
	applyExitOverlay(cfg, exitOverlay{Serve: true})
	inbound := cfg["firewall"].(map[string]interface{})["inbound"].([]interface{})
	pub := publicIPv4()
	if len(inbound) != 1+len(pub)+2 {
		t.Fatalf("%d inbound rules, want 1 + %d + 2", len(inbound), len(pub))
	}
	for i, p := range pub {
		r := inbound[1+i].(map[string]interface{})
		if r["local_cidr"] != p.String() || r["proto"] != "any" || !reflect.DeepEqual(r["groups"], []interface{}{"node"}) {
			t.Errorf("rule %d = %v", 1+i, r)
		}
	}
	for i, proto := range []string{"udp", "tcp"} {
		r := inbound[1+len(pub)+i].(map[string]interface{})
		if r["port"] != 53 || r["proto"] != proto || r["local_cidr"] != nil {
			t.Errorf("DNS rule = %v", r)
		}
	}
	if _, ok := cfg["tun"].(map[string]interface{})["unsafe_routes"]; ok {
		t.Error("an exit got routes")
	}
	if _, ok := cfg["listen"]; ok {
		t.Error("an exit got a mark")
	}
}

// Stripping the overlay gives back what nebula.yaml has, also after a
// round trip through YAML (what a loaded text gives).
func TestStripExitOverlay(t *testing.T) {
	plain := parseYAMLT(t, exitBaseYAML)
	cfg := parseYAMLT(t, exitBaseYAML)
	applyExitOverlay(cfg, exitOverlay{Serve: true, Via: netip.MustParseAddr("10.42.1.5"), Mark: 7})
	out, _ := yaml.Marshal(cfg)
	back := parseYAMLT(t, string(out))
	if !sameApartFromOverlays(plain, back) {
		t.Fatalf("not the same apart from the overlay:\n%s", out)
	}
	// Nothing to strip: unchanged.
	if !reflect.DeepEqual(stripExitOverlay(plain), plain) {
		t.Fatal("stripping a config without the overlay changed it")
	}
}

// A gateway and a user of subnets: a rule per subnet with local_cidr, and
// the subnets' routes installed by Nebula; Nebula accepts it.
func TestApplyExitOverlay_Subnets(t *testing.T) {
	cfg := parseYAMLT(t, exitBaseYAML)
	o := exitOverlay{
		Gateway: []netip.Prefix{netip.MustParsePrefix("192.168.77.0/24")},
		Routes: []subnetRoute{
			{Route: netip.MustParsePrefix("10.20.0.0/16"), Via: netip.MustParseAddr("10.42.1.9")},
			{Route: netip.MustParsePrefix("172.20.1.0/24"), Via: netip.MustParseAddr("10.42.1.8")},
		},
	}
	applyExitOverlay(cfg, o)
	inbound := cfg["firewall"].(map[string]interface{})["inbound"].([]interface{})
	if len(inbound) != 2 {
		t.Fatalf("%d inbound rules, want the network's and the subnet's", len(inbound))
	}
	if r := inbound[1].(map[string]interface{}); r["local_cidr"] != "192.168.77.0/24" || r["proto"] != "any" ||
		!reflect.DeepEqual(r["groups"], []interface{}{"node"}) {
		t.Errorf("the subnet's rule = %v", r)
	}
	routes := cfg["tun"].(map[string]interface{})["unsafe_routes"].([]interface{})
	if len(routes) != 2 {
		t.Fatalf("unsafe_routes = %v", routes)
	}
	for i, want := range o.Routes {
		r := routes[i].(map[string]interface{})
		if r["route"] != want.Route.String() || r["via"] != want.Via.String() || r["install"] != true {
			t.Errorf("route %d = %v, want %s via %s, installed", i, r, want.Route, want.Via)
		}
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.NewC(nil).LoadString(string(out)); err != nil {
		t.Fatalf("Nebula can't load it: %v", err)
	}
}

// What the overlay writes, exitOverlayOf reads back the same, after a round
// trip through YAML; a hand-written local_cidr rule is not taken for it.
func TestExitOverlay_RoundTrip(t *testing.T) {
	pub := publicIPv4()
	via, gw := netip.MustParseAddr("10.42.1.5"), netip.MustParseAddr("10.42.1.9")
	routes := []subnetRoute{
		{Route: netip.MustParsePrefix("10.20.0.0/16"), Via: gw},
		{Route: netip.MustParsePrefix("172.20.1.0/24"), Via: gw},
	}
	for name, o := range map[string]exitOverlay{
		"nothing":             {},
		"user":                {Via: via, Mark: 0x4873},
		"exit":                {Serve: true},
		"gateway":             {Gateway: []netip.Prefix{netip.MustParsePrefix("192.168.77.0/24")}},
		"routes":              {Routes: routes},
		"exit and gateway":    {Serve: true, Gateway: []netip.Prefix{netip.MustParsePrefix("192.168.77.0/24")}},
		"a public subnet":     {Gateway: []netip.Prefix{pub[0]}},
		"exit, public subnet": {Serve: true, Gateway: []netip.Prefix{pub[0]}},
		"user and routes":     {Via: via, Mark: 0x4873, Routes: routes},
	} {
		cfg := parseYAMLT(t, exitBaseYAML)
		applyExitOverlay(cfg, o)
		out, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := exitOverlayOf(parseYAMLT(t, string(out))); !got.equal(o) {
			t.Errorf("%s: read back %+v, want %+v", name, got, o)
		}
	}

	hand := parseYAMLT(t, exitBaseYAML+"    - port: 22\n      proto: tcp\n      host: any\n      local_cidr: 192.168.9.0/24\n")
	if got := exitOverlayOf(hand); !got.isZero() {
		t.Errorf("a rule of nebula.yaml read as the overlay's: %+v", got)
	}
}
