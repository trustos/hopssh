package mesh

import (
	"log/slog"
	"testing"
	"time"

	"github.com/slackhq/nebula/config"
	"github.com/trustos/hopssh/internal/db"
)

// A lighthouse gives a handshake as long as the agents do (see
// TestHandshakeWindow in internal/client): 1.1 s until November 2026.
func TestLighthouseHandshakeWindow(t *testing.T) {
	c := config.NewC(slog.New(slog.DiscardHandler))
	if err := c.LoadString(lighthouseConfig(&db.Network{}, 42001, nil)); err != nil {
		t.Fatal(err)
	}
	interval := c.GetDuration("handshakes.try_interval", 100*time.Millisecond)
	var window time.Duration
	for n := 1; n <= c.GetInt("handshakes.retries", 10); n++ {
		window += interval * time.Duration(n)
	}
	if window < 5*time.Second || window > 5500*time.Millisecond {
		t.Errorf("a handshake is given up after %s, want 5 to 5.5 s", window)
	}
}
