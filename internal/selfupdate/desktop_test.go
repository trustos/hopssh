package selfupdate

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	if err := VerifyDesktopUpdate([]string{k.pubFile()}, file, good, name, "v0.11.40"); err != nil {
		t.Fatalf("a good signature: %v", err)
	}
	if err := VerifyDesktopUpdate([]string{k.pubFile()}, file, append(good, '\n'), name, "v0.11.40"); err != nil {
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
		err := VerifyDesktopUpdate([]string{tc.pub}, tc.file, tc.sig, name, "v0.11.40")
		if err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want an error that says %q", what, err, tc.says)
		}
	}
}

// CheckDesktopDir checks every signature release-desktop.yml is about to
// upload, against the files it uploads with them.
func TestCheckDesktopDir(t *testing.T) {
	k := newTestKey(t)
	keys := t.TempDir()
	write(t, filepath.Join(keys, DesktopKeyFile), k.pubFile())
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
	if err := CheckDesktopDir(dir, sigs, "v0.11.40", keys); err != nil {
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
			if err := CheckDesktopDir(dir, sigs, "v0.11.40", keys); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("%v, want an error that says %q", err, tc.says)
			}
		})
	}
	dir, sigs = setup(t)
	if err := CheckDesktopDir(dir, sigs, "v0.11.40", t.TempDir()); err == nil {
		t.Errorf("without the public key: no error")
	}
}

// A key switch commits the key it replaces as updater.previous.pub. The
// release check then takes a signature by either key, and the app is still
// built with updater.pub alone (docs/wiki/decisions/update-signing.md, "Replacing
// a key after a signed release").
func TestCheckDesktopDirAcceptsThePreviousKey(t *testing.T) {
	current, previous, unrelated := newTestKey(t), newTestKey(t), newTestKey(t)
	const name = "hopssh-macos-aarch64.app.tar.gz"
	body := []byte("the app")
	signed := func(k testKey, tag string) []byte {
		return desktopSig(k, body, DesktopUpdateComment(name, tag, 1))
	}
	check := func(t *testing.T, keys string, sig []byte, tag string) error {
		dir, sigs := t.TempDir(), t.TempDir()
		write(t, filepath.Join(dir, name), string(body))
		write(t, filepath.Join(sigs, name+".sig"), string(sig))
		return CheckDesktopDir(dir, sigs, tag, keys)
	}
	both := dirWith(t, map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: previous.pubFile()})
	onlyCurrent := dirWith(t, map[string]string{DesktopKeyFile: current.pubFile()})

	for what, tc := range map[string]struct {
		keys string
		sig  []byte
		tag  string
		says string // the error it must give; "" when it must pass
	}{
		"signed by the key it replaces, which is kept":       {both, signed(previous, "v0.11.40"), "v0.11.40", ""},
		"signed by the key the app is built with":            {both, signed(current, "v0.11.40"), "v0.11.40", ""},
		"signed by the key it replaces, not kept":            {onlyCurrent, signed(previous, "v0.11.40"), "v0.11.40", "does not trust"},
		"signed by an unrelated key":                         {both, signed(unrelated, "v0.11.40"), "v0.11.40", "does not trust"},
		"signed by the key it replaces, for another release": {both, signed(previous, "v0.11.39"), "v0.11.40", "not 0.11.40"},
	} {
		t.Run(what, func(t *testing.T) {
			err := check(t, tc.keys, tc.sig, tc.tag)
			if tc.says == "" {
				if err != nil {
					t.Errorf("%v, want it accepted", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("%v, want an error that says %q", err, tc.says)
			}
		})
	}
}

// DesktopKeys is the one place that says which desktop keys a desktop update
// may be signed with: updater.pub, which must be there, and updater.previous.pub
// when it is. No other file of the directory is a key.
func TestDesktopKeys(t *testing.T) {
	current, previous := newTestKey(t), newTestKey(t)
	for what, tc := range map[string]struct {
		files map[string]string
		want  []string
		says  string // the error it must give; "" when it must pass
	}{
		"the key the app is built with": {
			map[string]string{DesktopKeyFile: current.pubFile()}, []string{current.pubFile()}, ""},
		"both keys": {
			map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: previous.pubFile()},
			[]string{current.pubFile(), previous.pubFile()}, ""},
		"no key the app is built with": {
			map[string]string{DesktopPreviousKeyFile: previous.pubFile()}, nil, DesktopKeyFile},
		"a previous key that is not a key": {
			map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: "hello"}, nil, DesktopPreviousKeyFile},
		"another file is not read": {
			map[string]string{DesktopKeyFile: current.pubFile(), "updater.bak.pub": "hello"}, []string{current.pubFile()}, ""},
	} {
		got, err := DesktopKeys(tc.files)
		if tc.says == "" {
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("%s: %q, %v; want %q", what, got, err, tc.want)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want an error that says %q", what, err, tc.says)
		}
	}
}

