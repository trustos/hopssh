package selfupdate

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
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

// DesktopUpdateFiles maps what the desktop app's updater (tauri-plugin-updater)
// reports, "<target>-<arch>-<bundle type>", to the file it installs. The
// control plane offers each of them (internal/api/distribution.go), and the
// release command checks what it offers (internal/release). release-desktop.yml
// signs each one and uploads the signature as <file>.sig after the file
// (docs/wiki/decisions/update-signing.md).
var DesktopUpdateFiles = map[string]string{
	"darwin-aarch64-app":    "hopssh-macos-aarch64.app.tar.gz",
	"windows-x86_64-nsis":   "hopssh-windows-x86_64-setup.exe",
	"windows-x86_64-msi":    "hopssh-windows-x86_64.msi",
	"windows-aarch64-nsis":  "hopssh-windows-aarch64-setup.exe",
	"windows-aarch64-msi":   "hopssh-windows-aarch64.msi",
	"linux-x86_64-appimage": "hopssh-linux-x86_64.AppImage",
	"linux-x86_64-deb":      "hopssh-linux-x86_64.deb",
	"linux-x86_64-rpm":      "hopssh-linux-x86_64.rpm",
	"linux-aarch64-deb":     "hopssh-linux-aarch64.deb",
	"linux-aarch64-rpm":     "hopssh-linux-aarch64.rpm",
}

// DesktopUpdateComment is the trusted comment of a desktop update's
// signature: tab-separated fields, as Tauri's own signer writes them. The
// app installs an update only if version is the one it was offered
// (requireSignedVersion), so a signature cannot be moved to another release.
func DesktopUpdateComment(name, tag string, timestamp int64) string {
	return fmt.Sprintf("timestamp:%d\tfile:%s\tversion:%s", timestamp, name, strings.TrimPrefix(tag, "v"))
}

// The desktop keys are files of the desktop app's source directory
// (clients/desktop/src-tauri). The app is built with DesktopKeyFile alone
// (build.rs). DesktopPreviousKeyFile is the key a key switch replaces: it is
// committed only while a release is still signed with it, and a desktop update
// is then accepted when either key signed it. DesktopKeys says which keys those
// are (docs/wiki/decisions/update-signing.md, "Replacing a key after a signed
// release").
const (
	DesktopKeyFile         = "updater.pub"
	DesktopPreviousKeyFile = "updater.previous.pub"
)

// DesktopKeys returns the texts of the desktop keys a desktop update may be
// signed with, from the texts of the files of the desktop key directory, by
// name: DesktopKeyFile, which must be there, and DesktopPreviousKeyFile when it
// is. Each must be a minisign public key. No other file is a key.
func DesktopKeys(files map[string]string) ([]string, error) {
	var pubs []string
	for _, name := range []string{DesktopKeyFile, DesktopPreviousKeyFile} {
		text, ok := files[name]
		if !ok && name == DesktopKeyFile {
			return nil, fmt.Errorf("%s is missing", name)
		}
		if !ok {
			continue
		}
		if _, err := parsePublicKey(text); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		pubs = append(pubs, text)
	}
	return pubs, nil
}

// VerifyDesktopUpdate checks that sig, a desktop update's .sig, is a signature
// of file by one of the desktop keys pubs (the texts of minisign .pub files, as
// DesktopKeys returns them), and that its trusted comment names the file name
// and the release tag.
func VerifyDesktopUpdate(pubs []string, file, sig []byte, name, tag string) error {
	keys, err := parsePublicKeys(pubs)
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
	comment, err := verifySignature(keys, file, minisig)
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

// ReadDesktopKeys returns the desktop keys in dir, read by name as DesktopKeys
// reads them.
func ReadDesktopKeys(dir string) ([]string, error) {
	files := map[string]string{}
	for _, name := range []string{DesktopKeyFile, DesktopPreviousKeyFile} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[name] = string(b)
	}
	return DesktopKeys(files)
}

// CheckDesktopDir checks every <file>.sig in sigDir against dir/<file>, for
// release tag, with the desktop keys in keyDir (ReadDesktopKeys). sigDir must
// hold signatures and nothing else.
func CheckDesktopDir(dir, sigDir, tag, keyDir string) error {
	pubs, err := ReadDesktopKeys(keyDir)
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
		if err := VerifyDesktopUpdate(pubs, file, sig, name, tag); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
