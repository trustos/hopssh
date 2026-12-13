//go:build !windows

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// subnetsOnDisk is an agent's subnets.json.
func (a *agent) subnetsOnDisk(name string) (serve []string, routes []string) {
	a.t.Helper()
	b, err := os.ReadFile(a.file(name, "subnets.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		a.t.Fatal(err)
	}
	var s struct {
		Serve  []string
		Routes []struct{ Route, Via string }
	}
	if err := json.Unmarshal(b, &s); err != nil {
		a.t.Fatal(err)
	}
	for _, r := range s.Routes {
		routes = append(routes, r.Route+" via "+r.Via)
	}
	return s.Serve, routes
}

// TestE2E_SubnetRoutes_InApp: the real server and two real agents, in-app
// (docs/wiki/decisions/subnet-routes.md). Routes an admin approves reach
// the gateway, which renews its cert to one that carries them and says why
// it does not forward (decision 10: an in-app network has no system
// interface); the other agent gets them with the gateway's mesh address as
// the way; taking them away takes them out of both. Forwarding needs root
// and kernel TUN: internal/netlab.
func TestE2E_SubnetRoutes_InApp(t *testing.T) {
	if agentTunMode() == "kernel" {
		t.Skip("as root the agents would install the routes on this machine; internal/netlab tests subnet routes in kernel mode")
	}
	s := e2etest.Start(t)
	owner := s.Register("owner")
	n := owner.CreateNetwork("home")
	a, b := newAgent(t), newAgent(t)
	aID := a.enroll(s, owner, n.ID, "home")
	bID := b.enroll(s, owner, n.ID, "home")
	const route = "192.168.77.0/24"
	aIP := strings.Split(owner.Nodes(n.ID)[aID].NebulaIP, "/")[0]

	owner.Want(http.StatusOK, "PUT", nodePath(n.ID, aID)+"/routes", M{"routes": []string{"192.168.77.9/24"}}, nil)
	start := time.Now()
	e2etest.Within(t, 4*time.Minute, "the dashboard to say why the gateway does not forward", func() bool {
		x := owner.Nodes(n.ID)[aID].Subnets
		return x != nil && len(x.Pending) == 0 && !x.Serving && x.Reason == "userspace" && slices.Equal(x.Routes, []string{route})
	})
	t.Logf("approval to the agent's answer: %v", time.Since(start).Round(time.Second))
	if nets := a.unsafeNetworks("home"); !slices.Contains(nets, route) || slices.Contains(nets, "0.0.0.0/0") {
		t.Errorf("the gateway's cert has unsafe networks %v, want %s and not 0.0.0.0/0", nets, route)
	}
	if serve, _ := a.subnetsOnDisk("home"); !slices.Equal(serve, []string{route}) {
		t.Errorf("the gateway's subnets.json serves %v, want %s", serve, route)
	}
	e2etest.Within(t, 2*time.Minute, "the other node to get the route", func() bool {
		_, routes := b.subnetsOnDisk("home")
		return slices.Equal(routes, []string{route + " via " + aIP})
	})
	if x := owner.Nodes(n.ID)[bID].Subnets; x != nil && len(x.Routes) > 0 {
		t.Errorf("the other node shows routes of its own: %+v", x)
	}

	owner.Want(http.StatusOK, "PUT", nodePath(n.ID, aID)+"/routes", M{"routes": []string{}}, nil)
	e2etest.Within(t, 4*time.Minute, "the gateway's cert to lose the route", func() bool {
		serve, _ := a.subnetsOnDisk("home")
		return !slices.Contains(a.unsafeNetworks("home"), route) && len(serve) == 0
	})
	e2etest.Within(t, 2*time.Minute, "the other node to drop the route", func() bool {
		_, routes := b.subnetsOnDisk("home")
		return len(routes) == 0
	})
	if x := owner.Nodes(n.ID)[aID].Subnets; x != nil && len(x.Routes) > 0 {
		t.Errorf("the dashboard still shows routes: %+v", x)
	}
}
