package client

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

// TestE2E_PacketsWhileHandshaking: a sends to b while its tunnel to b is
// being set up, forty times over. Nebula keeps such packets and sends them
// once the tunnel is up; it read how many it kept without the lock they are
// added under (upstream v1.12.0 too). Under -race that failed whatever test
// sent while a handshake was being answered, about one run of
// TestE2E_BlockIncoming in twenty once its checks sent every quarter second
// (2026-11-28). Without -race this only shows that the tunnel comes back.
func TestE2E_PacketsWhileHandshaking(t *testing.T) {
	a, ipB := firewallPair(t, agentFirewallFile(t, firewallPresetAll), agentFirewallFile(t, firewallPresetAll))
	b := netip.MustParseAddr(ipB)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := a.currentSvc().(meshDialer).DialContext(ctx, "udp", ipB+":9")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for round := 0; round < 40; round++ {
		ctrl := a.control()
		if !ctrl.CloseTunnel(b, false) {
			t.Fatalf("round %d: a has no tunnel to b", round)
		}
		for end := time.Now().Add(20 * time.Second); ctrl.GetHostInfoByVpnAddr(b, false) == nil; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("round %d: a's tunnel to b did not come back", round)
			}
			// An answer to an earlier datagram ("refused") is no failure.
			_, _ = conn.Write([]byte("x"))
		}
	}
}
