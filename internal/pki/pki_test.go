package pki

import (
	"net/netip"
	"testing"
	"time"

	"github.com/slackhq/nebula/cert"
)

func issueForTest(t *testing.T, unsafe []netip.Prefix) cert.Certificate {
	t.Helper()
	ca, err := GenerateCA("test-ca", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParsePrefix("10.42.1.5/24")
	b, err := IssueCertWithUnsafe(ca.CertPEM, ca.KeyPEM, "node-x", ip, []string{"node"}, unsafe, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := cert.UnmarshalCertificateFromPEM(b.CertPEM)
	if err != nil {
		t.Fatal(err)
	}
	// The CA must accept it: a cert the pool refuses would never load.
	pool := cert.NewCAPool()
	if _, err := pool.AddCAFromPEM(ca.CertPEM); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.VerifyCertificate(time.Now(), c); err != nil {
		t.Fatalf("CA refuses the cert: %v", err)
	}
	return c
}

// An exit node's cert carries the whole IPv4 internet as an unsafe network:
// without it every peer drops what it sends back (ErrInvalidRemoteIP).
func TestIssueCertWithUnsafe_ExitCarriesWholeInternet(t *testing.T) {
	c := issueForTest(t, []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")})
	got := c.UnsafeNetworks()
	if len(got) != 1 || got[0] != netip.MustParsePrefix("0.0.0.0/0") {
		t.Fatalf("unsafe networks = %v, want [0.0.0.0/0]", got)
	}
}

func TestIssueCert_NoUnsafeNetworks(t *testing.T) {
	ca, err := GenerateCA("test-ca", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	b, err := IssueCert(ca.CertPEM, ca.KeyPEM, "node-y", netip.MustParsePrefix("10.42.1.6/24"), []string{"node"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := cert.UnmarshalCertificateFromPEM(b.CertPEM)
	if err != nil {
		t.Fatal(err)
	}
	if n := c.UnsafeNetworks(); len(n) != 0 {
		t.Fatalf("unsafe networks = %v, want none", n)
	}
	if c := issueForTest(t, nil); len(c.UnsafeNetworks()) != 0 {
		t.Fatalf("nil unsafe gave %v", c.UnsafeNetworks())
	}
}
