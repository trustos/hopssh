package client

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

// An exit answers the DNS of the devices that use it (decision 4), on its
// address in the network, port 53: the network's own names from the
// lighthouse, the rest from the resolver the exit itself uses.

type exitDNSServer struct {
	udp, tcp *dns.Server
}

var exitDNSServers struct {
	sync.Mutex
	m map[string]*exitDNSServer // by instance name
}

// exitDNSResolvConf is where the exit finds its own resolver; tests change
// it.
var exitDNSResolvConf = "/etc/resolv.conf"

// startExitDNS starts the forwarder of inst on its address in the network,
// unless it runs.
func startExitDNS(inst *meshInstance, k *kernelTunMeshService) error {
	ip := inst.meshIP()
	if net.ParseIP(ip) == nil {
		return errors.New("the device's address in the network is not known")
	}
	exitDNSServers.Lock()
	defer exitDNSServers.Unlock()
	if _, ok := exitDNSServers.m[inst.name()]; ok {
		return nil
	}
	h := &exitDNSHandler{inst: inst}
	s, err := listenExitDNS(net.JoinHostPort(ip, fmt.Sprint(exitDNSPort)), h)
	if err != nil {
		return fmt.Errorf("DNS for the devices that use this exit: %w", err)
	}
	if exitDNSServers.m == nil {
		exitDNSServers.m = map[string]*exitDNSServer{}
	}
	exitDNSServers.m[inst.name()] = s
	log.Printf("[exit %s] answering DNS on %s", inst.name(), ip)
	return nil
}

// exitDNSReuseAddr sets SO_REUSEADDR on the forwarder's sockets on macOS.
// A Mac with Internet Sharing on has mDNSResponder answering DNS on *:53;
// without the option the bind of port 53 on the VPN address beside it fails
// with "address already in use", and the exit serves nobody. On BSD the
// option lets a socket bind a specific address beside a wildcard one (the
// more specific socket gets the packets); it does not let two sockets share
// the same address and port. Linux keeps its own rules (there the other
// socket would need the option too), so it is left as it was.
var exitDNSReuseAddr = runtime.GOOS == "darwin"

// listenExitDNS serves h on addr, UDP and TCP; it returns once both listen,
// or with the error of the one that could not.
func listenExitDNS(addr string, h dns.Handler) (*exitDNSServer, error) {
	s := &exitDNSServer{}
	for _, network := range []string{"udp", "tcp"} {
		started := make(chan struct{})
		failed := make(chan error, 1)
		srv := &dns.Server{
			Addr: addr, Net: network, Handler: h, ReuseAddr: exitDNSReuseAddr,
			ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
			NotifyStartedFunc: func() { close(started) },
		}
		go func() { failed <- srv.ListenAndServe() }()
		select {
		case <-started:
		case err := <-failed:
			s.shutdown()
			return nil, fmt.Errorf("%s %s: %w", network, addr, err)
		case <-time.After(5 * time.Second):
			_ = srv.Shutdown()
			s.shutdown()
			return nil, fmt.Errorf("%s %s: does not start", network, addr)
		}
		if network == "udp" {
			s.udp = srv
		} else {
			s.tcp = srv
		}
	}
	return s, nil
}

func (s *exitDNSServer) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if s.udp != nil {
		_ = s.udp.ShutdownContext(ctx)
	}
	if s.tcp != nil {
		_ = s.tcp.ShutdownContext(ctx)
	}
}

// stopExitDNS stops the forwarder of inst, if it runs.
func stopExitDNS(inst *meshInstance) {
	exitDNSServers.Lock()
	s := exitDNSServers.m[inst.name()]
	delete(exitDNSServers.m, inst.name())
	exitDNSServers.Unlock()
	if s != nil {
		s.shutdown()
	}
}

type exitDNSHandler struct {
	inst *meshInstance
}

func (h *exitDNSHandler) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	network := "udp"
	if _, ok := w.LocalAddr().(*net.TCPAddr); ok {
		network = "tcp"
	}
	resp, err := exitDNSForward(r, exitDNSUpstreams(h.inst, r), network)
	if err != nil {
		m := new(dns.Msg)
		m.SetRcode(r, dns.RcodeServerFailure)
		_ = w.WriteMsg(m)
		return
	}
	_ = w.WriteMsg(resp)
}

// exitDNSUpstreams are the servers to ask for r: the lighthouse for the
// network's own names, else the exit's own resolvers.
func exitDNSUpstreams(inst *meshInstance, r *dns.Msg) []string {
	if len(r.Question) == 1 {
		if cfg := readDNSConfig(inst); cfg != nil && inMeshDomain(r.Question[0].Name, cfg.Domain) {
			return []string{cfg.ServerAddr}
		}
	}
	cc, err := dns.ClientConfigFromFile(exitDNSResolvConf)
	if err != nil || len(cc.Servers) == 0 {
		return nil
	}
	var out []string
	for _, s := range cc.Servers {
		out = append(out, net.JoinHostPort(s, cc.Port))
	}
	return out
}

// inMeshDomain reports whether the query name is domain or below it.
func inMeshDomain(name, domain string) bool {
	name = strings.ToLower(dns.Fqdn(name))
	domain = strings.ToLower(dns.Fqdn(strings.TrimPrefix(domain, ".")))
	return name == domain || strings.HasSuffix(name, "."+domain)
}

// exitDNSForward asks each upstream in turn, over network; a truncated
// answer over UDP is asked again over TCP.
func exitDNSForward(r *dns.Msg, upstreams []string, network string) (*dns.Msg, error) {
	if len(upstreams) == 0 {
		return nil, errors.New("no resolver")
	}
	var last error
	for _, up := range upstreams {
		c := &dns.Client{Net: network, Timeout: 3 * time.Second}
		resp, _, err := c.Exchange(r, up)
		if err == nil && resp.Truncated && network == "udp" {
			c.Net = "tcp"
			resp, _, err = c.Exchange(r, up)
		}
		if err == nil {
			return resp, nil
		}
		last = err
	}
	return nil, last
}
