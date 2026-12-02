//go:build !windows

package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/db"
	"github.com/trustos/hopssh/internal/e2etest"
)

// Until 2026-12-02 Add Node and a new bundle each wrote a node at once, with
// a mesh address, and the row stayed when no device came: every click took
// an address and left a "pending" node behind. Now they make a token, and the
// node is written when a device uses it (docs/wiki/open-questions.md).

// tokenEnroll uses an enrollment token as an agent does.
func tokenEnroll(h household, token string, extra M) (int, e2etest.Enrollment, string) {
	body := M{"token": token, "hostname": "box", "os": "linux", "arch": "arm64"}
	for k, v := range extra {
		body[k] = v
	}
	status, b := h.s.Anonymous().Do("POST", "/api/enroll", body)
	var e e2etest.Enrollment
	if status == 200 {
		if err := json.Unmarshal(b, &e); err != nil {
			h.s.T().Fatal(err)
		}
	}
	return status, e, strings.TrimSpace(string(b))
}

// fillNetwork leaves network no free address: every one was released just
// now, and a released address is not given out for 48 h.
func fillNetwork(h household, n e2etest.Network) func() {
	prefix := n.Subnet[:strings.LastIndex(n.Subnet, ".")]
	h.s.Exec(`INSERT INTO released_node_ips (network_id, nebula_ip, released_at)
		WITH RECURSIVE o(n) AS (SELECT 2 UNION ALL SELECT n + 1 FROM o WHERE n < 254)
		SELECT ?, printf('%s.%d/24', ?, n), unixepoch() FROM o`, n.ID, prefix)
	return func() { h.s.Exec("DELETE FROM released_node_ips WHERE network_id = ?", n.ID) }
}

type listedToken struct {
	ID, Kind, CreatedBy  string
	CreatedAt, ExpiresAt int64
	Mine                 bool
}

func tokens(c *e2etest.Client, networkID string) map[string]listedToken {
	c.T.Helper()
	var list []listedToken
	c.Want(200, "GET", "/api/networks/"+networkID+"/enrollment-tokens", nil, &list)
	out := map[string]listedToken{}
	for _, t := range list {
		out[t.ID] = t
	}
	return out
}

func TestE2E_AddNodeMakesNoNode(t *testing.T) {
	h := newHousehold(t)
	before := count(h, "nodes")

	var made struct {
		NodeID, EnrollmentToken, Endpoint, NebulaIP string
		ExpiresAt                                   int64
	}
	h.owner.Want(201, "POST", h.url("/nodes"), M{}, &made)
	if n := count(h, "nodes"); n != before {
		t.Errorf("Add Node wrote %d node rows, want none", n-before)
	}
	if _, ok := h.owner.Nodes(h.net.ID)[made.NodeID]; ok {
		t.Error("the node list shows a node for a token no device has used")
	}
	if made.NebulaIP != "" {
		t.Errorf("Add Node answered with address %s; no address is taken before a device joins", made.NebulaIP)
	}
	if made.ExpiresAt == 0 || made.EnrollmentToken == "" {
		t.Errorf("Add Node answered %+v, want a token and when it expires", made)
	}

	status, e, body := tokenEnroll(h, made.EnrollmentToken, nil)
	if status != 200 {
		t.Fatalf("enroll: HTTP %d %s", status, body)
	}
	if e.NodeID != made.NodeID {
		t.Errorf("the device became node %s, want %s (the id Add Node answered)", e.NodeID, made.NodeID)
	}
	checkCert(t, e.CACert, e.NodeCert, e.NodeKey, e.NebulaIP)
	if n, ok := h.owner.Nodes(h.net.ID)[made.NodeID]; !ok || n.NebulaIP != e.NebulaIP {
		t.Errorf("after the join the node list has %+v, want the node at %s", n, e.NebulaIP)
	}
	if _, ok := tokens(h.owner, h.net.ID)[made.NodeID]; ok {
		t.Error("a used token is still listed")
	}
	if s, _, _ := tokenEnroll(h, made.EnrollmentToken, nil); s != 401 {
		t.Errorf("used token: HTTP %d, want 401", s)
	}

	// Ten clicks with no device take no address: the next device gets the
	// address after the first one's.
	for range 10 {
		h.owner.EnrollToken(h.net.ID)
	}
	next := h.owner.Enroll(h.net.ID, "next")
	if a, b := lastOctet(t, e.NebulaIP), lastOctet(t, next.NebulaIP); b != a+1 {
		t.Errorf("after ten unused tokens the next device got .%d, want .%d", b, a+1)
	}
}

func lastOctet(t *testing.T, prefix string) (n int) {
	t.Helper()
	ip, _, _ := strings.Cut(prefix, "/")
	if _, err := fmt.Sscanf(ip[strings.LastIndex(ip, ".")+1:], "%d", &n); err != nil {
		t.Fatalf("address %q: %v", prefix, err)
	}
	return n
}

