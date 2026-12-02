package db

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func newTokenStore(t *testing.T) (*EnrollmentTokenStore, *DBPair) {
	t.Helper()
	p, enc := openTestDB(t)
	addTestNetwork(t, p, enc, "net-a")
	addTestNetwork(t, p, enc, "net-b")
	return NewEnrollmentTokenStore(p), p
}

func consume(t *testing.T, p *DBPair, s *EnrollmentTokenStore, id string) error {
	t.Helper()
	tx, err := p.WriteDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := s.ConsumeIn(tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// A token is found by its secret and kind until it is used; using it twice
// fails the second time.
func TestEnrollmentTokens_LookupAndConsume(t *testing.T) {
	s, p := newTokenStore(t)
	tok, err := s.Create("net-a", "owner", TokenKindEnroll, "secret-1", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if tok.ID == "" || tok.NetworkID != "net-a" || tok.CreatedBy != "owner" || tok.Kind != TokenKindEnroll {
		t.Fatalf("Create = %+v", tok)
	}
	got, err := s.Lookup("secret-1", TokenKindEnroll)
	if err != nil || got == nil || got.ID != tok.ID {
		t.Fatalf("Lookup = %+v, %v; want %s", got, err, tok.ID)
	}
	if got, err := s.Lookup("secret-1", TokenKindBundle); err != nil || got != nil {
		t.Errorf("Lookup of the other kind = %+v, %v; want none", got, err)
	}
	if got, err := s.Lookup("wrong", TokenKindEnroll); err != nil || got != nil {
		t.Errorf("Lookup of a wrong secret = %+v, %v; want none", got, err)
	}
	if err := consume(t, p, s, tok.ID); err != nil {
		t.Fatalf("ConsumeIn: %v", err)
	}
	if got, _ := s.Lookup("secret-1", TokenKindEnroll); got != nil {
		t.Errorf("Lookup after use = %+v, want none", got)
	}
	if err := consume(t, p, s, tok.ID); !errors.Is(err, ErrTokenGone) {
		t.Errorf("second ConsumeIn = %v, want ErrTokenGone", err)
	}
}

// Only a hash of the secret is stored.
func TestEnrollmentTokens_StoresOnlyTheHash(t *testing.T) {
	s, p := newTokenStore(t)
	tok, err := s.Create("net-a", "owner", TokenKindEnroll, "secret-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := p.ReadDB.QueryRow(`SELECT token_hash FROM enrollment_tokens WHERE id = ?`, tok.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != hashToken("secret-1") {
		t.Errorf("stored %q, want the SHA-256 of the secret", stored)
	}
}

// An expired token is not found, cannot be used, is not listed and is
// deleted by DeleteExpired.
func TestEnrollmentTokens_Expired(t *testing.T) {
	s, p := newTokenStore(t)
	tok, err := s.Create("net-a", "owner", TokenKindEnroll, "old", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteDB.Exec(`UPDATE enrollment_tokens SET expires_at = ? WHERE id = ?`, time.Now().Unix()-1, tok.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Lookup("old", TokenKindEnroll); got != nil {
		t.Errorf("Lookup of an expired token = %+v", got)
	}
	if got, _ := s.Get(tok.ID); got != nil {
		t.Errorf("Get of an expired token = %+v", got)
	}
	if list, _ := s.ListForNetwork("net-a"); len(list) != 0 {
		t.Errorf("ListForNetwork lists %d expired tokens", len(list))
	}
	if err := consume(t, p, s, tok.ID); !errors.Is(err, ErrTokenGone) {
		t.Errorf("ConsumeIn of an expired token = %v, want ErrTokenGone", err)
	}
	if err := s.DeleteExpired(); err != nil {
		t.Fatal(err)
	}
	var n int
	p.ReadDB.QueryRow(`SELECT COUNT(*) FROM enrollment_tokens`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows after DeleteExpired, want 0", n)
	}
}

// A network holds at most MaxOpenTokens unused tokens of both kinds; a used
// or expired one makes room, and other networks are not affected.
func TestEnrollmentTokens_CapPerNetwork(t *testing.T) {
	s, p := newTokenStore(t)
	var first *EnrollmentToken
	for i := 0; i < MaxOpenTokens; i++ {
		kind := TokenKindEnroll
		if i%2 == 1 {
			kind = TokenKindBundle
		}
		tok, err := s.Create("net-a", "owner", kind, fmt.Sprintf("s%d", i), time.Minute)
		if err != nil {
			t.Fatalf("token %d: %v", i, err)
		}
		if first == nil {
			first = tok
		}
	}
	if _, err := s.Create("net-a", "owner", TokenKindEnroll, "one-more", time.Minute); !errors.Is(err, ErrTooManyTokens) {
		t.Fatalf("token %d = %v, want ErrTooManyTokens", MaxOpenTokens+1, err)
	}
	if _, err := s.Create("net-b", "owner", TokenKindEnroll, "other-net", time.Minute); err != nil {
		t.Errorf("another network: %v", err)
	}
	if err := consume(t, p, s, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("net-a", "owner", TokenKindEnroll, "after-use", time.Minute); err != nil {
		t.Errorf("after one was used: %v", err)
	}
	if _, err := p.WriteDB.Exec(`UPDATE enrollment_tokens SET expires_at = 1 WHERE token_hash = ?`, hashToken("s1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("net-a", "owner", TokenKindEnroll, "after-expiry", time.Minute); err != nil {
		t.Errorf("after one expired: %v", err)
	}
}

// Many tokens made at once never go past the cap.
func TestEnrollmentTokens_CapHoldsUnderConcurrency(t *testing.T) {
	s, p := newTokenStore(t)
	var wg sync.WaitGroup
	for i := 0; i < 3*MaxOpenTokens; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.Create("net-a", "owner", TokenKindEnroll, fmt.Sprintf("c%d", i), time.Minute)
		}(i)
	}
	wg.Wait()
	var n int
	p.ReadDB.QueryRow(`SELECT COUNT(*) FROM enrollment_tokens WHERE network_id = 'net-a'`).Scan(&n)
	if n != MaxOpenTokens {
		t.Errorf("%d tokens, want %d", n, MaxOpenTokens)
	}
}

// Revoke deletes a token of the network it names, and only there.
func TestEnrollmentTokens_Revoke(t *testing.T) {
	s, _ := newTokenStore(t)
	tok, err := s.Create("net-a", "owner", TokenKindEnroll, "r", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Revoke("net-b", tok.ID); err != nil || ok {
		t.Errorf("Revoke through another network = %v, %v; want false", ok, err)
	}
	if got, _ := s.Get(tok.ID); got == nil {
		t.Fatal("token gone after a revoke through another network")
	}
	if ok, err := s.Revoke("net-a", tok.ID); err != nil || !ok {
		t.Errorf("Revoke = %v, %v; want true", ok, err)
	}
	if got, _ := s.Lookup("r", TokenKindEnroll); got != nil {
		t.Error("a revoked token is still found")
	}
}

// A token dies with its network.
func TestEnrollmentTokens_GoWithTheirNetwork(t *testing.T) {
	s, p := newTokenStore(t)
	if _, err := s.Create("net-a", "owner", TokenKindEnroll, "n", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteDB.Exec(`DELETE FROM networks WHERE id = 'net-a'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := p.ReadDB.QueryRow(`SELECT COUNT(*) FROM enrollment_tokens`).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d tokens left after their network was deleted", n)
	}
}
