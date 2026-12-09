package selfupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// trust makes the tests of this process trust only the keys pubs (the texts of
// .pub files).
func trust(t *testing.T, pubs ...string) {
	t.Helper()
	saved := releasePubs
	releasePubs = func() ([]string, error) { return pubs, nil }
	t.Cleanup(func() { releasePubs = saved })
}

// release.yml runs CheckReleaseDir (scripts/verify-release) on what it is
// about to upload: what it accepts, hop-agent update must accept too, and
// what would leave a device unable to update must stop the release.
func TestCheckReleaseDir(t *testing.T) {
	key, other := newTestKey(t), newTestKey(t)
	trust(t, key.pubFile())
	const tag = "v1.2.3"

	files := map[string]string{
		"hop-agent-linux-amd64":        "agent",
		"hop-server-windows-arm64.exe": "server",
	}
	sumsOf := func(files map[string]string) string {
		var s strings.Builder
		for _, name := range []string{"hop-agent-linux-amd64", "hop-server-windows-arm64.exe"} {
			if content, ok := files[name]; ok {
				h := sha256.Sum256([]byte(content))
				fmt.Fprintf(&s, "%s  %s\n", hex.EncodeToString(h[:]), name)
			}
		}
		return s.String()
	}
	good := sumsOf(files)

	for _, tc := range []struct {
		what   string
		files  map[string]string // the binaries; nil: files
		sums   string            // SHA256SUMS; "": good
		sig    []byte            // nil: key signs sums for tag
		noSig  bool
		wantOK bool
	}{
		{what: "complete", wantOK: true},
		{what: "install.sh and others are not binaries", files: map[string]string{
			"hop-agent-linux-amd64": "agent", "hop-server-windows-arm64.exe": "server", "install.sh": "#!/bin/sh", "README": "x",
		}, wantOK: true},
		{what: "a binary changed after", files: map[string]string{"hop-agent-linux-amd64": "agent2", "hop-server-windows-arm64.exe": "server"}},
		{what: "a binary that is not in the checksums", files: map[string]string{
			"hop-agent-linux-amd64": "agent", "hop-server-windows-arm64.exe": "server", "hop-agent-darwin-arm64": "new",
		}},
		{what: "a binary the checksums name is not there", files: map[string]string{"hop-agent-linux-amd64": "agent"}},
		{what: "a name twice", sums: good + strings.SplitAfter(good, "\n")[0]},
		{what: "a line that is not a checksum", sums: good + "not a checksum line\n"},
		{what: "a path for a name", sums: good + strings.Repeat("0", 64) + "  ../hop-agent-linux-amd64\n"},
		{what: "binary mode", sums: strings.ReplaceAll(good, "  hop-", " *hop-")},
		{what: "no checksums at all", sums: "\n"},
		{what: "signed for another release", sig: key.sign([]byte(good), ChecksumsComment("v1.2.4"), false)},
		{what: "signed with a key this release does not trust", sig: other.sign([]byte(good), ChecksumsComment(tag), false)},
		{what: "no signature", noSig: true},
	} {
		t.Run(tc.what, func(t *testing.T) {
			dir := t.TempDir()
			fs := tc.files
			if fs == nil {
				fs = files
			}
			for name, content := range fs {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sums := tc.sums
			if sums == "" {
				sums = good
			}
			if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
				t.Fatal(err)
			}
			if !tc.noSig {
				sig := tc.sig
				if sig == nil {
					sig = key.sign([]byte(sums), ChecksumsComment(tag), false)
				}
				if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS.minisig"), sig, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := CheckReleaseDir(dir, tag)
			if ok := err == nil; ok != tc.wantOK {
				t.Fatalf("accepted %v, want %v: %v", ok, tc.wantOK, err)
			}
			t.Log(err)
		})
	}
}
