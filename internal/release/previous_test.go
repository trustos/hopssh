package release

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// A release that is not finished is finished first, and then nothing else is
// released: origin/main has moved on, and the next make release releases it.
func TestReleaseFinishesThePreviousTagFirst(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.populatePrev(prevUnfinished)
	f.cfg.Deploy = false
	err := f.run()
	want := "origin/main has moved since " + prevTag + ": run make release again for the next release"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	if _, ok := f.originTag(testTag); ok {
		t.Errorf("origin got %s, but the release stopped for the next make release", testTag)
	}
	if got, want := f.approvals(), []string{"201/1", "202/1"}; !slices.Equal(got, want) {
		t.Errorf("approved %v, want %v: the previous release's runs, and nothing of the new one", got, want)
	}
	if got := f.ciAsked(); got != f.prevSha {
		t.Errorf("CI script was asked about %q, want the previous release's commit %s", got, f.prevSha)
	}
	for _, want := range []string{
		prevTag + " is not finished",
		"released " + prevTag + " at " + short(f.prevSha),
	} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("output has no %q:\n%s", want, f.out)
		}
	}
}

// A previous release whose run failed for real is said so, and origin/main is
// released with a new tag.
func TestReleaseNamesAFailedPreviousTag(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.populatePrev(prevFailed)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), prevTag+" did not pass") || !strings.Contains(f.out.String(), "origin/main is released with a new tag") {
		t.Errorf("output does not say the previous release failed:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
}

// A previous release whose run passed without its upload job (release) did not
// pass: no Go file went up, and it has no signature, as v0.11.39 had not. It is
// said to have failed, with the run named, not to predate signed releases, and
// origin/main is released with the next tag.
func TestReleaseNamesAPreviousTagWhoseUploadWasSkipped(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.populatePrev(prevUploadSkipped)
	f.edit(func(h *hub) { h.releases[prevTag].remove(signatureName) })
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	want := fmt.Sprintf("%s did not pass: release.yml: run 201 passed but its release job was skipped: no Go files were uploaded; see https://github.com/%s/actions/runs/201: origin/main is released with a new tag", prevTag, testRepo)
	if !strings.Contains(f.out.String(), want) {
		t.Errorf("output does not say the previous release failed:\n%s", f.out)
	}
	if strings.Contains(f.out.String(), "predates signed releases") {
		t.Errorf("the previous release is said to predate signed releases:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
}

// A finished previous release is reported as finished, and origin/main is
// released as usual.
func TestReleaseReleasesOnAFinishedPreviousTag(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.populatePrev(prevFinished)
	f.cfg.Deploy = false
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), prevTag+" is finished") {
		t.Errorf("output does not say the previous release is finished:\n%s", f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
}

// A tag on origin/main's commit that someone pushed by hand is not signed for
// until CI has passed on its commit: the red CI stops the release before any
// approval.
func TestReleaseStopsOnATagPushedByHandOnARedCommit(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(ciRunID, []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("test", "failure")}}})
	f.tagByHand(testTag, f.sha)
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "ci.yml did not pass (failure): test (failure)") {
		t.Fatalf("make release: %v, want the failed CI named", err)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v for a tag on a red commit, want nothing", got)
	}
	if got := f.ciAsked(); got != "" {
		t.Errorf("CI script ran (about %q) on a red commit", got)
	}
}

// origin/main is already released and finished: nothing is released, and the
// release says which tag it is.
func TestReleaseReportsACommitThatIsReleased(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("build", "docker", "sign", "release")}})
	f.setAttempts(deskRunID, []hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop", "build-linux")}})
	f.tagByHand(testTag, f.sha)
	f.cp.setCurrent(testTag)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "origin/main is released as "+testTag+": nothing to release") {
		t.Errorf("output does not say what is released:\n%s", f.out)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v for a release that is finished, want nothing", got)
	}
	if got := f.ciAsked(); got != "" {
		t.Errorf("CI script ran (about %q) for a release that is finished", got)
	}
	if got := f.nomad.callsMade(); len(got) != 0 {
		t.Errorf("GitHub was asked about the deploy of a finished release: %v", got)
	}
}

// A finished previous release is not downloaded again: it was verified when it
// was finished. The release being made is verified in full.
func TestReleaseDoesNotDownloadAFinishedPreviousTag(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.populatePrev(prevFinished)
	f.cfg.Deploy = false
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	for _, d := range f.downloads() {
		if strings.HasPrefix(d, prevTag+"/") {
			t.Errorf("downloaded %s of the previous release", d)
		}
	}
	if !strings.Contains(f.out.String(), "verified "+testTag) {
		t.Errorf("the new release was not verified:\n%s", f.out)
	}
}
