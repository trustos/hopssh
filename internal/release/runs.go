package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// serverManifestJob is the job of build-main.yml that makes the binaries' manifest
// (its name in the workflow): a patch release promotes the server's files once it
// passed. TestEachGroupsManifestIsTheOneItsJobUploads holds the name to the workflow.
const serverManifestJob = "Manifest of the build"

// signingJobs are the jobs that wait for the approval of release-signing, by
// workflow. Such a job is never asked to run again: its approval is for one
// attempt. TestSigningJobs holds this list to the workflows.
var signingJobs = map[string][]string{
	releaseWorkflow: {"sign"},
	desktopWorkflow: {"sign-desktop"},
}

// uploadJob is the job of releaseWorkflow that uploads the Go files: a run that
// passed without it uploaded none (see uploadGap).
const uploadJob = "release"

// waitCI waits until ci.yml passed on sha, judged by its newest run that is
// not a pull request's. Then scripts/ci-passed.sh decides, the check the
// release workflows make too (it also needs the nightly), and has the last
// word. A run that has not appeared within RunsWait stops the wait: a commit
// message with "[skip ci]" is the likely cause.
func (r *releaser) waitCI(ctx context.Context, sha string) error {
	appearBy := time.Now().Add(r.cfg.RunsWait)
	seen := map[string]bool{}
	for {
		passed := true
		expired := time.Now().After(appearBy) // once per pass: the first missing workflow is the one named
		for _, wf := range ciWorkflows {
			// Until the run has appeared, a failed look waits for it to appear;
			// after that, for the release's own deadline.
			deadline, wait := appearBy, r.cfg.RunsWait
			if seen[wf] {
				deadline, wait = r.until, r.cfg.Timeout
			}
			run, err := r.newestRun(ctx, wf, sha)
			if err != nil {
				if err := r.failedLook(ctx, "the runs of "+wf+" on main", err, deadline, wait); err != nil {
					return err
				}
				passed = false
				continue
			}
			if run != nil {
				seen[wf] = true
			}
			switch {
			case run == nil:
				if expired {
					return fmt.Errorf("no run of %s on main for %s appeared within %s: '[skip ci]' in its commit message is a likely cause; %s",
						wf, short(sha), r.cfg.RunsWait, again)
				}
				r.logChange(wf, "no run on main yet")
				passed = false
			case run.Status != "completed":
				r.logChange(wf, stateOf(*run))
				passed = false
			case run.Conclusion != "success":
				r.logChange(wf, stateOf(*run))
				if err := r.retry(ctx, *run, wf, true); err != nil {
					return err
				}
				passed = false
			default:
				r.logChange(wf, stateOf(*run))
			}
		}
		if passed {
			return r.ciScript(ctx, sha)
		}
		if err := r.sleep(ctx); err != nil {
			return fmt.Errorf("CI has not passed on %s: %w", short(sha), err)
		}
	}
}

// waitBuild waits for the build of main that a patch release promotes: the newest
// run of build-main.yml on sha, and in it the job serverManifestJob, which makes
// the binaries' manifest. The tag needs that job alone: the Go binaries and the
// image are promoted once it passed, whatever the desktop jobs of the run are doing
// (promote-check.sh judges the desktop group on its own, so a desktop job that
// is still going is never a reason to wait here). A job still going is waited for,
// up to BuildWait. A build that has not appeared within RunsWait, that GitHub does
// not list (a 404), that did not pass, or that is still going when BuildWait ends
// is not waited for: the tag then builds the release itself, and the workflow
// chooses that path. A failed run in which GitHub cancelled jobs before a runner
// took them is asked to run those jobs again (retry), at most maxReruns times; a
// rerun that is refused, or that fails, leaves the tag to build the release itself.
// Minor and major releases are not promoted from main, so they do not wait.
func (r *releaser) waitBuild(ctx context.Context, sha string) error {
	if r.cfg.Bump != "patch" {
		return nil
	}
	appearBy := time.Now().Add(r.cfg.RunsWait)
	passBy := time.Now().Add(r.cfg.BuildWait)
	seen := false
	for {
		deadline, wait := appearBy, r.cfg.RunsWait
		if seen {
			deadline, wait = passBy, r.cfg.BuildWait
		}
		run, err := r.newestRun(ctx, buildWorkflow, sha)
		if err != nil && notFound(err) {
			r.logf("no build of %s on main: GitHub lists no runs of %s (%v): the release builds it itself", short(sha), buildWorkflow, err)
			return nil
		}
		if err != nil {
			if err := r.failedLook(ctx, "the runs of "+buildWorkflow+" on main", err, deadline, wait); err != nil {
				return err
			}
		} else if run == nil {
			if time.Now().After(appearBy) {
				r.logf("no build of %s on main within %s: the release builds it itself", short(sha), r.cfg.RunsWait)
				return nil
			}
			r.logChange(buildWorkflow, "no run on main yet")
		} else {
			seen = true
			over, err := r.checkServerBuild(ctx, sha, *run, passBy)
			if err != nil {
				return err
			}
			if over {
				return nil
			}
		}
		if err := r.sleep(ctx); err != nil {
			return err
		}
	}
}

