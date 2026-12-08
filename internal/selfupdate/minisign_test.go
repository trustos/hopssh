package selfupdate

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"golang.org/x/crypto/blake2b"
)

// testdata/minisign was made with the real minisign (2.0, an Ed25519 key:
// -G -E -W), not with the signer below, so the check is tested against an
// independent implementation of the format:
//
//	minisign -S -s test.key -m SHA256SUMS -x SHA256SUMS.minisig -t "hopssh v9.9.9 SHA256SUMS"
//	minisign -S -l -s test.key -m SHA256SUMS -x legacy.minisig -t "hopssh v9.9.9 SHA256SUMS"
//
// The secret key was thrown away.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/minisign/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixtureKey(t *testing.T) publicKey {
	t.Helper()
	k, err := parsePublicKey(string(fixture(t, "test.pub")))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestVerifySignature_MadeByMinisign(t *testing.T) {
	comment, err := verifySignature([]publicKey{fixtureKey(t)}, fixture(t, "SHA256SUMS"), fixture(t, "SHA256SUMS.minisig"))
	if err != nil {
		t.Fatal(err)
	}
	if comment != "hopssh v9.9.9 SHA256SUMS" {
		t.Errorf("trusted comment %q", comment)
	}
	// Any of the keys may have signed it.
	other := newTestKey(t)
	if _, err := verifySignature([]publicKey{other.pub, fixtureKey(t)}, fixture(t, "SHA256SUMS"), fixture(t, "SHA256SUMS.minisig")); err != nil {
		t.Errorf("with two keys: %v", err)
	}
}

func TestVerifySignature_Refuses(t *testing.T) {
	key := fixtureKey(t)
	sums := fixture(t, "SHA256SUMS")
	sig := fixture(t, "SHA256SUMS.minisig")
	lines := strings.Split(string(sig), "\n")
	other := newTestKey(t)

	// The fixture's key id with another key: the signature names it, the
	// key must still not verify it.
	impostor := other.pub
	impostor.id = key.id

	flip := func(line int, at int) []byte {
		raw, err := base64.StdEncoding.DecodeString(lines[line])
		if err != nil {
			t.Fatal(err)
		}
		raw[at] ^= 1
		l := append([]string(nil), lines...)
		l[line] = base64.StdEncoding.EncodeToString(raw)
		return []byte(strings.Join(l, "\n"))
	}
	replaceLine := func(line int, s string) []byte {
		l := append([]string(nil), lines...)
		l[line] = s
		return []byte(strings.Join(l, "\n"))
	}

	for _, tc := range []struct {
		what string
		keys []publicKey
		data []byte
		sig  []byte
	}{
		{"no key", nil, sums, sig},
		{"another key", []publicKey{other.pub}, sums, sig},
		{"another key with the same id", []publicKey{impostor}, sums, sig},
		{"other checksums", []publicKey{key}, append(append([]byte(nil), sums...), '\n'), sig},
		{"the trusted comment changed", []publicKey{key}, sums, bytes.Replace(sig, []byte("v9.9.9"), []byte("v9.9.8"), 1)},
		{"a bit of the signature", []publicKey{key}, sums, flip(1, 20)},
		{"a bit of the key id", []publicKey{key}, sums, flip(1, 3)},
		{"a bit of the comment's signature", []publicKey{key}, sums, flip(3, 5)},
		{"the legacy kind (minisign -l)", []publicKey{key}, sums, fixture(t, "legacy.minisig")},
		{"no trusted comment line", []publicKey{key}, sums, replaceLine(2, "hopssh v9.9.9 SHA256SUMS")},
		{"no untrusted comment line", []publicKey{key}, sums, replaceLine(0, "signature from minisign secret key")},
		{"not base64", []publicKey{key}, sums, replaceLine(1, "not base64!")},
		{"a short signature", []publicKey{key}, sums, replaceLine(1, lines[1][:40])},
		{"a short comment signature", []publicKey{key}, sums, replaceLine(3, lines[3][:40])},
		{"three lines", []publicKey{key}, sums, []byte(strings.Join(lines[:3], "\n"))},
		{"a line more", []publicKey{key}, sums, append(append([]byte(nil), sig...), []byte("more\n")...)},
		{"empty", []publicKey{key}, sums, nil},
	} {
		t.Run(tc.what, func(t *testing.T) {
			if comment, err := verifySignature(tc.keys, tc.data, tc.sig); err == nil {
				t.Errorf("accepted, trusted comment %q", comment)
			}
		})
	}
}

