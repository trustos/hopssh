package client

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/slackhq/nebula/cert"
)

// A network is Connected when its certificate is valid, the network-change
// watcher is alive and this device reaches the lighthouse (decision of
// 2026-12-08, docs/wiki/decisions/desktop-status-and-device-list.md). A
// heartbeat (HTTPS to the control plane) alone no longer counts, and neither
// does a tunnel to the lighthouse that answers nothing: Phase P painted green
// on either.

func reached(state string, now time.Time) *reachSnapshot {
	return &reachSnapshot{At: now, Lighthouse: state, Since: now.Add(-time.Minute), LastHeard: now.Add(-5 * time.Second)}
}

func TestConnection_OnlyWhenTheLighthouseIsReached(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name          string
		cert, watcher bool
		snap          *reachSnapshot
		want          bool
		state         string
	}{
		{"all well", true, true, reached(reachReached, now), true, reachReached},
		{"lighthouse unreachable", true, true, reached(reachUnreachable, now), false, reachUnreachable},
		{"lighthouse connecting", true, true, reached(reachConnecting, now), false, reachConnecting},
		{"no result yet", true, true, nil, false, reachConnecting},
		{"certificate expired", false, true, reached(reachReached, now), false, reachReached},
		{"watcher stuck", true, false, reached(reachReached, now), false, reachReached},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, lh := connection(c.cert, c.watcher, c.snap)
			if got != c.want {
				t.Errorf("connected %v, want %v", got, c.want)
			}
			if lh == nil || lh.State != c.state {
				t.Fatalf("lighthouse %+v, want state %q", lh, c.state)
			}
			if c.snap != nil && (lh.Since != c.snap.Since.Unix() || lh.LastHeard != c.snap.LastHeard.Unix()) {
				t.Errorf("lighthouse %+v, want since %d, last heard %d", lh, c.snap.Since.Unix(), c.snap.LastHeard.Unix())
			}
		})
	}
}

// A result the loop stopped renewing is not trusted.
func TestReachNow_StaleIsNone(t *testing.T) {
	inst := testInstance(t, "home", t.TempDir())
	now := time.Now()
	if inst.reachNow(now) != nil {
		t.Fatal("a result before the loop ran")
	}
	inst.reach.Store(reached(reachReached, now))
	if inst.reachNow(now.Add(reachStale)) == nil {
		t.Error("a result as old as reachStale was dropped")
	}
	if inst.reachNow(now.Add(reachStale+time.Second)) != nil {
		t.Error("a result older than reachStale was used")
	}
}

// Integration-style test using the real expired-cert fixture from
// the user's MBP 2026-05-02 incident. Demonstrates the bug that
// motivated this fix: pre-Phase-P the green pill rendered while
// the cert was hard-expired.
func TestEnrollmentStatus_ExpiredCertFixtureLastError(t *testing.T) {
	// Read the actual expired Nebula cert from the fixture.
	// The cert NotAfter is 2026-05-02T06:14:27Z — already in the
	// past at any time the test runs after that date.
	pem, err := readFixtureCert(t)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	notAfter, err := parseNebulaCertNotAfter(pem)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	expectedNotAfter := time.Date(2026, 5, 2, 6, 14, 27, 0, time.UTC)
	if !notAfter.Equal(expectedNotAfter) {
		t.Errorf("fixture NotAfter = %s, expected %s", notAfter.Format(time.RFC3339), expectedNotAfter.Format(time.RFC3339))
	}
	// The pre-Phase-P bug: this cert would render green. Now it
	// cannot — production derivation gates on certValid and
	// LastError = "certificate expired" sets certValid = false.
	certValid := time.Until(notAfter) > 0
	if certValid {
		t.Skipf("test must be run after 2026-05-02T06:14:27Z; cert hasn't expired yet at %s", time.Now().UTC().Format(time.RFC3339))
	}
	// Whatever the lighthouse says: if the cert is expired, Connected MUST be false.
	if ok, _ := connection(certValid, true, reached(reachReached, time.Now())); ok {
		t.Errorf("expired-cert fixture rendered Connected=true with the lighthouse reached (regression of Phase P fix)")
	}
}

// Test helpers — read the on-disk fixture without dragging
// internal/api into the agent build.

func readFixtureCert(t *testing.T) ([]byte, error) {
	t.Helper()
	const fixturePath = "testdata/expired-cert-mbp-2026-05-02/node.crt"
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(data), "NEBULA CERTIFICATE") {
		return nil, errors.New("fixture is not a Nebula certificate")
	}
	return data, nil
}

// parseNebulaCertNotAfter unmarshals a Nebula PEM cert and returns
// its NotAfter timestamp.
func parseNebulaCertNotAfter(pem []byte) (time.Time, error) {
	c, _, err := cert.UnmarshalCertificateFromPEM(pem)
	if err != nil {
		return time.Time{}, err
	}
	return c.NotAfter(), nil
}
