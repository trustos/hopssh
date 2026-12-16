//go:build darwin

package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/slackhq/nebula/udp"
	"github.com/trustos/hopssh/internal/scdns"
	"golang.org/x/net/route"
)

// The system's part of exits on macOS; the commands are in exit_sys.go.

func exitNATTool() bool {
	_, err := exec.LookPath("pfctl")
	return err == nil
}

// exitBypassControl binds the agent's connections to the control plane to
// the interface Nebula's sockets are bound to, while they are.
func exitBypassControl(network, address string, c syscall.RawConn) error {
	idx := udp.BoundInterface()
	if idx == 0 {
		return nil
	}
	var serr error
	err := c.Control(func(fd uintptr) {
		if strings.HasSuffix(network, "6") {
			serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, syscall.IPV6_BOUND_IF, idx)
		} else {
			serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_BOUND_IF, idx)
		}
	})
	if err != nil {
		return err
	}
	return serr
}

// exitPhysicalInterface is the interface of the system's default route:
// the exit's routes are longer, and a lookup would find them.
func exitPhysicalInterface(string) (string, error) {
	idx, err := defaultRouteIndex()
	if err != nil {
		return "", err
	}
	iface, err := net.InterfaceByIndex(idx)
	if err != nil {
		return "", err
	}
	return iface.Name, nil
}

// defaultRouteIndex is the interface index of the IPv4 default route that
// is not scoped to an interface.
func defaultRouteIndex() (int, error) {
	idx, _, err := defaultRouteV4()
	return idx, err
}

// defaultRouteV4 is that route's interface index and its gateway: Nebula's
// own next-hops are routed to the gateway (darwinHostRouteAdd), because the
// route of the packet that carries them is the one the table gives, not the
// one the socket is bound to. A default route with no gateway (a
// point-to-point link) leaves gw invalid: the caller names the interface
// instead.
func defaultRouteV4() (int, netip.Addr, error) {
	rib, err := route.FetchRIB(syscall.AF_INET, route.RIBTypeRoute, 0)
	if err != nil {
		return 0, netip.Addr{}, fmt.Errorf("routing table: %w", err)
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return 0, netip.Addr{}, fmt.Errorf("routing table: %w", err)
	}
	for _, m := range msgs {
		rm, ok := m.(*route.RouteMessage)
		if !ok || rm.Flags&syscall.RTF_UP == 0 || rm.Flags&syscall.RTF_GATEWAY == 0 ||
			rm.Flags&(syscall.RTF_IFSCOPE|syscall.RTF_REJECT|syscall.RTF_BLACKHOLE) != 0 {
			continue
		}
		if len(rm.Addrs) <= syscall.RTAX_NETMASK {
			continue
		}
		dst, ok := rm.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		if !ok || dst.IP != [4]byte{} {
			continue
		}
		if mask, ok := rm.Addrs[syscall.RTAX_NETMASK].(*route.Inet4Addr); ok && mask.IP != [4]byte{} {
			continue
		}
		if rm.Index > 0 {
			var gw netip.Addr
			if len(rm.Addrs) > syscall.RTAX_GATEWAY {
				if g, ok := rm.Addrs[syscall.RTAX_GATEWAY].(*route.Inet4Addr); ok {
					gw, _ = netip.AddrFromSlice(g.IP[:])
				}
			}
			return rm.Index, gw, nil
		}
	}
	return 0, netip.Addr{}, errors.New("no default route")
}

// darwinHalves looks for routes of the halves of the address space (0/1,
// 128/1, ::/1, 8000::/1): ours are rejects; another VPN's that sends all
// traffic through it are not.
func darwinHalves() (ours, others bool, err error) {
	for _, af := range []int{syscall.AF_INET, syscall.AF_INET6} {
		rib, err := route.FetchRIB(af, route.RIBTypeRoute, 0)
		if err != nil {
			return false, false, fmt.Errorf("routing table: %w", err)
		}
		msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
		if err != nil {
			return false, false, fmt.Errorf("routing table: %w", err)
		}
		for _, m := range msgs {
			rm, ok := m.(*route.RouteMessage)
			if !ok || len(rm.Addrs) <= syscall.RTAX_NETMASK || !isHalfRoute(rm.Addrs[syscall.RTAX_DST], rm.Addrs[syscall.RTAX_NETMASK]) {
				continue
			}
			if rm.Flags&syscall.RTF_REJECT != 0 {
				ours = true
			} else {
				others = true
			}
		}
	}
	return ours, others, nil
}

