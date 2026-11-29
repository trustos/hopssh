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
		// No tunnel to close is no failure: b starts handshakes of its own
		// (it answers the datagrams), and of two tunnels made at once one can
		// be gone again a moment later. Seen once in 35 runs on Linux under
		// load; which packet removed it was not shown.
		ctrl.CloseTunnel(b, false)
		start := time.Now()
		for pause := 3 * time.Second; ctrl.GetHostInfoByVpnAddr(b, false) == nil; time.Sleep(time.Millisecond) {
			waited := time.Since(start)
			if waited > 60*time.Second {
				t.Fatalf("round %d: a's tunnel to b did not come back", round)
			}
			// An attempt was given up after 1.1 s then (ten tries; 5 s
			// since, see nebulacfg.HandshakeRetries). A machine that takes
			// longer to answer never catches up while new attempts keep
			// coming: six of six runs failed here on six busy CPUs under
			// -race (2026-11-29). So stop sending for a while, as a program
			// would.
			if waited > pause {
				time.Sleep(3 * time.Second)
				pause += 6 * time.Second
			}
			// An answer to an earlier datagram ("refused") is no failure.
			_, _ = conn.Write([]byte("x"))
		}
	}
}
