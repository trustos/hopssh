package db

import (
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/crypto"
)

// openDBBefore opens a database as a server that has applied the migrations
// below version left it.
func openDBBefore(t *testing.T, version string) (*DBPair, *crypto.Encryptor) {
	t.Helper()
	p, err := Open(filepath.Join(t.TempDir(), "hopssh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	if _, err := p.WriteDB.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL DEFAULT (unixepoch()))`); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		v := filepath.Base(f)
		if v >= version {
			break
		}
		b, err := migrationsFS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.WriteDB.Exec(string(b)); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if _, err := p.WriteDB.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, v); err != nil {
			t.Fatal(err)
		}
	}
	enc, err := crypto.NewEncryptor(strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	return p, enc
}

// Migration 014: the tokens of pending nodes and of bundles not yet
// downloaded move to enrollment_tokens, and still work; the rows Add Node
// and bundles made for devices that never came go, and their addresses are
// free again, as no device ever got a certificate for them. Nodes that hold
// a certificate a device has stay, connected or not.
func TestMigration014_EnrollmentTokens(t *testing.T) {
	p, enc := openDBBefore(t, "014")
	addTestNetwork(t, p, enc, "net")
	now := time.Now().Unix()
	future, past := now+600, now-600
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := p.WriteDB.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	node := func(id, ip, status string, cert bool, token *string, expires int64, createdBy any, lastSeen any) {
		t.Helper()
		var c []byte
		if cert {
			c = []byte("cert-" + id)
		}
		var h any
		if token != nil {
			h = hashToken(*token)
		}
		exec(`INSERT INTO nodes (id, network_id, nebula_ip, agent_token, status, nebula_cert, enrollment_token,
			enrollment_expires_at, created_by, last_seen_at) VALUES (?, 'net', ?, 'x', ?, ?, ?, ?, ?, ?)`,
			id, "10.42.1."+ip+"/24", status, c, h, expires, createdBy, lastSeen)
		if cert {
			exec(`INSERT INTO node_certs (fingerprint, network_id, node_id, not_after) VALUES (?, 'net', ?, ?)`,
				"fp-"+id, id, future)
		}
	}
	bundle := func(nodeID, token string, downloaded int, expires int64) {
		t.Helper()
		exec(`INSERT INTO enrollment_bundles (id, node_id, download_token, downloaded, expires_at) VALUES (?, ?, ?, ?, ?)`,
			"b-"+nodeID, nodeID, hashToken(token), downloaded, expires)
	}
	str := func(s string) *string { return &s }

	node("tok-live", "2", "pending", false, str("live"), future, "owner", nil)
	node("tok-expired", "3", "pending", false, str("expired"), past, "owner", nil)
	node("tok-nocreator", "4", "pending", false, str("nocreator"), future, nil, nil)
	node("tok-gone-user", "5", "pending", false, str("gone"), future, "deleted-user", nil)
	node("dev-orphan", "6", "pending", false, nil, 0, "owner", nil)
	node("real", "7", "online", true, nil, 0, "owner", now)
	node("never", "8", "enrolled", true, nil, 0, "owner", nil)
	node("bundle-open", "9", "enrolled", true, nil, 0, "owner", nil)
	bundle("bundle-open", "open", 0, future)
	node("bundle-done", "10", "enrolled", true, nil, 0, "owner", nil)
	bundle("bundle-done", "done", 1, past)
	node("bundle-expired", "11", "enrolled", true, nil, 0, "owner", nil)
	bundle("bundle-expired", "expired-b", 0, past)

	if err := Migrate(p.WriteDB); err != nil {
		t.Fatal(err)
	}

	ids := func(q string) []string {
		t.Helper()
		rows, err := p.ReadDB.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	if got, want := ids(`SELECT id FROM nodes`), []string{"bundle-done", "never", "real"}; !slices.Equal(got, want) {
		t.Errorf("nodes after 014: %v, want %v", got, want)
	}
	if got, want := ids(`SELECT id || ':' || kind FROM enrollment_tokens`), []string{"bundle-open:bundle", "tok-live:token"}; !slices.Equal(got, want) {
		t.Errorf("tokens after 014: %v, want %v", got, want)
	}
	if got := ids(`SELECT nebula_ip FROM released_node_ips`); len(got) != 0 {
		t.Errorf("addresses held for rows no device ever had a certificate for: %v", got)
	}
	if got, want := ids(`SELECT node_id FROM node_certs`), []string{"bundle-done", "never", "real"}; !slices.Equal(got, want) {
		t.Errorf("node_certs after 014: %v, want %v", got, want)
	}
	if got := ids(`SELECT name FROM sqlite_master WHERE name = 'enrollment_bundles'`); len(got) != 0 {
		t.Error("enrollment_bundles is still there")
	}

	tokens := NewEnrollmentTokenStore(p)
	if tok, err := tokens.Lookup("live", TokenKindEnroll); err != nil || tok == nil || tok.ID != "tok-live" ||
		tok.CreatedBy != "owner" || tok.NetworkID != "net" || tok.ExpiresAt != future {
		t.Errorf("the migrated token: %+v, %v", tok, err)
	}
	if tok, err := tokens.Lookup("open", TokenKindBundle); err != nil || tok == nil || tok.ID != "bundle-open" || tok.ExpiresAt != future {
		t.Errorf("the migrated bundle: %+v, %v", tok, err)
	}

	idx, err := NewNodeStore(p, enc).NextNodeIndex("net")
	if err != nil {
		t.Fatal(err)
	}
	if idx+2 != 11 {
		t.Errorf("the next node gets .%d, want .11: the highest address a device has is .10", idx+2)
	}
}

// Servers before v0.11.27 ran without foreign keys (the _pragma fix), so a
// deleted network could leave its nodes and bundles behind. Their tokens
// must not stop 014: moved, they would break enrollment_tokens' foreign key
// and the server would not start.
func TestMigration014_RowsOfADeletedNetwork(t *testing.T) {
	p, enc := openDBBefore(t, "014")
	addTestNetwork(t, p, enc, "net")
	future := time.Now().Unix() + 600
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := p.WriteDB.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`PRAGMA foreign_keys=OFF`)
	exec(`INSERT INTO nodes (id, network_id, nebula_ip, agent_token, status, enrollment_token, enrollment_expires_at, created_by)
		VALUES ('orphan-tok', 'gone', '10.42.9.2/24', 'x', 'pending', ?, ?, 'owner')`, hashToken("t"), future)
	exec(`INSERT INTO nodes (id, network_id, nebula_ip, agent_token, status, nebula_cert, created_by)
		VALUES ('orphan-bundle', 'gone', '10.42.9.3/24', 'x', 'enrolled', X'01', 'owner')`)
	exec(`INSERT INTO enrollment_bundles (id, node_id, download_token, downloaded, expires_at) VALUES ('b', 'orphan-bundle', ?, 0, ?)`,
		hashToken("b"), future)
	exec(`PRAGMA foreign_keys=ON`)

	if err := Migrate(p.WriteDB); err != nil {
		t.Fatalf("migrate with rows of a deleted network: %v", err)
	}
	var n int
	if err := p.ReadDB.QueryRow(`SELECT COUNT(*) FROM enrollment_tokens`).Scan(&n); err != nil || n != 0 {
		t.Errorf("tokens of a deleted network: %d (%v), want none", n, err)
	}
	if err := p.ReadDB.QueryRow(`SELECT COUNT(*) FROM nodes WHERE network_id = 'gone'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("unused rows of a deleted network left: %d (%v), want none", n, err)
	}
}
