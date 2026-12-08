package api

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A release build of the desktop app carries the tag's version
// (clients/desktop/scripts/set-version.mjs): the updater compares it with
// what /desktop/update offers, and an app that stayed 0.1.0 would be offered
// every release again, forever.
func TestDesktopSetVersion(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "clients", "desktop", "scripts", "set-version.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	versions := func(dir string) (conf, pkg string) {
		for f, v := range map[string]*string{"src-tauri/tauri.conf.json": &conf, "package.json": &pkg} {
			b, err := os.ReadFile(filepath.Join(dir, f))
			if err != nil {
				t.Fatal(err)
			}
			var c struct{ Version string }
			if err := json.Unmarshal(b, &c); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			*v = c.Version
		}
		return conf, pkg
	}
	for tag, want := range map[string]string{
		"v0.11.40":     "0.11.40",
		"v1.2.3":       "1.2.3",
		"main":         "0.1.0", // workflow_dispatch from a branch: a development build
		"v0.11":        "0.1.0",
		"v0.11.40-rc1": "0.1.0",
		"":             "0.1.0",
	} {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "src-tauri"), 0o755)
		os.WriteFile(filepath.Join(dir, "src-tauri", "tauri.conf.json"), []byte(`{"productName": "hopssh", "version": "0.1.0", "identifier": "com.hopssh.desktop"}`), 0o644)
		os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name": "hopssh-desktop", "version": "0.1.0"}`), 0o644)
		cmd := exec.Command(node, script, tag)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("tag %q: %v\n%s", tag, err, out)
			continue
		}
		if conf, pkg := versions(dir); conf != want || pkg != want {
			t.Errorf("tag %q: tauri.conf.json %q, package.json %q, want %q", tag, conf, pkg, want)
		}
	}
}
