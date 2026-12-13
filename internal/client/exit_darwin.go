//go:build darwin

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/slackhq/nebula/udp"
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
	rib, err := route.FetchRIB(syscall.AF_INET, route.RIBTypeRoute, 0)
	if err != nil {
		return 0, fmt.Errorf("routing table: %w", err)
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return 0, fmt.Errorf("routing table: %w", err)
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
			return rm.Index, nil
		}
	}
	return 0, errors.New("no default route")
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
	if idx, err := defaultRouteIndex(); err == nil {
		udp.SetBoundInterface(idx)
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

// exitUseUp: Nebula's sockets leave by the physical interface; the reject
// halves stay; the quarters go through dev while the exit is ready (via
// valid).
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
	for _, c := range append(darwinQuartersDel(), darwinRejectDel()...) {
		if _, err := exitRun("", c...); err != nil && !strings.Contains(err.Error(), "not in table") {
			log.Printf("[exit] %v", err)
		}
	}
	bindNebulaSockets(0)
	return restoreDarwinDNS()
}

// darwinDNSFile keeps the DNS servers each network service had before an
// exit took them, set by hand or none ("Empty"), across a crash.
func darwinDNSFile() string {
	return filepath.Join(configDir, "exit-dns.json")
}

// exitDNSUp sets via as the DNS server of every enabled network service.
func exitDNSUp(inst *meshInstance, dev string, via netip.Addr) error {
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
	for _, s := range svcs {
		if _, ok := saved[s]; ok {
			continue
		}
		cur, err := exitRun("", "networksetup", "-getdnsservers", s)
		if err != nil {
			continue
		}
		saved[s] = parseDNSServers(cur)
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

// restoreDarwinDNS gives each service the DNS servers it had.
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
	var errs []string
	for s, servers := range saved {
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

// darwinServe: the networks this device is an exit of, the pf token that
// keeps pf on, and what ip.forwarding was before the first.
var darwinServe struct {
	sync.Mutex
	nets   map[string]netip.Prefix
	token  string
	fwdWas string
}

func darwinLoadAnchor(phys string) error {
	var nets []netip.Prefix
	names := make([]string, 0, len(darwinServe.nets))
	for n := range darwinServe.nets {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		nets = append(nets, darwinServe.nets[n])
	}
	_, err := exitRun(darwinNATRules(phys, nets), "pfctl", "-a", darwinPFAnchor, "-f", "-")
	return err
}

func exitServeUp(inst *meshInstance, dev, phys string, vpn netip.Prefix) error {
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
		darwinServe.nets = map[string]netip.Prefix{}
	}
	darwinServe.nets[inst.name()] = vpn
	if err := darwinLoadAnchor(phys); err != nil {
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
		phys, err := exitPhysicalInterface("")
		if err != nil {
			return err
		}
		return darwinLoadAnchor(phys)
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