// A refused join leaves the token usable: the device can try again.
func TestE2E_RefusedJoinKeepsTheToken(t *testing.T) {
	h := newHousehold(t)
	box := h.owner.Enroll(h.net.ID, "box")
	sum := sha256.Sum256([]byte(box.CACert))
	fingerprint := hex.EncodeToString(sum[:])[:12]

	nodeID, token := h.owner.EnrollToken(h.net.ID)
	before := count(h, "nodes")
	if s, _, body := tokenEnroll(h, token, M{"existingNetworkCAs": []string{fingerprint}}); s != 409 {
		t.Errorf("a device already in the network: HTTP %d %s, want 409", s, body)
	}
	unfill := fillNetwork(h, h.net)
	if s, _, body := tokenEnroll(h, token, nil); s != 409 || !strings.Contains(body, "no free mesh address") {
		t.Errorf("a full network: HTTP %d %s, want 409 with a JSON error", s, body)
	}
	if n := count(h, "nodes"); n != before {
		t.Errorf("refused joins wrote %d node rows", n-before)
	}
	unfill()
	s, e, body := tokenEnroll(h, token, nil)
	if s != 200 || e.NodeID != nodeID {
		t.Errorf("after the refusals: HTTP %d %s, want the device enrolled as %s", s, body, nodeID)
	}

	// The device flow: an approved code survives a full network.
	var dc struct{ DeviceCode, UserCode string }
	h.s.Anonymous().Want(200, "POST", "/api/device/code", nil, &dc)
	h.member.Want(200, "POST", "/api/device/authorize", M{"userCode": dc.UserCode, "networkId": h.net.ID}, nil)
	poll := func() (int, string) {
		s, b := h.s.Anonymous().Do("POST", "/api/device/poll", M{"deviceCode": dc.DeviceCode, "hostname": "laptop"})
		return s, strings.TrimSpace(string(b))
	}
	unfill = fillNetwork(h, h.net)
	if s, body := poll(); s != 409 {
		t.Errorf("device flow on a full network: HTTP %d %s, want 409", s, body)
	}
	unfill()
	if s, body := poll(); s != 200 {
		t.Errorf("device flow after an address came free: HTTP %d %s, want 200", s, body)
	}
}

