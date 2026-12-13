package client

import (
	"fmt"
	"net/netip"
	"strings"
)

// The commands exit nodes run, as pure builders so that every system's are
// tested everywhere; exit_linux.go and exit_darwin.go run them.

// Linux, a node that uses an exit: Nebula's own packets carry exitMark
// (listen.so_mark) and the agent's to the control plane too
// (exit_bypass.go). Every other packet that the main table would send by its
// default route goes to table exitTable, whose default route is the
// network's interface; while that interface is gone (a restart, a crash),
// the unreachable route below it is all the table has, and nothing leaks.
// The main table still routes the LAN and the mesh itself.
const (
	exitMark         = 0x4873
	exitTable        = 4873
	exitPrioSuppress = 4870 // table main, without its default route
	exitPrioTable    = 4871 // the rest, unless marked: table exitTable
)

// linuxUseRoutes are the routes of exitTable while the exit is used through
// the network's interface dev; while it is not ready (gone, or its address
// not known yet) the table has only its unreachable routes.
func linuxUseRoutes(dev string, ready bool) [][]string {
	t := fmt.Sprint(exitTable)
	cmds := [][]string{
		{"ip", "-4", "route", "replace", "unreachable", "default", "metric", "4294967295", "table", t},
		// IPv6 does not go through an exit (decision 6), nor anywhere else.
		{"ip", "-6", "route", "replace", "unreachable", "default", "metric", "4294967295", "table", t},
	}
	if ready {
		return append(cmds, []string{"ip", "-4", "route", "replace", "default", "dev", dev, "table", t})
	}
	return append(cmds, []string{"ip", "-4", "route", "del", "default", "dev", dev, "table", t})
}

// linuxUseRules are the policy rules of a node that uses an exit, for one
// family ("-4" or "-6"), that `ip <family> rule show` does not list yet.
func linuxUseRules(family, shown string) [][]string {
	var cmds [][]string
	if !ruleShown(shown, exitPrioSuppress) {
		cmds = append(cmds, []string{"ip", family, "rule", "add", "priority", fmt.Sprint(exitPrioSuppress),
			"table", "main", "suppress_prefixlength", "0"})
	}
	if !ruleShown(shown, exitPrioTable) {
		cmds = append(cmds, []string{"ip", family, "rule", "add", "priority", fmt.Sprint(exitPrioTable),
			"not", "fwmark", fmt.Sprintf("0x%x", exitMark), "table", fmt.Sprint(exitTable)})
	}
	return cmds
}

// ruleShown reports whether `ip rule show` output lists a rule of priority
// prio.
func ruleShown(shown string, prio int) bool {
	p := fmt.Sprintf("%d:", prio)
	for _, line := range strings.Split(shown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), p) {
			return true
		}
	}
	return false
}

// linuxUseDown takes a user's state down: the rules first, so that nothing
// goes to the table while it empties. A flush leaves an IPv6 unreachable
// route behind, so the unreachable routes go by name.
func linuxUseDown() [][]string {
	var cmds [][]string
	t := fmt.Sprint(exitTable)
	for _, fam := range []string{"-4", "-6"} {
		for _, prio := range []int{exitPrioTable, exitPrioSuppress} {
			cmds = append(cmds, []string{"ip", fam, "rule", "del", "priority", fmt.Sprint(prio)})
		}
	}
	for _, fam := range []string{"-4", "-6"} {
		cmds = append(cmds,
			[]string{"ip", fam, "route", "flush", "table", t},
			[]string{"ip", fam, "route", "del", "unreachable", "default", "metric", "4294967295", "table", t})
	}
	return cmds
}

// linuxUseDNS points the system's resolver at the exit for every name,
// through the network's interface (decision 4); the mesh's own names go to
// the exit too, which asks the lighthouse.
func linuxUseDNS(dev string, via netip.Addr, meshDomain string) [][]string {
	domains := []string{"domain", dev, "~."}
	if meshDomain != "" {
		domains = append(domains, "~"+meshDomain)
	}
	return [][]string{
		{"resolvectl", "dns", dev, via.String()},
		append([]string{"resolvectl"}, domains...),
		{"resolvectl", "default-route", dev, "yes"},
	}
}

// Linux, an exit: shared chains, one rule set per network.
const (
	exitNATChain = "HOPSSH-NAT"
	exitFwdChain = "HOPSSH-FWD"
)

// linuxServeRules are the iptables rules of an exit for the network on dev
// with VPN network net: masquerade what leaves by another interface, and
// forward it there and back. Each is an iptables argument list without the
// action ("-A"/"-C"/"-D" go before it).
func linuxServeRules(dev string, net netip.Prefix) [][]string {
	n := net.Masked().String()
	return [][]string{
		{"-t", "nat", exitNATChain, "-s", n, "!", "-o", dev, "-j", "MASQUERADE"},
		{"-t", "filter", exitFwdChain, "-i", dev, "!", "-o", dev, "-s", n, "-j", "ACCEPT"},
		{"-t", "filter", exitFwdChain, "-o", dev, "-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT"},
	}
}

// iptablesCmd puts action (-A, -C, -D, -I) in rule after its table.
func iptablesCmd(action string, rule []string) []string {
	out := []string{"iptables", rule[0], rule[1], action}
	return append(out, rule[2:]...)
}

