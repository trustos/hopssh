package selfupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ChecksumsComment is the trusted comment of a release's SHA256SUMS.minisig:
// it says which release the checksums are of.
func ChecksumsComment(version string) string { return "hopssh " + version + " SHA256SUMS" }

// VerifyChecksums checks that sig is a signature of sums with a release key
// this build has, made for version.
func VerifyChecksums(sums, sig []byte, version string) error {
	pubs, err := releasePubs()
	if err != nil {
		return err
	}
	return VerifyChecksumsWith(pubs, sums, sig, version)
}

// VerifyChecksumsWith is VerifyChecksums with the minisign public keys pubs
// (the texts of .pub files) in place of the keys of this build. The release
// command checks a release with the keys committed to origin/main.
func VerifyChecksumsWith(pubs []string, sums, sig []byte, version string) error {
	keys, err := parsePublicKeys(pubs)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errors.New("no release key to check the checksums with")
	}
	return verifyChecksums(keys, sums, sig, version)
}

func verifyChecksums(keys []publicKey, sums, sig []byte, version string) error {
	comment, err := verifySignature(keys, sums, sig)
	if err != nil {
		return fmt.Errorf("the checksums of %s are not signed with a release key: %v", version, err)
	}
	if want := ChecksumsComment(version); comment != want {
		return fmt.Errorf("the checksums are signed as %q, not %q", comment, want)
	}
	return nil
}

// sumsLine is a line of SHA256SUMS as sha256sum writes it.
var sumsLine = regexp.MustCompile(`^([0-9a-f]{64})  ([A-Za-z0-9._-]+)$`)

// CheckReleaseDir checks a release's files in dir before release.yml uploads
// them (scripts/verify-release), with the code hop-agent update checks them
// with: SHA256SUMS.minisig must be a signature of SHA256SUMS with a key this
// build trusts, for tag, and SHA256SUMS must list every hop-* file in dir,
// each with its SHA-256, and no file that is not there.
func CheckReleaseDir(dir, tag string) error {
	sums, err := os.ReadFile(filepath.Join(dir, checksumsFile))
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(filepath.Join(dir, signatureFile))
	if err != nil {
		return err
	}
	if err := VerifyChecksums(sums, sig, tag); err != nil {
		return err
	}

	listed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
		m := sumsLine.FindStringSubmatch(line)
		if m == nil {
			return fmt.Errorf("%s: %q is not a line of sha256sum", checksumsFile, line)
		}
		if _, twice := listed[m[2]]; twice {
			return fmt.Errorf("%s names %s twice", checksumsFile, m[2])
		}
		listed[m[2]] = m[1]
	}
	binaries, err := filepath.Glob(filepath.Join(dir, "hop-*"))
	if err != nil {
		return err
	}
	for _, path := range binaries {
		if _, ok := listed[filepath.Base(path)]; !ok {
			return fmt.Errorf("%s is not in %s", filepath.Base(path), checksumsFile)
		}
	}
	for name, want := range listed {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("%s names %s: %w", checksumsFile, name, err)
		}
		if got := sha256.Sum256(b); hex.EncodeToString(got[:]) != want {
			return fmt.Errorf("%s is not the file %s names", name, checksumsFile)
		}
	}
	return nil
}
