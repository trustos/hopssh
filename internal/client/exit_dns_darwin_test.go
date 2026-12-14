//go:build darwin

package client

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// On a Mac with Internet Sharing on, mDNSResponder answers DNS on *:53, UDP
// and TCP. The exit's forwarder binds port 53 on the device's VPN address
// beside it; without SO_REUSEADDR the UDP bind fails with "address already
// in use", and the exit reports "failed" and serves nobody (seen on a Mac
// mini, 2026-12-15).
func TestExitDNSBindsBesideAWildcardListener(t *testing.T) {
	var (
		wildUDP net.PacketConn
		wildTCP net.Listener
		port    int
	)
	// A free port that is free for both UDP and TCP on the wildcard.
	for i := 0; i < 20 && wildTCP == nil; i++ {
		pc, err := net.ListenPacket("udp4", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		p := pc.LocalAddr().(*net.UDPAddr).Port
		ln, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", p))
		if err != nil {
			pc.Close()
			continue
		}
		wildUDP, wildTCP, port = pc, ln, p
	}
	if wildTCP == nil {
		t.Fatal("no port free for both UDP and TCP")
	}
	defer wildUDP.Close()
	defer wildTCP.Close()

	answer := net.ParseIP("192.0.2.53")
	h := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Answer = append(m.Answer, &dns.A{
			Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 1},
			A:   answer,
		})
		_ = w.WriteMsg(m)
	})
	addr := net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
	s, err := listenExitDNS(addr, h)
	if err != nil {
		t.Fatalf("the forwarder could not bind %s beside a wildcard listener on the same port: %v", addr, err)
	}
	defer s.shutdown()

	for _, network := range []string{"udp", "tcp"} {
		q := new(dns.Msg)
		q.SetQuestion("example.test.", dns.TypeA)
		c := &dns.Client{Net: network, Timeout: 3 * time.Second}
		resp, _, err := c.Exchange(q, addr)
		if err != nil {
			t.Fatalf("%s query to %s: %v", network, addr, err)
		}
		if len(resp.Answer) != 1 || !resp.Answer[0].(*dns.A).A.Equal(answer) {
			t.Fatalf("%s query to %s was not answered by the forwarder: %v", network, addr, resp.Answer)
		}
	}
}
