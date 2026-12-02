package db

import (
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/pki"
)

// A node is written only when a device joins: one transaction uses the
// token, takes an address, issues the certificate and writes the node. Add
// Node used to write a pending node at once, which took an address and a
// row on every click and stayed when no device came.

// issuer issues certs for the address CreateEnrolled hands it, and counts
// the calls.
type issuer struct {
	t     *testing.T
	ca    *pki.CertBundle
	calls atomic.Int32
	fail  error
}

func (c *certsTest) issuer() *issuer { return &issuer{t: c.t, ca: c.ca} }

func (is *issuer) issue(index int) (string, []byte, []byte, error) {
	is.calls.Add(1)
	if is.fail != nil {
		return "", nil, nil, is.fail
	}
	ip := fmt.Sprintf("10.42.1.%d/24", index+2)
	nc, err := pki.IssueCert(is.ca.CertPEM, is.ca.KeyPEM, "n", netip.MustParsePrefix(ip), []string{"node"}, time.Hour)
	if err != nil {
		return "", nil, nil, err
	}
	return ip, nc.CertPEM, nc.KeyPEM, nil
}

func (c *certsTest) count(query string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.p.ReadDB.QueryRow(query, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func newEnrolled(id string) *Node {
	return &Node{ID: id, NetworkID: "net", Hostname: "host-" + id, OS: "linux", Arch: "arm64",
		AgentToken: "agent-" + id, NodeType: "node", CreatedBy: "owner"}
}

func TestCreateEnrolled_WritesAnEnrolledNode(t *testing.T) {
	c := newCertsTest(t, "net")
	is := c.issuer()
	n := newEnrolled("n1")
	if err := c.nodes.CreateEnrolled(n, nil, is.issue); err != nil {
		t.Fatal(err)
	}
	if n.NebulaIP != "10.42.1.2/24" || n.Status != "enrolled" || len(n.NebulaCert) == 0 || len(n.NebulaKey) == 0 {
		t.Errorf("node after CreateEnrolled: ip %q status %q cert %d key %d", n.NebulaIP, n.Status, len(n.NebulaCert), len(n.NebulaKey))
	}
	got, err := c.nodes.Get("n1")
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if got.Status != "enrolled" || got.NebulaIP != "10.42.1.2/24" || got.Hostname != "host-n1" ||
		got.AgentToken != "agent-n1" || string(got.NebulaKey) != string(n.NebulaKey) || got.NodeType != "node" {
		t.Errorf("stored node = %+v", got)
	}
	if by, _ := c.nodes.CreatedBy("n1"); by != "owner" {
		t.Errorf("created_by = %q", by)
	}
	if got := c.count(`SELECT count(*) FROM node_certs WHERE node_id = 'n1'`); got != 1 {
		t.Errorf("%d certs recorded, want 1: a deleted node's cert must reach the blocklist", got)
	}
	n2 := newEnrolled("n2")
	if err := c.nodes.CreateEnrolled(n2, nil, is.issue); err != nil {
		t.Fatal(err)
	}
	if n2.NebulaIP != "10.42.1.3/24" {
		t.Errorf("second node got %s, want 10.42.1.3/24", n2.NebulaIP)
	}
}

// A claim that fails (the token was used or revoked) writes nothing and
// issues no certificate.
func TestCreateEnrolled_ClaimFails(t *testing.T) {
	c := newCertsTest(t, "net")
	is := c.issuer()
	err := c.nodes.CreateEnrolled(newEnrolled("n1"), func(*sql.Tx) error { return ErrTokenGone }, is.issue)
	if !errors.Is(err, ErrTokenGone) {
		t.Fatalf("CreateEnrolled = %v, want ErrTokenGone", err)
	}
	if is.calls.Load() != 0 {
		t.Error("a certificate was issued for a refused claim")
	}
	if got := c.count(`SELECT count(*) FROM nodes`); got != 0 {
		t.Errorf("%d nodes written", got)
	}
}

// When issuing fails nothing is written and the token can still be used.
func TestCreateEnrolled_IssueFailsKeepsTheToken(t *testing.T) {
	c := newCertsTest(t, "net")
	tokens := NewEnrollmentTokenStore(c.p)
	tok, err := tokens.Create("net", "owner", TokenKindEnroll, "secret", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	is := c.issuer()
	is.fail = errors.New("no CA")
	claim := func(tx *sql.Tx) error { return tokens.ConsumeIn(tx, tok.ID) }
	if err := c.nodes.CreateEnrolled(newEnrolled(tok.ID), claim, is.issue); err == nil {
		t.Fatal("CreateEnrolled succeeded with a failing issuer")
	}
	if got := c.count(`SELECT count(*) FROM nodes`); got != 0 {
		t.Errorf("%d nodes written", got)
	}
	if got, _ := tokens.Lookup("secret", TokenKindEnroll); got == nil {
		t.Fatal("the token is gone after a failed join")
	}
	is.fail = nil
	if err := c.nodes.CreateEnrolled(newEnrolled(tok.ID), claim, is.issue); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got, _ := tokens.Lookup("secret", TokenKindEnroll); got != nil {
		t.Error("the token is still there after the join")
	}
}

// A full network refuses before issuing, and the token stays.
func TestCreateEnrolled_NetworkFull(t *testing.T) {
	c := newCertsTest(t, "net")
	for octet := 2; octet <= maxNodeOctet; octet++ {
		if _, err := c.p.WriteDB.Exec(`INSERT INTO nodes (id, network_id, nebula_ip, agent_token, status)
			VALUES (?, 'net', ?, 'x', 'enrolled')`, fmt.Sprint("full-", octet), fmt.Sprintf("10.42.1.%d/24", octet)); err != nil {
			t.Fatal(err)
		}
	}
	tokens := NewEnrollmentTokenStore(c.p)
	tok, err := tokens.Create("net", "owner", TokenKindEnroll, "secret", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	is := c.issuer()
	claim := func(tx *sql.Tx) error { return tokens.ConsumeIn(tx, tok.ID) }
	if err := c.nodes.CreateEnrolled(newEnrolled(tok.ID), claim, is.issue); !errors.Is(err, ErrNetworkFull) {
		t.Fatalf("CreateEnrolled = %v, want ErrNetworkFull", err)
	}
	if is.calls.Load() != 0 {
		t.Error("a certificate was issued in a full network")
	}
	if got, _ := tokens.Lookup("secret", TokenKindEnroll); got == nil {
		t.Error("the token is gone after the network was full")
	}
}

// Devices joining at once get distinct addresses.
func TestCreateEnrolled_ConcurrentJoinsGetDistinctAddresses(t *testing.T) {
	c := newCertsTest(t, "net")
	is := c.issuer()
	const joins = 20
	var wg sync.WaitGroup
	errs := make(chan error, joins)
	for i := 0; i < joins; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- c.nodes.CreateEnrolled(newEnrolled(fmt.Sprint("c", i)), nil, is.issue)
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := c.count(`SELECT count(DISTINCT nebula_ip) FROM nodes`); got != joins {
		t.Errorf("%d distinct addresses for %d nodes", got, joins)
	}
}

// One token used by two devices at once makes one node.
func TestCreateEnrolled_OneTokenOneNode(t *testing.T) {
	c := newCertsTest(t, "net")
	tokens := NewEnrollmentTokenStore(c.p)
	tok, err := tokens.Create("net", "owner", TokenKindEnroll, "secret", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	is := c.issuer()
	claim := func(tx *sql.Tx) error { return tokens.ConsumeIn(tx, tok.ID) }
	var wg sync.WaitGroup
	var ok, gone atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch err := c.nodes.CreateEnrolled(newEnrolled(tok.ID), claim, is.issue); {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrTokenGone):
				gone.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || gone.Load() != 7 {
		t.Errorf("%d joins succeeded and %d were refused, want 1 and 7", ok.Load(), gone.Load())
	}
	if got := c.count(`SELECT count(*) FROM nodes`); got != 1 {
		t.Errorf("%d nodes", got)
	}
}

// An enrolled node that never connected is kept: it has no last_seen_at,
// and pruning (opt-in) deletes only nodes that were seen and went offline.
func TestPrune_NeverDeletesANodeThatNeverConnected(t *testing.T) {
	c := newCertsTest(t, "net")
	if err := c.nodes.CreateEnrolled(newEnrolled("quiet"), nil, c.issuer().issue); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(365 * 24 * time.Hour).Unix()
	if n, err := c.nodes.PruneOfflineSinceAllNetworks(future); err != nil || n != 0 {
		t.Errorf("PruneOfflineSinceAllNetworks = %d, %v; want 0", n, err)
	}
	if n, err := c.nodes.PruneOfflineSince("net", future); err != nil || n != 0 {
		t.Errorf("PruneOfflineSince = %d, %v; want 0", n, err)
	}
	if got, _ := c.nodes.Get("quiet"); got == nil {
		t.Error("the node that never connected was deleted")
	}
}
