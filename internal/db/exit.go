package db

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
)

// Exit is a node's exit-node settings (docs/wiki/decisions/exit-nodes.md).
// The columns are read here and not in Node: the generated queries of Node
// list their columns, and only the exit code needs these.
type Exit struct {
	NodeID     string
	Offer      bool   // an admin offered the node as an exit
	Via        string // the exit this node uses; "" for none
	SetAt      int64  // when Via was chosen, unix milliseconds; 0 if never
	Report     string // the exit part of the node's last heartbeat, JSON; "" if none
	CertUnsafe string // the unsafe networks of the node's last cert, comma separated
	// Routes are the subnet routes an admin approved for the node
	// (docs/wiki/decisions/subnet-routes.md). They are read here because
	// the cert carries them beside the exit's 0.0.0.0/0.
	Routes []string
}

const exitColumns = `id, exit_offer, COALESCE(exit_via, ''), COALESCE(exit_set_at, 0), COALESCE(exit_report, ''), cert_unsafe, COALESCE(routes, '')`

func scanExit(row interface{ Scan(...any) error }) (*Exit, error) {
	var e Exit
	var routes string
	if err := row.Scan(&e.NodeID, &e.Offer, &e.Via, &e.SetAt, &e.Report, &e.CertUnsafe, &routes); err != nil {
		return nil, err
	}
	// Routes that do not decode are no routes: one bad row must not take
	// the exits and routes of the whole network with it.
	var rs []NodeRoute
	if routes != "" && json.Unmarshal([]byte(routes), &rs) == nil {
		for _, r := range rs {
			e.Routes = append(e.Routes, r.Route)
		}
	}
	return &e, nil
}

// GetExit returns the exit settings of a node, or sql.ErrNoRows.
func (s *NodeStore) GetExit(nodeID string) (*Exit, error) {
	return scanExit(s.rdb.QueryRow(`SELECT `+exitColumns+` FROM nodes WHERE id = ?`, nodeID))
}

// ExitsForNetwork returns the exit settings of every node of a network, by
// node ID.
func (s *NodeStore) ExitsForNetwork(networkID string) (map[string]*Exit, error) {
	rows, err := s.rdb.Query(`SELECT `+exitColumns+` FROM nodes WHERE network_id = ?`, networkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Exit{}
	for rows.Next() {
		e, err := scanExit(rows)
		if err != nil {
			return nil, err
		}
		out[e.NodeID] = e
	}
	return out, rows.Err()
}

// SetExitOffer records whether an admin offers the node as an exit.
func (s *NodeStore) SetExitOffer(nodeID string, offer bool) error {
	return s.execOne(`UPDATE nodes SET exit_offer = ? WHERE id = ?`, offer, nodeID)
}

// SetExitUse records the exit a node uses ("" for none), chosen at setAt
// (unix milliseconds). A choice older than the stored one, or of the same
// instant, is ignored: the dashboard and the device both set it, and a device
// that was offline must not overwrite a later choice with its own. It reports
// whether the choice was stored.
func (s *NodeStore) SetExitUse(nodeID, via string, setAt int64) (bool, error) {
	var v any
	if via != "" {
		v = via
	}
	res, err := s.wdb.Exec(
		`UPDATE nodes SET exit_via = ?, exit_set_at = ? WHERE id = ? AND COALESCE(exit_set_at, 0) < ?`,
		v, setAt, nodeID, setAt,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RecordExitReport stores the exit part of a heartbeat. A heartbeat without
// one (an agent older than exit nodes) leaves the stored one. It writes only
// when the report changed: heartbeats come every minute and the report rarely
// changes.
func (s *NodeStore) RecordExitReport(nodeID string, report []byte) error {
	if len(report) == 0 {
		return nil
	}
	if prev, ok := s.lastExitReport.Load(nodeID); ok && bytes.Equal(prev.([]byte), report) {
		return nil
	}
	if err := s.execOne(`UPDATE nodes SET exit_report = ? WHERE id = ?`, string(report), nodeID); err != nil {
		return err
	}
	s.lastExitReport.Store(nodeID, bytes.Clone(report))
	return nil
}

// SetCertUnsafe records the unsafe networks of the cert just issued to a node.
func (s *NodeStore) SetCertUnsafe(nodeID, unsafe string) error {
	return s.execOne(`UPDATE nodes SET cert_unsafe = ? WHERE id = ?`, unsafe, nodeID)
}

// execOne runs an update of one node and returns sql.ErrNoRows if the node
// does not exist.
func (s *NodeStore) execOne(query string, args ...any) error {
	res, err := s.wdb.Exec(query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("node: %w", sql.ErrNoRows)
	}
	return nil
}
