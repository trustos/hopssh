package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestE2E_ReachTheLighthouse: on real Nebula, a network whose lighthouse
// answers is Connected, and stays so while nothing else is sent (the loop asks
// a quiet lighthouse; traffic alone is not enough on an idle network); it is
// not once the lighthouse is gone. The lighthouse is in no count, neither the
// app's nor the heartbeat's.
func TestE2E_ReachTheLighthouse(t *testing.T) {
	// Short timings, the same mechanism. Under -race a round trip through
	// Nebula takes up to about a second, so lost is four asks' worth.
	tick, ask, lost := reachTick, reachAskAfter, reachLostAfter
	reachTick, reachAskAfter, reachLostAfter = 200*time.Millisecond, time.Second, 4*time.Second
	t.Cleanup(func() { reachTick, reachAskAfter, reachLostAfter = tick, ask, lost })

	m := newE2EMesh(t)
	ip, port := e2eSubnet+"1", freeUDPPort(t)
	m.enroll("a", e2eSubnet+"6", freeUDPPort(t), time.Hour, nil)
	m.enroll("server", ip, port, time.Hour, nil)
	for name, change := range map[string][2]string{
		"a":      {"127.0.0.1:9", localUDP(port)},
		"server": {`am_lighthouse: false, hosts: ["` + ip + `"]`, "am_lighthouse: true"},
	} {
		file := filepath.Join(m.dir, name, "nebula.yaml")
		yaml, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(yaml), change[0]) {
			t.Fatalf("%s: %v", yaml, err)
		}
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(yaml), change[0], change[1])), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The last heartbeat of a.
	var beat atomic.Pointer[map[string]any]
	fn := func(body map[string]any) any {
		if body["nodeId"] == "node-a" {
			beat.Store(&body)
		}
		return map[string]any{}
	}
	m.onHeartbeat.Store(&fn)
	if err := m.c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := &localAPIServer{client: m.c, token: "test-token", events: newLocalEventHub()}
	api := localAuthMiddleware(srv.token, srv.routes())
	status := func() map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", "/local/status", nil)
		r.Header.Set("Authorization", "Bearer "+srv.token)
		r.RemoteAddr = "127.0.0.1:50000"
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("/local/status: %d %s", rec.Code, rec.Body)
		}
		var out struct {
			Enrollments []map[string]any `json:"enrollments"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, e := range out.Enrollments {
			if e["name"] == "a" {
				return e
			}
		}
		t.Fatalf("/local/status has no a: %s", rec.Body)
		return nil
	}
	lighthouse := func(e map[string]any) string {
		lh, _ := e["lighthouse"].(map[string]any)
		s, _ := lh["state"].(string)
		return s
	}

	within(t, 20*time.Second, "a to reach the lighthouse", func() bool {
		e := status()
		return e["connected"] == true && lighthouse(e) == reachReached
	})
	e := status()
	if e["peersDirect"] != float64(0) || e["peersRelayed"] != float64(0) {
		t.Errorf("the lighthouse was counted: direct %v relayed %v", e["peersDirect"], e["peersRelayed"])
	}
	beat.Store(nil)
	m.c.instances.get("a").signalHeartbeat()
	within(t, 10*time.Second, "a heartbeat with a's peers", func() bool {
		b := beat.Load()
		return b != nil && (*b)["peersDirect"] != nil
	})
	b := *beat.Load()
	if b["peersDirect"] != float64(0) || b["peersRelayed"] != float64(0) {
		t.Errorf("the heartbeat counted the lighthouse: direct %v relayed %v", b["peersDirect"], b["peersRelayed"])
	}
	// And it tells the server that a reaches its lighthouse, and for how long
	// (the test waited for it, so under a minute).
	lh, _ := b["lighthouse"].(map[string]any)
	held, isNum := lh["for"].(float64)
	if lh["state"] != reachReached || lh["since"] != nil || !isNum || held < 0 || held > 60 {
		t.Errorf("the heartbeat's lighthouse: %v; want reached, for under a minute", b["lighthouse"])
	}

	// Idle: nothing but what Nebula and the loop send. It must stay reached
	// for several times reachLostAfter.
	for end := time.Now().Add(3 * reachLostAfter); time.Now().Before(end); time.Sleep(reachTick) {
		if e := status(); e["connected"] != true {
			t.Fatalf("idle network went from Connected to %v (lighthouse %q)", e["connected"], lighthouse(e))
		}
	}

	// The lighthouse goes.
	if err := m.c.Disconnect(context.Background(), "server"); err != nil {
		t.Fatal(err)
	}
	within(t, 3*reachLostAfter, "a to notice the lighthouse is gone", func() bool {
		e := status()
		return e["connected"] == false && lighthouse(e) == reachUnreachable
	})
}
