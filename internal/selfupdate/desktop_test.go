package selfupdate

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// desktopSig is a .sig as release-desktop.yml makes it: the base64 of a
// minisign signature with the trusted comment the app's updater reads.
func desktopSig(k testKey, file []byte, comment string) []byte {
	return []byte(base64.StdEncoding.EncodeToString(k.sign(file, comment, false)))
}

func TestVerifyDesktopUpdate(t *testing.T) {
	k, other := newTestKey(t), newTestKey(t)
	const name = "hopssh-macos-aarch64.app.tar.gz"
	file := []byte("the app")
	comment := DesktopUpdateComment(name, "v0.11.40", 1765000000)
	if want := "timestamp:1765000000\tfile:" + name + "\tversion:0.11.40"; comment != want {
		t.Errorf("DesktopUpdateComment = %q, want %q", comment, want)
	}
	good := desktopSig(k, file, comment)
	if err := VerifyDesktopUpdate(k.pubFile(), file, good, name, "v0.11.40"); err != nil {
		t.Fatalf("a good signature: %v", err)
	}
	if err := VerifyDesktopUpdate(k.pubFile(), file, append(good, '\n'), name, "v0.11.40"); err != nil {
		t.Errorf("a good signature with a newline after it: %v", err)
	}

	for what, tc := range map[string]struct {
		pub       string
		file, sig []byte
		says      string
	}{
		"another key":  {other.pubFile(), file, good, "does not trust"},
		"another file": {k.pubFile(), []byte("the app, changed"), good, "does not match the file"},
		"another name": {k.pubFile(), file, desktopSig(k, file, DesktopUpdateComment("hopssh-linux-x86_64.deb", "v0.11.40", 1)), "not " + name},
		"another version": {k.pubFile(), file, desktopSig(k, file, DesktopUpdateComment(name, "v0.11.39", 1)),
			"not 0.11.40"},
		"no version":      {k.pubFile(), file, desktopSig(k, file, "timestamp:1\tfile:"+name), "not 0.11.40"},
		"version twice":   {k.pubFile(), file, desktopSig(k, file, comment+"\tversion:0.11.39"), "twice"},
		"the legacy kind": {k.pubFile(), file, []byte(base64.StdEncoding.EncodeToString(k.sign(file, comment, true))), "legacy"},
		"not base64":      {k.pubFile(), file, k.sign(file, comment, false), "base64"},
		"wrapped":         {k.pubFile(), file, append(append(append([]byte{}, good[:40]...), '\n'), good[40:]...), "one line"},
		"not a key":       {"hello", file, good, "public key"},
	} {
		err := VerifyDesktopUpdate(tc.pub, tc.file, tc.sig, name, "v0.11.40")
		if err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want an error that says %q", what, err, tc.says)
		}
	}
}

// CheckDesktopDir checks every signature release-desktop.yml is about to
// upload, against the files it uploads with them.
func TestCheckDesktopDir(t *testing.T) {
	k := newTestKey(t)
	pub := filepath.Join(t.TempDir(), "updater.pub")
	if err := os.WriteFile(pub, []byte(k.pubFile()), 0o644); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"hopssh-macos-aarch64.app.tar.gz": "mac",
		"hopssh-linux-x86_64.deb":         "deb",
	}
	setup := func(t *testing.T) (dir, sigs string) {
		dir, sigs = t.TempDir(), t.TempDir()
		for name, body := range files {
			write(t, filepath.Join(dir, name), body)
			write(t, filepath.Join(sigs, name+".sig"), string(desktopSig(k, []byte(body), DesktopUpdateComment(name, "v0.11.40", 1))))
		}
		write(t, filepath.Join(dir, "hopssh-macos-aarch64.dmg"), "an installer, not an update")
		return dir, sigs
	}

	dir, sigs := setup(t)
	if err := CheckDesktopDir(dir, sigs, "v0.11.40", pub); err != nil {
		t.Fatalf("good: %v", err)
	}
	for what, tc := range map[string]struct {
		change func(dir, sigs string)
		says   string
	}{
		"a changed file": {func(dir, _ string) { write(t, filepath.Join(dir, "hopssh-linux-x86_64.deb"), "deb, changed") },
			"hopssh-linux-x86_64.deb: the signature"},
		"a signature without its file": {func(dir, _ string) { os.Remove(filepath.Join(dir, "hopssh-linux-x86_64.deb")) },
			"hopssh-linux-x86_64.deb"},
		"no signature": {func(_, sigs string) {
			for name := range files {
				os.Remove(filepath.Join(sigs, name+".sig"))
			}
		}, "no signatures"},
		"a signature of another release": {func(dir, sigs string) {
			write(t, filepath.Join(sigs, "hopssh-linux-x86_64.deb.sig"), string(desktopSig(k, []byte("deb"), DesktopUpdateComment("hopssh-linux-x86_64.deb", "v0.11.39", 1))))
		}, "not 0.11.40"},
		"something else in the signatures": {func(_, sigs string) { write(t, filepath.Join(sigs, "notes.txt"), "hi") },
			"notes.txt"},
	} {
		t.Run(what, func(t *testing.T) {
			dir, sigs := setup(t)
			tc.change(dir, sigs)
			if err := CheckDesktopDir(dir, sigs, "v0.11.40", pub); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("%v, want an error that says %q", err, tc.says)
			}
		})
	}
	dir, sigs = setup(t)
	if err := CheckDesktopDir(dir, sigs, "v0.11.40", filepath.Join(t.TempDir(), "none.pub")); err == nil {
		t.Errorf("without the public key: no error")
	}
}

// The desktop key is not a release key: an agent must not install a file
// the desktop key signed, nor the other way round
// (docs/wiki/decisions/update-signing.md).
func TestDesktopKeyIsNotAReleaseKey(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "clients", "desktop", "src-tauri", "updater.pub"))
	if os.IsNotExist(err) {
		t.Skip("no desktop key yet (scripts/release-keys.sh makes it)")
	}
	if err != nil {
		t.Fatal(err)
	}
	desktop, err := parsePublicKey(string(b))
	if err != nil {
		t.Fatalf("updater.pub: %v", err)
	}
	keys, err := loadKeys(keyDir)
	if err != nil {
		t.Skipf("no release key yet: %v", err)
	}
	for _, k := range keys {
		if k.id == desktop.id || k.key == desktop.key {
			t.Errorf("the desktop key %s is also a release key", desktop)
		}
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
