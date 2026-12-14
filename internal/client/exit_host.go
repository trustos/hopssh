package client

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/trustos/hopssh/internal/nebulacfg"
)

// What exits need of the host: commands with a time limit, the interface to
// the internet, and connections to the control plane that do not go through
// the exit.

// exitExec runs a command; tests replace it.
var exitExec = func(ctx context.Context, input string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	return cmd.CombinedOutput()
}

// exitRun runs args, with input on its stdin when not "", for at most 10 s
// (the callers hold startMu).
func exitRun(input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exitExec(ctx, input, args[0], args[1:]...)
	if err != nil {
		return string(out), fmt.Errorf("%s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// exitRunAll runs each command; it goes on after a failure, and returns
// them all.
func exitRunAll(cmds [][]string) error {
	var errs []string
	for _, c := range cmds {
		if _, err := exitRun("", c...); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// physicalInterface is the interface this device reaches host by, as if no
// exit were used: while one is, the routes the system has would name the
// network's own.
func physicalInterface(host string) (string, error) {
	if !exitInUse() {
		return nebulacfg.DetectPhysicalInterface(host)
	}
	return exitPhysicalInterface(host)
}

// subnetInterface is the interface this device reaches a served subnet by: the
// route to the subnet's own range, as DetectPhysicalInterface finds it. Not
// physicalInterface: while an exit is in use that returns the default route's
// interface, and a subnet on another interface does not follow the default
// route — pf would rewrite on the wrong interface and the source would stay
// the mesh address, so the LAN host has no way back.
func subnetInterface(subnet string) (string, error) {
	return nebulacfg.DetectPhysicalInterface(subnet)
}

// interfaceWithIP names the interface that has ip.
func interfaceWithIP(ip net.IP) (string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", fmt.Errorf("list interfaces: %w", err)
	}
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
				return iface.Name, nil
			}
		}
	}
	return "", fmt.Errorf("no interface has %s", ip)
}

// controlPlaneTransport is the transport of the agent's requests to the
// control plane. A fresh connection each time: one kept from before a
// network change times out for minutes. Its connections do not go through
// an exit, which may be gone: the device must still learn that it should
// use another.
func controlPlaneTransport() *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true,
		DialContext:       exitBypassDial,
	}
}

// cpAddrs are the last addresses the control plane's names resolved to:
// while an exit is used the system resolves through it, and while it is
// gone, not at all.
var cpAddrs struct {
	sync.Mutex
	m map[string][]string
}

// exitBypassDial dials address; while an exit is used, by the physical
// interface (exitBypassControl), and with the last addresses its name
// resolved to when it no longer resolves.
func exitBypassDial(ctx context.Context, network, address string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !exitInUse() {
		return d.DialContext(ctx, network, address)
	}
	d.Control = exitBypassControl
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		resolved, err := net.DefaultResolver.LookupHost(rctx, host)
		cancel()
		cpAddrs.Lock()
		if err == nil && len(resolved) > 0 {
			if cpAddrs.m == nil {
				cpAddrs.m = map[string][]string{}
			}
			cpAddrs.m[host] = resolved
		}
		addrs = cpAddrs.m[host]
		cpAddrs.Unlock()
		if len(addrs) == 0 {
			return nil, fmt.Errorf("resolve %s: %v", host, err)
		}
	}
	var last error
	for _, a := range addrs {
		c, err := d.DialContext(ctx, network, net.JoinHostPort(a, port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// rememberControlPlane resolves the control plane's name while it still
// can, before an exit takes the system's DNS.
func rememberControlPlane(endpoint string) {
	host := extractHost(endpoint)
	if host == "" || net.ParseIP(host) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if resolved, err := net.DefaultResolver.LookupHost(ctx, host); err == nil && len(resolved) > 0 {
		cpAddrs.Lock()
		if cpAddrs.m == nil {
			cpAddrs.m = map[string][]string{}
		}
		cpAddrs.m[host] = resolved
		cpAddrs.Unlock()
	}
}
