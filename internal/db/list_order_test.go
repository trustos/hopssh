package db

import (
	"fmt"
	"strings"
	"testing"
)

// created_at is in whole seconds, so devices, networks and members made in
// the same second tied, and the order between them was whatever SQLite's
// sort left. Ties go by when the row was added (rowid): oldest first where
// the list is oldest first, newest first where it is newest first. The ids
// are chosen so that their own order is neither.
func TestLists_SameSecondGoByWhenAdded(t *testing.T) {
	p, enc := openTestDB(t)
	tie := func(table string) {
		t.Helper()
		if _, err := p.WriteDB.Exec(`UPDATE ` + table + ` SET created_at = 1700000000`); err != nil {
			t.Fatal(err)
		}
	}
	added := []string{"m", "z", "a"}

	for _, id := range added {
		addTestNetwork(t, p, enc, "net-"+id)
	}
	tie("networks")
	networks, err := NewNetworkStore(p, enc).ListForUser("owner")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range networks {
		got = append(got, n.ID)
	}
	if want := "net-a net-z net-m"; strings.Join(got, " ") != want {
		t.Errorf("networks (newest first) = %v, want %s", got, want)
	}

	nodes := NewNodeStore(p, enc)
	for i, id := range added {
		if err := nodes.Create(&Node{ID: "node-" + id, NetworkID: "net-m", NebulaIP: fmt.Sprintf("10.42.1.%d/24", i+2),
			AgentToken: "tok", NodeType: "node", Status: "enrolled"}); err != nil {
			t.Fatal(err)
		}
	}
	tie("nodes")
	list, err := nodes.ListForNetwork("net-m")
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, n := range list {
		got = append(got, n.ID)
	}
	if want := "node-m node-z node-a"; strings.Join(got, " ") != want {
		t.Errorf("devices (oldest first) = %v, want %s", got, want)
	}

	members := NewNetworkMemberStore(p)
	for _, id := range added {
		if _, err := p.WriteDB.Exec(`INSERT INTO users (id, email, name, password_hash) VALUES (?, ?, ?, 'x')`, "user-"+id, id+"@test", id); err != nil {
			t.Fatal(err)
		}
		if err := members.Add("member-"+id, "net-m", "user-"+id, "member"); err != nil {
			t.Fatal(err)
		}
		// One user in every network, joined in the order added.
		if id != "m" {
			continue
		}
		for _, net := range []string{"net-z", "net-a"} {
			if err := members.Add("member-m-"+net, net, "user-m", "member"); err != nil {
				t.Fatal(err)
			}
		}
	}
	tie("network_members")
	ml, err := members.ListForNetwork("net-m")
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, m := range ml {
		got = append(got, m.ID)
	}
	if want := "member-m member-z member-a"; strings.Join(got, " ") != want {
		t.Errorf("members (oldest first) = %v, want %s", got, want)
	}
	shared, err := members.ListNetworkIDsForUser("user-m")
	if err != nil {
		t.Fatal(err)
	}
	if want := "net-m net-z net-a"; strings.Join(shared, " ") != want {
		t.Errorf("networks shared with a user (oldest first) = %v, want %s", shared, want)
	}

	invites := NewInviteStore(p)
	for _, id := range added {
		if err := invites.Create(&NetworkInvite{ID: "invite-" + id, NetworkID: "net-m", CreatedBy: "owner", Code: "code-" + id, Role: "member"}); err != nil {
			t.Fatal(err)
		}
	}
	tie("network_invites")
	il, err := invites.ListForNetwork("net-m")
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, i := range il {
		got = append(got, i.ID)
	}
	if want := "invite-a invite-z invite-m"; strings.Join(got, " ") != want {
		t.Errorf("invites (newest first) = %v, want %s", got, want)
	}
}