// checkServerBuild looks once at the build of main that is run, and reports whether
// the wait for it is over. It is over when the server build passed (the release
// promotes it), and when the build will not pass (the release builds it itself).
// A failed run in which GitHub cancelled jobs before a runner took them is asked to
// run those jobs again, once per attempt (retry); the wait goes on until the new
// attempt has passed or failed, and a run that is still going when BuildWait ends
// is not waited for any longer.
func (r *releaser) checkServerBuild(ctx context.Context, sha string, run ghRun, passBy time.Time) (bool, error) {
	jobs, err := r.jobsOf(ctx, run.ID)
	if err != nil {
		return false, err
	}
	server := jobNamed(jobs, serverManifestJob)
	asked := r.askedAt[run.ID] == run.RunAttempt
	switch {
	case server != nil && server.done() && server.Conclusion == "success":
		r.logf("the server build of %s on main passed (run %d): the release promotes its binaries and image", short(sha), run.ID)
		r.warnBuildJobs(sha, jobs)
		return true, nil
	case run.Status == "completed" && asked:
		// The rerun was asked for, and GitHub has not started it: the run still
		// shows the attempt that was asked about.
	case run.Status == "completed" && run.Conclusion == "failure" && time.Now().Before(passBy) && rerunnable(run, jobs) && r.reruns[run.ID] < maxReruns:
		// Only while the tag still waits: a rerun asked after BuildWait starts jobs
		// that nothing waits for.
		if err := r.retry(ctx, run, buildWorkflow, false); err != nil {
			r.logf("the build of %s on main could not be run again (%v): the release builds it itself", short(sha), err)
			return true, nil
		}
	case run.Status == "completed":
		r.logf("the build of %s on main did not pass (%s, run %d): the release builds it itself", short(sha), run.Conclusion, run.ID)
		return true, nil
	case server != nil && server.done():
		// The server build failed while the run goes on (its desktop jobs): a
		// rerun needs the run to end, so the tag does not wait for that.
		r.logf("the server build of %s on main did not pass (%s, run %d): the release builds it itself", short(sha), server.Conclusion, run.ID)
		return true, nil
	}
	r.logChange(buildWorkflow, stateOf(run))
	if time.Now().After(passBy) {
		r.logf("the build of %s is not finished within %s: the release builds it itself", short(sha), r.cfg.BuildWait)
		return true, nil
	}
	return false, nil
}

// warnBuildJobs warns about each job of a build of main that did not pass. The
// tag does not wait for the desktop jobs, so a warning names those that had ended
// when the server build passed.
func (r *releaser) warnBuildJobs(sha string, jobs []ghJob) {
	for _, j := range jobs {
		if j.Conclusion == "failure" || j.Conclusion == "cancelled" {
			r.logf("warning: %s of the build of %s did not pass (%s); the release does not wait for it", j.Name, short(sha), j.Conclusion)
		}
	}
}

// jobNamed returns the job called name, or nil.
func jobNamed(jobs []ghJob, name string) *ghJob {
	for i := range jobs {
		if jobs[i].Name == name {
			return &jobs[i]
		}
	}
	return nil
}

