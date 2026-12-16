package release

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The Go part of a release does not wait for its desktop run. hopssh.com runs
// the tag as soon as release.yml passed and its files are verified; the desktop
// run is waited for after the deploy, and a stop there is the release's failure,
// said as one: the deploy is not rolled back.

// desktopStop is the start of the error a desktop run that did not pass after
// the deploy gives.
func desktopStop(tag string) string {
	return "hopssh.com runs " + tag + ", but its desktop part did not pass: "
}

// desktopUnfinished is the start of the error of a desktop run that was still
// going when the release ran out of time, or was interrupted, after the deploy.
func desktopUnfinished(tag string) string {
	return "hopssh.com runs " + tag + ", but its desktop part is not finished: "
}

// A desktop run that is still going when the Go part is done does not hold the
// deploy back.
func TestDeployDoesNotWaitForTheDesktopRun(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(deskRunID, []hubFrame{{status: "in_progress"}}) // it never passes
	f.cfg.Timeout = 5 * time.Second
	before := f.nomadMain(t)
	err := f.run()
	if got := f.nomadMain(t); got == before {
		t.Fatal("the production job was not pushed while the desktop run was still going")
	}
	if err == nil || !strings.Contains(err.Error(), desktopUnfinished(testTag)) {
		t.Fatalf("make release: %v, want the desktop run named as the stop after the deploy", err)
	}
	if strings.Contains(f.out.String(), "released "+testTag) {
		t.Errorf("the release was reported as done with its desktop part unfinished:\n%s", f.out)
	}
}

// A desktop run that fails for real after the deploy is reported as the failure
// of the desktop part, and the deploy stays: nothing is rolled back.
func TestDesktopRunThatFailsAfterTheDeployIsReported(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(deskRunID, []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{
		jobRan("build-macos", "failure"), jobSkipped("sign-desktop"),
	}}})
	before := f.nomadMain(t)
	err := f.run()
	want := desktopStop(testTag) + "release-desktop.yml did not pass (failure): build-macos (failure)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	after := f.nomadMain(t)
	if after == before {
		t.Fatal("the production job was not pushed: the Go part passed, and the deploy does not wait for the desktop run")
	}
	if got := mustGit(t, f.nomadOrigin, "log", "-1", "--format=%s", "main"); got != "hopssh: deploy "+testTag {
		t.Errorf("main's last commit says %q: the deploy was changed after the desktop run failed", got)
	}
	if strings.Contains(f.out.String(), "released "+testTag) {
		t.Errorf("the release was reported as done:\n%s", f.out)
	}
}

// A desktop run that never appears after the deploy is reported the same way.
func TestDesktopRunThatNeverAppearsAfterTheDeployIsReported(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.dropRuns(deskRunID)
	f.cfg.RunsWait = 50 * time.Millisecond
	before := f.nomadMain(t)
	err := f.run()
	want := desktopStop(testTag) + "no run of release-desktop.yml for " + testTag + " appeared within 50ms"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	if got := f.nomadMain(t); got == before {
		t.Fatal("the production job was not pushed: the desktop run never appeared, and the deploy does not wait for it")
	}
}

// The desktop run is approved while the Go run goes on, not after the deploy:
// otherwise its signing waits for the whole Go part. The Go run here takes
// several looks after its approval, so the desktop approval must come before
// it ends.
func TestDesktopRunIsApprovedWhileTheGoRunGoes(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{
		waitingForSigning(),
		{status: "in_progress"},
		{status: "in_progress"},
		{status: "in_progress"},
		{status: "completed", conclusion: "success", jobs: succeeded("build", "docker", "sign", "release")},
	})
	goAtDesktopApproval := ""
	f.hub.with(func() {
		f.hub.afterApprove = func(r *hubRun) {
			if r.id == deskRunID {
				goAtDesktopApproval = f.hub.run(relRunID).frame().status
			}
		}
	})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
	f.hub.with(func() {
		if goAtDesktopApproval == "" {
			t.Errorf("the desktop run was never approved")
		} else if goAtDesktopApproval == "completed" {
			t.Errorf("the desktop run was approved after the Go run had ended")
		}
	})
}

// A rerun does not take a release for finished while a desktop offer of it is
// still wrong: the offers are checked again, as the first make release checked
// them, and the rerun stops on the same offer.
func TestRerunChecksTheDesktopOffersAgain(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cfg.OfferWait = 100 * time.Millisecond
	f.cp.setOffer(deployQueries["macOS"], cpOffer{version: testTag, signature: "not the signature of the release"})
	const want = "/desktop/update offers hopssh-macos-aarch64.app.tar.gz with a signature that is not the release's"
	if err := f.run(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("first make release: %v, want %q", err, want)
	}
	f.out.Reset()
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release again: %v, want %q: a rerun must not report the release finished\n%s", err, want, f.out)
	}
	// Once the offer is right, the rerun finishes the release.
	f.cp.setOffer(deployQueries["macOS"], cpOffer{version: testTag, signature: f.releaseSignature(t, "hopssh-macos-aarch64.app.tar.gz")})
	f.out.Reset()
	if err := f.run(); err != nil {
		t.Fatalf("make release once the offer is right: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "origin/main is released as "+testTag+": nothing to release") {
		t.Errorf("the finished release was not reported as finished:\n%s", f.out)
	}
}

