package netlab

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// forward makes the router send what comes in on an outside port to one machine,
// in place of whatever it sent there before: a mapping whose lease went from one
// machine to another. As on a real router, connections it already knows stay
// where they were.
func (r *Router) forward(out int, host string) {
	r.l.t.Helper()
	r.sh(fmt.Sprintf("nft flush chain ip nat pre; nft add rule ip nat pre iifname wan udp dport %d dnat to %s:4242", out, host))
}

// Two machines of one home both use port 4242. The one that has it outside too
// leaves the house, and the port goes to the other one later, when the lease has
// run out. From then on there is a direct path.
//
// Seen on 2026-12-29: 90 minutes later the two were still on the relay.
func TestPortMovesToTheOther(t *testing.T) {
	for _, c := range []struct {
		remembers int // seconds the home router keeps a quiet UDP connection
		quiet     time.Duration
	}{{30, 0}, {120, 0}, {120, 45 * time.Second}, {120, 150 * time.Second}} {
		quiet := c.quiet
		t.Run(fmt.Sprintf("remembers %ds quiet %s", c.remembers, quiet), func(t *testing.T) {
			l := newLab(t)
			home := l.router("home", inetPrefix+"21", "192.168.1.1", Home, l.inet)
			home.natTimeout(c.remembers)
			office := l.router("office", inetPrefix+"22", "192.168.2.1", Home, l.inet)
			ag := l.joinAll(l.host("stays", "192.168.1.50", home.lan), l.host("leaves", "192.168.1.51", home.lan))
			a, b := ag[0], ag[1]
			home.forward(4242, "192.168.1.51")
			tcp(a, b, time.Minute)
			want(a, b, "direct 192.168.1.51:", time.Minute)

			b.unplug("eth0")
			b.plug("eth0", "192.168.2.50", office.lan)
			if !b.reaches(a, 2*time.Minute) {
				t.Logf("server, relay lines:\n%s", relayLines(l.server.log.Tail(100000)))
				t.Fatal("no connection at all, not even over the relay, 2 minutes after the move")
			}
			time.Sleep(90 * time.Second)
			l.report("the port still leads to the one that left: %s | %s", b.path(a), a.path(b))
			before := home.sh("grep -c . /proc/net/nf_conntrack 2>/dev/null; grep 'dport=4242' /proc/net/nf_conntrack || true")

			home.forward(4242, "192.168.1.50")
			if quiet > 0 { // silence from the office: does the router forget the old connection?
				office.line.cut.Store(true)
				time.Sleep(quiet)
				office.line.cut.Store(false)
			}
			start, got := time.Now(), ""
			for time.Since(start) < 2*time.Minute {
				if got = b.path(a); strings.HasPrefix(got, "direct") {
					break
				}
				time.Sleep(time.Second)
			}
			l.report("the port leads to the other one, remembers %ds, quiet %s: %s after %s", c.remembers, quiet, got, time.Since(start).Round(time.Second))
			t.Logf("router before:\n%s\nrouter after:\n%s", before, home.sh("grep 'dport=4242' /proc/net/nf_conntrack || true"))
			if !strings.HasPrefix(got, "direct") {
				t.Errorf("still %s 2 minutes after the port was free", got)
			}
		})
	}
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
	if !opened(office, 2*time.Minute) {
		t.Error("the office router was not asked for a port within 2 minutes")
	}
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