func isHalfRoute(dst, mask route.Addr) bool {
	switch d := dst.(type) {
	case *route.Inet4Addr:
		m, ok := mask.(*route.Inet4Addr)
		return ok && m.IP == [4]byte{128} && (d.IP == [4]byte{} || d.IP == [4]byte{128})
	case *route.Inet6Addr:
		m, ok := mask.(*route.Inet6Addr)
		return ok && m.IP == [16]byte{0x80} && (d.IP == [16]byte{} || d.IP == [16]byte{0x80})
	}
	return false
}

// exitLeftovers: routes or DNS servers an exit set, on a device that uses
// none now (an agent that stopped without its teardown).
func exitLeftoversPresent() bool {
	if _, err := os.Stat(darwinDNSFile()); err == nil {
		return true
	}
	if _, err := os.Stat(darwinHostRoutesFile()); err == nil {
		return true
	}
	ours, _, err := darwinHalves()
	return err == nil && ours
}

// exitUninstall takes away what exits may have left. pf stays enabled and
// ip.forwarding as it is: what they were before is not known any more.
func exitUninstall() {
	if exitLeftoversPresent() {
		if err := exitUseDown(nil, ""); err != nil {
			log.Printf("[exit] %v", err)
		}
	}
	_, _ = exitRun("", "pfctl", "-a", darwinPFAnchor, "-F", "all")
}

// bindNebulaSockets binds every network's Nebula socket to the interface
// idx (0: none), and rebinds them.
func bindNebulaSockets(idx int) {
	if udp.BoundInterface() == idx {
		return
	}
	udp.SetBoundInterface(idx)
	exitInstances.Range(func(_, v any) bool {
		inst := v.(*meshInstance)
		if svc := inst.liveSvc(); svc != nil {
			if ctrl := svc.NebulaControl(); ctrl != nil {
				runWithTimeout(inst.name(), "RebindUDPServer", 5*time.Second, ctrl.RebindUDPServer)
			}
		}
		return true
	})
}

// exitInterfaceChanged: the network-change watcher found another physical
// interface; Nebula's sockets follow it, by the watcher's rebind.
func exitInterfaceChanged() {
	if udp.BoundInterface() == 0 {
		return
	}
	// bindNebulaSockets, not just SetBoundInterface: the sockets of the
	// networks whose watcher has not ticked yet (another utun, a USB
	// adapter) would keep sending from the old interface until it does.
	if idx, err := defaultRouteIndex(); err == nil {
		bindNebulaSockets(idx)
	}
	// A service that came up since (a USB adapter, tethering) gets the
	// exit's DNS too; not on the watcher's path.
	go exitInstances.Range(func(_, v any) bool {
		inst := v.(*meshInstance)
		inst.dnsMu.Lock()
		reapplyExitDNS(inst)
		inst.dnsMu.Unlock()
		return true
	})
}

// exitUseUp: Nebula's sockets leave by the physical interface, and so do the
// packets that carry Nebula's own traffic, by the host routes that
// syncExitHostRoutes puts under the quarters; the reject halves stay; the
// quarters go through dev while the exit is ready (via valid).
func exitUseUp(inst *meshInstance, dev string, via netip.Addr) error {
	if inst != nil {
		rememberControlPlane(inst.endpoint())
	}
	idx, err := defaultRouteIndex()
	if err != nil {
		return err
	}
	// Another VPN's halves would take the traffic from the quarters' way
	// back, and its routes would go with ours.
	if _, others, err := darwinHalves(); err == nil && others {
		return errors.New("another VPN sends all traffic through it; turn it off to use an exit node")
	}
	bindNebulaSockets(idx)
	if inst != nil {
		startExitHostRoutes(inst.lifetimeCtx())
	}
	// Before the quarters: once they are in the table, the first packet to
	// a peer whose endpoint is public is blackholed, and the tunnel carries
	// nothing until the next refresh. If those routes could not be laid down,
	// putting the quarters in anyway is the failure this path exists to avoid
	// — the device's internet would die — so it fails closed: undo the socket
	// binding and leave the traffic on its own path. The caller retries on the
	// next reconcile; the periodic refresh is left running, and its /32s are
	// harmless while no quarters capture them.
	if err := syncExitHostRoutes(); err != nil {
		bindNebulaSockets(0)
		return fmt.Errorf("host routes for Nebula's own next-hops (the default route is on interface %d): %w", idx, err)
	}
	for _, c := range darwinRejectAdd() {
		if _, err := exitRun("", c...); err != nil && !strings.Contains(err.Error(), "File exists") {
			return err
		}
	}
	// The quarters again: dev may be another utun than last time.
	for _, c := range darwinQuartersDel() {
		_, _ = exitRun("", c...)
	}
	if via.IsValid() {
		return exitRunAll(darwinQuartersAdd(dev))
	}
	return nil
}

