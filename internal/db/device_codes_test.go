package db

import (
	"errors"
	"testing"
)

// A device code is used in the transaction that writes the node
// (ClaimAuthorizedIn). Before, it was spent first: when issuing the
// certificate failed, the device had no node and its code was gone.
func TestDeviceCodes_ClaimAuthorizedIn(t *testing.T) {
	p, enc := openTestDB(t)
	addTestNetwork(t, p, enc, "net")
	s := NewDeviceCodeStore(p)
	dc, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	claim := func(commit bool) error {
		t.Helper()
		tx, err := p.WriteDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := s.ClaimAuthorizedIn(tx, dc.DeviceCode, "node-1"); err != nil {
			return err
		}
		if commit {
			return tx.Commit()
		}
		return nil
	}
	status := func() *DeviceCode {
		t.Helper()
		got, err := s.GetByDeviceCode(dc.DeviceCode)
		if err != nil || got == nil {
			t.Fatalf("GetByDeviceCode = %v, %v", got, err)
		}
		return got
	}

	if err := claim(true); !errors.Is(err, ErrTokenGone) {
		t.Errorf("claim of a code not yet approved = %v, want ErrTokenGone", err)
	}
	if err := s.Authorize(dc.UserCode, "owner", "net"); err != nil {
		t.Fatal(err)
	}
	if err := claim(false); err != nil {
		t.Fatal(err)
	}
	if got := status(); got.Status != "authorized" || got.NodeID != nil {
		t.Errorf("after a rolled-back claim: status %q node %v, want authorized and none", got.Status, got.NodeID)
	}
	if err := claim(true); err != nil {
		t.Fatal(err)
	}
	if got := status(); got.Status != "completed" || got.NodeID == nil || *got.NodeID != "node-1" {
		t.Errorf("after the claim: status %q node %v, want completed and node-1", got.Status, got.NodeID)
	}
	if err := claim(true); !errors.Is(err, ErrTokenGone) {
		t.Errorf("second claim = %v, want ErrTokenGone", err)
	}

	expired, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(expired.UserCode, "owner", "net"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteDB.Exec(`UPDATE device_codes SET expires_at = 1 WHERE user_code = ?`, expired.UserCode); err != nil {
		t.Fatal(err)
	}
	tx, err := p.WriteDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := s.ClaimAuthorizedIn(tx, expired.DeviceCode, "node-2"); !errors.Is(err, ErrTokenGone) {
		t.Errorf("claim of an expired code = %v, want ErrTokenGone", err)
	}
}