// A bundle is a token too: the node is written when the bundle is fetched.
func TestE2E_BundleMakesNoNodeUntilFetched(t *testing.T) {
	h := newHousehold(t)
	before := count(h, "nodes")
	var out struct{ BundleURL, NodeID, NebulaIP string }
	h.owner.Want(201, "POST", h.url("/bundles"), nil, &out)
	if n := count(h, "nodes"); n != before {
		t.Errorf("a new bundle wrote %d node rows, want none", n-before)
	}
	if out.NebulaIP != "" {
		t.Errorf("a new bundle answered with address %s", out.NebulaIP)
	}
	if tok, ok := tokens(h.owner, h.net.ID)[out.NodeID]; !ok || tok.Kind != db.TokenKindBundle {
		t.Errorf("the bundle is listed as %+v, want kind %q", tok, db.TokenKindBundle)
	}
	get := func() int {
		req, _ := http.NewRequest("GET", out.BundleURL, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// The node appears when the bundle is fetched; an open dashboard learns of
	// it as of a device that joined with a token (live, and in the history).
	live, _, err := wsDial(h.owner, h.url("/events"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if s := get(); s != 200 {
		t.Fatalf("download: HTTP %d", s)
	}
	if _, ok := h.owner.Nodes(h.net.ID)[out.NodeID]; !ok {
		t.Error("after the download there is no node with the bundle's id")
	}
	live.SetReadDeadline(time.Now().Add(10 * time.Second))
	for seen := ""; !strings.Contains(seen, "node.enrolled") || !strings.Contains(seen, out.NodeID); {
		_, msg, err := live.ReadMessage()
		if err != nil {
			t.Errorf("no live node.enrolled for the bundle's node: %v after %q", err, seen)
			break
		}
		seen += string(msg)
	}
	e2etest.Within(t, 15*time.Second, "node.enrolled for the bundle's node in the event history", func() bool {
		var hist []struct {
			Type     string
			TargetID *string
		}
		h.owner.Want(200, "GET", h.url("/events/history"), nil, &hist)
		for _, e := range hist {
			if e.Type == "node.enrolled" && e.TargetID != nil && *e.TargetID == out.NodeID {
				return true
			}
		}
		return false
	})
	if s := get(); s != 404 {
		t.Errorf("second download: HTTP %d, want 404", s)
	}
}

// Members see and revoke their own tokens; the owner and admins all of them.
// The secret is never listed.
func TestE2E_EnrollmentTokens(t *testing.T) {
	h := newHousehold(t)
	mine, mineSecret := h.member.EnrollToken(h.net.ID)
	theirs, theirsSecret := h.owner.EnrollToken(h.net.ID)

	if got := tokens(h.member, h.net.ID); len(got) != 1 || !got[mine].Mine {
		t.Errorf("the member sees %+v, want only their own token", got)
	}
	for _, c := range []*e2etest.Client{h.owner, h.admin} {
		got := tokens(c, h.net.ID)
		if len(got) != 2 || got[mine].CreatedBy != h.member.ID || got[theirs].CreatedBy != h.owner.ID {
			t.Errorf("%s sees %+v, want both tokens with who made them", c.Email, got)
		}
		if got[mine].Kind != db.TokenKindEnroll || got[mine].ExpiresAt <= got[mine].CreatedAt {
			t.Errorf("%s sees %+v", c.Email, got[mine])
		}
	}
	for _, c := range []*e2etest.Client{h.owner, h.admin, h.member} {
		_, b := c.Do("GET", h.url("/enrollment-tokens"), nil)
		if strings.Contains(string(b), mineSecret) || strings.Contains(string(b), theirsSecret) {
			t.Errorf("%s: the list holds a token's secret", c.Email)
		}
	}
	h.outsider.Want(404, "GET", h.url("/enrollment-tokens"), nil, nil)

	h.member.Want(403, "DELETE", h.url("/enrollment-tokens/%s", theirs), nil, nil)
	h.outsider.Want(404, "DELETE", h.url("/enrollment-tokens/%s", mine), nil, nil)
	h.member.Want(204, "DELETE", h.url("/enrollment-tokens/%s", mine), nil, nil)
	if s, _, _ := tokenEnroll(h, mineSecret, nil); s != 401 {
		t.Errorf("a revoked token: HTTP %d, want 401", s)
	}
	h.admin.Want(204, "DELETE", h.url("/enrollment-tokens/%s", theirs), nil, nil)
	if s, _, _ := tokenEnroll(h, theirsSecret, nil); s != 401 {
		t.Errorf("a token revoked by an admin: HTTP %d, want 401", s)
	}
	if got := tokens(h.owner, h.net.ID); len(got) != 0 {
		t.Errorf("after revoking both %d are listed", len(got))
	}
	// One that is not there (any more) is a 204, as for invites.
	h.owner.Want(204, "DELETE", h.url("/enrollment-tokens/%s", theirs), nil, nil)

	// A token of another network can't be revoked through this one.
	other := h.outsider.CreateNetwork("other")
	id, secret := h.outsider.EnrollToken(other.ID)
	h.owner.Want(204, "DELETE", h.url("/enrollment-tokens/%s", id), nil, nil)
	if s, _, _ := tokenEnroll(h, secret, nil); s != 200 {
		t.Errorf("another network's token after a revoke through this one: HTTP %d, want 200", s)
	}
}

// A network holds db.MaxOpenTokens unused tokens of both kinds; a user makes
// 30 a minute. A device that joins frees its token's place.
func TestE2E_TokenLimits(t *testing.T) {
	h := newHousehold(t)
	_, first := h.owner.EnrollToken(h.net.ID)
	for range db.MaxOpenTokens - 2 {
		h.owner.EnrollToken(h.net.ID)
	}
	h.owner.Want(201, "POST", h.url("/bundles"), nil, nil)
	if s, b := h.admin.Do("POST", h.url("/nodes"), M{}); s != 409 || !strings.Contains(string(b), "unused") {
		t.Errorf("token %d: HTTP %d %s, want 409 with a JSON error", db.MaxOpenTokens+1, s, b)
	}
	if s, _ := h.owner.Do("POST", h.url("/bundles"), nil); s != 409 {
		t.Errorf("bundle %d: HTTP %d, want 409", db.MaxOpenTokens+1, s)
	}
	if s, _, body := tokenEnroll(h, first, nil); s != 200 {
		t.Fatalf("enroll: HTTP %d %s", s, body)
	}
	h.admin.Want(201, "POST", h.url("/nodes"), M{}, nil)

	busy := h.s.Register("busy")
	nets := []e2etest.Network{busy.CreateNetwork("a"), busy.CreateNetwork("b")}
	for i := range 30 {
		busy.Want(201, "POST", "/api/networks/"+nets[i%2].ID+"/nodes", M{}, nil)
	}
	elsewhere := *busy
	elsewhere.IP = h.s.Anonymous().IP
	if s, _ := elsewhere.Do("POST", "/api/networks/"+busy.CreateNetwork("c").ID+"/nodes", M{}); s != 429 {
		t.Errorf("request 31 of a minute, from another address: HTTP %d, want 429", s)
	}
	h.owner.Want(201, "POST", "/api/networks/"+h.owner.CreateNetwork("mine").ID+"/nodes", M{}, nil)
}
