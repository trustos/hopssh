package nebulacfg

import (
	"context"
	"log/slog"
	"testing"

	"github.com/slackhq/nebula/config"
)

// Nebula v1.11 no longer sets the level of the logger it is given, so the
// logging.level of the config only takes effect if Logger applies it.
func TestLogger_AppliesConfiguredLevel(t *testing.T) {
	cases := []struct {
		level string
		probe slog.Level
		want  bool
	}{
		{"debug", slog.LevelDebug, true},
		{"error", slog.LevelInfo, false},
	}
	for _, tc := range cases {
		t.Run(tc.level, func(t *testing.T) {
			c := config.NewC(slog.New(slog.DiscardHandler))
			if err := c.LoadString("logging:\n  level: " + tc.level + "\n"); err != nil {
				t.Fatalf("load config with logging.level %q: %v", tc.level, err)
			}
			l, err := Logger(c)
			if err != nil {
				t.Fatalf("Logger: %v", err)
			}
			if got := l.Enabled(context.Background(), tc.probe); got != tc.want {
				t.Fatalf("logging.level %q: Enabled(%v) = %v, want %v: nebulacfg.Logger ignores the configured level (it must call logging.ApplyConfig, since Nebula v1.11 no longer sets it)",
					tc.level, tc.probe, got, tc.want)
			}
		})
	}
}
