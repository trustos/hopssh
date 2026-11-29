package client

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

// TestE2E_RebindWhileSending: a sends to b while its UDP socket is rebound,
// as the agent does on every network change. Nebula counts the rebinds so
// that each tunnel asks the lighthouse again afterwards; the sending threads
// read that count while RebindUDPServer wrote it, and read and wrote each
// tunnel's copy of it, with nothing between them (upstream v1.12.0 too). Under -race that failed whatever test was sending
// when the network of the machine changed: TestE2E_UDPKeepsSending in the
// release gate of 2026-11-29. Without -race this only shows that sending
// goes on.
func TestE2E_RebindWhileSending(t *testing.T) {
	a, ipB := firewallPair(t, agentFirewallFile(t, firewallPresetAll), agentFirewallFile(t, firewallPresetAll))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := a.currentSvc().(meshDialer).DialContext(ctx, "udp", ipB+":9")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctrl := a.control()
	b := netip.MustParseAddr(ipB)
	taken := 0
	for i := 0; i < 200; i++ {
		if i%10 == 0 {
			ctrl.RebindUDPServer()
		}
		// A second sender to the same peer, as the path loop and the
		// connection manager are: each tunnel keeps the count it last saw,
		// and every sender read and wrote that with nothing between them.
		ctrl.ProbeEndpoint(b, netip.AddrPort{})
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		// An answer to an earlier datagram ("refused") is no failure.
		if _, err := conn.Write([]byte("x")); err == nil {
			taken++
		}
		time.Sleep(time.Millisecond)
	}
	if taken < 50 {
		t.Fatalf("%d of 200 datagrams were taken", taken)
	}
}
