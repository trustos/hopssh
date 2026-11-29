//go:build !windows

package client

import (
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Windows has no SIGSTOP; there the same is done with NtSuspendProcess, by hand.

// TestTicker_SurvivesSIGSTOP — empirical proof of the architectural
// claim. SIGSTOP-then-SIGCONT a sub-process; verify the ticker fires
// post-resume. This is the canonical "macOS deep-sleep simulation"
// per CLAUDE.md (Linux Platform: "use SIGSTOP/SIGCONT on the agent
// process — exercises Go runtime tick-gap detection without needing
// real suspend").
//
// Sub-process design: a tiny Go program (built fresh from this same
// test binary via os.Args[0] + special env var) starts a ticker and
// writes timestamps to stdout on each tick. The parent test SIGSTOPs
// it for 2 seconds, SIGCONTs, and asserts that ticks ATTRIBUTABLE TO
// POST-RESUME wall-clock time fire correctly.
//
// What this proves: even though Go's runtime monotonic time may have
// frozen during SIGSTOP (mirroring deep-sleep behavior), the ticker
// resumes firing post-SIGCONT. The Phase S polling loop relies on
// this primitive — and this test catches a hypothetical Go runtime
// regression where ticker behavior across pause/resume changes.
func TestTicker_SurvivesSIGSTOP(t *testing.T) {
	if testing.Short() {
		t.Skip("requires sub-process spawn + SIGSTOP cycle (~3s)")
	}
	if os.Getenv("HOPSSH_RENEW_SLEEP_TEST_CHILD") == "1" {
		// Running as the child sub-process: tick + log + exit.
		runTickerChild()
		return
	}
	runTickerParent(t)
}

// runTickerChild is the body of the sub-process spawned by
// runTickerParent. It writes a "TICK <unix-ts-ms>" line to stdout
// every 200ms for 6 seconds, then exits 0.
func runTickerChild() {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	deadline := time.Now().Add(6 * time.Second)
	for {
		select {
		case <-t.C:
			// Use stdlib stdout — parent reads via Stdout pipe.
			os.Stdout.WriteString(formatTickLine(time.Now()))
		default:
		}
		if time.Now().After(deadline) {
			os.Exit(0)
		}
		// Tight-ish loop so SIGSTOP is observable in the timestamp
		// gap. Runtime scheduler will yield; ticker fires inside
		// the select.
		time.Sleep(10 * time.Millisecond)
	}
}

func formatTickLine(t time.Time) string {
	ms := t.UnixMilli()
	const buf = "TICK 0000000000000\n"
	out := []byte(buf)
	for i := len(out) - 2; i >= 5; i-- {
		out[i] = byte('0' + ms%10)
		ms /= 10
		if ms == 0 {
			break
		}
	}
	return string(out)
}

func runTickerParent(t *testing.T) {
	t.Helper()
	// Spawn ourselves with HOPSSH_RENEW_SLEEP_TEST_CHILD=1 so the
	// child reaches runTickerChild on entry.
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(bin, "-test.run", "TestTicker_SurvivesSIGSTOP")
	cmd.Env = append(os.Environ(), "HOPSSH_RENEW_SLEEP_TEST_CHILD=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	// Read TICK lines for 1 second, then SIGSTOP, sleep wall-clock
	// 2s, SIGCONT, read more for 1 second.
	startWall := time.Now()
	var ticks atomic.Int64
	stopAt := startWall.Add(1 * time.Second)
	go func() {
		buf := make([]byte, 64)
		for {
			n, err := stdout.Read(buf)
			if err != nil {
				return
			}
			if n > 0 {
				ticks.Add(1)
			}
		}
	}()

	// Phase 1: read for ~1s
	time.Sleep(time.Until(stopAt))
	preStopCount := ticks.Load()
	if preStopCount < 3 {
		t.Fatalf("pre-SIGSTOP: expected ≥3 ticks in 1s with 200ms cadence; got %d", preStopCount)
	}

	// SIGSTOP the child.
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("SIGSTOP child: %v", err)
	}

	// Wall-clock sleep 2s while child is paused. No tick log lines
	// should arrive during this window.
	time.Sleep(2 * time.Second)
	pausedCount := ticks.Load()

	// SIGCONT the child.
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatalf("SIGCONT child: %v", err)
	}

	// Read post-resume ticks.
	time.Sleep(1 * time.Second)
	postResumeCount := ticks.Load()

	// Architectural claim: ticker resumes firing AFTER SIGCONT.
	// We don't assert exact tick counts because pause/resume
	// timing varies; we assert post-resume produces NEW ticks
	// and the count meaningfully grew during the 1s post-resume
	// window.
	if postResumeCount <= pausedCount {
		t.Errorf("ticker did not resume after SIGCONT: paused=%d post-resume=%d (expected post-resume > paused)",
			pausedCount, postResumeCount)
	}
	postResumeNew := postResumeCount - pausedCount
	if postResumeNew < 2 {
		t.Errorf("post-resume tick count too low (%d new ticks in 1s, expected ≥2 with 200ms cadence) — Phase S polling-loop assumption may be invalid",
			postResumeNew)
	}
	t.Logf("ticker survived SIGSTOP cycle: pre-stop=%d paused=%d post-resume=%d (Δ=%d)",
		preStopCount, pausedCount, postResumeCount, postResumeNew)
}
