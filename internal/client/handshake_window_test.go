package client

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/slackhq/nebula/config"
	"gopkg.in/yaml.v3"
)

// handshakeWindow is how long Nebula keeps trying one handshake with the
// config given: try n goes out try_interval*n after the one before, and the
// defaults are Nebula's (handshake_manager.go).
func handshakeWindow(t *testing.T, yamlText string) time.Duration {
	t.Helper()
	c := config.NewC(slog.New(slog.DiscardHandler))
	if err := c.LoadString(yamlText); err != nil {
		t.Fatal(err)
	}
	interval := c.GetDuration("handshakes.try_interval", 100*time.Millisecond)
	var window time.Duration
	for n := 1; n <= c.GetInt("handshakes.retries", 10); n++ {
		window += interval * time.Duration(n)
	}
	return window
}

// From April to November 2026 we set only the interval (20 ms) and left the
// number of tries at Nebula's 10, so a handshake was given up after 1.1 s,
// where upstream's settings give 5.5 s. A peer whose answer took longer (two
// satellite lines, an overloaded machine) was never met.
func TestHandshakeWindow(t *testing.T) {
	check := func(name, yamlText string) {
		t.Helper()
		if w := handshakeWindow(t, yamlText); w < 5*time.Second || w > 5500*time.Millisecond {
			t.Errorf("%s: a handshake is given up after %s, want 5 to 5.5 s", name, w)
		}
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	dir := t.TempDir()
	writeNebulaConfig(dir, "10.42.1.1", "127.0.0.1", 42001, "kernel", 4242, firewallPresetTCP)
	check("a new enrollment", read(filepath.Join(dir, "nebula.yaml")))

	check("hop-agent join", clientNebulaConfig("10.42.1.1", "127.0.0.1", 42001, ""))

	// An enrollment from before: the interval is there, the tries are not.
	old := t.TempDir()
	path := filepath.Join(old, "nebula.yaml")
	var cfg map[string]any
	if err := yaml.Unmarshal(nebulaYAMLForP2P(4242), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["handshakes"] = map[string]any{"try_interval": "20ms"}
	data, _ := yaml.Marshal(cfg)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	if w := handshakeWindow(t, string(data)); w != 1100*time.Millisecond {
		t.Fatalf("the old config gives %s, want 1.1 s: the test would show nothing", w)
	}
	inst := newMeshInstance(&Enrollment{Name: "home", ListenPort: 4242})
	inst.customDir = old
	ensureP2PConfig(inst)
	healed := read(path)
	check("an enrollment from before, after a start", healed)
	ensureP2PConfig(inst)
	if again := read(path); again != healed {
		t.Error("a second start changed the config again")
	}
}