func TestParsePublicKey(t *testing.T) {
	file := string(fixture(t, "test.pub"))
	line := strings.Split(strings.TrimSpace(file), "\n")[1]
	for _, s := range []string{file, line, line + "\n", strings.TrimSpace(file)} {
		k, err := parsePublicKey(s)
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if k != fixtureKey(t) {
			t.Errorf("%q: another key", s)
		}
	}
	raw, _ := base64.StdEncoding.DecodeString(line)
	alg := append([]byte("ED"), raw[2:]...) // a signature's algorithm, not a key's
	for _, s := range []string{
		"",
		"not base64!",
		line[:30],
		base64.StdEncoding.EncodeToString(alg),
		base64.StdEncoding.EncodeToString(append(raw, 0)),
		"comment without its prefix\n" + line,
		"untrusted comment: a\nuntrusted comment: b\n" + line,
	} {
		if _, err := parsePublicKey(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

// The keys a build trusts are keys/*.pub. Every file there must be a key:
// one that does not parse would leave every device of that release unable
// to update.
func TestLoadKeys(t *testing.T) {
	keys, err := loadKeys(keyDir)
	if err != nil && !strings.Contains(err.Error(), "no release key") {
		t.Fatalf("keys/: %v", err)
	}
	t.Logf("%d release keys compiled in", len(keys))

	a, b := newTestKey(t), newTestKey(t)
	two, err := loadKeys(fstest.MapFS{
		"keys/a.pub":    {Data: []byte(a.pubFile())},
		"keys/b.pub":    {Data: []byte(b.pubFile())},
		"keys/README":   {Data: []byte("not a key")},
		"keys/c.pub.md": {Data: []byte("not a key either")},
	})
	if err != nil || len(two) != 2 {
		t.Fatalf("two keys: %v %v", two, err)
	}
	if _, err := loadKeys(fstest.MapFS{"keys/README": {Data: []byte("x")}}); err == nil {
		t.Error("no key: no error")
	}
	if _, err := loadKeys(fstest.MapFS{"keys/a.pub": {Data: []byte("garbage")}}); err == nil {
		t.Error("a key that does not parse: no error")
	}
}

// testKey signs as minisign does, for the cases the fixture cannot cover:
// another key, another comment, other data.
type testKey struct {
	pub  publicKey
	priv ed25519.PrivateKey
}

func newTestKey(t *testing.T) testKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := testKey{priv: priv}
	copy(k.pub.key[:], pub)
	if _, err := rand.Read(k.pub.id[:]); err != nil {
		t.Fatal(err)
	}
	return k
}

// pubLine is the key's base64 line, pubFile the whole .pub file.
func (k testKey) pubLine() string {
	return base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), k.pub.id[:]...), k.pub.key[:]...))
}

func (k testKey) pubFile() string {
	return "untrusted comment: minisign public key (test)\n" + k.pubLine() + "\n"
}

// sign returns a .minisig file for data. legacy signs data itself ("Ed"),
// as minisign -l does, instead of its BLAKE2b-512 hash ("ED").
func (k testKey) sign(data []byte, comment string, legacy bool) []byte {
	alg, msg := "ED", data
	if legacy {
		alg = "Ed"
	} else {
		h := blake2b.Sum512(data)
		msg = h[:]
	}
	sig := ed25519.Sign(k.priv, msg)
	global := ed25519.Sign(k.priv, append(append([]byte(nil), sig...), comment...))
	line := append(append([]byte(alg), k.pub.id[:]...), sig...)
	return []byte("untrusted comment: signature from minisign secret key (test)\n" +
		base64.StdEncoding.EncodeToString(line) + "\n" +
		"trusted comment: " + comment + "\n" +
		base64.StdEncoding.EncodeToString(global) + "\n")
}

// The test signer agrees with the check, and its legacy kind is refused.
func TestTestSigner(t *testing.T) {
	k := newTestKey(t)
	data := []byte("checksums\n")
	comment, err := verifySignature([]publicKey{k.pub}, data, k.sign(data, "hopssh v1.2.3 SHA256SUMS", false))
	if err != nil || comment != "hopssh v1.2.3 SHA256SUMS" {
		t.Fatalf("%q %v", comment, err)
	}
	if _, err := verifySignature([]publicKey{k.pub}, data, k.sign(data, "c", true)); err == nil {
		t.Error("legacy accepted")
	}
	if k2, err := parsePublicKey(k.pubFile()); err != nil || k2 != k.pub {
		t.Errorf("pubFile: %v", err)
	}
}
