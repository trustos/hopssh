package client

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"
)

// Exit nodes (docs/wiki/decisions/exit-nodes.md) and subnet routes
// (docs/wiki/decisions/subnet-routes.md): what the agent puts over
// nebula.yaml when it loads it, as it does for the firewall of a device that
// blocks incoming and for the blocklist (withOverlays). nebula.yaml keeps
// the network's own config; the overlay is rebuilt from the exit and subnet
// state at every start and every reload. tun.unsafe_routes is the overlay's
// alone: nebula.yaml has none (dropLegacyRoutes).

// exitNotInternet are the IPv4 ranges an exit does not forward to: its own
// machine, its LAN, the carrier's NAT, link-local, multicast and the rest.
// Forwarding into the exit's LAN is subnet routing (roadmap #5), with an
// approval of its own.
var exitNotInternet = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/3"),
}

// exitHalves are the two routes that send a user's internet traffic to the
// exit: together they cover the whole IPv4 space and win over the default
// route without replacing it.
var exitHalves = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/1"),
	netip.MustParsePrefix("128.0.0.0/1"),
}

// publicIPv4 is the IPv4 space without exitNotInternet, as the fewest
// prefixes, in address order.
func publicIPv4() []netip.Prefix {
	var out []netip.Prefix
	var walk func(p netip.Prefix)
	walk = func(p netip.Prefix) {
		for _, x := range exitNotInternet {
			if x.Bits() <= p.Bits() && x.Contains(p.Addr()) {
				return // all of p is excluded
			}
		}
		overlaps := false
		for _, x := range exitNotInternet {
			if p.Overlaps(x) {
				overlaps = true
				break
			}
		}
		if !overlaps {
			out = append(out, p)
			return
		}
		lo, hi := splitPrefix(p)
		walk(lo)
		walk(hi)
	}
	walk(netip.MustParsePrefix("0.0.0.0/0"))
	sort.Slice(out, func(i, j int) bool { return out[i].Addr().Less(out[j].Addr()) })
	return out
}

// splitPrefix gives the two halves of an IPv4 prefix shorter than /32.
func splitPrefix(p netip.Prefix) (netip.Prefix, netip.Prefix) {
	bits := p.Bits() + 1
	lo := netip.PrefixFrom(p.Addr(), bits)
	a := p.Addr().As4()
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= 1 << (32 - bits)
	hi := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), bits)
	return lo, hi
}

// exitOverlay is what one network's Nebula gets for exit nodes and subnet
// routes. Compare with equal.
type exitOverlay struct {
	// Serve: this node forwards for the others (an offered exit that can):
	// its firewall lets the network's nodes reach public addresses through
	// it, and its DNS forwarder.
	Serve bool
	// Via is the VPN address of the exit this node sends its internet
	// traffic to; invalid for none. Nebula gets the two halves in its own
	// route table only (install: false): the agent puts them, or the rules
	// that lead to them, in the system's.
	Via netip.Addr
	// Mark is listen.so_mark (Linux): Nebula's own packets carry it and go
	// around the routes into the tunnel. 0 for none.
	Mark int
	// Gateway: the subnets this node forwards to for the others; its
	// firewall lets the network's nodes reach them. Sorted (sortPrefixes).
	Gateway []netip.Prefix
	// Routes: the other nodes' subnets this node sends through them. Nebula
	// installs them in the system's routes (install: true). By Route.
	Routes []subnetRoute
}

// subnetRoute is a subnet another node of the network forwards to.
type subnetRoute struct {
	Route netip.Prefix
	Via   netip.Addr
}

func (o exitOverlay) equal(p exitOverlay) bool {
	return o.Serve == p.Serve && o.Via == p.Via && o.Mark == p.Mark &&
		slices.Equal(o.Gateway, p.Gateway) && slices.Equal(o.Routes, p.Routes)
}

func (o exitOverlay) isZero() bool { return o.equal(exitOverlay{}) }

// sortPrefixes puts prefixes in address order, the shorter first.
func sortPrefixes(ps []netip.Prefix) {
	slices.SortFunc(ps, comparePrefixes)
}

