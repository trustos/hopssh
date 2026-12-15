//go:build linux

package client

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// The system's part of exits on Linux; the commands are in exit_sys.go.

// exitProcSys is /proc/sys; tests change it.
var exitProcSys = "/proc/sys"

func exitNATTool() bool {
	_, err := exec.LookPath("iptables")
	return err == nil
}

// exitBypassControl marks the agent's connections to the control plane, so
// that they leave by the main table and not by the exit.
func exitBypassControl(network, address string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, exitMark)
	})
	if err != nil {
		return err
	}
	return serr
}

// exitPhysicalInterface asks the kernel which interface a marked packet to
// host leaves by: the main table's answer, before the exit's.
func exitPhysicalInterface(host string) (string, error) {
	var last error
	for _, network := range []string{"udp4", "udp6"} {
		d := net.Dialer{Control: exitBypassControl}
		conn, err := d.Dial(network, net.JoinHostPort(host, "1"))
		if err != nil {
			last = err
			continue
		}
		ip := conn.LocalAddr().(*net.UDPAddr).IP
		conn.Close()
		return interfaceWithIP(ip)
	}
	return "", fmt.Errorf("detect physical interface: %w", last)
}

// exitInterfaceChanged: on Linux the mark follows every interface.
func exitInterfaceChanged() {}

