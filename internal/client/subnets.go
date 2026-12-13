package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Subnet routes (docs/wiki/decisions/subnet-routes.md): the subnets an
// admin approved, as the heartbeat brings them. A gateway forwards to its
// own (exitPlan.Gateway); every other node of the network sends what it has
// for them through the gateway (exitPlan.Routes). Both go in the overlay
// the exit uses (exit_config.go) and in the forwarding an exit sets up.

const subnetsFileName = "subnets.json"

// subnetsMsg is the subnets part of a heartbeat answer (internal/api's
// subnetsAnswer).
type subnetsMsg struct {
	Serve  []string         `json:"serve"`
	Routes []subnetRouteMsg `json:"routes"`
}

type subnetRouteMsg struct {
	Route string `json:"route"`
	Via   string `json:"via"`
	Name  string `json:"name,omitempty"`
}

// subnetsFile is subnets.json: the last answer, so that a start applies it
// before the first heartbeat, and the control plane's host, which a peer
// route must not take into the mesh (subnetKeep).
type subnetsFile struct {
	subnetsMsg
	ControlPlane string `json:"controlPlane,omitempty"`
}

func loadSubnets(dir string) subnetsFile {
	var s subnetsFile
	b, err := os.ReadFile(filepath.Join(dir, subnetsFileName))
	if err != nil {
		return s
	}
	if err := json.Unmarshal(b, &s); err != nil {
		log.Printf("[subnets] %s: %v", filepath.Join(dir, subnetsFileName), err)
		return subnetsFile{}
	}
	return s
}

// saveSubnetsAnswer keeps the subnets of a heartbeat answer; m nil (a
// server from before subnet routes) changes nothing. The next reconcile
// applies them.
func saveSubnetsAnswer(inst *meshInstance, m *subnetsMsg) {
	if m == nil {
		return
	}
	next := subnetsFile{subnetsMsg: *m, ControlPlane: extractHost(inst.endpoint())}
	if len(next.Serve) == 0 {
		next.Serve = nil
	}
	if len(next.Routes) == 0 {
		next.Routes = nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return
	}
	path := filepath.Join(inst.dir(), subnetsFileName)
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, b) {
		return
	}
	if err := atomicWrite(path, b, 0600); err != nil {
		log.Printf("[subnets %s] save: %v", inst.name(), err)
		return
	}
	var routes []string
	for _, r := range next.Routes {
		routes = append(routes, r.Route+" via "+r.Via)
	}
	log.Printf("[subnets %s] gateway of %v; routes %v", inst.name(), next.Serve, routes)
}

// planSubnets adds the subnets of s to p: those this node forwards to
// (decision 6), and the other nodes' it installs routes for (decision 5).
func planSubnets(p *exitPlan, s subnetsFile, e exitEnv) {
	supported := e.GOOS == "linux" || e.GOOS == "darwin"
	for _, r := range s.Serve {
		if pf, err := netip.ParsePrefix(r); err == nil && pf.Addr().Is4() {
			p.Gateway = append(p.Gateway, pf.Masked())
		}
	}
	sortPrefixes(p.Gateway)
	p.Gateway = slices.Compact(p.Gateway)
	if len(p.Gateway) > 0 {
		// In the order of an exit's (planExit): the switch first.
		switch {
		case e.Blocked:
			p.GatewayReason = "incoming-blocked"
		case e.GOOS == "windows":
			p.GatewayReason = "windows"
		case !supported:
			p.GatewayReason = "other"
		case !e.Kernel:
			p.GatewayReason = "userspace"
		case !e.NATTool:
			p.GatewayReason = "no-nat-tool"
		}
	}

	if len(s.Routes) == 0 {
		return
	}
	if !supported || !e.Kernel {
		p.Skipped = append(p.Skipped, "all: the network runs inside the app here, without a system interface, or on a system without subnet routes")
		return
	}
	for _, r := range s.Routes {
		pf, err := netip.ParsePrefix(r.Route)
		via, err2 := netip.ParseAddr(r.Via)
		if err != nil || err2 != nil || !pf.Addr().Is4() || !via.Is4() {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s via %s: not an IPv4 route", r.Route, r.Via))
			continue
		}
		pf = pf.Masked()
		if why := routeConflict(pf, e); why != "" {
			p.Skipped = append(p.Skipped, fmt.Sprintf("%s via %s (%s): %s", pf, via, r.Name, why))
			continue
		}
		p.Routes = append(p.Routes, subnetRoute{Route: pf, Via: via})
	}
	sortSubnetRoutes(p.Routes)
}