// newestRun returns the newest run of workflow file wf on main for sha, that
// is not a pull request's. It returns nil when there is none.
func (r *releaser) newestRun(ctx context.Context, wf, sha string) (*ghRun, error) {
	var out struct {
		WorkflowRuns []ghRun `json:"workflow_runs"`
	}
	p := fmt.Sprintf("actions/workflows/%s/runs?head_sha=%s&branch=main&per_page=50", wf, sha)
	if err := r.api.get(ctx, p, &out); err != nil {
		return nil, err
	}
	var newest *ghRun
	for i := range out.WorkflowRuns {
		run := &out.WorkflowRuns[i]
		if run.Event == "pull_request" {
			continue
		}
		if newest == nil || run.CreatedAt > newest.CreatedAt {
			newest = run
		}
	}
	return newest, nil
}

// ciScript runs scripts/ci-passed.sh on sha. Its output goes to the log.
func (r *releaser) ciScript(ctx context.Context, sha string) error {
	cmd := exec.CommandContext(ctx, r.cfg.CIScript, sha)
	cmd.Dir = r.cfg.Dir
	cmd.Stdout, cmd.Stderr = r.cfg.Out, r.cfg.Out
	cmd.Env = append(os.Environ(), "GH_TOKEN="+r.cfg.Token, "GITHUB_REPOSITORY="+r.cfg.Repo)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("scripts/ci-passed.sh refused %s (%v, its output is above); %s", short(sha), err, again)
	}
	return nil
}

// releaseRuns lists the runs that the push of a tag started on sha.
func (r *releaser) releaseRuns(ctx context.Context, sha string) ([]ghRun, error) {
	var out struct {
		WorkflowRuns []ghRun `json:"workflow_runs"`
	}
	if err := r.api.get(ctx, "actions/runs?head_sha="+sha+"&event=push&per_page=100", &out); err != nil {
		return nil, err
	}
	return out.WorkflowRuns, nil
}

// findRun returns the newest run of workflow path for tag, or nil.
func findRun(runs []ghRun, path, tag string) *ghRun {
	var found *ghRun
	for i := range runs {
		run := &runs[i]
		if run.Path == path && run.HeadBranch == tag && (found == nil || run.CreatedAt > found.CreatedAt) {
			found = run
		}
	}
	return found
}

// stateOf is a run's state, as the log shows it.
func stateOf(run ghRun) string {
	if run.Status != "completed" {
		return fmt.Sprintf("%s (attempt %d)", run.Status, run.RunAttempt)
	}
	return fmt.Sprintf("completed: %s (attempt %d)", run.Conclusion, run.RunAttempt)
}

// watchRuns follows the two release runs of tag until the run wanted has
// passed: release.yml before the deploy, release-desktop.yml after it. Both
// runs are looked at, so a run waiting for its signing is approved while the
// other goes on, and the desktop run is not kept waiting for the Go part. Only
// the run wanted is awaited and asked to run again (retry): a failure of the
// other run is left to the step that waits for it, which looks again. Then it
// warns about each job of the run wanted that did not pass in a run that did: a
// desktop platform that has no file. A look at the runs that fails is tried
// again until the run wanted has appeared, within RunsWait, and after that until
// the release's own deadline.
func (r *releaser) watchRuns(ctx context.Context, tag, sha, wanted string) error {
	appearBy := time.Now().Add(r.cfg.RunsWait)
	var got *ghRun // the run wanted, once it has appeared
	for {
		runs, err := r.releaseRuns(ctx, sha)
		if err != nil {
			deadline, wait := appearBy, r.cfg.RunsWait
			if got != nil {
				deadline, wait = r.until, r.cfg.Timeout
			}
			if err := r.failedLook(ctx, "the release runs of "+tag, err, deadline, wait); err != nil {
				return err
			}
			if err := r.sleep(ctx); err != nil {
				return fmt.Errorf("the release runs of %s have not finished: %w", tag, err)
			}
			continue
		}
		done := true
		for _, path := range []string{releaseWorkflow, desktopWorkflow} {
			label := workflowName(path)
			run := findRun(runs, path, tag)
			if run == nil {
				if path != wanted {
					continue
				}
				if time.Now().Before(appearBy) {
					done = false
					continue
				}
				return fmt.Errorf("no run of %s for %s appeared within %s: see the Actions tab of the repository", label, tag, r.cfg.RunsWait)
			}
			r.logChange(label, fmt.Sprintf("run %d: %s", run.ID, stateOf(*run)))
			if run.Status == "waiting" {
				// An approval the account cannot give is not this run's to stop the
				// other on: the step that waits for it asks again, and reports it. The
				// other run gets one look here, so a failed look is asked again by the
				// next loop instead of holding up the run wanted.
				if err := r.approve(ctx, *run, tag, sha, path != wanted); err != nil && path == wanted {
					return err
				}
			}
			if path != wanted {
				continue
			}
			got = run
			switch {
			case run.Status != "completed":
				done = false
			case run.Conclusion != "success":
				if err := r.retry(ctx, *run, label, false); err != nil {
					return err
				}
				done = false
			}
		}
		if done {
			break
		}
		if err := r.sleep(ctx); err != nil {
			return fmt.Errorf("the release runs of %s have not finished: %w", tag, err)
		}
	}
	jobs, err := r.jobsOf(ctx, got.ID)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.Conclusion == "failure" || j.Conclusion == "cancelled" {
			r.logf("warning: %s of %s did not pass (%s), though the run did", j.Name, tag, j.Conclusion)
		}
	}
	return nil
}

