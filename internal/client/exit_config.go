package client

import (
	"net/netip"
	"sort"
)

// Exit nodes (docs/wiki/decisions/exit-nodes.md): what the agent puts over
// nebula.yaml when it loads it, as it does for the firewall of a device that
// blocks incoming and for the blocklist (withOverlays). nebula.yaml keeps
// the network's own config; the overlay is rebuilt from the exit state at
// every start and every reload.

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

// exitOverlay is what one network's Nebula gets for exit nodes.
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
}

// exitDNSPort is where an exit answers DNS on its VPN address.
const exitDNSPort = 53

// applyExitOverlay puts o over a parsed nebula.yaml. The firewall rules go
// on whatever firewall cfg has, so a firewall that blocks incoming must be
// in place before (with it, o.Serve is false: the switch wins).
func applyExitOverlay(cfg map[string]interface{}, o exitOverlay) {
	if o.Serve {
		if fw, ok := cfg["firewall"].(map[string]interface{}); ok {
			inbound, _ := fw["inbound"].([]interface{})
			fw["inbound"] = append(inbound, exitInboundRules()...)
		}
	}
	if o.Via.IsValid() {
		tun, _ := cfg["tun"].(map[string]interface{})
		if tun == nil {
			tun = map[string]interface{}{}
			cfg["tun"] = tun
		}
		routes, _ := tun["unsafe_routes"].([]interface{})
		for _, h := range exitHalves {
			routes = append(routes, map[string]interface{}{
				"route":   h.String(),
				"via":     o.Via.String(),
				"install": false,
			})
		}
		tun["unsafe_routes"] = routes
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

// exitInboundRules are the firewall rules of a serving exit: every node of
// the network may send to any public address through it, and ask its DNS
// forwarder (no local_cidr: the exit's own address).
func exitInboundRules() []interface{} {
	var rules []interface{}
	for _, p := range publicIPv4() {
		rules = append(rules, map[string]interface{}{
			"port":       "any",
			"proto":      "any",
			"groups":     []interface{}{"node"},
			"local_cidr": p.String(),
		})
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
// (sameApartFromOverlays leaves the whole section out): the two halves in
// tun.unsafe_routes, and listen.so_mark. It returns a copy; cfg is not
// changed.
func stripExitOverlay(cfg map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	if tun, ok := cfg["tun"].(map[string]interface{}); ok {
		if routes, ok := tun["unsafe_routes"].([]interface{}); ok {
			t := make(map[string]interface{}, len(tun))
			for k, v := range tun {
				t[k] = v
			}
			var kept []interface{}
			for _, r := range routes {
				if !isExitHalf(r) {
					kept = append(kept, r)
				}
			}
			if len(kept) == 0 {
				delete(t, "unsafe_routes")
			} else {
				t["unsafe_routes"] = kept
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
	o.Serve = hasExitRules(cfg)
	if tun, ok := cfg["tun"].(map[string]interface{}); ok {
		routes, _ := tun["unsafe_routes"].([]interface{})
		for _, r := range routes {
			if !isExitHalf(r) {
				continue
			}
			via, _ := r.(map[string]interface{})["via"].(string)
			if a, err := netip.ParseAddr(via); err == nil {
				o.Via = a
				break
			}
		}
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

// hasExitRules reports whether the firewall of cfg has the rules of a
// serving exit: its first rule, to the first public prefix, is enough.
func hasExitRules(cfg map[string]interface{}) bool {
	fw, _ := cfg["firewall"].(map[string]interface{})
	inbound, _ := fw["inbound"].([]interface{})
	first := publicIPv4()[0].String()
	for _, r := range inbound {
		if m, ok := r.(map[string]interface{}); ok && m["local_cidr"] == first {
			return true
		}
	}
	return false
}

// withExitRules is a copy of the firewall section fw with the rules of a
// serving exit added to its inbound rules; fw is not changed.
func withExitRules(fw interface{}) interface{} {
	m, ok := fw.(map[string]interface{})
	if !ok {
		return fw
	}
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	inbound, _ := m["inbound"].([]interface{})
	rules := make([]interface{}, 0, len(inbound)+len(exitInboundRules()))
	rules = append(rules, inbound...)
	out["inbound"] = append(rules, exitInboundRules()...)
	return out
}
