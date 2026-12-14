package client

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackhq/nebula/config"
)

// A reload that fails is reported in the device's next heartbeat, so the
// dashboard shows why the policy (or the deleted-device list) is not running.
// Until now the reload's error went to the log only, and the report stayed
// as it was.
func TestReloadInPlace_FailureIsReported(t *testing.T) {
	const t0 = "a: 0\n"
	c := config.NewC(slog.New(slog.DiscardHandler))
	if err := c.LoadString(t0); err != nil {
		t.Fatal(err)
	}
	conf := &loadedConfig{cfg: c, text: t0}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	inst.customDir = t.TempDir()

	if err := reloadInPlace(inst, conf, t0, "a: [\n", false); err == nil {
		t.Fatal("a reload of text that does not parse reported success")
	}
	ack := inst.firewallAck()
	if ack == nil || ack.Error == "" {
		t.Fatalf("after a failed reload the report says nothing: %+v", ack)
	}
	if !strings.Contains(ack.Error, "reload") {
		t.Errorf("the report's error does not say what failed: %q", ack.Error)
	}

	// The next reload that works clears it.
	if err := reloadInPlace(inst, conf, t0, "a: 1\n", false); err != nil {
		t.Fatalf("a valid reload after the failed one: %v", err)
	}
	if ack := inst.firewallAck(); ack != nil && ack.Error != "" {
		t.Errorf("after a reload that worked the report still says %q", ack.Error)
	}
}

// A reload that does not return in time is reported as such, and the report
// keeps saying so until the reload returns and is recorded. A device whose
// reload never returns is the one the dashboard must not show as fine.
func TestReloadInPlace_TimeoutIsReportedUntilItFinishes(t *testing.T) {
	const t0, t1 = "a: 0\n", "a: 1\n"
	c := config.NewC(slog.New(slog.DiscardHandler))
	if err := c.LoadString(t0); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	c.RegisterReloadCallback(func(*config.C) { <-release })
	conf := &loadedConfig{cfg: c, text: t0}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	inst.customDir = t.TempDir()

	if err := reloadInPlace(inst, conf, t0, t1, false); err == nil {
		t.Fatal("a reload that did not return within its limit reported success")
	}
	ack := inst.firewallAck()
	if ack == nil || !strings.Contains(ack.Error, "did not finish") {
		t.Fatalf("a timed-out reload is not reported: %+v", ack)
	}

	once.Do(func() { close(release) })
	within(t, 5*time.Second, "the late reload to be recorded", func() bool { return conf.loadedText() == t1 })
	if ack := inst.firewallAck(); ack != nil && ack.Error != "" {
		t.Errorf("after the late reload returned the report still says %q", ack.Error)
	}
}
