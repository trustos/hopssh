//go:build !windows

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/slackhq/nebula/cert"

	"github.com/trustos/hopssh/internal/e2etest"
)

// exitStatus is the exit part of an enrollment's /local/status.
type exitStatus struct {
	Offered, Serving          bool
	Reason, Via, State, Error string
	Choices                   []struct{ NodeID, Name, State string }
}

func (a *agent) exitNode(name string) exitStatus {
	a.t.Helper()
	var out struct {
		Enrollments []struct {
			Name     string
			ExitNode *exitStatus
		}
	}
	a.want(http.StatusOK, "GET", "/local/status", nil, &out)
	for _, e := range out.Enrollments {
		if e.Name == name && e.ExitNode != nil {
			return *e.ExitNode
		}
	}
	return exitStatus{}
}

// unsafeNetworks are the unsafe networks of the certificate on disk.
func (a *agent) unsafeNetworks(name string) []string {
	a.t.Helper()
	c, _, err := cert.UnmarshalCertificateFromPEM([]byte(a.read(name, "node.crt") + "\n"))
	if err != nil {
		a.t.Fatal(err)
	}
	var out []string
	for _, p := range c.UnsafeNetworks() {
		out = append(out, p.String())
	}
	return out
}

// TestE2E_ExitNode_InApp: the real server and two real agents, in-app
// (docs/wiki/decisions/exit-nodes.md). An offer from the dashboard reaches
// the agent, which renews its cert to one with 0.0.0.0/0 and says why it
// does not forward (decision 7: an in-app network has no system interface);
// the other agent lists it as an exit, and its choice is saved and reaches
// the dashboard even though it can't be used here; the dashboard's "none"
// reaches the agent; a withdrawal takes 0.0.0.0/0 out of the cert. Routing
// through an exit needs root and kernel TUN: internal/netlab.
func TestE2E_ExitNode_InApp(t *testing.T) {
	if agentTunMode() == "kernel" {
		t.Skip("as root the agents would send this machine's internet through each other; internal/netlab tests exit nodes in kernel mode")
	}
	s := e2etest.Start(t)
	owner := s.Register("owner")
	n := owner.CreateNetwork("home")
	a, b := newAgent(t), newAgent(t)
	aID := a.enroll(s, owner, n.ID, "home")
	bID := b.enroll(s, owner, n.ID, "home")
	exitOf := func(id string) string {
		if x := owner.Nodes(n.ID)[id].Exit; x != nil {
			return x.Reason + "|" + x.Via + "|" + x.State
		}
		return ""
	}

	owner.Want(http.StatusOK, "PUT", nodePath(n.ID, aID)+"/exit-node", M{"offer": true}, nil)
	start := time.Now()
	e2etest.Within(t, 4*time.Minute, "the dashboard to say why the offered node does not forward", func() bool {
		x := owner.Nodes(n.ID)[aID].Exit
		return x != nil && x.Offer && !x.Ready && x.Reason == "userspace"
	})
	t.Logf("offer to the agent's answer: %v", time.Since(start).Round(time.Second))
	if nets := a.unsafeNetworks("home"); !slices.Contains(nets, "0.0.0.0/0") {
		t.Errorf("the offered node's cert has unsafe networks %v, want 0.0.0.0/0", nets)
	}
	if st := a.exitNode("home"); !st.Offered || st.Serving || st.Reason != "userspace" {
		t.Errorf("the offered node's status: %+v, want offered, not serving, reason userspace", st)
	}

	e2etest.Within(t, 2*time.Minute, "the other node to list the exit", func() bool {
		return slices.ContainsFunc(b.exitNode("home").Choices, func(c struct{ NodeID, Name, State string }) bool {
			return c.NodeID == aID && c.State == "offline"
		})
	})
	var chose struct {
		Applied bool
		Error   string
	}
	b.want(http.StatusOK, "POST", "/local/exit-node", M{"enrollment": "home", "via": aID}, &chose)
	if chose.Applied || !strings.Contains(chose.Error, "inside the app") {
		t.Errorf("choosing an exit in-app: %+v, want not applied, the error saying the network runs inside the app", chose)
	}
	if st := b.exitNode("home"); st.Via != aID || st.State != "failed" {
		t.Errorf("the choosing node's status: %+v, want via %s, state failed", st, aID)
	}
	e2etest.Within(t, 2*time.Minute, "the dashboard to show the device's choice", func() bool {
		return exitOf(bID) == "|"+aID+"|offline"
	})

	owner.Want(http.StatusOK, "PUT", nodePath(n.ID, bID)+"/exit-node-use", M{"via": ""}, nil)
	e2etest.Within(t, 2*time.Minute, "the device to drop the choice the dashboard took away", func() bool {
		st := b.exitNode("home")
		return st.Via == "" && st.State == ""
	})

	owner.Want(http.StatusOK, "PUT", nodePath(n.ID, aID)+"/exit-node", M{"offer": false}, nil)
	e2etest.Within(t, 4*time.Minute, "the withdrawn node's cert to lose 0.0.0.0/0", func() bool {
		return !slices.Contains(a.unsafeNetworks("home"), "0.0.0.0/0") && !a.exitNode("home").Offered
	})
	e2etest.Within(t, 2*time.Minute, "the other node to list no exit", func() bool {
		return len(b.exitNode("home").Choices) == 0
	})
	if got := exitOf(aID) + exitOf(bID); got != "" {
		t.Errorf("the dashboard still shows exit settings: %q", got)
	}
}
