package selfupdate

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The desktop app updates itself with tauri-plugin-updater, which checks
// each update against the desktop key compiled into the app
// (clients/desktop/src-tauri/updater.pub), not against the release keys of
// hop-agent update: docs/wiki/decisions/update-signing.md. Its signature
// (<file>.sig) is the base64 of a minisign signature file. The checks here
// are the ones the upload job of release-desktop.yml runs before it uploads
// anything (scripts/verify-desktop-release), so that a release never carries
// an update every app would refuse.

// DesktopUpdateComment is the trusted comment of a desktop update's
// signature: tab-separated fields, as Tauri's own signer writes them. The
// app installs an update only if version is the one it was offered
// (requireSignedVersion), so a signature cannot be moved to another release.
func DesktopUpdateComment(name, tag string, timestamp int64) string {
	return fmt.Sprintf("timestamp:%d\tfile:%s\tversion:%s", timestamp, name, strings.TrimPrefix(tag, "v"))
}

// VerifyDesktopUpdate checks that sig, a desktop update's .sig, is a
// signature of file with the key pub (the text of a minisign .pub file), and
// that its trusted comment names the file name and the release tag.
func VerifyDesktopUpdate(pub string, file, sig []byte, name, tag string) error {
	key, err := parsePublicKey(pub)
	if err != nil {
		return err
	}
	line := strings.TrimSpace(string(sig))
	// Go's base64 skips line ends; the app's does not (the control plane
	// refuses such a .sig too).
	if strings.ContainsAny(line, " \t\r\n") {
		return errors.New("the signature is not one line of base64")
	}
	minisig, err := base64.StdEncoding.DecodeString(line)
	if err != nil {
		return fmt.Errorf("the signature is not base64: %v", err)
	}
	comment, err := verifySignature([]publicKey{key}, file, minisig)
	if err != nil {
		return err
	}
	fields := map[string][]string{}
	for _, f := range strings.Split(comment, "\t") {
		k, v, _ := strings.Cut(f, ":")
		fields[k] = append(fields[k], v)
	}
	for k, want := range map[string]string{"file": name, "version": strings.TrimPrefix(tag, "v")} {
		switch got := fields[k]; {
		case len(got) > 1:
			return fmt.Errorf("the trusted comment %q names %s twice", comment, k)
		case len(got) == 0 || got[0] != want:
			return fmt.Errorf("the trusted comment %q is of %s %q, not %s", comment, k, got, want)
		}
	}
	return nil
}

// CheckDesktopDir checks every <file>.sig in sigDir against dir/<file>, with
// the desktop key in pubFile, for release tag. sigDir must hold signatures
// and nothing else.
func CheckDesktopDir(dir, sigDir, tag, pubFile string) error {
	pub, err := os.ReadFile(pubFile)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(sigDir)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return errors.New("no signatures")
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".sig")
		if !ok || e.IsDir() {
			return fmt.Errorf("%s is not a signature", e.Name())
		}
		sig, err := os.ReadFile(filepath.Join(sigDir, e.Name()))
		if err != nil {
			return err
		}
		file, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := VerifyDesktopUpdate(string(pub), file, sig, name, tag); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
