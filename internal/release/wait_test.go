package release

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A CI run that never appears on main stops the wait after RunsWait, and names
// "[skip ci]" as the likely cause.
func TestReleaseStopsWhenNoCIRunAppears(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.dropRuns(ciRunID, macosRunID)
	f.cfg.RunsWait = 50 * time.Millisecond
	err := f.run()
	want := "no run of ci.yml on main for " + short(f.sha) + " appeared within 50ms: '[skip ci]' in its commit message is a likely cause"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	f.requireNothingTagged(t)
}

// The full Mac suite (macos.yml) runs by hand, and nightly.yml runs it each night. It does not gate a
// release: a Mac run that is still going, or would take an hour, holds none
// back. The release waits for ci.yml and for scripts/ci-passed.sh only.
func TestReleaseDoesNotWaitForTheMacSuite(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(macosRunID, []hubFrame{{status: "in_progress"}})
	f.cfg.Timeout = 2 * time.Second
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if strings.Contains(f.out.String(), "macos.yml") {
		t.Errorf("output names macos.yml, which a release does not wait for:\n%s", f.out)
	}
	if _, ok := f.originTag(testTag); !ok {
		t.Errorf("origin has no %s: the release waited for the Mac suite", testTag)
	}
}

// A look at CI that fails with a 502 is tried again: the release goes on.
func TestReleaseWaitsOutA502DuringCI(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.edit(func(h *hub) { h.failures["actions/workflows/ci.yml/runs@"+f.sha] = []int{502} })
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "the runs of ci.yml on main: ") || !strings.Contains(f.out.String(), "trying again") {
		t.Errorf("output does not say the look was tried again:\n%s", f.out)
	}
	if _, ok := f.originTag(testTag); !ok {
		t.Errorf("origin has no %s after the 502", testTag)
	}
}

// A look at the release runs that fails with a 502 is tried again: the release
// goes on. The first look with the release's commit is watchRuns's.
func TestReleaseWaitsOutA502DuringWatchRuns(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.edit(func(h *hub) { h.failures["actions/runs@"+f.sha] = []int{502} })
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "the release runs of "+testTag+": ") || !strings.Contains(f.out.String(), "trying again") {
		t.Errorf("output does not say the release runs were tried again:\n%s", f.out)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
}
