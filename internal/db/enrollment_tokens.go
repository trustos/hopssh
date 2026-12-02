package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Kinds of enrollment token: one for hop-agent enroll --token, and the
// secret of a bundle's download link.
const (
	TokenKindEnroll = "token"
	TokenKindBundle = "bundle"
)

// MaxOpenTokens is how many unused tokens of both kinds a network holds at
// once. A token takes no address and no node, but each is a way into the
// network for 10 to 15 minutes; 20 covers bringing in a rack of machines.
const MaxOpenTokens = 20

var (
	// ErrTooManyTokens: the network holds MaxOpenTokens unused tokens.
	ErrTooManyTokens = errors.New("too many unused enrollment tokens in this network")
	// ErrTokenGone: the token was used, revoked or expired meanwhile.
	ErrTokenGone = errors.New("enrollment token used, revoked or expired")
)

// EnrollmentToken is a token waiting for a device. The node the device
// becomes takes its ID. The secret is never stored, only its SHA-256.
type EnrollmentToken struct {
	ID        string
	Kind      string
	NetworkID string
	CreatedBy string
	CreatedAt int64
	ExpiresAt int64
}

type EnrollmentTokenStore struct {
	rdb *sql.DB
	wdb *sql.DB
}

func NewEnrollmentTokenStore(p *DBPair) *EnrollmentTokenStore {
	return &EnrollmentTokenStore{rdb: p.ReadDB, wdb: p.WriteDB}
}

const tokenColumns = `id, kind, network_id, created_by, created_at, expires_at`

func scanToken(row interface{ Scan(...any) error }) (*EnrollmentToken, error) {
	t := &EnrollmentToken{}
	err := row.Scan(&t.ID, &t.Kind, &t.NetworkID, &t.CreatedBy, &t.CreatedAt, &t.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// Create stores a token of kind for secret, valid for ttl.
// ErrTooManyTokens when the network holds MaxOpenTokens unused ones.
func (s *EnrollmentTokenStore) Create(networkID, createdBy, kind, secret string, ttl time.Duration) (*EnrollmentToken, error) {
	now := time.Now()
	t := &EnrollmentToken{ID: uuid.New().String(), Kind: kind, NetworkID: networkID, CreatedBy: createdBy,
		CreatedAt: now.Unix(), ExpiresAt: now.Add(ttl).Unix()}
	tx, err := s.wdb.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	var open int
	if err := tx.QueryRow(`SELECT count(*) FROM enrollment_tokens WHERE network_id = ? AND expires_at > ?`,
		networkID, now.Unix()).Scan(&open); err != nil {
		return nil, err
	}
	if open >= MaxOpenTokens {
		return nil, ErrTooManyTokens
	}
	if _, err := tx.Exec(`INSERT INTO enrollment_tokens (id, token_hash, kind, network_id, created_by, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, t.ID, hashToken(secret), kind, networkID, createdBy, t.CreatedAt, t.ExpiresAt); err != nil {
		return nil, fmt.Errorf("create enrollment token: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return t, nil
}

// Lookup finds the unexpired token of kind for secret; nil if there is none.
// Only ConsumeIn decides whether it can still be used.
func (s *EnrollmentTokenStore) Lookup(secret, kind string) (*EnrollmentToken, error) {
	return scanToken(s.rdb.QueryRow(`SELECT `+tokenColumns+` FROM enrollment_tokens
		WHERE token_hash = ? AND kind = ? AND expires_at > ?`, hashToken(secret), kind, time.Now().Unix()))
}

// Get returns the unexpired token id; nil if there is none.
func (s *EnrollmentTokenStore) Get(id string) (*EnrollmentToken, error) {
	return scanToken(s.rdb.QueryRow(`SELECT `+tokenColumns+` FROM enrollment_tokens
		WHERE id = ? AND expires_at > ?`, id, time.Now().Unix()))
}

// ConsumeIn uses token id inside tx: it is gone when tx commits.
// ErrTokenGone when it was used, revoked or expired.
func (s *EnrollmentTokenStore) ConsumeIn(tx *sql.Tx, id string) error {
	res, err := tx.Exec(`DELETE FROM enrollment_tokens WHERE id = ? AND expires_at > ?`, id, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("use enrollment token: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrTokenGone
	}
	return nil
}

// ListForNetwork returns the network's unexpired tokens, newest first.
func (s *EnrollmentTokenStore) ListForNetwork(networkID string) ([]*EnrollmentToken, error) {
	rows, err := s.rdb.Query(`SELECT `+tokenColumns+` FROM enrollment_tokens
		WHERE network_id = ? AND expires_at > ? ORDER BY created_at DESC, id`, networkID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*EnrollmentToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Revoke deletes token id of network networkID; false if there was none.
func (s *EnrollmentTokenStore) Revoke(networkID, id string) (bool, error) {
	res, err := s.wdb.Exec(`DELETE FROM enrollment_tokens WHERE id = ? AND network_id = ?`, id, networkID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteExpired removes the tokens past their time.
func (s *EnrollmentTokenStore) DeleteExpired() error {
	_, err := s.wdb.Exec(`DELETE FROM enrollment_tokens WHERE expires_at <= ?`, time.Now().Unix())
	return err
}