func comparePrefixes(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

func sortSubnetRoutes(rs []subnetRoute) {
	slices.SortFunc(rs, func(a, b subnetRoute) int {
		if c := comparePrefixes(a.Route, b.Route); c != 0 {
			return c
		}
		return a.Via.Compare(b.Via)
	})
}

// exitDNSPort is where an exit answers DNS on its VPN address.
const exitDNSPort = 53

// applyExitOverlay puts o over a parsed nebula.yaml. The firewall rules go
// on whatever firewall cfg has, so a firewall that blocks incoming must be
// in place before (with it, o.Serve is false and o.Gateway empty: the switch
// wins). tun.unsafe_routes becomes the overlay's.
func applyExitOverlay(cfg map[string]interface{}, o exitOverlay) {
	if rules := overlayRules(o); len(rules) > 0 {
		if fw, ok := cfg["firewall"].(map[string]interface{}); ok {
			inbound, _ := fw["inbound"].([]interface{})
			fw["inbound"] = append(inbound, rules...)
		}
	}
	var routes []interface{}
	if o.Via.IsValid() {
		for _, h := range exitHalves {
			routes = append(routes, map[string]interface{}{
				"route":   h.String(),
				"via":     o.Via.String(),
				"install": false,
			})
		}
	}
	for _, r := range o.Routes {
		routes = append(routes, map[string]interface{}{
			"route":   r.Route.String(),
			"via":     r.Via.String(),
			"install": true,
		})
	}
	tun, _ := cfg["tun"].(map[string]interface{})
	switch {
	case len(routes) > 0:
		if tun == nil {
			tun = map[string]interface{}{}
			cfg["tun"] = tun
		}
		tun["unsafe_routes"] = routes
	case tun != nil:
		delete(tun, "unsafe_routes")
	}
	if o.Mark != 0 {
		listen, _ := cfg["listen"].(map[string]interface{})
		if listen == nil {
			listen = map[string]interface{}{}
			cfg["listen"] = listen
		}
		listen["so_mark"] = o.Mark
	}
}

// overlayRules are the firewall rules o adds: a serving exit's, then one per
// subnet of a gateway.
func overlayRules(o exitOverlay) []interface{} {
	var rules []interface{}
	if o.Serve {
		rules = exitInboundRules()
	}
	for _, p := range o.Gateway {
		rules = append(rules, forwardRule(p))
	}
	return rules
}

// forwardRule lets every node of the network reach p through this node.
func forwardRule(p netip.Prefix) map[string]interface{} {
	return map[string]interface{}{
		"port":       "any",
		"proto":      "any",
		"groups":     []interface{}{"node"},
		"local_cidr": p.String(),
	}
}

// forwardRuleOf is the prefix of r when r is a forwardRule.
func forwardRuleOf(r interface{}) (netip.Prefix, bool) {
	m, ok := r.(map[string]interface{})
	if !ok || len(m) != 4 || m["port"] != "any" || m["proto"] != "any" {
		return netip.Prefix{}, false
	}
	if g, ok := m["groups"].([]interface{}); !ok || len(g) != 1 || g[0] != "node" {
		return netip.Prefix{}, false
	}
	s, _ := m["local_cidr"].(string)
	p, err := netip.ParsePrefix(s)
	return p, err == nil
}

// exitInboundRules are the firewall rules of a serving exit: every node of
// the network may send to any public address through it, and ask its DNS
// forwarder (no local_cidr: the exit's own address).
func exitInboundRules() []interface{} {
	var rules []interface{}
	for _, p := range publicIPv4() {
		rules = append(rules, forwardRule(p))
	}
	for _, proto := range []string{"udp", "tcp"} {
		rules = append(rules, map[string]interface{}{
			"port":   exitDNSPort,
			"proto":  proto,
			"groups": []interface{}{"node"},
		})
	}
	return rules
}

// stripExitOverlay takes out of a parsed config what applyExitOverlay put
// in, but the firewall rules, which go with the firewall section
// (sameApartFromOverlays leaves the whole section out): tun.unsafe_routes,
// and listen.so_mark. It returns a copy; cfg is not changed.
func stripExitOverlay(cfg map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	if tun, ok := cfg["tun"].(map[string]interface{}); ok {
		if _, ok := tun["unsafe_routes"]; ok {
			t := make(map[string]interface{}, len(tun))
			for k, v := range tun {
				if k != "unsafe_routes" {
					t[k] = v
				}
			}
			if len(t) == 0 {
				delete(out, "tun")
			} else {
				out["tun"] = t
			}
		}
	}
	if listen, ok := cfg["listen"].(map[string]interface{}); ok {
		if _, has := listen["so_mark"]; has {
			l := make(map[string]interface{}, len(listen))
			for k, v := range listen {
				if k != "so_mark" {
					l[k] = v
				}
			}
			if len(l) == 0 {
				delete(out, "listen")
			} else {
				out["listen"] = l
			}
		}
	}
	return out
}

// isExitHalf reports whether an entry of tun.unsafe_routes is one of the
// halves the overlay adds: one of exitHalves, not installed by Nebula.
func isExitHalf(r interface{}) bool {
	m, ok := r.(map[string]interface{})
	if !ok {
		return false
	}
	route, _ := m["route"].(string)
	install, _ := m["install"].(bool)
	if _, has := m["install"]; !has || install {
		return false
	}
	for _, h := range exitHalves {
		if route == h.String() {
			return true
		}
	}
	return false
}

// exitOverlayOf reads the overlay a parsed config carries.
func exitOverlayOf(cfg map[string]interface{}) exitOverlay {
	var o exitOverlay
	o.Serve, o.Gateway = overlayRulesOf(cfg)
	if tun, ok := cfg["tun"].(map[string]interface{}); ok {
		routes, _ := tun["unsafe_routes"].([]interface{})
		for _, r := range routes {
			m, _ := r.(map[string]interface{})
			via, err := netip.ParseAddr(fmt.Sprint(m["via"]))
			if err != nil {
				continue
			}
			if isExitHalf(r) {
				if !o.Via.IsValid() {
					o.Via = via
				}
				continue
			}
			if p, err := netip.ParsePrefix(fmt.Sprint(m["route"])); err == nil {
				o.Routes = append(o.Routes, subnetRoute{Route: p, Via: via})
			}
		}
		sortSubnetRoutes(o.Routes)
	}
	if listen, ok := cfg["listen"].(map[string]interface{}); ok {
		switch m := listen["so_mark"].(type) {
		case int:
			o.Mark = m
		case int64:
			o.Mark = int(m)
		case uint64:
			o.Mark = int(m)
		case float64:
			o.Mark = int(m)
		}
	}
	return o
}

// overlayRulesOf reads the firewall rules of the overlay in cfg: whether
// they are a serving exit's (its rule to the first public prefix is
// enough), and the gateway's subnets. Only the overlay's rules have a
// local_cidr; a gateway's subnet may be a public prefix too, so each of the
// exit's prefixes is taken once.
func overlayRulesOf(cfg map[string]interface{}) (serve bool, gateway []netip.Prefix) {
	fw, _ := cfg["firewall"].(map[string]interface{})
	inbound, _ := fw["inbound"].([]interface{})
	count := map[netip.Prefix]int{}
	for _, r := range inbound {
		if p, ok := forwardRuleOf(r); ok {
			count[p]++
		}
	}
	// An exit has the rule of every public prefix; a gateway's subnet may
	// be one of them too.
	public := publicIPv4()
	serve = true
	for _, p := range public {
		if count[p] == 0 {
			serve = false
			break
		}
	}
	if serve {
		for _, p := range public {
			count[p]--
		}
	}
	for p, n := range count {
		if n > 0 {
			gateway = append(gateway, p)
		}
	}
	sortPrefixes(gateway)
	return serve, gateway
}

// withOverlayRules is a copy of the firewall section fw with the overlay
// rules of o added to its inbound rules; fw is not changed.
func withOverlayRules(fw interface{}, o exitOverlay) interface{} {
	m, ok := fw.(map[string]interface{})
	add := overlayRules(o)
	if !ok || len(add) == 0 {
		return fw
	}
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	inbound, _ := m["inbound"].([]interface{})
	rules := make([]interface{}, 0, len(inbound)+len(add))
	rules = append(rules, inbound...)
	out["inbound"] = append(rules, add...)
	return out
}
