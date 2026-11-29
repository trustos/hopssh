package client

import (
	"context"
	"testing"
	"time"
)

// TestE2E_UDPKeepsSending: a UDP socket on a userspace network sends 2 MB,
// a thousand bytes at a time. Nebula's service read each packet from the
// netstack and never released it, and the netstack counts a socket's
// unreleased packets against its send buffer: after about 340 kB every
// further write waited for ever (upstream v1.11.2; found 2026-11-29).
// Nothing in the product sends UDP this way yet; the tests do.
func TestE2E_UDPKeepsSending(t *testing.T) {
	a, ipB := firewallPair(t, agentFirewallFile(t, firewallPresetAll), agentFirewallFile(t, firewallPresetAll))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := a.currentSvc().(meshDialer).DialContext(ctx, "udp", ipB+":9")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	datagram := make([]byte, 1000)
	taken := 0
	for i := 0; i < 2000; i++ {
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		// An answer to an earlier datagram ("refused") is no failure.
		_, err := conn.Write(datagram)
		if te, ok := err.(interface{ Timeout() bool }); ok && te.Timeout() {
			t.Fatalf("datagram %d was not taken within 5 s: %v", i, err)
		}
		if err == nil {
			taken++
		}
		time.Sleep(200 * time.Microsecond)
	}
	// Without this a socket that refuses every write at once would pass.
	// About 1430 are taken (the rest report a refusal); 343 without the fix.
	if taken < 600 {
		t.Fatalf("%d of 2000 datagrams were taken", taken)
	}
	t.Logf("%d of 2000 datagrams taken", taken)
}
