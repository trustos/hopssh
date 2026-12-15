package client

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackhq/nebula/config"
	"github.com/trustos/hopssh/internal/fwpolicy"
)

// runsConf gives inst a mesh service that runs conf, as a started Nebula does:
// the reports of inst are about conf while it is the one the instance runs.
func runsConf(inst *meshInstance, conf *loadedConfig) {
	inst.svc = inPlaceFake{newFakeMeshService("home"), conf}
}

// inPlaceFake is a mesh service whose config is conf (inPlaceConfig).
type inPlaceFake struct {
	*fakeMeshService
	conf *loadedConfig
}

func (f inPlaceFake) loaded() *loadedConfig { return f.conf }

// A reload that fails is reported in the device's next heartbeat, so the
// dashboard shows why the policy (or the deleted-device list) is not running.
// The reload's error is its own field: the policy's refusal is Error.
func TestReloadInPlace_FailureIsReported(t *testing.T) {
	const t0 = "a: 0\n"
	c := config.NewC(slog.New(slog.DiscardHandler))
	if err := c.LoadString(t0); err != nil {
		t.Fatal(err)
	}
	conf := &loadedConfig{cfg: c, text: t0}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	inst.customDir = t.TempDir()
	runsConf(inst, conf)

	if err := reloadInPlace(inst, conf, t0, "a: [\n", false); err == nil {
		t.Fatal("a reload of text that does not parse reported success")
	}
	ack := inst.firewallAck()
	if ack == nil || ack.ReloadError == "" {
		t.Fatalf("after a failed reload the report says nothing: %+v", ack)
	}
	if !strings.Contains(ack.ReloadError, "reload") {
		t.Errorf("the report's reload error does not say what failed: %q", ack.ReloadError)
	}
	if ack.Error != "" {
		t.Errorf("a reload fault was reported as a policy refusal: %q", ack.Error)
	}

	// The next reload that works clears it.
	if err := reloadInPlace(inst, conf, t0, "a: 1\n", false); err != nil {
		t.Fatalf("a valid reload after the failed one: %v", err)
	}
	if ack := inst.firewallAck(); ack != nil && ack.ReloadError != "" {
		t.Errorf("after a reload that worked the report still says %q", ack.ReloadError)
	}
}

// A policy refusal and a reload fault are both reported, each in its field.
func TestReloadFault_ReportedBesideAPolicyRefusal(t *testing.T) {
	const t0 = "a: 0\n"
	c := config.NewC(slog.New(slog.DiscardHandler))
	if err := c.LoadString(t0); err != nil {
		t.Fatal(err)
	}
	conf := &loadedConfig{cfg: c, text: t0}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	inst.customDir = t.TempDir()
	runsConf(inst, conf)
	inst.firewall.ack = &fwpolicy.Ack{Error: "Nebula refuses it: bad"}

	if err := reloadInPlace(inst, conf, t0, "a: [\n", false); err == nil {
		t.Fatal("a reload of text that does not parse reported success")
	}
	ack := inst.firewallAck()
	if ack == nil || ack.Error != "Nebula refuses it: bad" || ack.ReloadError == "" {
		t.Fatalf("the refusal and the reload fault are not both reported: %+v", ack)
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
	runsConf(inst, conf)

	if err := reloadInPlace(inst, conf, t0, t1, false); err == nil {
		t.Fatal("a reload that did not return within its limit reported success")
	}
	ack := inst.firewallAck()
	if ack == nil || !strings.Contains(ack.ReloadError, "did not finish") {
		t.Fatalf("a timed-out reload is not reported: %+v", ack)
	}

	once.Do(func() { close(release) })
	within(t, 5*time.Second, "the late reload to be recorded", func() bool { return conf.loadedText() == t1 })
	within(t, 5*time.Second, "the late reload's outcome to be in the report", func() bool {
		ack := inst.firewallAck()
		return ack == nil || ack.ReloadError == ""
	})
}

// The timer that gives up on a reload never writes over one that has returned:
// the report says what the reload did, not that it timed out.
func TestReloadOutcome_TimerDoesNotOverwriteAFinishedReload(t *testing.T) {
	conf := &loadedConfig{}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	runsConf(inst, conf)

	done := make(chan struct{})
	inst.reloadFinished(conf, nil, done)
	if !inst.giveUpOn(conf, done) {
		t.Fatal("a reload that had returned was given up on")
	}
	if ack := inst.firewallAck(); ack != nil && ack.ReloadError != "" {
		t.Errorf("a finished reload reads as timed out: %q", ack.ReloadError)
	}

	// The same, for a reload that returned with an error: the timer keeps it.
	done = make(chan struct{})
	inst.reloadFinished(conf, errors.New("bad yaml"), done)
	if !inst.giveUpOn(conf, done) {
		t.Fatal("a reload that had returned was given up on")
	}
	if ack := inst.firewallAck(); ack == nil || !strings.Contains(ack.ReloadError, "bad yaml") {
		t.Errorf("the failed reload's error was overwritten: %+v", ack)
	}
}

// A reload still running when the timer gives up is reported as not finished.
func TestReloadOutcome_TimerRecordsAStillRunningReload(t *testing.T) {
	conf := &loadedConfig{}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	runsConf(inst, conf)

	done := make(chan struct{})
	if inst.giveUpOn(conf, done) {
		t.Fatal("a reload still running was taken as returned")
	}
	if ack := inst.firewallAck(); ack == nil || !strings.Contains(ack.ReloadError, "did not finish") {
		t.Fatalf("a reload still running is not reported: %+v", ack)
	}
}

// A fault belongs to the config it came from. After a restart the instance runs
// another config, and the old one's fault is not reported for the device.
func TestReloadFault_NotReportedForAReplacedConfig(t *testing.T) {
	old := &loadedConfig{}
	inst := newMeshInstance(&Enrollment{Name: "home"})
	runsConf(inst, old)
	done := make(chan struct{})
	inst.reloadFinished(old, errors.New("bad yaml"), done)
	if ack := inst.firewallAck(); ack == nil || ack.ReloadError == "" {
		t.Fatalf("the fault of the running config is not reported: %+v", ack)
	}

	runsConf(inst, &loadedConfig{})
	if ack := inst.firewallAck(); ack != nil && ack.ReloadError != "" {
		t.Errorf("a restarted instance reports the fault of the config it replaced: %q", ack.ReloadError)
	}
}