// routeConflict says why this device must not send pf into the mesh: it is
// on that network itself, where the route would take its neighbours away,
// or the route holds an address the device reaches the mesh by, whose
// packets would then go into the mesh they carry.
func routeConflict(pf netip.Prefix, e exitEnv) string {
	for _, l := range e.Local {
		if l.Bits() <= pf.Bits() && l.Contains(pf.Addr()) {
			return fmt.Sprintf("this device is on %s", l)
		}
	}
	for _, a := range e.Keep {
		if pf.Contains(a) {
			return fmt.Sprintf("it holds %s, which this device reaches the network by", a)
		}
	}
	return ""
}

// logSkippedRoutes logs the peer routes the plan leaves out, when they
// changed since the last reconcile.
func logSkippedRoutes(inst *meshInstance, skipped []string) {
	s := strings.Join(skipped, "; ")
	inst.exitRt.mu.Lock()
	changed := inst.exitRt.skipped != s
	inst.exitRt.skipped = s
	inst.exitRt.mu.Unlock()
	if changed && s != "" {
		log.Printf("[subnets %s] not routed here: %s", inst.name(), s)
	}
}

// localPrefixes are the IPv4 networks of this device's interfaces.
func localPrefixes() []netip.Prefix {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() == nil {
				continue
			}
			ip, _ := netip.AddrFromSlice(n.IP.To4())
			ones, bits := n.Mask.Size()
			if bits != 32 {
				continue
			}
			out = append(out, netip.PrefixFrom(ip, ones).Masked())
		}
	}
	return out
}

// subnetKeep are the addresses this device reaches the network by: the
// control plane's, and the lighthouses' of nebula.yaml's static_host_map.
// A name resolves as the exit's dial does (cpAddrs); one that does not is
// left out.
func subnetKeep(dir, controlPlane string) []netip.Addr {
	hosts := []string{}
	if controlPlane != "" {
		hosts = append(hosts, controlPlane)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "nebula.yaml")); err == nil {
		var cfg struct {
			StaticHostMap map[string][]string `yaml:"static_host_map"`
		}
		if yaml.Unmarshal(raw, &cfg) == nil {
			for _, addrs := range cfg.StaticHostMap {
				for _, a := range addrs {
					if h, _, err := net.SplitHostPort(a); err == nil {
						hosts = append(hosts, h)
					}
				}
			}
		}
	}
	slices.Sort(hosts)
	var out []netip.Addr
	for _, h := range slices.Compact(hosts) {
		for _, s := range resolveKept(h) {
			if a, err := netip.ParseAddr(s); err == nil {
				out = append(out, a.Unmap())
			}
		}
	}
	return out
}

// resolveKept is host's addresses: itself when it is one, else the last it
// resolved to, else what it resolves to now (and that is kept).
func resolveKept(host string) []string {
	if _, err := netip.ParseAddr(host); err == nil {
		return []string{host}
	}
	cpAddrs.Lock()
	addrs := cpAddrs.m[host]
	cpAddrs.Unlock()
	if len(addrs) > 0 {
		return addrs
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resolved, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil || len(resolved) == 0 {
		return nil
	}
	cpAddrs.Lock()
	if cpAddrs.m == nil {
		cpAddrs.m = map[string][]string{}
	}
	cpAddrs.m[host] = resolved
	cpAddrs.Unlock()
	return resolved
}

// dropLegacyRoutes takes out what the agent's first subnet routes wrote:
// routes.json, and tun.unsafe_routes in nebula.yaml without a gateway,
// which Nebula refuses. The overlay brings the routes now. Before any
// network starts.
func dropLegacyRoutes(reg *enrollmentRegistry) {
	for _, e := range reg.List() {
		dir := enrollmentDir(configDir, e.Name)
		if err := os.Remove(filepath.Join(dir, "routes.json")); err == nil {
			log.Printf("[migrate %s] removed routes.json", e.Name)
		}
		if err := dropUnsafeRoutes(filepath.Join(dir, "nebula.yaml")); err != nil {
			log.Printf("[migrate %s] WARNING: tun.unsafe_routes: %v", e.Name, err)
		}
	}
}

// dropUnsafeRoutes removes tun.unsafe_routes from the nebula.yaml at path.
func dropUnsafeRoutes(path string) error {
	unlock := lockNebulaYAML(path)
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cfg, err := parseNebulaYAML(data)
	if err != nil {
		return err
	}
	tun, _ := cfg["tun"].(map[string]any)
	if _, ok := tun["unsafe_routes"]; !ok {
		return nil
	}
	delete(tun, "unsafe_routes")
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := writeNebulaYAML(path, out); err != nil {
		return err
	}
	log.Printf("[migrate] %s: removed tun.unsafe_routes (the agent's routes are not kept in nebula.yaml any more)", path)
	return nil
}