// approve approves the signing of the current attempt of run, if that attempt
// waits for it. Only release-signing is approved, once for each attempt: any
// other environment is not this command's to approve. With oneLook, the approvals
// are read once: a failed read is returned, and the caller looks again.
func (r *releaser) approve(ctx context.Context, run ghRun, tag, sha string, oneLook bool) error {
	look := func(c context.Context) ([]ghPending, error) {
		var out []ghPending
		err := r.api.get(c, fmt.Sprintf("actions/runs/%d/pending_deployments", run.ID), &out)
		return out, err
	}
	var pending []ghPending
	var err error
	if oneLook {
		pending, err = look(ctx)
	} else {
		pending, err = pollRead(ctx, r, fmt.Sprintf("the approvals of run %d", run.ID), r.until, r.cfg.Timeout, look)
	}
	if err != nil {
		return err
	}
	var ids []int64
	for _, p := range pending {
		if p.Environment.Name != signingEnv {
			continue
		}
		if !p.CanApprove {
			return fmt.Errorf("this gh account cannot approve %s, which run %d of %s waits for: approve it on GitHub or use an account that can; %s", signingEnv, run.ID, tag, again)
		}
		ids = append(ids, p.Environment.ID)
	}
	key := fmt.Sprintf("%d/%d", run.ID, run.RunAttempt)
	if len(ids) == 0 || r.approved[key] {
		return nil
	}
	body := map[string]any{
		"environment_ids": ids,
		"state":           "approved",
		"comment":         fmt.Sprintf("make release %s (%s)", tag, short(sha)),
	}
	if err := r.api.post(ctx, fmt.Sprintf("actions/runs/%d/pending_deployments", run.ID), body, nil); err != nil {
		return err
	}
	r.approved[key] = true
	r.logf("approved %s for run %d, attempt %d", signingEnv, run.ID, run.RunAttempt)
	return nil
}

// retry handles a run that did not succeed. Its jobs are asked to run again
// only when rerunnable says GitHub may do that, at most maxReruns times for each
// run. Any other outcome stops the release, naming the run and each job that
// did not pass. While GitHub has not started the rerun yet, the run is only
// watched.
func (r *releaser) retry(ctx context.Context, run ghRun, label string, resumable bool) error {
	if at, asked := r.askedAt[run.ID]; asked && at == run.RunAttempt {
		return nil
	}
	jobs, err := r.jobsOf(ctx, run.ID)
	if err != nil {
		return err
	}
	hint := ""
	if resumable {
		hint = "; " + again
	}
	if !rerunnable(run, jobs) {
		what := strings.Join(notPassed(jobs), ", ")
		if what == "" {
			what = "no job says why"
		}
		return fmt.Errorf("%s did not pass (%s): %s; see %s%s", label, run.Conclusion, what, run.HTMLURL, hint)
	}
	if r.reruns[run.ID] >= maxReruns {
		return fmt.Errorf("%s: GitHub cancelled its jobs before they started %d times; see %s%s", label, maxReruns, run.HTMLURL, hint)
	}
	if err := r.api.post(ctx, fmt.Sprintf("actions/runs/%d/rerun-failed-jobs", run.ID), nil, nil); err != nil {
		return err
	}
	r.reruns[run.ID]++
	r.askedAt[run.ID] = run.RunAttempt
	r.logf("%s: %d job(s) cancelled before they started, no runner came: asked GitHub to run them again", label, len(notPassed(jobs)))
	return nil
}