// linuxServeJumps: the chains, and the jumps to them from the system's.
// -N fails when the chain exists, -C when the jump does not.
var linuxServeJumps = []struct{ table, chain, from, insert string }{
	{"nat", exitNATChain, "POSTROUTING", "-A"},
	{"filter", exitFwdChain, "FORWARD", "-I"},
}

// macOS, a node that uses an exit: reject routes for the internet's two
// halves, and, while the exit is ready, its four quarters through the
// network's utun. The quarters win (they are longer), and they go with the
// utun when it goes; the halves stay until the exit is left, so a restart
// or a crash leaks nothing. Nebula's own sockets are bound to the physical
// interface (IP_BOUND_IF), and the agent's to the control plane too
// (exit_bypass.go): they route as if neither were there.
var (
	darwinRejectV4 = []string{"0.0.0.0/1", "128.0.0.0/1"}
	darwinRejectV6 = []string{"::/1", "8000::/1"}
	darwinQuarters = []string{"0.0.0.0/2", "64.0.0.0/2", "128.0.0.0/2", "192.0.0.0/2"}
)

func darwinRejectAdd() [][]string {
	var cmds [][]string
	for _, p := range darwinRejectV4 {
		cmds = append(cmds, []string{"route", "-n", "add", "-net", p, "127.0.0.1", "-reject"})
	}
	for _, p := range darwinRejectV6 {
		cmds = append(cmds, []string{"route", "-n", "add", "-inet6", "-net", p, "::1", "-reject"})
	}
	return cmds
}

func darwinRejectDel() [][]string {
	var cmds [][]string
	for _, p := range darwinRejectV4 {
		cmds = append(cmds, []string{"route", "-n", "delete", "-net", p})
	}
	for _, p := range darwinRejectV6 {
		cmds = append(cmds, []string{"route", "-n", "delete", "-inet6", "-net", p})
	}
	return cmds
}

func darwinQuartersAdd(dev string) [][]string {
	var cmds [][]string
	for _, p := range darwinQuarters {
		cmds = append(cmds, []string{"route", "-n", "add", "-net", p, "-interface", dev})
	}
	return cmds
}

func darwinQuartersDel() [][]string {
	var cmds [][]string
	for _, p := range darwinQuarters {
		cmds = append(cmds, []string{"route", "-n", "delete", "-net", p})
	}
	return cmds
}

// macOS, an exit: NAT in a pf anchor of its own, under com.apple's, which
// the system's pf.conf evaluates.
const darwinPFAnchor = "com.apple/hopssh-exit"

// serveNAT is what a node that forwards for the others rewrites to its own
// address: what comes from the network's range VPN and leaves for the
// internet by Phys ("" when it is no exit), or for a subnet it is the
// gateway of by that subnet's interface (macOS; Linux masquerades whatever
// leaves by another interface than the network's).
type serveNAT struct {
	VPN     netip.Prefix
	Phys    string
	Subnets []subnetNAT
}

type subnetNAT struct {
	Route netip.Prefix
	Ifc   string
}

// darwinNATRules is the anchor's text for the networks served.
func darwinNATRules(nats []serveNAT) string {
	var b strings.Builder
	for _, n := range nats {
		m := n.VPN.Masked().String()
		if n.Phys != "" {
			fmt.Fprintf(&b, "nat on %s inet from %s to ! %s -> (%s)\n", n.Phys, m, m, n.Phys)
		}
		for _, s := range n.Subnets {
			fmt.Fprintf(&b, "nat on %s inet from %s to %s -> (%s)\n", s.Ifc, m, s.Route.Masked(), s.Ifc)
		}
	}
	return b.String()
}

// subnetNATFor builds the per-subnet NAT entries for a gateway: each subnet's
// interface, found by resolve. A subnet whose interface cannot be found goes
// into skipped, not into the entries, so one range with no route does not take
// the rest of the forwarding — or the node's exit — down with it.
func subnetNATFor(subnets []netip.Prefix, resolve func(string) (string, error)) (nats []subnetNAT, skipped []netip.Prefix) {
	for _, s := range subnets {
		ifc, err := resolve(s.Addr().String())
		if err != nil {
			skipped = append(skipped, s)
			continue
		}
		nats = append(nats, subnetNAT{Route: s, Ifc: ifc})
	}
	return nats, skipped
}

// parsePFToken reads the token `pfctl -E` prints ("Token : 1234").
func parsePFToken(out string) string {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(k) == "Token" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// parseNetworkServices reads `networksetup -listallnetworkservices`: the
// services, without the note on its first line and the disabled ones
// (marked with an asterisk).
func parseNetworkServices(out string) []string {
	var svcs []string
	for i, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 && strings.Contains(line, "asterisk") || line == "" || strings.HasPrefix(line, "*") {
			continue
		}
		svcs = append(svcs, line)
	}
	return svcs
}

// parseDNSServers reads `networksetup -getdnsservers`: the servers set by
// hand, or "Empty" when there are none (the ones from DHCP are not listed),
// which is also what -setdnsservers takes to clear them.
func parseDNSServers(out string) []string {
	var servers []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if _, err := netip.ParseAddr(line); err == nil {
			servers = append(servers, line)
		}
	}
	if len(servers) == 0 {
		return []string{"Empty"}
	}
	return servers
}