func exitUseDown(inst *meshInstance, dev string) error {
	// First: once the routes are gone nobody answers at its address, and
	// macOS would go on asking it before any other.
	if err := exitDNSEntry.clear(); err != nil {
		log.Printf("[exit] the exit's DNS entry: %v", err)
	}
	for _, c := range append(darwinQuartersDel(), darwinRejectDel()...) {
		if _, err := exitRun("", c...); err != nil && !strings.Contains(err.Error(), "not in table") {
			log.Printf("[exit] %v", err)
		}
	}
	stopExitHostRoutes()
	if err := clearExitHostRoutes(); err != nil {
		log.Printf("[exit] %v", err)
	}
	bindNebulaSockets(0)
	return restoreDarwinDNS()
}

// exitHostRoutesEvery is how often the host routes of Nebula's own next-hops
// are refreshed while an exit is in use: peer endpoints roam (the lighthouse
// rewrites the hostmap every minute), and exitSystemUse does not set the
// routes up again per heartbeat, so this is the only refresh there is.
// A variable for tests.
var exitHostRoutesEvery = 5 * time.Second

// darwinHostRoutes are the host routes that keep Nebula's own UDP egress off
// the exit's quarters: the next hop they were added through, and the instant
// each address was last wanted. The table gives no way to tell our routes
// from another VPN's (x/net/route reads no route label), so the file beside
// them is what a teardown after a crash has to go by.
var darwinHostRoutes struct {
	sync.Mutex
	gw    netip.Addr
	addrs map[string]time.Time
}

// exitHostRoutesOp is held over a whole change of those routes: the set, the
// file and the commands. A refresh between a teardown's deletes and its end
// would put routes back that nothing takes away. The commands have a time
// limit (exitRun), so it is not held for ever.
var exitHostRoutesOp sync.Mutex

func darwinHostRoutesFile() string {
	return filepath.Join(configDir, "exit-host-routes.json")
}

// darwinHostRoutesSave is that file: the next hop and the addresses, which is
// all a teardown needs.
type darwinHostRoutesSave struct {
	Gateway string   `json:"gateway"`
	Addrs   []string `json:"addrs"`
}

// physNetworks are the ranges of the interface idx: an address inside one is
// reached on the interface itself, and a host route through the gateway would
// hairpin it through the router.
func physNetworks(idx int) ([]netip.Prefix, error) {
	iface, err := net.InterfaceByIndex(idx)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	var nets []netip.Prefix
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP.To4())
		if !ok {
			continue
		}
		ones, bits := n.Mask.Size()
		if bits != 32 || ones <= 0 {
			continue
		}
		nets = append(nets, netip.PrefixFrom(ip, ones))
	}
	return nets, nil
}

// syncExitHostRoutes brings those routes in line with the addresses Nebula
// sends its own packets to: every peer endpoint and relay in every network's
// hostmap, the lighthouses of their configs, and the control plane's cached
// addresses. It runs before the quarters go in (exitUseUp) and every
// exitHostRoutesEvery after that (runExitHostRoutes); a peer that roams to an
// address that is not in the set yet costs the tunnel a few seconds, not the
// device's internet.
func syncExitHostRoutes() error {
	exitHostRoutesOp.Lock()
	defer exitHostRoutesOp.Unlock()
	return syncExitHostRoutesLocked()
}

