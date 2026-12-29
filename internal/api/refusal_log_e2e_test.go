//go:build !windows

package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// TestE2E_RefusalsAreLogged: the server's log says which device is refused,
// from where and why, once, and never holds the token. The caller is told
// the same whatever the reason.
func TestE2E_RefusalsAreLogged(t *testing.T) {
	h := newHousehold(t)
	const wrong = "5ec7e75ec7e75ec7e75ec7e7"
	for _, endpoint := range []string{"heartbeat", "renew"} {
		box, gone, bare := h.owner.Enroll(h.net.ID, endpoint+"-box"), h.owner.Enroll(h.net.ID, endpoint+"-gone"), h.owner.Enroll(h.net.ID, endpoint+"-bare")
		h.owner.Want(204, "DELETE", h.url("/nodes/%s", gone.NodeID), nil, nil)
		for _, c := range []struct{ nodeID, token, reason string }{
			{box.NodeID, wrong, "wrong token"},
			{gone.NodeID, gone.AgentToken, "unknown node"},
			{bare.NodeID, "", "no token"},
		} {
			caller := h.s.Anonymous() // each has an address of its own, sent as the proxy does
			caller.Token = c.token
			for i := 0; i < 3; i++ {
				if s, body := caller.Do("POST", "/api/"+endpoint, M{"nodeId": c.nodeID}); s != 401 || string(body) != "unauthorized\n" {
					t.Errorf("%s, %s: HTTP %d %q", endpoint, c.reason, s, body)
				}
			}
			want := fmt.Sprintf("[%s] refused: node %s from %s: %s\n", endpoint, c.nodeID[:8], caller.IP, c.reason)
			e2etest.Within(t, 5*time.Second, "the log to hold "+want, func() bool { return strings.Contains(h.s.Log(), want) })
			if n := strings.Count(h.s.Log(), "refused: node "+c.nodeID[:8]); n != 1 {
				t.Errorf("%s, %s: %d lines for three refusals, want 1", endpoint, c.reason, n)
			}
			if c.token != "" && strings.Contains(h.s.Log(), c.token[:8]) {
				t.Errorf("%s, %s: the log holds the token", endpoint, c.reason)
			}
		}
	}
}