func readProcSys(key string) string {
	b, err := os.ReadFile(filepath.Join(exitProcSys, key))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeProcSys(key, value string) error {
	return os.WriteFile(filepath.Join(exitProcSys, key), []byte(value+"\n"), 0o644)
}

// exitRPFilter: strict reverse-path filtering drops what comes back to
// Nebula's socket and to the agent's (unmarked on the way in, the route back
// is the exit's); while an exit is used, the strict ones are loose, and
// they are put back after.
var exitRPFilter struct {
	sync.Mutex
	was map[string]string // key -> value before
}

func loosenRPFilter() {
	exitRPFilter.Lock()
	defer exitRPFilter.Unlock()
	keys, _ := filepath.Glob(filepath.Join(exitProcSys, "net/ipv4/conf/*/rp_filter"))
	for _, path := range keys {
		key, _ := filepath.Rel(exitProcSys, path)
		if readProcSys(key) != "1" {
			continue
		}
		if err := writeProcSys(key, "2"); err != nil {
			log.Printf("[exit] %s: %v", key, err)
			continue
		}
		if exitRPFilter.was == nil {
			exitRPFilter.was = map[string]string{}
		}
		if _, ok := exitRPFilter.was[key]; !ok {
			exitRPFilter.was[key] = "1"
		}
	}
}

func restoreRPFilter() {
	exitRPFilter.Lock()
	defer exitRPFilter.Unlock()
	for key, v := range exitRPFilter.was {
		if readProcSys(key) == "2" {
			_ = writeProcSys(key, v)
		}
	}
	exitRPFilter.was = nil
}

// exitUseUp sends every packet that is not the mesh's, the LAN's or
// Nebula's own through dev; with via not valid (the exit not ready),
// nowhere.
func exitUseUp(inst *meshInstance, dev string, via netip.Addr) error {
	if inst != nil {
		rememberControlPlane(inst.endpoint())
	}
	if err := writeProcSys("net/ipv4/conf/all/src_valid_mark", "1"); err != nil {
		return fmt.Errorf("src_valid_mark: %w", err)
	}
	loosenRPFilter()
	// The table first, then the rules that send to it.
	for _, c := range linuxUseRoutes(dev, via.IsValid()) {
		if _, err := exitRun("", c...); err != nil && c[3] != "del" {
			return err
		}
	}
	for _, fam := range []string{"-4", "-6"} {
		shown, err := exitRun("", "ip", fam, "rule", "show")
		if err != nil {
			return err
		}
		if err := exitRunAll(linuxUseRules(fam, shown)); err != nil {
			return err
		}
	}
	return nil
}

// exitUseDown takes down what exitUseUp set up; what is not there is not
// an error.
func exitUseDown(inst *meshInstance, dev string) error {
	for _, c := range linuxUseDown() {
		if _, err := exitRun("", c...); err != nil && !notThere(err) {
			log.Printf("[exit] %v", err)
		}
	}
	restoreRPFilter()
	return nil
}

// exitLeftoversPresent: rules an exit set, on a device that uses none now
// (an agent that stopped without its teardown).
func exitLeftoversPresent() bool {
	for _, fam := range []string{"-4", "-6"} {
		shown, err := exitRun("", "ip", fam, "rule", "show")
		if err == nil && (ruleShown(shown, exitPrioTable) || ruleShown(shown, exitPrioSuppress)) {
			return true
		}
	}
	return false
}

// exitUninstall takes away what exits may have left. ip_forward and
// rp_filter stay as they are: what they were before is not known any more.
func exitUninstall() {
	if exitLeftoversPresent() {
		_ = exitUseDown(nil, "")
	}
	for _, j := range linuxServeJumps {
		if _, err := exitRun("", "iptables", "-t", j.table, "-S", j.chain); err != nil {
			continue
		}
		_, _ = exitRun("", "iptables", "-t", j.table, "-D", j.from, "-j", j.chain)
		_, _ = exitRun("", "iptables", "-t", j.table, "-F", j.chain)
		_, _ = exitRun("", "iptables", "-t", j.table, "-X", j.chain)
	}
}

func notThere(err error) bool {
	s := err.Error()
	return strings.Contains(s, "No such file") || strings.Contains(s, "Cannot find") ||
		strings.Contains(s, "No such process")
}

// exitDNSUp sends every name to the exit, through dev (resolvectl).
func exitDNSUp(inst *meshInstance, dev string, via netip.Addr) error {
	if _, err := exec.LookPath("resolvectl"); err != nil {
		return errors.New("resolvectl not found: names would not be looked up through the exit")
	}
	var domain string
	if cfg := readDNSConfig(inst); cfg != nil {
		domain = cfg.Domain
	}
	return exitRunAll(linuxUseDNS(dev, via, domain))
}

// exitDNSDown gives dev back the network's own split DNS.
func exitDNSDown(inst *meshInstance, dev string) error {
	if dev == "" {
		return nil
	}
	if _, err := exec.LookPath("resolvectl"); err != nil {
		return nil
	}
	if _, err := exitRun("", "resolvectl", "revert", dev); err != nil && !notThere(err) {
		return err
	}
	if inst != nil {
		if cfg := readDNSConfig(inst); cfg != nil {
			configureDNS(inst, cfg)
		}
	}
	return nil
}

// exitForwarding counts the networks this device is an exit of, and keeps
// what ip_forward was before the first.
var exitForwarding struct {
	sync.Mutex
	by  map[string]bool
	was string
}

func exitServeUp(inst *meshInstance, dev string, nat serveNAT) error {
	exitForwarding.Lock()
	defer exitForwarding.Unlock()
	if len(exitForwarding.by) == 0 {
		was := readProcSys("net/ipv4/ip_forward")
		if was != "1" {
			if err := writeProcSys("net/ipv4/ip_forward", "1"); err != nil {
				return fmt.Errorf("ip_forward: %w", err)
			}
		}
		exitForwarding.was = was
	}
	if exitForwarding.by == nil {
		exitForwarding.by = map[string]bool{}
	}
	exitForwarding.by[inst.name()] = true

	for _, j := range linuxServeJumps {
		// -N fails when the chain is there.
		_, _ = exitRun("", "iptables", "-t", j.table, "-N", j.chain)
		if _, err := exitRun("", "iptables", "-t", j.table, "-C", j.from, "-j", j.chain); err != nil {
			if _, err := exitRun("", "iptables", "-t", j.table, j.insert, j.from, "-j", j.chain); err != nil {
				return err
			}
		}
	}
	for _, r := range linuxServeRules(dev, nat.VPN) {
		if _, err := exitRun("", iptablesCmd("-C", r)...); err == nil {
			continue
		}
		if _, err := exitRun("", iptablesCmd("-A", r)...); err != nil {
			return err
		}
	}
	return nil
}

func exitServeDown(inst *meshInstance, dev string) error {
	exitForwarding.Lock()
	defer exitForwarding.Unlock()
	var errs []error
	if vpn := inst.meshSubnet(); vpn.IsValid() {
		for _, r := range linuxServeRules(dev, vpn) {
			if _, err := exitRun("", iptablesCmd("-D", r)...); err != nil && !notThere(err) &&
				!strings.Contains(err.Error(), "does a matching rule exist") {
				errs = append(errs, err)
			}
		}
	}
	delete(exitForwarding.by, inst.name())
	if len(exitForwarding.by) == 0 {
		for _, j := range linuxServeJumps {
			_, _ = exitRun("", "iptables", "-t", j.table, "-D", j.from, "-j", j.chain)
			_, _ = exitRun("", "iptables", "-t", j.table, "-F", j.chain)
			_, _ = exitRun("", "iptables", "-t", j.table, "-X", j.chain)
		}
		if exitForwarding.was == "0" {
			if err := writeProcSys("net/ipv4/ip_forward", "0"); err != nil {
				errs = append(errs, err)
			}
		}
		exitForwarding.was = ""
	}
	return errors.Join(errs...)
}

// Names through the exit are not tried on Linux: the fault this looks for
// is macOS's (exit_check.go).
func exitForeignDNS() error { return nil }

func exitCheckDNS(ctx context.Context) error { return nil }