// rerunnable reports whether GitHub may be asked to run the jobs of run again.
// That is so only when GitHub failed the run (a run someone cancelled, or that
// concurrency cancelled, is not restarted), every job that did not pass was
// cancelled before a runner took it, and none of those jobs is a signing job.
func rerunnable(run ghRun, jobs []ghJob) bool {
	if run.Conclusion != "failure" {
		return false
	}
	starved := 0
	for _, j := range jobs {
		if j.Conclusion == "success" || j.Conclusion == "skipped" {
			continue
		}
		if !j.unstarted() || slices.Contains(signingJobs[run.Path], j.Name) {
			return false
		}
		starved++
	}
	return starved > 0
}

// notPassed returns each job that neither passed nor was skipped, as "name (conclusion)".
func notPassed(jobs []ghJob) []string {
	var out []string
	for _, j := range jobs {
		if j.Conclusion != "success" && j.Conclusion != "skipped" {
			out = append(out, j.Name+" ("+j.Conclusion+")")
		}
	}
	return out
}

// jobsOf returns the jobs of the latest attempt of run. A look that fails is tried
// again until the release's deadline (see pollRead).
func (r *releaser) jobsOf(ctx context.Context, id int64) ([]ghJob, error) {
	return pollRead(ctx, r, fmt.Sprintf("the jobs of run %d", id), r.until, r.cfg.Timeout,
		func(c context.Context) ([]ghJob, error) {
			var out struct {
				Jobs []ghJob `json:"jobs"`
			}
			err := r.api.get(c, fmt.Sprintf("actions/runs/%d/jobs?per_page=100", id), &out)
			return out.Jobs, err
		})
}

// uploadGap says why run, a run of releaseWorkflow that passed, uploaded no Go
// file: its upload job did not pass. It is "" when the job passed. On v0.11.39
// (2026-12-15) a promotion skipped build, and that skipped the upload too.
func (r *releaser) uploadGap(ctx context.Context, run ghRun) (string, error) {
	jobs, err := r.jobsOf(ctx, run.ID)
	if err != nil {
		return "", err
	}
	j := jobNamed(jobs, uploadJob)
	if j != nil && j.Conclusion == "success" {
		return "", nil
	}
	what := "had no " + uploadJob + " job"
	if j != nil {
		what = "its " + uploadJob + " job was " + j.Conclusion
	}
	return fmt.Sprintf("%s: run %d passed but %s: no Go files were uploaded; see %s", workflowName(run.Path), run.ID, what, run.HTMLURL), nil
}

// filesUploaded checks that the release run of tag uploaded the Go files: its
// upload job passed in the latest attempt. Without it no SHA256SUMS will come,
// so the release stops here and does not wait for one.
func (r *releaser) filesUploaded(ctx context.Context, tag, sha string) error {
	runs, err := pollRead(ctx, r, "the release runs of "+short(sha), r.until, r.cfg.Timeout,
		func(c context.Context) ([]ghRun, error) { return r.releaseRuns(c, sha) })
	if err != nil {
		return err
	}
	run := findRun(runs, releaseWorkflow, tag)
	if run == nil {
		return fmt.Errorf("no run of %s for %s: no Go files were uploaded", workflowName(releaseWorkflow), tag)
	}
	gap, err := r.uploadGap(ctx, *run)
	if err != nil {
		return err
	}
	if gap != "" {
		return errors.New(gap)
	}
	return nil
}
