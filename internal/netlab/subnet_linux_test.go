package netlab

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// TestSubnetRoute: a machine of the network that the owner approves as the
// gateway of its home's LAN (docs/wiki/decisions/subnet-routes.md) lets
// another machine reach a host there that runs no agent: the gateway's
// firewall lets the traffic in, and the host sees it come from the gateway.
// When the gateway's agent stops the traffic is lost, and it comes back with
// the agent. Taken away in the dashboard, the route leaves the other machine
// and the gateway's NAT goes.
func TestSubnetRoute(t *testing.T) {
	l := newLab(t)
	const lan = "192.168.77.0/24"
	ru := l.router("router-u", inetPrefix+"21", "192.168.1.1", Home, l.inet)
	rg := l.router("router-g", inetPrefix+"22", "192.168.77.1", Home, l.inet)
	printer := l.host("printer", "192.168.77.60", rg.lan)
	ag := l.joinAll(l.host("u", "192.168.1.50", ru.lan), l.host("g", "192.168.77.50", rg.lan))
	u, g := ag[0], ag[1]
	seen := whoAsks(printer, "192.168.77.60:80")
	if got := seen(u); got != "" {
		t.Fatalf("before any route %s reaches the printer as %q", u.Name, got)
	}

	start := time.Now()
	l.owner.Want(http.StatusOK, "PUT", "/api/networks/"+l.net.ID+"/nodes/"+g.NodeID+"/routes", e2etest.M{"routes": []string{lan}}, nil)
	through(u, seen, "192.168.77.50", 4*time.Minute, "through "+g.Name)
	l.report("%s approved as the gateway of %s, reached from %s after %s", g.Name, lan, u.Name, time.Since(start).Round(time.Second))
	e2etest.Within(t, 2*time.Minute, "the dashboard to show the gateway forwarding", func() bool {
		x := l.owner.Nodes(l.net.ID)[g.NodeID].Subnets
		return x != nil && x.Serving && len(x.Pending) == 0 && slices.Equal(x.Routes, []string{lan})
	})
	tcp(u, g, 10*time.Second) // the mesh itself still works
	bulkTo(u, printer, "192.168.77.60:81", 20<<20, time.Minute, "the printer through its gateway")

	// The gateway's agent stops: the traffic is lost, and comes back with it.
	g.stop()
	blocked(u, seen, 10*time.Second, "its gateway stopped")
	g.run()
	through(u, seen, "192.168.77.50", 3*time.Minute, "through "+g.Name+" after it restarted")

	// The owner takes the route away: it leaves the other machine, and the
	// gateway forwards no more.
	l.owner.Want(http.StatusOK, "PUT", "/api/networks/"+l.net.ID+"/nodes/"+g.NodeID+"/routes", e2etest.M{"routes": []string{}}, nil)
	e2etest.Within(t, 2*time.Minute, u.Name+" to drop the route", func() bool {
		return strings.TrimSpace(u.sh("ip route show "+lan)) == ""
	})
	blocked(u, seen, 5*time.Second, "the route was taken away")
	e2etest.Within(t, 2*time.Minute, g.Name+" to take its NAT away", func() bool {
		return !strings.Contains(g.sh("iptables -t nat -S; iptables -S"), "HOPSSH")
	})
}
