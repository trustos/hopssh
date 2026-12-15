package release

import (
	"strings"
	"testing"
	"time"
)

// buildLooks counts the looks at the runs of build-main.yml the hub got.
func buildLooks(f *fixture) int {
	n := 0
	for _, c := range f.calls() {
		if c == "GET actions/workflows/"+buildWorkflow+"/runs" {
			n++
		}
	}
	return n
}

// A patch release waits for the build of main that is still running, and then
// promotes its artifacts: the tag is made once the server build (the binaries'
// manifest job) has passed.
func TestPatchReleaseWaitsForABuildInProgress(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{
		{status: "in_progress", jobs: []hubJob{jobRunning(serverManifestJob)}},
		{status: "in_progress", jobs: []hubJob{jobRunning(serverManifestJob)}},
		{status: "completed", conclusion: "success", jobs: succeeded(serverManifestJob)},
	})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := buildLooks(f); n < 3 {
		t.Errorf("the build was looked at %d times, want at least 3 while it ran", n)
	}
	if !strings.Contains(f.out.String(), "the server build of "+short(f.sha)+" on main passed") {
		t.Errorf("output does not say the build passed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if !strings.Contains(f.out.String(), "verified "+testTag) {
		t.Errorf("the promoted release was not verified:\n%s", f.out)
	}
}

// A build that failed is not promoted, and the release goes on: the tag then
// builds the release itself, and the release is verified the same way.
func TestPatchReleaseGoesOnWhenTheBuildFailed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{{status: "completed", conclusion: "failure"}})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "the build of "+short(f.sha)+" on main did not pass (failure") {
		t.Errorf("output does not say the build failed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if !strings.Contains(f.out.String(), "verified "+testTag) {
		t.Errorf("the release was not verified:\n%s", f.out)
	}
}

