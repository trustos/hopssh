package release

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// job is a job as GitHub lists it, from its JSON.
func job(t *testing.T, js string) ghJob {
	t.Helper()
	var j ghJob
	if err := json.Unmarshal([]byte(js), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// TestRerunnable is the rule for asking GitHub to run failed jobs again: the
// run failed, every job that did not pass was cancelled before a runner took
// it, and none of them waits for a signing.
func TestRerunnable(t *testing.T) {
	starved := `{"name":"build","conclusion":"cancelled","runner_name":"","steps":[]}`
	started := `{"name":"build","conclusion":"cancelled","runner_name":"r1","steps":[{"started_at":"2026-12-08T11:00:00Z"}]}`
	withRunner := `{"name":"build","conclusion":"cancelled","runner_name":"r1","steps":[]}`
	failed := `{"name":"build","conclusion":"failure","runner_name":"r1","steps":[{"started_at":"2026-12-08T11:00:00Z"}]}`
	passed := `{"name":"build","conclusion":"success","runner_name":"r1","steps":[{"started_at":"2026-12-08T11:00:00Z"}]}`
	skipped := `{"name":"sign","conclusion":"skipped","runner_name":"","steps":[]}`
	signStarved := `{"name":"sign","conclusion":"cancelled","runner_name":"","steps":[]}`
	signDesktopStarved := `{"name":"sign-desktop","conclusion":"cancelled","runner_name":"","steps":[]}`

	cases := []struct {
		name string
		run  ghRun
		jobs []string
		want bool
	}{
		{"failed run, a job no runner took", ghRun{Path: releaseWorkflow, Conclusion: "failure"}, []string{starved, skipped}, true},
		{"failed desktop run, build-macos no runner took and sign-desktop skipped", ghRun{Path: desktopWorkflow, Conclusion: "failure"}, []string{starved, skipped}, true},
		{"cancelled run, not failed: someone cancelled it", ghRun{Path: releaseWorkflow, Conclusion: "cancelled"}, []string{starved, skipped}, false},
		{"job cancelled after a step started", ghRun{Path: releaseWorkflow, Conclusion: "failure"}, []string{started, skipped}, false},
		{"job cancelled with a runner, no step", ghRun{Path: releaseWorkflow, Conclusion: "failure"}, []string{withRunner, skipped}, false},
		{"job that failed", ghRun{Path: releaseWorkflow, Conclusion: "failure"}, []string{failed, skipped}, false},
		{"signing job no runner took", ghRun{Path: releaseWorkflow, Conclusion: "failure"}, []string{signStarved}, false},
		{"desktop signing job no runner took", ghRun{Path: desktopWorkflow, Conclusion: "failure"}, []string{signDesktopStarved}, false},
		{"nothing that did not pass", ghRun{Path: releaseWorkflow, Conclusion: "failure"}, []string{passed, skipped}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var jobs []ghJob
			for _, js := range c.jobs {
				jobs = append(jobs, job(t, js))
			}
			if got := rerunnable(c.run, jobs); got != c.want {
				t.Errorf("rerunnable = %v, want %v", got, c.want)
			}
		})
	}
}

// A person re-runs the whole release run while its first attempt waits for the
// signing. GitHub cancels that attempt, which had not ended, and starts a second
// one, which waits for the signing again. The release reads the newest attempt,
// so it approves that one too: the approval is for an attempt, not for the run.
// The run did not fail, so no job is asked to run again.
func TestReleaseApprovesEachAttemptOfAWholeRerun(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, releaseFrames(), releaseFrames())
	f.edit(func(h *hub) {
		h.afterApprove = func(r *hubRun) {
			if r.id == relRunID && r.cur == 0 { // the person's rerun, right after the first approval
				r.cur, r.pos = 1, 0
			}
		}
	})
	f.cfg.Timeout = 15 * time.Second // a release that never approves the second attempt ends here
	err := f.run()
	if got, want := f.approvals(), []string{"101/1", "101/2", "102/1"}; !slices.Equal(got, want) {
		t.Errorf("approved %v, want %v: the signing of each attempt of the release run", got, want)
	}
	if err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := f.reruns(); len(n) != 0 {
		t.Errorf("asked GitHub to run jobs again after a rerun by a person: %v", n)
	}
}

// Owner cancelled while the signing waits: GitHub's run conclusion is
// cancelled, so nothing is approved and nothing is run again.
func TestReleaseStopsOnAnOwnerCancelledRun(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{{status: "completed", conclusion: "cancelled", jobs: []hubJob{
		jobRan("build", "success"), jobCancelled("sign"), jobSkipped("release"),
	}}})
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "release.yml did not pass (cancelled)") {
		t.Fatalf("make release: %v, want the cancelled run named", err)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v after the owner cancelled the run, want nothing", got)
	}
	if n := f.reruns(); len(n) != 0 {
		t.Errorf("a cancelled run was asked to run again: %v", n)
	}
}

// A job cancelled after a step started did not starve: it is not run again.
func TestReleaseStopsOnAJobCancelledAfterItStarted(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{
		{name: "build", conclusion: "cancelled", started: true}, jobSkipped("sign"), jobSkipped("release"),
	}}})
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "release.yml did not pass (failure): build (cancelled)") {
		t.Fatalf("make release: %v, want the cancelled job named", err)
	}
	if n := f.reruns(); len(n) != 0 {
		t.Errorf("a job that started was asked to run again: %v", n)
	}
}
