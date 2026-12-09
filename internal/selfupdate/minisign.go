package selfupdate

// A release's SHA256SUMS is signed in minisign's format
// (https://jedisct1.github.io/minisign/) with an Ed25519 key: what
// `minisign -G` makes (`minisign -G -E` in minisign 2). Anyone can check a
// release by hand with `minisign -Vm SHA256SUMS -P <key>`.
// docs/wiki/decisions/update-signing.md.

import (
	"crypto/ed25519"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"golang.org/x/crypto/blake2b"
)

// publicKey is a minisign public key: the Ed25519 key and the id that
// signatures name it by.
type publicKey struct {
	id  [8]byte
	key [ed25519.PublicKeySize]byte
}

// String is the id as minisign prints it.
func (k publicKey) String() string { return keyID(k.id) }

func keyID(id [8]byte) string {
	var s strings.Builder
	for i := len(id) - 1; i >= 0; i-- {
		fmt.Fprintf(&s, "%02X", id[i])
	}
	return s.String()
}

const (
	untrustedPrefix = "untrusted comment: "
	trustedPrefix   = "trusted comment: "
)

// parsePublicKey reads a public key: the content of a minisign .pub file, or
// its base64 line alone.
func parsePublicKey(text string) (publicKey, error) {
	var k publicKey
	lines := strings.Split(strings.TrimSpace(text), "\n")
	switch {
	case len(lines) == 2 && strings.HasPrefix(lines[0], untrustedPrefix):
	case len(lines) == 1:
	default:
		return k, errors.New("not a minisign public key")
	}
	raw, err := base64.StdEncoding.DecodeString(lines[len(lines)-1])
	if err != nil || len(raw) != 2+len(k.id)+len(k.key) || string(raw[:2]) != "Ed" {
		return k, errors.New("not a minisign Ed25519 public key")
	}
	copy(k.id[:], raw[2:])
	copy(k.key[:], raw[2+len(k.id):])
	return k, nil
}

// verifySignature checks a minisign signature (the content of a .minisig
// file) over data and returns its trusted comment. It must be by one of
// keys, of the kind `minisign -S` makes (over data's BLAKE2b-512 hash, not
// the legacy kind over data itself), and its trusted comment must be the one
// that was signed.
func verifySignature(keys []publicKey, data, sigFile []byte) (string, error) {
	lines := strings.Split(strings.TrimSuffix(string(sigFile), "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], untrustedPrefix) {
		return "", errors.New("not a minisign signature")
	}
	sig, err := base64.StdEncoding.DecodeString(lines[1])
	if err != nil || len(sig) != 2+8+ed25519.SignatureSize {
		return "", errors.New("not a minisign signature")
	}
	if string(sig[:2]) != "ED" {
		return "", errors.New("a signature of the legacy kind (minisign -l), which is not accepted")
	}
	comment, ok := strings.CutPrefix(lines[2], trustedPrefix)
	if !ok {
		return "", errors.New("not a minisign signature: no trusted comment")
	}
	global, err := base64.StdEncoding.DecodeString(lines[3])
	if err != nil || len(global) != ed25519.SignatureSize {
		return "", errors.New("not a minisign signature")
	}

	var id [8]byte
	copy(id[:], sig[2:])
	var key *publicKey
	for i := range keys {
		if keys[i].id == id {
			key = &keys[i]
			break
		}
	}
	if key == nil {
		return "", fmt.Errorf("signed with key %s, which this build does not trust", keyID(id))
	}
	pub := ed25519.PublicKey(key.key[:])
	hash := blake2b.Sum512(data)
	signature := sig[10:]
	if !ed25519.Verify(pub, hash[:], signature) {
		return "", fmt.Errorf("the signature (key %s) does not match the file", key)
	}
	if !ed25519.Verify(pub, append(append([]byte(nil), signature...), comment...), global) {
		return "", fmt.Errorf("the trusted comment is not the one key %s signed", key)
	}
	return comment, nil
}

// keyDir holds the public keys a release must be signed with (keys/*.pub).
//
//go:embed keys
var keyDir embed.FS

// releasePubs returns the texts of the keys a release must be signed with, as
// this build has them. Tests replace it.
var releasePubs = func() ([]string, error) { return loadPubs(keyDir) }

// loadPubs reads keys/*.pub and returns the text of each. A file there that is
// not a key is an error, and so is having none: either way no update could be
// checked.
func loadPubs(fsys fs.FS) ([]string, error) {
	names, err := fs.Glob(fsys, "keys/*.pub")
	if err != nil {
		return nil, err
	}
	var pubs []string
	for _, name := range names {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		if _, err := parsePublicKey(string(b)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		pubs = append(pubs, string(b))
	}
	if len(pubs) == 0 {
		return nil, errors.New("this build has no release key, so it cannot check an update")
	}
	return pubs, nil
}

// loadKeys is loadPubs, parsed.
func loadKeys(fsys fs.FS) ([]publicKey, error) {
	pubs, err := loadPubs(fsys)
	if err != nil {
		return nil, err
	}
	return parsePublicKeys(pubs)
}

// parsePublicKeys parses each text of pubs (see parsePublicKey).
func parsePublicKeys(pubs []string) ([]publicKey, error) {
	keys := make([]publicKey, 0, len(pubs))
	for _, p := range pubs {
		k, err := parsePublicKey(p)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}