// A build that has not appeared within RunsWait is not waited for.
func TestPatchReleaseGoesOnWithoutABuild(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.dropRuns(buildRunID)
	f.cfg.RunsWait = 50 * time.Millisecond
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "no build of "+short(f.sha)+" on main within") {
		t.Errorf("output does not say there is no build:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// A build still running when BuildWait ends is not waited for any longer: the
// release goes on, and the tag builds it.
func TestPatchReleaseStopsWaitingForABuildAfterBuildWait(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{{status: "in_progress"}})
	f.cfg.BuildWait = 100 * time.Millisecond
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "is not finished within 100ms: the release builds it itself") {
		t.Errorf("output does not say the wait ended:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// A minor release is not promoted from a build of main, so it does not wait for
// one: the build is not looked at.
func TestMinorReleaseDoesNotWaitForABuild(t *testing.T) {
	const minor = "v0.12.0"
	f := newFixture(t)
	f.populate(minor)
	f.setAttempts(buildRunID, []hubFrame{{status: "in_progress"}})
	f.cfg.Bump = "minor"
	f.cfg.BuildWait = time.Hour
	f.cfg.Deploy = false
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := buildLooks(f); n != 0 {
		t.Errorf("the build of main was looked at %d times for a minor release, want none", n)
	}
	if got, ok := f.originTag(minor); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", minor, got, ok, f.sha)
	}
}

// The poll looks at GitHub every 5 seconds and at hopssh.com's /version every 3
// seconds, unless the config says otherwise.
func TestPollIntervals(t *testing.T) {
	c := Config{Dir: t.TempDir(), Repo: testRepo, Bump: "patch", Token: testToken}
	if err := c.setDefaults(); err != nil {
		t.Fatal(err)
	}
	if c.Poll != 5*time.Second {
		t.Errorf("Poll = %v, want 5s", c.Poll)
	}
	if c.VersionPoll != 3*time.Second {
		t.Errorf("VersionPoll = %v, want 3s", c.VersionPoll)
	}
	if c.BuildWait != 30*time.Minute {
		t.Errorf("BuildWait = %v, want 30m", c.BuildWait)
	}
}

// A build of main that GitHub does not list (a 404: the workflow file is not on
// main) is not waited for, as a build that never appeared is not: the release
// builds the artifacts itself. It does not stop before it tags.
func TestPatchReleaseGoesOnWhenTheBuildIsNotListed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.edit(func(h *hub) { h.failures["actions/workflows/"+buildWorkflow+"/runs@"+f.sha] = []int{404} })
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "the release builds it itself") {
		t.Errorf("output does not say the release builds it itself:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// A desktop job of a build of main that failed (continue-on-error, so the build
// passed) leaves its platform out of the promoted release. The tag's own run
// skips that job, so the release names it while it waits for the build.
func TestPatchReleaseNamesADesktopJobOfTheBuildThatFailed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{{status: "completed", conclusion: "success", jobs: []hubJob{
		jobRan(serverManifestJob, "success"),
		jobRan("Desktop Windows x86_64 (informational)", "failure"),
		jobRan("Desktop Linux aarch64 (informational)", "success"),
	}}})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	want := "warning: Desktop Windows x86_64 (informational) of the build of " + short(f.sha) + " did not pass (failure)"
	if !strings.Contains(f.out.String(), want) {
		t.Errorf("output does not warn about the failed desktop job, want %q:\n%s", want, f.out)
	}
	if strings.Contains(f.out.String(), "Desktop Linux aarch64") {
		t.Errorf("output warns about a job that passed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// The server build is the binaries' manifest job of the build of main, and a
// patch release waits for that job alone. The desktop jobs of the run are not
// waited for: a Mac runner that is slow, or a desktop build that failed, does not
// hold the tag. The desktop group is judged by promote-check.sh on its own.

// The tag does not wait for the desktop part of the build: once the server
// build passed, the release promotes its binaries, while the Mac and Linux
// desktop jobs of the same run are still going.
func TestPatchReleaseTagsOnceTheServerBuildPassesWhileTheDesktopRuns(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{{status: "in_progress", jobs: []hubJob{
		jobRan(serverManifestJob, "success"),
		jobRunning("Desktop app (.app and DMG)"),
		jobRunning("Desktop Linux x86_64 (informational)"),
	}}})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := buildLooks(f); n != 1 {
		t.Errorf("the build of main was looked at %d times, want 1: the tag does not wait for the desktop jobs", n)
	}
	if !strings.Contains(f.out.String(), "the server build of "+short(f.sha)+" on main passed") {
		t.Errorf("output does not say the server build passed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if !strings.Contains(f.out.String(), "verified "+testTag) {
		t.Errorf("the promoted release was not verified:\n%s", f.out)
	}
}

// A server build that failed while the desktop jobs still run is not waited for:
// the tag builds the release itself, without waiting for the desktop jobs to end.
func TestPatchReleaseGoesOnWhenTheServerBuildFailedWhileTheDesktopRuns(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{{status: "in_progress", jobs: []hubJob{
		jobRan(serverManifestJob, "failure"),
		jobRunning("Desktop app (.app and DMG)"),
	}}})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := buildLooks(f); n != 1 {
		t.Errorf("the build of main was looked at %d times, want 1: a failed server build is not waited out", n)
	}
	if !strings.Contains(f.out.String(), "the server build of "+short(f.sha)+" on main did not pass (failure") {
		t.Errorf("output does not say the server build failed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// GitHub cancels a job before any runner takes it when none comes for it. A
// build of main that failed that way, with no job that started, is asked to run
// its failed jobs again once, and the rerun passed: the tag promotes it.
func TestPatchReleaseRerunsAServerBuildGitHubCancelledBeforeItsRunners(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	starved := []hubJob{jobCancelled("Go linux/amd64"), jobSkipped(serverManifestJob), jobCancelled("Desktop app (.app and DMG)")}
	f.setAttempts(buildRunID,
		[]hubFrame{{status: "completed", conclusion: "failure", jobs: starved}},
		[]hubFrame{
			{status: "in_progress", jobs: []hubJob{jobRunning(serverManifestJob)}},
			{status: "completed", conclusion: "success", jobs: succeeded(serverManifestJob)},
		})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.reruns()[buildRunID]; got != 1 {
		t.Errorf("the build was asked to run again %d times, want 1", got)
	}
	if !strings.Contains(f.out.String(), "the server build of "+short(f.sha)+" on main passed") {
		t.Errorf("output does not say the rerun's server build passed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// Three reruns are the most asked for a build of main. When the fourth attempt
// is cancelled the same way, the release builds the artifacts itself: the refused
// rerun does not stop the tag.
func TestPatchReleaseStopsRerunningAServerBuildAfterThreeReruns(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	starved := []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{
		jobCancelled("Go linux/amd64"), jobSkipped(serverManifestJob),
	}}}
	f.setAttempts(buildRunID, starved, starved, starved, starved)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.reruns()[buildRunID]; got != maxReruns {
		t.Errorf("the build was asked to run again %d times, want %d", got, maxReruns)
	}
	if !strings.Contains(f.out.String(), "the release builds it itself") {
		t.Errorf("output does not say the release builds the build itself:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}

// A server job that started and failed is a failure of the code, not a runner that
// did not come: the build is not run again.
func TestPatchReleaseDoesNotRerunAServerBuildThatStarted(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(buildRunID, []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{
		jobRan("Go linux/amd64", "failure"), jobSkipped(serverManifestJob),
	}}})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.reruns()[buildRunID]; got != 0 {
		t.Errorf("the build was asked to run again %d times, want none", got)
	}
	if !strings.Contains(f.out.String(), "the release builds it itself") {
		t.Errorf("output does not say the release builds the build itself:\n%s", f.out)
	}
}

// A build of main that GitHub cancelled before its runners, and that is seen to
// have ended after BuildWait has passed, is not asked to run again: the tag has
// stopped waiting for it, and a rerun would start jobs that nothing waits for.
func TestPatchReleaseDoesNotRerunABuildThatEndsAfterBuildWait(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cfg.BuildWait = time.Nanosecond // passed before the first look at the build
	starved := []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{
		jobCancelled("Go linux/amd64"), jobSkipped(serverManifestJob),
	}}}
	f.setAttempts(buildRunID, starved, starved)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.reruns()[buildRunID]; got != 0 {
		t.Errorf("the build was asked to run again %d times after BuildWait passed, want none", got)
	}
	if !strings.Contains(f.out.String(), "the release builds it itself") {
		t.Errorf("output does not say the release builds the build itself:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
}
