//go:build !windows

package api_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/trustos/hopssh/internal/e2etest"
)

// TestE2E_RemovedMemberCredentials: what a member made to bring a device in
// (an enrollment token, a device code they approved, a bundle link) stops
// working when they are removed from the network. Until 2026-11-29 each kept
// working until it expired, 10 to 15 minutes later.
func TestE2E_RemovedMemberCredentials(t *testing.T) {
	h := newHousehold(t)
	machine := M{"hostname": "laptop", "os": "darwin", "arch": "arm64"}
	enroll := func(token string) (int, string) {
		s, b := h.s.Anonymous().Do("POST", "/api/enroll", M{"token": token, "hostname": "laptop", "os": "darwin", "arch": "arm64"})
		return s, string(b)
	}
	approvedBy := func(c *e2etest.Client) (deviceCode string) {
		var code struct{ DeviceCode, UserCode string }
		h.s.Anonymous().Want(200, "POST", "/api/device/code", machine, &code)
		c.Want(200, "POST", "/api/device/authorize", M{"userCode": code.UserCode, "networkId": h.net.ID}, nil)
		return code.DeviceCode
	}
	poll := func(deviceCode string) (int, string) {
		s, b := h.s.Anonymous().Do("POST", "/api/device/poll", M{"deviceCode": deviceCode, "hostname": "laptop", "os": "darwin", "arch": "arm64"})
		return s, string(b)
	}
	// Only the owner can make a bundle today, and the owner cannot be removed:
	// the bundle is made theirs in the database.
	bundleOf := func(c *e2etest.Client) (path string) {
		var out struct{ BundleURL, NodeID string }
		h.owner.Want(201, "POST", h.url("/bundles"), nil, &out)
		if n := h.s.Exec("UPDATE enrollment_tokens SET created_by = ? WHERE id = ?", c.ID, out.NodeID); n != 1 {
			t.Fatalf("%d tokens changed, want 1", n)
		}
		return strings.TrimPrefix(out.BundleURL, h.s.URL)
	}
	download := func(path string) int {
		req, _ := http.NewRequest("GET", h.s.URL+path, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	// While they are a member all three work: without this the refusals below
	// could have another cause.
	_, token := h.member.EnrollToken(h.net.ID)
	if s, body := enroll(token); s != 200 {
		t.Fatalf("a member's token: HTTP %d %s", s, body)
	}
	if s, body := poll(approvedBy(h.member)); s != 200 {
		t.Fatalf("a code a member approved: HTTP %d %s", s, body)
	}
	if s := download(bundleOf(h.member)); s != 200 {
		t.Fatalf("a member's bundle: HTTP %d", s)
	}

	_, token = h.member.EnrollToken(h.net.ID)
	code := approvedBy(h.member)
	bundle := bundleOf(h.member)
	_, adminToken := h.admin.EnrollToken(h.net.ID)
	adminCode := approvedBy(h.admin)
	_, ownerToken := h.owner.EnrollToken(h.net.ID)
	before := enrolled(h)

	h.owner.Want(204, "DELETE", h.url("/members/%s", memberID(h.owner, h.net.ID, h.member.ID)), nil, nil)

	if s, body := enroll(token); s != 401 {
		t.Errorf("the token of a removed member: HTTP %d %s, want 401", s, body)
	}
	if s, body := poll(code); s != 403 || !strings.Contains(body, "no longer a member") {
		t.Errorf("a code a removed member approved: HTTP %d %s, want 403 and the reason", s, body)
	}
	if s := download(bundle); s != 404 {
		t.Errorf("the bundle of a removed member: HTTP %d, want 404", s)
	}
	// A second try gets nothing either.
	if s, _ := enroll(token); s == 200 {
		t.Error("the token of a removed member worked on the second try")
	}
	if s, _ := poll(code); s == 200 {
		t.Error("a code a removed member approved worked on the second try")
	}
	if s := download(bundle); s == 200 {
		t.Error("the bundle of a removed member worked on the second try")
	}
	if after := enrolled(h); after != before {
		t.Errorf("%d enrolled nodes after the refusals, %d before", after, before)
	}

	// Everyone else's still work.
	if s, body := enroll(adminToken); s != 200 {
		t.Errorf("the admin's token: HTTP %d %s", s, body)
	}
	if s, body := poll(adminCode); s != 200 {
		t.Errorf("a code the admin approved: HTTP %d %s", s, body)
	}
	if s, body := enroll(ownerToken); s != 200 {
		t.Errorf("the owner's token: HTTP %d %s", s, body)
	}
}

func enrolled(h household) (n int) {
	for _, node := range h.owner.Nodes(h.net.ID) {
		if node.Status != "pending" {
			n++
		}
	}
	return n
}
