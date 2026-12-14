package release

import (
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
	if err == nil || !strings.Contains(err.Error(), desktopStop(testTag)) {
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
