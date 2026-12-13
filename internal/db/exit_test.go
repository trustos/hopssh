package db

import (
	"testing"
)

func newExitTestStore(t *testing.T, nodes ...string) *NodeStore {
	t.Helper()
	p, enc := openTestDB(t)
	addTestNetwork(t, p, enc, "net")
	for _, id := range nodes {
		if _, err := p.WriteDB.Exec(`INSERT INTO nodes (id, network_id, hostname, agent_token) VALUES (?, 'net', ?, 't')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	return NewNodeStore(p, enc)
}

// TestExit_Offer: an offer is stored and listed with the network's exits.
func TestExit_Offer(t *testing.T) {
	s := newExitTestStore(t, "exit", "user")
	if err := s.SetExitOffer("exit", true); err != nil {
		t.Fatal(err)
	}
	e, err := s.GetExit("exit")
	if err != nil {
		t.Fatal(err)
	}
	if !e.Offer || e.Via != "" || e.SetAt != 0 {
		t.Fatalf("got %+v, want offered and using nothing", e)
	}
	all, err := s.ExitsForNetwork("net")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || !all["exit"].Offer || all["user"].Offer {
		t.Fatalf("ExitsForNetwork = %+v", all)
	}
	if err := s.SetExitOffer("exit", false); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.GetExit("exit"); e.Offer {
		t.Fatal("offer still set after withdrawal")
	}
}

// TestExit_UseLaterChoiceWins: the dashboard and the device both set the
// choice; one made earlier than the stored one (a device that was offline)
// does not overwrite it.
func TestExit_UseLaterChoiceWins(t *testing.T) {
	s := newExitTestStore(t, "user")
	for _, step := range []struct {
		via     string
		at      int64
		applied bool
		wantVia string
	}{
		{"a", 2000, true, "a"},
		{"b", 1000, false, "a"}, // older: ignored
		{"b", 2000, false, "a"}, // same instant: the first stays
		{"", 3000, true, ""},    // cleared
		{"c", 4000, true, "c"},
	} {
		applied, err := s.SetExitUse("user", step.via, step.at)
		if err != nil {
			t.Fatal(err)
		}
		e, err := s.GetExit("user")
		if err != nil {
			t.Fatal(err)
		}
		if applied != step.applied || e.Via != step.wantVia {
			t.Fatalf("SetExitUse(%q, %d) = %v, via %q; want %v, via %q", step.via, step.at, applied, e.Via, step.applied, step.wantVia)
		}
	}
	if e, _ := s.GetExit("user"); e.SetAt != 4000 {
		t.Fatalf("SetAt = %d, want 4000", e.SetAt)
	}
}

// TestExit_UseOfDeletedNodeStays: deleting the exit leaves the choice of its
// users in place, so they keep their traffic blocked instead of sending it
// out directly.
func TestExit_UseOfDeletedNodeStays(t *testing.T) {
	s := newExitTestStore(t, "exit", "user")
	if _, err := s.SetExitUse("user", "exit", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.wdb.Exec(`DELETE FROM nodes WHERE id = 'exit'`); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.GetExit("user"); e.Via != "exit" {
		t.Fatalf("via = %q after the exit was deleted, want it kept", e.Via)
	}
}

// TestExit_Report: the exit part of a heartbeat is stored; a heartbeat
// without one (an older agent) leaves the stored one.
func TestExit_Report(t *testing.T) {
	s := newExitTestStore(t, "exit")
	if err := s.RecordExitReport("exit", []byte(`{"serving":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordExitReport("exit", nil); err != nil {
		t.Fatal(err)
	}
	e, err := s.GetExit("exit")
	if err != nil {
		t.Fatal(err)
	}
	if e.Report != `{"serving":true}` {
		t.Fatalf("report = %q", e.Report)
	}
	if err := s.RecordExitReport("exit", []byte(`{"serving":false,"reason":"userspace"}`)); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.GetExit("exit"); e.Report != `{"serving":false,"reason":"userspace"}` {
		t.Fatalf("report = %q after a change", e.Report)
	}
}

// TestExit_CertUnsafe: the unsafe networks of the last cert are recorded.
func TestExit_CertUnsafe(t *testing.T) {
	s := newExitTestStore(t, "exit")
	if e, _ := s.GetExit("exit"); e.CertUnsafe != "" {
		t.Fatalf("new node has cert_unsafe %q", e.CertUnsafe)
	}
	if err := s.SetCertUnsafe("exit", "0.0.0.0/0"); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.GetExit("exit"); e.CertUnsafe != "0.0.0.0/0" {
		t.Fatalf("cert_unsafe = %q", e.CertUnsafe)
	}
}

func TestExit_GetMissingNode(t *testing.T) {
	s := newExitTestStore(t)
	if _, err := s.GetExit("nope"); err == nil {
		t.Fatal("GetExit of a missing node: no error")
	}
}
