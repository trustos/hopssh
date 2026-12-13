package netlab

import (
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// TestExitNode: a machine of the network that the owner offers as an exit
// node carries another's internet traffic, so a server on the internet sees
// the exit's public address, while the mesh and the control plane still
// work. When the exit's agent or the user's own agent is gone, the user's
// internet is blocked, never sent direct, and comes back with it. Turned off
// from the dashboard, the traffic goes direct again and nothing is left.
func TestExitNode(t *testing.T) {
	l := newLab(t)
	x, u, rx, ru := l.twoHomes(Home, Home)
	web := l.host("web", inetPrefix+"50", l.inet)
	seen := whoAsks(web, inetPrefix+"50:80")

	if got := seen(u); got != ru.wan {
		t.Fatalf("before any exit node the internet sees %s as %q, want %s", u.Name, got, ru.wan)
	}

	start := time.Now()
	l.owner.Want(http.StatusOK, "PUT", "/api/networks/"+l.net.ID+"/nodes/"+x.NodeID+"/exit-node", e2etest.M{"offer": true}, nil)
	u.waitExitChoice(x, 4*time.Minute)
	l.report("%s offered, ready for %s after %s", x.Name, u.Name, time.Since(start).Round(time.Second))

	var r struct {
		Applied bool
		Error   string
	}
	l.must(u.local("POST", "/local/exit-node", map[string]any{"enrollment": labName, "via": x.NodeID}, &r))
	if !r.Applied {
		t.Logf("%s: choice not applied in full: %s", u.Name, r.Error) // no resolved in the lab: DNS cannot be set
	}
	through(u, seen, rx.wan, 30*time.Second, "through "+x.Name)
	tcp(u, x, 10*time.Second) // the mesh itself does not go through the exit
	bulkTo(u, web, inetPrefix+"50:81", 20<<20, time.Minute, "the internet through its exit node")

	// The user's agent crashes: its block stays, nothing goes direct.
	u.signal(syscall.SIGKILL)
	u.cmd.Wait()
	u.cmd = nil
	blocked(u, seen, 10*time.Second, "its agent crashed")
	u.run()
	through(u, seen, rx.wan, 2*time.Minute, "through "+x.Name+" after its agent restarted")

	// The exit's agent stops: the user's internet is blocked.
	x.stop()
	blocked(u, seen, 15*time.Second, "its exit node stopped")
	x.run()
	through(u, seen, rx.wan, 3*time.Minute, "through "+x.Name+" after it restarted")

	// The owner turns it off in the dashboard: the device learns it from a
	// heartbeat and goes direct, with nothing of the exit left behind.
	l.owner.Want(http.StatusOK, "PUT", "/api/networks/"+l.net.ID+"/nodes/"+u.NodeID+"/exit-node-use", e2etest.M{"via": ""}, nil)
	through(u, seen, ru.wan, 2*time.Minute, "direct after the dashboard turned it off")
	// Both families by name: an IPv6 route of the table outlived a flush.
	rules := u.sh("ip -4 rule; ip -6 rule")
	// An emptied table "does not exist" (exit status 2).
	table := u.sh("for f in -4 -6; do ip $f route show table 4873 2>/dev/null || true; done")
	if strings.Contains(rules, "4873") || strings.Contains(rules, "suppress_prefixlength") || strings.TrimSpace(table) != "" {
		t.Errorf("%s: exit routing left after it was turned off:\n%s%s", u.Name, rules, table)
	}
}

// whoAsks runs a server on n at addr that answers each connection with the
// address it came from. It returns how that server sees a machine: "" when
// the machine cannot reach it.
func whoAsks(n *Node, addr string) func(*Agent) string {
	ln := n.Listen(addr)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			c.Write([]byte(host))
			c.Close()
		}
	}()
	return func(a *Agent) string {
		c, err := a.Dial("tcp", addr, 3*time.Second)
		if err != nil {
			return ""
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		b, _ := io.ReadAll(c)
		return string(b)
	}
}

// through requires that the server of seen sees a as from within the time
// given.
func through(a *Agent, seen func(*Agent) string, from string, within time.Duration, what string) {
	a.l.t.Helper()
	start := time.Now()
	var got string
	for time.Since(start) < within {
		if got = seen(a); got == from {
			a.l.report("%s seen as %s (%s) after %s", a.Name, from, what, time.Since(start).Round(100*time.Millisecond))
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	a.l.t.Fatalf("%s: seen as %q after %s, want %s (%s)", a.Name, got, within, from, what)
}

// blocked requires that a does not reach the server of seen for d, neither
// through an exit or a gateway nor directly.
func blocked(a *Agent, seen func(*Agent) string, d time.Duration, why string) {
	a.l.t.Helper()
	for start := time.Now(); time.Since(start) < d; time.Sleep(500 * time.Millisecond) {
		if got := seen(a); got != "" {
			a.l.t.Fatalf("%s got through as %s after %s, although %s", a.Name, got, time.Since(start).Round(100*time.Millisecond), why)
		}
	}
	a.l.report("%s blocked for %s: %s", a.Name, d, why)
}

// bulkTo requires that a can send n bytes to a server on n2 at addr; to
// says where that is.
func bulkTo(a *Agent, n2 *Node, addr string, n int64, within time.Duration, to string) {
	a.l.t.Helper()
	ln := n2.Listen(addr)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if got, _ := io.Copy(io.Discard, c); got == n {
			c.Write([]byte("ok"))
		}
	}()
	c, err := a.Dial("tcp", ln.Addr().String(), 10*time.Second)
	a.l.must(err)
	defer c.Close()
	start := time.Now()
	c.SetDeadline(start.Add(within))
	_, err = io.CopyN(c, zeroes{}, n)
	if err == nil {
		c.(*net.TCPConn).CloseWrite()
		_, err = io.ReadFull(c, make([]byte, 2))
	}
	if err != nil {
		a.l.t.Fatalf("%s could not send %d MB to %s within %s: %v", a.Name, n>>20, to, within, err)
	}
	took := time.Since(start)
	a.l.report("%s -> %s: %d MB in %s, %.0f Mbit/s", a.Name, to, n>>20, took.Round(10*time.Millisecond), float64(n)*8/1e6/took.Seconds())
}

// waitExitChoice waits until a may choose exit as its exit node.
func (a *Agent) waitExitChoice(exit *Agent, within time.Duration) {
	a.l.t.Helper()
	type exitNode struct {
		Offered, Serving bool
		Reason           string
		Choices          []struct{ NodeID, State string }
	}
	var st struct {
		Enrollments []struct{ ExitNode *exitNode }
	}
	ready := func() bool {
		if err := a.local("GET", "/local/status", nil, &st); err != nil || len(st.Enrollments) != 1 || st.Enrollments[0].ExitNode == nil {
			return false
		}
		for _, c := range st.Enrollments[0].ExitNode.Choices {
			if c.NodeID == exit.NodeID && c.State == "ready" {
				return true
			}
		}
		return false
	}
	for start := time.Now(); time.Since(start) < within; time.Sleep(time.Second) {
		if ready() {
			return
		}
	}
	var xs struct {
		Enrollments []struct{ ExitNode *exitNode }
	}
	exit.local("GET", "/local/status", nil, &xs)
	var said any = xs.Enrollments
	if len(xs.Enrollments) == 1 && xs.Enrollments[0].ExitNode != nil {
		said = *xs.Enrollments[0].ExitNode
	}
	a.l.t.Fatalf("%s cannot choose %s as its exit node after %s; %s says %+v", a.Name, exit.Name, within, exit.Name, said)
}
