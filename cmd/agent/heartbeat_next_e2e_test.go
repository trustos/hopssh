//go:build !windows

package main

import (
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/e2etest"
)

// The server declares how long a device waits between its beats: "next", in
// seconds (cmd/server --heartbeat-next, default 60). The server writes a beat to
// the node's last_seen_at every 5 s, when it flushes them, so a device that beats
// every 5 s moves last_seen_at about every 5 s, and one that beats every 60 s
// moves it about once a minute. The two tests count those moves on the real
// server and the real agent.

// lastSeen is the node's last_seen_at as the server reports it; 0 before its
// first beat.
func lastSeen(c *e2etest.Client, networkID, nodeID string) int64 {
	if n, ok := c.Nodes(networkID)[nodeID]; ok && n.LastSeenAt != nil {
		return *n.LastSeenAt
	}
	return 0
}

// movesIn counts how many times the node's last_seen_at moves within d, from its
// current value, and stops counting at stopAt.
func movesIn(c *e2etest.Client, networkID, nodeID string, d time.Duration, stopAt int) int {
	last := lastSeen(c, networkID, nodeID)
	moves := 0
	for deadline := time.Now().Add(d); moves < stopAt && time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if now := lastSeen(c, networkID, nodeID); now != last {
			last = now
			moves++
		}
	}
	return moves
}

// settled waits until the node's last_seen_at has not moved for quiet, and says
// whether that happened within max. An agent sends beats of its own while it
// starts (its first, then when the lighthouse answers, then when it reaches it:
// about 7 s on a CI runner, 2026-12-14), apart from the cadence the tests count.
func settled(c *e2etest.Client, networkID, nodeID string, quiet, max time.Duration) bool {
	last, since := lastSeen(c, networkID, nodeID), time.Now()
	for deadline := time.Now().Add(max); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if now := lastSeen(c, networkID, nodeID); now != last {
			last, since = now, time.Now()
		}
		if time.Since(since) >= quiet {
			return true
		}
	}
	return false
}

// startupBeats is how long the tests leave an agent to send the beats of its
// start before they count the cadence.
const startupBeats = 15 * time.Second

// TestE2E_HeartbeatNext_FiveSecondsIsHonoured: the e2e harness's server answers
// next 5, so the agent beats about every 5 s and, once the beats of its start are
// over, the server sees at least three moves within 30 s. An agent that kept its
// own 60 s beats again no sooner than 54 s after it started, after this window,
// so it shows none.
func TestE2E_HeartbeatNext_FiveSecondsIsHonoured(t *testing.T) {
	s := e2etest.Start(t)
	owner := s.Register("owner")
	n := owner.CreateNetwork("home")
	a := newAgent(t)
	id := a.enroll(s, owner, n.ID, "home")
	e2etest.Within(t, time.Minute, "the server's first beat from the agent", func() bool { return lastSeen(owner, n.ID, id) != 0 })
	time.Sleep(startupBeats)

	start := time.Now()
	got := movesIn(owner, n.ID, id, 30*time.Second, 3)
	t.Logf("the server saw %d beats in %s, after the beats of the start", got, time.Since(start).Round(100*time.Millisecond))
	if got < 3 {
		t.Errorf("the server saw %d beats within 30 s after the agent's start; next 5 means about one every 5 s", got)
	}
}

// TestE2E_HeartbeatNext_DefaultWaitsAMinute: with HOPSSH_HEARTBEAT_NEXT unset (the
// harness's value is replaced by an empty one, which the server reads as unset)
// the answer says 60: once the beats of the agent's start are over (no move for
// 10 s), no beat comes for the next 25 s. The next one is due no sooner than 54 s
// after the last.
func TestE2E_HeartbeatNext_DefaultWaitsAMinute(t *testing.T) {
	s := e2etest.Start(t, "HOPSSH_HEARTBEAT_NEXT=")
	owner := s.Register("owner")
	n := owner.CreateNetwork("home")
	a := newAgent(t)
	id := a.enroll(s, owner, n.ID, "home")
	e2etest.Within(t, time.Minute, "the server's first beat from the agent", func() bool { return lastSeen(owner, n.ID, id) != 0 })
	if !settled(owner, n.ID, id, 10*time.Second, startupBeats+10*time.Second) {
		t.Fatalf("the agent kept beating for %s after its first beat; the default is one a minute", startupBeats+10*time.Second)
	}

	start := time.Now()
	got := movesIn(owner, n.ID, id, 25*time.Second, 1)
	t.Logf("the server saw %d beats in %s after the beats of the start", got, time.Since(start).Round(100*time.Millisecond))
	if got != 0 {
		t.Errorf("the server saw a beat within 25 s after the agent's start was over; the default is one every 60 s")
	}
}