// The desktop keys are not release keys, and no two of them are the same key:
// an agent must not install a file the desktop key signed, nor the other way
// round (docs/wiki/decisions/update-signing.md).
func TestDesktopKeyIsNotAReleaseKey(t *testing.T) {
	dir := filepath.Join("..", "..", "clients", "desktop", "src-tauri")
	if _, err := os.Stat(filepath.Join(dir, DesktopKeyFile)); os.IsNotExist(err) {
		t.Skip("no desktop key yet (scripts/release-keys.sh makes it)")
	}
	release, err := loadKeys(keyDir)
	if err != nil {
		t.Skipf("no release key yet: %v", err)
	}
	if err := checkDesktopKeys(dir, release); err != nil {
		t.Error(err)
	}
}

// checkDesktopKeys is the check TestDesktopKeyIsNotAReleaseKey makes on the
// desktop keys of dir (ReadDesktopKeys): none is a release key, and no two are
// the same key.
func checkDesktopKeys(dir string, release []publicKey) error {
	pubs, err := ReadDesktopKeys(dir)
	if err != nil {
		return err
	}
	desktop, err := parsePublicKeys(pubs)
	if err != nil {
		return err
	}
	for i, d := range desktop {
		for _, k := range release {
			if sameKey(k, d) {
				return fmt.Errorf("the desktop key %s is also a release key", d)
			}
		}
		for _, o := range desktop[:i] {
			if sameKey(o, d) {
				return fmt.Errorf("the desktop keys hold %s twice", d)
			}
		}
	}
	return nil
}

func sameKey(a, b publicKey) bool { return a.id == b.id || a.key == b.key }

// TestDesktopKeysAreNotReleaseKeys runs checkDesktopKeys on temp directories,
// so that a key switch's check is shown to pass and to fail, not only skipped
// while the repository has no updater.previous.pub.
func TestDesktopKeysAreNotReleaseKeys(t *testing.T) {
	release, current, previous := newTestKey(t), newTestKey(t), newTestKey(t)
	releaseKeys := []publicKey{release.pub}
	for what, tc := range map[string]struct {
		files map[string]string
		says  string // the error it must give; "" when it must pass
	}{
		"the key the app is built with": {
			map[string]string{DesktopKeyFile: current.pubFile()}, ""},
		"a previous key of its own": {
			map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: previous.pubFile()}, ""},
		"a previous key that is the key the app is built with": {
			map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: current.pubFile()}, "twice"},
		"a previous key that is a release key": {
			map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: release.pubFile()}, "also a release key"},
		"the key the app is built with, which is a release key": {
			map[string]string{DesktopKeyFile: release.pubFile()}, "also a release key"},
		"a previous key that is not a key": {
			map[string]string{DesktopKeyFile: current.pubFile(), DesktopPreviousKeyFile: "hello\n"}, DesktopPreviousKeyFile},
		"no key the app is built with": {
			map[string]string{DesktopPreviousKeyFile: previous.pubFile()}, DesktopKeyFile},
	} {
		t.Run(what, func(t *testing.T) {
			err := checkDesktopKeys(dirWith(t, tc.files), releaseKeys)
			if tc.says == "" {
				if err != nil {
					t.Errorf("%v, want it to pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("%v, want an error that says %q", err, tc.says)
			}
		})
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dirWith makes a directory holding files, by name.
func dirWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		write(t, filepath.Join(dir, name), text)
	}
	return dir
}
