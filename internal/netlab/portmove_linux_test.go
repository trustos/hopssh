package netlab

import (
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// Two machines of one home. Its router opens one port for one machine, refuses
// it to the other, and remembers a quiet connection for two minutes. One of them
// leaves the house. The other one's port is its own, so nothing that the router
// remembers leads to it, and the two meet there at once.
//
// Seen on 2026-12-29, when every machine asked for port 4242: the port went from
// the one that had left to the one that stayed, old connections followed the one
// that had left, and 90 minutes later the two were still on the relay.
func TestPortMovesToTheOther(t *testing.T) {
	l := newLab(t)
	home := l.router("home", inetPrefix+"21", "192.168.1.1", Home, l.inet)
	home.natTimeout(120)
	home.refuses = true
	office := l.router("office", inetPrefix+"22", "192.168.2.1", Home, l.inet)
	mapped := func(x *Agent) func() bool {
		return func() bool { return strings.Contains(x.log.String(), "portmap: established public mapping") }
	}
	// Both use port 4242 inside. The one that stays is there first, so what it
	// sends leaves the router under 4242 too. The router opens ports only from
	// then on, so the one that leaves gets the port it asks for.
	a := l.join(l.host("stays", "192.168.1.50", home.lan))
	home.natPMP()
	b := l.join(l.host("leaves", "192.168.1.51", home.lan))
	e2etest.Within(t, 30*time.Second, "the port of the one that leaves", mapped(b))
	// Not required here: what counts is the path after the move.
	for start := time.Now(); !mapped(a)() && time.Since(start) < 40*time.Second; time.Sleep(time.Second) {
	}
	l.report("the one that stays has a port of its own: %v", mapped(a)())
	tcp(a, b, time.Minute)
	want(a, b, "direct 192.168.1.51:", time.Minute)

	b.unplug("eth0")
	b.plug("eth0", "192.168.2.50", office.lan)
	moved := time.Now()
	reached := b.reaches(a, time.Minute)
	l.report("after the move: connected %v after %s", reached, time.Since(moved).Round(time.Second))
	for {
		there, back := b.path(a), a.path(b)
		if strings.HasPrefix(there, "direct "+inetPrefix+"21:") && strings.HasPrefix(back, "direct "+inetPrefix+"22:") {
			l.report("%s and %s, %s after the move", there, back, time.Since(moved).Round(time.Second))
			return
		}
		if time.Since(moved) > time.Minute {
			t.Logf("server, relay lines:\n%s", relayLines(l.server.log.Tail(100000)))
			t.Logf("router:\n%s", home.sh("nft list chain ip nat pre; grep 'dport=4242' /proc/net/nf_conntrack || true"))
			t.Fatalf("not direct a minute after the move: %q and %q", there, back)
		}
		time.Sleep(time.Second)
	}
}

// A laptop leaves the house and no direct path is left: the router still sends
// what comes for the other machine to the laptop's old address. The server's
// request for a relay goes there too and is lost, and the laptop asks for one
// itself. Without the change in patches/relays.patch the two never met again
// (10 of 10 runs on 2026-12-29, 2 minutes each).
func TestRelayAfterMove(t *testing.T) {
	l := newLab(t)
	home := l.router("home", inetPrefix+"21", "192.168.1.1", Home, l.inet)
	home.natTimeout(120)
	office := l.router("office", inetPrefix+"22", "192.168.2.1", Home, l.inet)
	ag := l.joinAll(l.host("stays", "192.168.1.50", home.lan), l.host("leaves", "192.168.1.51", home.lan))
	a, b := ag[0], ag[1]
	home.sh("nft flush chain ip nat pre; nft add rule ip nat pre iifname wan udp dport 4242 dnat to 192.168.1.51:4242")
	tcp(a, b, time.Minute)
	want(a, b, "direct 192.168.1.51:", time.Minute)

	b.unplug("eth0")
	b.plug("eth0", "192.168.2.50", office.lan)
	start := time.Now()
	if !b.reaches(a, time.Minute) {
		t.Fatalf("no connection a minute after the move; the server on relays:\n%s", relayLines(l.server.log.Tail(100000)))
	}
	l.report("connected %s after the move, path %s", time.Since(start).Round(100*time.Millisecond), b.path(a))
}

// A laptop comes to another network whose router opens ports too: it asks that
// router, not the one it left.
func TestNewRouterIsAsked(t *testing.T) {
	l := newLab(t)
	home := l.router("home", inetPrefix+"21", "192.168.1.1", Home, l.inet)
	office := l.router("office", inetPrefix+"22", "192.168.2.1", Home, l.inet)
	home.natPMP()
	office.natPMP()
	b := l.joinAll(l.host("leaves", "192.168.1.51", home.lan))[0]
	opened := func(r *Router, within time.Duration) bool {
		for start := time.Now(); time.Since(start) < within; time.Sleep(time.Second) {
			if strings.Contains(r.sh("nft list chain ip nat pre"), "dnat to 192.168.") {
				return true
			}
		}
		return false
	}
	if !opened(home, 30*time.Second) {
		t.Fatal("no port at home")
	}
	b.unplug("eth0")
	b.plug("eth0", "192.168.2.50", office.lan)
	start := time.Now()
	if !opened(office, time.Minute) {
		t.Fatal("the office router was not asked for a port within a minute")
	}
	l.report("the office router opened a port %s after the move", time.Since(start).Round(time.Second))
}

// relayLines is what a log says about setting up relays, without the repeats.
func relayLines(log string) string {
	var out []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "Relay") || strings.Contains(line, "relay") || strings.Contains(line, "Handshake message received") || strings.Contains(line, "Close tunnel") {
			out = append(out, line)
		}
	}
	return strings.Join(out[:min(len(out), 80)], "\n")
}