// syncExitHostRoutesLocked is syncExitHostRoutes for a caller that holds
// exitHostRoutesOp.
func syncExitHostRoutesLocked() error {
	idx, gw, err := defaultRouteV4()
	if err != nil {
		return err
	}
	phys := ""
	if !gw.IsValid() {
		if iface, err := net.InterfaceByIndex(idx); err == nil {
			phys = iface.Name
		}
		log.Printf("[exit] the default route by %d has no gateway: Nebula's next-hops route by the interface", idx)
	}
	nets, err := physNetworks(idx)
	if err != nil {
		return err
	}

	seen := map[netip.Addr]struct{}{}
	var overlay []netip.Prefix
	exitInstances.Range(func(_, v any) bool {
		inst := v.(*meshInstance)
		// The network's own range: an address in it is a tunnel destination,
		// not a place Nebula sends its own packets, so it never needs a route.
		overlay = append(overlay, inst.meshSubnet())
		if svc := inst.liveSvc(); svc != nil {
			if ctrl := svc.NebulaControl(); ctrl != nil {
				for _, h := range ctrl.ListHostmapHosts(false) {
					if a := h.CurrentRemote.Addr(); a.IsValid() {
						seen[a] = struct{}{}
					}
					for _, r := range h.RemoteAddrs {
						seen[r.Addr()] = struct{}{}
					}
					for _, r := range h.CurrentRelaysToMe {
						seen[r] = struct{}{}
					}
				}
			}
		}
		for a := range readLighthouseAddrs(filepath.Join(inst.dir(), "nebula.yaml")) {
			seen[a] = struct{}{}
		}
		return true
	})
	cpAddrs.Lock()
	for _, addrs := range cpAddrs.m {
		for _, a := range addrs {
			if addr, err := netip.ParseAddr(a); err == nil {
				seen[addr] = struct{}{}
			}
		}
	}
	cpAddrs.Unlock()

	want := make(map[string]struct{}, len(seen))
	for a := range seen {
		if darwinHostRouteNeeded(a, nets, overlay) {
			want[a.String()] = struct{}{}
		}
	}

	darwinHostRoutes.Lock()
	gwChanged := darwinHostRoutes.gw != gw
	change, add, del, kept := darwinHostRouteDiff(want, darwinHostRoutes.addrs, gwChanged, time.Now(), 2*exitHostRoutesEvery)
	darwinHostRoutes.gw = gw
	darwinHostRoutes.addrs = kept
	// The file is the durable record of routes this feature may have added, so
	// a crash followed by a smaller hostmap does not erase the teardown list.
	// It is rewritten when something moved, not every tick, and each rewrite
	// keeps what an earlier process recorded.
	wrote := gwChanged || len(change)+len(add)+len(del) > 0
	var saved darwinHostRoutesSave
	if wrote {
		saved.Gateway = gw.String()
		merged := map[string]struct{}{}
		for ip := range kept {
			merged[ip] = struct{}{}
		}
		if b, err := os.ReadFile(darwinHostRoutesFile()); err == nil {
			var old darwinHostRoutesSave
			if json.Unmarshal(b, &old) == nil {
				for _, ip := range old.Addrs {
					merged[ip] = struct{}{}
				}
			}
		}
		for ip := range merged {
			saved.Addrs = append(saved.Addrs, ip)
		}
		sort.Strings(saved.Addrs)
	}
	darwinHostRoutes.Unlock()

	if wrote {
		if b, err := json.Marshal(saved); err == nil {
			if err := atomicWrite(darwinHostRoutesFile(), b, 0o600); err != nil {
				log.Printf("[exit] save the host routes: %v", err)
			}
		}
	}

	var cmds [][]string
	for _, ip := range change {
		cmds = append(cmds, darwinHostRouteChange(ip, gw, phys)...)
	}
	for _, ip := range add {
		cmds = append(cmds, darwinHostRouteAdd(ip, gw, phys))
	}
	for _, ip := range del {
		cmds = append(cmds, darwinHostRouteDel(ip))
	}
	var errs []string
	for _, c := range cmds {
		if _, err := exitRun("", c...); err != nil {
			m := err.Error()
			// A route that is already there (a crash left it, the last
			// refresh has not pruned it) and one that is already gone (a
			// reboot cleared it) are both what was wanted.
			if strings.Contains(m, "File exists") || strings.Contains(m, "not in table") {
				continue
			}
			errs = append(errs, m)
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// clearExitHostRoutes takes away every host route this process added, or,
// after a crash, every one the file says it added. Unconditional is right: a
// /32 through the default gateway is what the main table gives the same
// address once the quarters are gone, and one device uses one exit
// (exitOwner), so there is no other exit's route to keep.
func clearExitHostRoutes() error {
	exitHostRoutesOp.Lock()
	defer exitHostRoutesOp.Unlock()
	darwinHostRoutes.Lock()
	merged := map[string]struct{}{}
	for ip := range darwinHostRoutes.addrs {
		merged[ip] = struct{}{}
	}
	darwinHostRoutes.addrs = nil
	darwinHostRoutes.gw = netip.Addr{}
	darwinHostRoutes.Unlock()
	// The file records what an earlier process may have left after a crash, so
	// its addresses are deleted too; one a reboot already cleared is tolerated
	// below. Reading it always, not only when the in-memory set is empty, is
	// what catches routes for peers that dropped out of the hostmap while this
	// process kept its own set.
	if b, err := os.ReadFile(darwinHostRoutesFile()); err == nil {
		var saved darwinHostRoutesSave
		if err := json.Unmarshal(b, &saved); err != nil {
			log.Printf("[exit] the saved host routes: %v", err)
		}
		for _, ip := range saved.Addrs {
			merged[ip] = struct{}{}
		}
	}
	ips := make([]string, 0, len(merged))
	for ip := range merged {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	var cmds [][]string
	for _, ip := range ips {
		cmds = append(cmds, darwinHostRouteDel(ip))
	}
	var errs []string
	for _, c := range cmds {
		if _, err := exitRun("", c...); err != nil && !strings.Contains(err.Error(), "not in table") {
			errs = append(errs, err.Error())
		}
	}
	if err := os.Remove(darwinHostRoutesFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// refreshExitHostRoutes is one tick of runExitHostRoutes. Whether an exit is
// in use is asked under the lock: the teardown gives the exit up before it
// clears the routes, so a tick that comes after it adds nothing.
func refreshExitHostRoutes() error {
	exitHostRoutesOp.Lock()
	defer exitHostRoutesOp.Unlock()
	if !exitInUse() {
		return nil
	}
	keepExitDNSEntry()
	return syncExitHostRoutesLocked()
}

// keepExitDNSEntry puts the exit's DNS entry again when it is gone: configd
// loses it when it starts anew, and another program can take it away. Names
// would go to the other VPN then.
func keepExitDNSEntry() {
	again, err := exitDNSEntry.sync()
	if again {
		log.Printf("[exit] the exit's DNS entry was not there; it is now")
	}
	if s := errString(err); s != exitDNSEntryErr {
		exitDNSEntryErr = s
		if err != nil {
			log.Printf("[exit] the exit's DNS entry: %v", err)
		}
	}
}

// exitDNSEntryErr is what keepExitDNSEntry logged last, so that it is not
// every few seconds. Under exitHostRoutesOp.
var exitDNSEntryErr string

// runExitHostRoutes refreshes the routes, and the exit's DNS entry, while an
// exit is in use, and sleeps the rest of the time. It never takes startMu: it runs route(8) for as long
// as a tick's worth of commands, and a heartbeat's reconcile that changes no
// route must not wait behind it.
func runExitHostRoutes(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := refreshExitHostRoutes(); err != nil {
				// A send that the table strands looks like this from here:
				// the two indices differing is the whole diagnosis.
				idx, _, _ := defaultRouteV4()
				log.Printf("[exit] host routes: %v (Nebula's sockets on interface %d, the default route on %d)", err, udp.BoundInterface(), idx)
			}
		}
	}
}

// startExitHostRoutes starts that loop for as long as ctx lives, in place of
// the one that runs: that one may be another network's, and end with it.
func startExitHostRoutes(ctx context.Context) {
	exitHostRoutesMu.Lock()
	defer exitHostRoutesMu.Unlock()
	if exitHostRoutesStop != nil {
		exitHostRoutesStop()
	}
	ctx, exitHostRoutesStop = context.WithCancel(ctx)
	go runExitHostRoutes(ctx, exitHostRoutesEvery)
}

// stopExitHostRoutes ends that loop. A tick in progress finishes; the
// teardown's clearExitHostRoutes waits for it.
func stopExitHostRoutes() {
	exitHostRoutesMu.Lock()
	defer exitHostRoutesMu.Unlock()
	if exitHostRoutesStop != nil {
		exitHostRoutesStop()
		exitHostRoutesStop = nil
	}
}

var (
	exitHostRoutesMu   sync.Mutex
	exitHostRoutesStop context.CancelFunc
)

// exitDNSOrder puts the exit's resolver before every other one for names that
// none claims: whoever chose an exit sends all traffic through it, and no
// other VPN's resolver can be counted on from behind it. The other ones keep
// the domains that are theirs.
const exitDNSOrder = 1

// exitDNSEntry is the exit's resolver in the system's configuration
// (internal/scdns); variables for tests.
var exitDNSEntry = struct {
	set   func(scdns.Entry) error
	clear func() error
	sync  func() (bool, error)
}{scdns.Set, scdns.Clear, scdns.Sync}

// darwinDNSFile keeps the DNS servers each network service had before an
// exit took them, set by hand or none ("Empty"), across a crash. Under
// darwinDNSVias, which no service is named, are the exits' own.
func darwinDNSFile() string {
	return filepath.Join(configDir, "exit-dns.json")
}

const darwinDNSVias = ""

// exitDNSSetBy reports whether servers are one of vias alone, as an exit
// sets them. Anything else someone set since.
func exitDNSSetBy(vias, servers []string) bool {
	return len(servers) == 1 && slices.Contains(vias, servers[0])
}

// exitDNSUp makes via the resolver of the system: the DNS server of every
// enabled network service, and an entry of its own before another VPN's.
func exitDNSUp(inst *meshInstance, dev string, via netip.Addr) error {
	if err := exitDNSEntry.set(scdns.Entry{Service: "hopssh-exit", Iface: dev, Server: via, Order: exitDNSOrder}); err != nil {
		// Without another VPN's DNS the services are enough; with one the
		// trial finds it out. runExitHostRoutes tries again.
		log.Printf("[exit] the exit's DNS entry: %v", err)
	}
	out, err := exitRun("", "networksetup", "-listallnetworkservices")
	if err != nil {
		return err
	}
	svcs := parseNetworkServices(out)
	saved := map[string][]string{}
	if b, err := os.ReadFile(darwinDNSFile()); err == nil {
		_ = json.Unmarshal(b, &saved)
	}
	changed := false
	vias := saved[darwinDNSVias]
	// A file of an older version does not say what the exits' own servers
	// were: its services go back to what it has, whatever they have now.
	older := len(saved) > 0 && len(vias) == 0
	for _, s := range svcs {
		_, known := saved[s]
		if known && older {
			continue
		}
		out, err := exitRun("", "networksetup", "-getdnsservers", s)
		if err != nil {
			continue
		}
		cur := parseDNSServers(out)
		if known && (exitDNSSetBy(vias, cur) || slices.Equal(saved[s], cur)) {
			continue
		}
		// New, or set by someone while the exit was in use: what to go back to.
		saved[s] = cur
		changed = true
	}
	if !older && !slices.Contains(vias, via.String()) {
		saved[darwinDNSVias] = append(vias, via.String())
		changed = true
	}
	if changed {
		b, _ := json.Marshal(saved)
		if err := atomicWrite(darwinDNSFile(), b, 0o600); err != nil {
			return fmt.Errorf("save the DNS servers: %w", err)
		}
	}
	var errs []string
	for _, s := range svcs {
		if _, ok := saved[s]; !ok {
			continue // what it had could not be read: nothing to go back to
		}
		if _, err := exitRun("", "networksetup", "-setdnsservers", s, via.String()); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// exitDNSDown: the DNS of the services goes back when the exit's routes
// do (exitUseDown).
func exitDNSDown(inst *meshInstance, dev string) error { return nil }

// restoreDarwinDNS gives each service the DNS servers it had, unless someone
// set others since.
func restoreDarwinDNS() error {
	b, err := os.ReadFile(darwinDNSFile())
	if err != nil {
		return nil
	}
	saved := map[string][]string{}
	if err := json.Unmarshal(b, &saved); err != nil {
		os.Remove(darwinDNSFile())
		return fmt.Errorf("the saved DNS servers: %w", err)
	}
	vias := saved[darwinDNSVias]
	delete(saved, darwinDNSVias)
	var errs []string
	for s, servers := range saved {
		if len(vias) > 0 {
			if out, err := exitRun("", "networksetup", "-getdnsservers", s); err == nil && !exitDNSSetBy(vias, parseDNSServers(out)) {
				continue
			}
		}
		args := append([]string{"networksetup", "-setdnsservers", s}, servers...)
		if _, err := exitRun("", args...); err != nil && !strings.Contains(err.Error(), "not a recognized network service") {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	os.Remove(darwinDNSFile())
	return nil
}

// exitForeignDNS says which other VPN answers the system's DNS in place of
// the exit in use, if one does (foreignDNS). What can't be read is no reason
// to refuse: exitCheckDNS comes after.
func exitForeignDNS() error {
	for end := time.Now().Add(exitDNSTake); ; time.Sleep(exitDNSTake / 10) {
		out, err := exitRun("", "scutil", "--dns")
		if err != nil {
			log.Printf("[exit] %v", err)
			return nil
		}
		r, ok := parsePrimaryResolver(out)
		if !ok {
			return nil
		}
		ours, inUse := exitDNSIsOurs(r.Servers)
		if ours || !inUse {
			return nil
		}
		idx, err := defaultRouteIndex()
		if err != nil {
			return nil
		}
		// macOS takes a moment to work out the order with our entry.
		if err := foreignDNS(r, idx); err == nil || time.Now().After(end) {
			return err
		}
	}
}

// exitDNSTake is how long macOS may take to put the exit's entry first; a
// variable for tests.
var exitDNSTake = 3 * time.Second

// exitCheckDNS reports whether names resolve now that the exit is in use, and
// by the exit's resolver: another VPN's may answer too, with what it has of
// its own.
func exitCheckDNS(ctx context.Context) error {
	err := askSystemDNS(ctx, func() error {
		return exitRunAll([][]string{
			{"dscacheutil", "-flushcache"},
			{"killall", "-HUP", "mDNSResponder"},
		})
	})
	if err != nil {
		return err
	}
	return exitForeignDNS()
}

// darwinServe: what each network this device forwards for rewrites, the pf
// token that keeps pf on, and what ip.forwarding was before the first.
var darwinServe struct {
	sync.Mutex
	nets   map[string]serveNAT
	token  string
	fwdWas string
}

func darwinLoadAnchor() error {
	names := make([]string, 0, len(darwinServe.nets))
	for n := range darwinServe.nets {
		names = append(names, n)
	}
	sort.Strings(names)
	nats := make([]serveNAT, 0, len(names))
	for _, n := range names {
		nats = append(nats, darwinServe.nets[n])
	}
	_, err := exitRun(darwinNATRules(nats), "pfctl", "-a", darwinPFAnchor, "-f", "-")
	return err
}

func exitServeUp(inst *meshInstance, dev string, nat serveNAT) error {
	darwinServe.Lock()
	defer darwinServe.Unlock()
	if len(darwinServe.nets) == 0 {
		was, err := exitRun("", "sysctl", "-n", "net.inet.ip.forwarding")
		if err != nil {
			return err
		}
		darwinServe.fwdWas = strings.TrimSpace(was)
		if darwinServe.fwdWas != "1" {
			if _, err := exitRun("", "sysctl", "-w", "net.inet.ip.forwarding=1"); err != nil {
				return err
			}
		}
	}
	if darwinServe.nets == nil {
		darwinServe.nets = map[string]serveNAT{}
	}
	darwinServe.nets[inst.name()] = nat
	if err := darwinLoadAnchor(); err != nil {
		return err
	}
	if darwinServe.token == "" {
		out, err := exitRun("", "pfctl", "-E")
		if err != nil {
			return err
		}
		darwinServe.token = parsePFToken(out)
	}
	return nil
}

func exitServeDown(inst *meshInstance, dev string) error {
	darwinServe.Lock()
	defer darwinServe.Unlock()
	if _, ok := darwinServe.nets[inst.name()]; !ok {
		return nil
	}
	delete(darwinServe.nets, inst.name())
	if len(darwinServe.nets) > 0 {
		return darwinLoadAnchor()
	}
	var errs []string
	if _, err := exitRun("", "pfctl", "-a", darwinPFAnchor, "-F", "all"); err != nil {
		errs = append(errs, err.Error())
	}
	if darwinServe.token != "" {
		if _, err := exitRun("", "pfctl", "-X", darwinServe.token); err != nil {
			errs = append(errs, err.Error())
		}
		darwinServe.token = ""
	}
	if darwinServe.fwdWas == "0" {
		if _, err := exitRun("", "sysctl", "-w", "net.inet.ip.forwarding=0"); err != nil {
			errs = append(errs, err.Error())
		}
	}
	darwinServe.fwdWas = ""
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