// The desktop run waits for its signing, and each look at its approvals fails
// for the whole release. A look that fails is left to the next look of the Go
// part: the Go part is waited for and deployed on its own, and the desktop part
// is still not finished when the release runs out of time.
func TestFailedApprovalOfTheDesktopRunDoesNotHoldTheGoPart(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cfg.Timeout = 3 * time.Second
	failing := make([]int, 100000)
	for i := range failing {
		failing[i] = http.StatusInternalServerError
	}
	f.edit(func(h *hub) {
		h.failures[fmt.Sprintf("actions/runs/%d/pending_deployments", deskRunID)] = failing
	})
	before := f.nomadMain(t)
	err := f.run()
	if got := f.nomadMain(t); got == before {
		t.Fatalf("the production job was not pushed: the Go part waited for the desktop run's approvals\n%s", f.out)
	}
	if !strings.Contains(f.out.String(), "the Go part of "+testTag+" is done") {
		t.Errorf("the Go part was not done:\n%s", f.out)
	}
	if err == nil || !strings.Contains(err.Error(), desktopUnfinished(testTag)) {
		t.Errorf("make release: %v, want the desktop part named as not finished after the deploy", err)
	}
}

// A release that runs out of time while the desktop run is still going has not
// failed anything: no job of the desktop run failed, so the stop says the desktop
// part is not finished, and does not ask for its failed jobs to be rerun. An
// interrupt is the same kind of stop.
func TestDesktopPartThatRunsOutOfTimeIsNotReportedAsFailed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(deskRunID, []hubFrame{{status: "in_progress"}}) // it never passes
	f.cfg.Timeout = 2 * time.Second
	err := f.run()
	if err == nil {
		t.Fatalf("make release succeeded with its desktop part still going\n%s", f.out)
	}
	if strings.Contains(err.Error(), "did not pass") || strings.Contains(err.Error(), "failed jobs") {
		t.Errorf("make release: %v: a stop by the clock is reported as a failure of the desktop part", err)
	}
	if !strings.Contains(err.Error(), "its desktop part is not finished") || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("make release: %v, want the desktop part named as not finished, with the deadline", err)
	}
}

// An interrupt is a stop by the clock, not a failure: the desktop part is not
// finished, and no failed job is named or asked to run again.
func TestDesktopStopByAnInterruptIsNotAFailure(t *testing.T) {
	r := &releaser{cfg: Config{Deploy: true}}
	err := r.desktopStopped(testTag, fmt.Errorf("the release runs of %s have not finished: %w", testTag, context.Canceled))
	got := err.Error()
	if !strings.HasPrefix(got, desktopUnfinished(testTag)) {
		t.Errorf("stop: %v, want the desktop part named as not finished", err)
	}
	if strings.Contains(got, "did not pass") || strings.Contains(got, "failed jobs") {
		t.Errorf("stop: %v: an interrupt is reported as a failure of the desktop part", err)
	}
}

// The release can run out of time while a look at GitHub is failing. The stop is
// still one by the clock, whichever ends first: the release's context, or the
// step whose deadline is the release's own. A failure that no later look would
// mend stays a failure, and so does a step that ran out of its own, shorter wait.
func TestDesktopStopByTheClockDuringAFailingLook(t *testing.T) {
	past := time.Now().Add(-time.Second)
	ended, cancel := context.WithDeadline(context.Background(), past)
	defer cancel()
	interrupted, interrupt := context.WithCancel(context.Background())
	interrupt()
	http500 := &statusError{code: http.StatusInternalServerError}
	for _, c := range []struct {
		name     string
		ctx      context.Context
		look     error
		until    time.Time
		byClock  bool
		mentions string
	}{
		{"the context ended first", ended, http500, past, true, "context deadline exceeded"},
		{"the step's deadline passed first", context.Background(), http500, past, true, "did not answer within"},
		{"an interrupt", interrupted, http500, past.Add(time.Hour), true, "context canceled"},
		{"a refused look", ended, &statusError{code: http.StatusNotFound}, past, false, ""},
		{"a step with its own wait", context.Background(), http500, past.Add(time.Hour), false, "did not answer within"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &releaser{cfg: Config{Deploy: true}, until: c.until, warned: map[string]bool{}}
			look := r.failedLook(c.ctx, "the approvals of run 102", c.look, past, time.Second)
			if !errors.Is(look, c.look) {
				t.Fatalf("failedLook: %v, want the failure of the look kept", look)
			}
			err := r.desktopStopped(testTag, look)
			if got := strings.HasPrefix(err.Error(), desktopUnfinished(testTag)); got != c.byClock {
				t.Errorf("stop: %v: named as not finished: %v, want %v", err, got, c.byClock)
			}
			if !strings.Contains(err.Error(), c.mentions) {
				t.Errorf("stop: %v, want %q in it", err, c.mentions)
			}
		})
	}
}
