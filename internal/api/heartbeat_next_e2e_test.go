//go:build !windows

package api_test

import (
	"testing"
)

// The answer to a heartbeat declares the next beat's interval (next, seconds),
// read from HOPSSH_HEARTBEAT_NEXT by the real hop-server. The e2e harness sets
// it to 5; an empty value is the product's 60.

// heartbeatNext sends one beat for a new device and returns the answer's next.
func heartbeatNext(t *testing.T, h household) float64 {
	t.Helper()
	box := h.owner.Enroll(h.net.ID, "box")
	agent := h.s.Anonymous()
	agent.Token = box.AgentToken
	var out map[string]any
	agent.Want(200, "POST", "/api/heartbeat", M{"nodeId": box.NodeID}, &out)
	next, ok := out["next"].(float64)
	if !ok {
		t.Fatalf("the answer has no next: %v", out)
	}
	return next
}

// TestE2E_HeartbeatAnswerCarriesTheServersInterval: the environment reaches the
// binary, and the answer says what it was set to.
func TestE2E_HeartbeatAnswerCarriesTheServersInterval(t *testing.T) {
	h := newHousehold(t, "HOPSSH_HEARTBEAT_NEXT=30")
	if got := heartbeatNext(t, h); got != 30 {
		t.Errorf("next = %v, want 30 (HOPSSH_HEARTBEAT_NEXT=30)", got)
	}
}

// TestE2E_HeartbeatAnswerDefaultIsSixtySeconds: an empty value is unset, so the
// product's default is the answer.
func TestE2E_HeartbeatAnswerDefaultIsSixtySeconds(t *testing.T) {
	h := newHousehold(t, "HOPSSH_HEARTBEAT_NEXT=")
	if got := heartbeatNext(t, h); got != 60 {
		t.Errorf("next = %v, want the default 60", got)
	}
}

// TestE2E_HeartbeatAnswerInTheHarnessIsFiveSeconds: the e2e harness sets 5 for
// every server it starts, so the tests that wait for beats do not wait 60 s.
func TestE2E_HeartbeatAnswerInTheHarnessIsFiveSeconds(t *testing.T) {
	h := newHousehold(t)
	if got := heartbeatNext(t, h); got != 5 {
		t.Errorf("next = %v, want 5 (the e2e harness)", got)
	}
}
