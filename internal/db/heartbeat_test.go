package db

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newHeartbeatTestDB(t *testing.T) (*NodeStore, *DBPair) {
	t.Helper()
	sqlDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	_, err = sqlDB.Exec(`
		CREATE TABLE nodes (
			id TEXT PRIMARY KEY,
			network_id TEXT NOT NULL,
			hostname TEXT NOT NULL,
			os TEXT NOT NULL DEFAULT '',
			arch TEXT NOT NULL DEFAULT '',
			nebula_cert BLOB,
			nebula_key BLOB,
			nebula_ip TEXT,
			agent_token TEXT NOT NULL DEFAULT '',
			enrollment_token TEXT,
			enrollment_expires_at INTEGER,
			agent_real_ip TEXT,
			node_type TEXT NOT NULL DEFAULT 'server',
			exposed_ports TEXT,
			dns_name TEXT,
			capabilities TEXT,
			status TEXT NOT NULL DEFAULT 'pending',
			last_seen_at INTEGER,
			created_at INTEGER NOT NULL DEFAULT (unixepoch()),
			peers_direct INTEGER,
			peers_relayed INTEGER,
			peers_reported_at INTEGER,
			peer_state TEXT,
			agent_version TEXT,
			lighthouse_state TEXT,
			lighthouse_since INTEGER
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.Exec(`INSERT INTO nodes (id, network_id, hostname, status) VALUES ('node-1', 'net-1', 'test-host', 'online')`)
	sqlDB.Exec(`INSERT INTO nodes (id, network_id, hostname, status) VALUES ('node-2', 'net-1', 'test-host-2', 'online')`)
	pair := &DBPair{ReadDB: sqlDB, WriteDB: sqlDB}
	store := NewNodeStore(pair, nil)
	return store, pair
}

func TestRecordHeartbeat_BatchFlush(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	store.RecordHeartbeat("node-1", "1.2.3.4", nil, nil, nil, nil, nil, nil)
	store.RecordHeartbeat("node-2", "5.6.7.8", nil, nil, nil, nil, nil, nil)

	// Nothing written yet.
	var count int
	pair.ReadDB.QueryRow("SELECT COUNT(*) FROM nodes WHERE agent_real_ip IS NOT NULL").Scan(&count)
	if count != 0 {
		t.Fatalf("expected 0 nodes with IP before flush, got %d", count)
	}

	store.FlushHeartbeats()

	// Verify both nodes updated.
	var ip1, ip2 string
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-1'").Scan(&ip1)
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-2'").Scan(&ip2)
	if ip1 != "1.2.3.4" {
		t.Errorf("node-1 IP: got %q, want 1.2.3.4", ip1)
	}
	if ip2 != "5.6.7.8" {
		t.Errorf("node-2 IP: got %q, want 5.6.7.8", ip2)
	}

	// Verify last_seen_at and status updated.
	var status string
	var lastSeen int64
	pair.ReadDB.QueryRow("SELECT status, last_seen_at FROM nodes WHERE id = 'node-1'").Scan(&status, &lastSeen)
	if status != "online" {
		t.Errorf("status: got %q, want online", status)
	}
	if lastSeen == 0 {
		t.Error("last_seen_at should be set")
	}
}

func TestRecordHeartbeat_Coalesces(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	// Same node, multiple heartbeats — only latest IP should be kept.
	store.RecordHeartbeat("node-1", "1.1.1.1", nil, nil, nil, nil, nil, nil)
	store.RecordHeartbeat("node-1", "2.2.2.2", nil, nil, nil, nil, nil, nil)
	store.RecordHeartbeat("node-1", "3.3.3.3", nil, nil, nil, nil, nil, nil)

	store.FlushHeartbeats()

	var ip string
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-1'").Scan(&ip)
	if ip != "3.3.3.3" {
		t.Errorf("expected coalesced IP 3.3.3.3, got %q", ip)
	}
}

func TestRecordHeartbeat_EmptyIPPreservesExisting(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	// Set an initial IP.
	pair.WriteDB.Exec("UPDATE nodes SET agent_real_ip = '10.0.0.1' WHERE id = 'node-1'")

	// Heartbeat with empty IP (health check path).
	store.RecordHeartbeat("node-1", "", nil, nil, nil, nil, nil, nil)
	store.FlushHeartbeats()

	var ip string
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-1'").Scan(&ip)
	if ip != "10.0.0.1" {
		t.Errorf("empty IP should preserve existing, got %q", ip)
	}
}

func TestRecordHeartbeat_EmptyFlush(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	// Should not panic or error.
	store.FlushHeartbeats()
}

func TestRecordHeartbeat_FlushOnContextCancel(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	ctx, cancel := context.WithCancel(context.Background())
	store.StartHeartbeatFlusher(ctx)

	store.RecordHeartbeat("node-1", "9.9.9.9", nil, nil, nil, nil, nil, nil)
	cancel()
	time.Sleep(100 * time.Millisecond)

	var ip string
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-1'").Scan(&ip)
	if ip != "9.9.9.9" {
		t.Errorf("expected flush on cancel, got IP %q", ip)
	}
}

func TestRecordHeartbeat_MultipleFlushes(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	store.RecordHeartbeat("node-1", "1.0.0.1", nil, nil, nil, nil, nil, nil)
	store.FlushHeartbeats()

	store.RecordHeartbeat("node-1", "2.0.0.2", nil, nil, nil, nil, nil, nil)
	store.FlushHeartbeats()

	var ip string
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-1'").Scan(&ip)
	if ip != "2.0.0.2" {
		t.Errorf("second flush should update IP, got %q", ip)
	}
}

// A device's word on its lighthouse is kept with its peers (migration 015): a
// heartbeat with peers stores it, or clears it when it has none (an agent
// before v0.11.36); one without peers (a proxy beat) keeps it.
func TestRecordHeartbeat_LighthouseComesWithThePeers(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()
	read := func() (state *string, since *int64) {
		t.Helper()
		if err := pair.ReadDB.QueryRow(`SELECT lighthouse_state, lighthouse_since FROM nodes WHERE id = 'node-1'`).Scan(&state, &since); err != nil {
			t.Fatal(err)
		}
		return state, since
	}
	two, unreachable, at := int64(2), "unreachable", int64(1_800_000_000)

	store.RecordHeartbeat("node-1", "", &two, nil, nil, nil, &unreachable, &at)
	store.FlushHeartbeats()
	if st, si := read(); st == nil || *st != unreachable || si == nil || *si != at {
		t.Fatalf("stored %v %v, want unreachable %d", st, si, at)
	}
	store.RecordHeartbeat("node-1", "", nil, nil, nil, nil, nil, nil)
	store.FlushHeartbeats()
	if st, si := read(); st == nil || *st != unreachable || si == nil {
		t.Fatalf("a beat without peers changed it: %v %v", st, si)
	}
	store.RecordHeartbeat("node-1", "", &two, nil, nil, nil, nil, nil)
	store.FlushHeartbeats()
	if st, si := read(); st != nil || si != nil {
		t.Fatalf("a beat with peers and no word kept %v %v", st, si)
	}
}

// A beat without a report (a proxy interaction, a certificate renewal) must not
// erase the report of a heartbeat still waiting for the flush: the flush would
// write its peer counts and lighthouse word as nil. The flush sets last_seen_at
// for the waiting heartbeat anyway.
func TestRecordHeartbeat_BeatWithoutReportKeepsThePendingOne(t *testing.T) {
	two, unreachable, at := int64(2), "unreachable", int64(1_800_000_000)
	beats := []struct {
		name string
		beat func(*NodeStore)
	}{
		{"proxy activity", func(s *NodeStore) { s.RecordProxyActivity("node-1") }},
		{"certificate renewal", func(s *NodeStore) { s.RecordLiveness("node-1", "1.2.3.4") }},
	}
	for _, b := range beats {
		t.Run(b.name, func(t *testing.T) {
			store, pair := newHeartbeatTestDB(t)
			defer pair.ReadDB.Close()

			store.RecordHeartbeat("node-1", "1.2.3.4", &two, nil, nil, nil, &unreachable, &at)
			b.beat(store)
			store.FlushHeartbeats()

			var direct sql.NullInt64
			var state sql.NullString
			var since sql.NullInt64
			if err := pair.ReadDB.QueryRow(`SELECT peers_direct, lighthouse_state, lighthouse_since FROM nodes WHERE id = 'node-1'`).Scan(&direct, &state, &since); err != nil {
				t.Fatal(err)
			}
			if !direct.Valid || direct.Int64 != 2 || !state.Valid || state.String != unreachable || !since.Valid || since.Int64 != at {
				t.Errorf("the flush stored peers %+v, lighthouse %+v since %+v; want 2, unreachable since %d", direct, state, since, at)
			}
		})
	}
}

// With nothing waiting for the flush, a beat without a report still stores its
// address: a renewal of an idle device is what tells the server where it is.
func TestRecordLiveness_StoresTheAddressWhenNothingIsPending(t *testing.T) {
	store, pair := newHeartbeatTestDB(t)
	defer pair.ReadDB.Close()

	store.RecordLiveness("node-2", "7.7.7.7")
	store.FlushHeartbeats()

	var ip string
	pair.ReadDB.QueryRow("SELECT agent_real_ip FROM nodes WHERE id = 'node-2'").Scan(&ip)
	if ip != "7.7.7.7" {
		t.Errorf("agent_real_ip = %q, want 7.7.7.7", ip)
	}
}
