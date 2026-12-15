// Package release makes a release from the owner's machine. make release runs
// it through scripts/release. It tags the commit of origin/main that CI
// passed, watches the release runs, approves the signing of its own runs and
// checks what they published with the keys committed to origin/main.
package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	releaseWorkflow = ".github/workflows/release.yml"
	desktopWorkflow = ".github/workflows/release-desktop.yml"
	// buildWorkflow builds each push to main; a patch release promotes its artifacts.
	buildWorkflow = "build-main.yml"
	signingEnv    = "release-signing"
	maxReruns     = 3
	// again ends an error that running make release again resumes from.
	again = "run make release again to pick up where it stopped"
	// desktopAgain ends an error of the desktop part that stops after the deploy:
	// the owner decides what to do with the desktop run.
	desktopAgain = "the owner decides: rerun its failed jobs from the run's page, or find the run in the Actions tab, then run make release again to finish the desktop part"
)

// ciWorkflows are the workflows whose newest run on main must pass before a
// tag is made. Only ci.yml: the full Mac suite (macos.yml) runs by hand and in the
// nightly, and does not gate a release, and the nightly is checked by
// scripts/ci-passed.sh, which has the last word.
var ciWorkflows = []string{"ci.yml"}

// Config is what make release asks for. An empty field takes the default its
// comment names.
type Config struct {
	Dir    string // the checkout, where git runs (default: the current directory)
	Repo   string // owner/name
	Bump   string // patch, minor or major
	Deploy bool   // run the deploy step after the release
	Token  string // a GitHub token for the API; never printed

	API      string // the GitHub API (default https://api.github.com)
	CIScript string // scripts/ci-passed.sh of Dir (default)

	NomadRepo    string // the repository of the production job, owner/name (default trustos/oci_nomad_cluster)
	NomadURL     string // where git clones NomadRepo from (default https://github.com/<NomadRepo>.git)
	ControlPlane string // the control plane that runs the release (default https://hopssh.com)

	Poll        time.Duration // between two looks at GitHub (default 5s, see setDefaults for the calls it makes)
	VersionPoll time.Duration // between two looks at hopssh.com's /version (default 3s)
	Timeout     time.Duration // for the whole release (default 4h); also the wait of a step that has no deadline of its own
	RunsWait    time.Duration // for the runs of main or of a tag to appear (default 10m)
	BuildWait   time.Duration // for the server build of main of a patch release to pass (default 30m); then the tag builds the release itself
	ReleaseWait time.Duration // for the files of the release, and for it to be the latest, to appear (default 5m)
	JobWait     time.Duration // for the deploy workflow of NomadRepo to finish (default 30m)
	VersionWait time.Duration // for the control plane to run the tag (default 15m)
	OfferWait   time.Duration // for /desktop/update to offer each desktop update of the tag (default 3m; longer than the 60 s hopssh.com keeps its list of releases)

	Out io.Writer // progress (default: standard output)
}

// checkRepo reports whether repo is owner/name.
func checkRepo(repo string) error {
	if parts := strings.Split(repo, "/"); len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return fmt.Errorf("the repository is %q, not owner/name", repo)
	}
	return nil
}

func (c *Config) setDefaults() error {
	if err := checkRepo(c.Repo); err != nil {
		return err
	}
	if c.Token == "" {
		return errors.New("no GitHub token: set GH_TOKEN or log in with gh auth login")
	}
	if err := ValidBump(c.Bump); err != nil {
		return err
	}
	if c.Dir == "" {
		c.Dir = "."
	}
	dir, err := filepath.Abs(c.Dir)
	if err != nil {
		return err
	}
	c.Dir = dir
	if c.API == "" {
		c.API = "https://api.github.com"
	}
	if c.CIScript == "" {
		c.CIScript = filepath.Join(c.Dir, "scripts", "ci-passed.sh")
	}
	// Looks at GitHub are 5 s apart, and each look of a loop is one call, or two
	// where it needs a run's jobs: CI, the build of main (its runs, then its
	// jobs), the watch of the release runs (one listing of both runs, and one
	// look at the approvals of each run that waits for one), the release and
	// GitHub's latest, the deploy's runs, and the desktop check's read of the
	// release. That is 24 calls a minute while the build of main is watched, 12
	// in the other phases, and 36 while both runs wait for approval. A login gets
	// 5000 an hour, 83 a minute. /version is hopssh.com's, asked every 3 s: 20
	// looks a minute, none to GitHub.
	if c.Poll == 0 {
		c.Poll = 5 * time.Second
	}
	if c.VersionPoll == 0 {
		c.VersionPoll = 3 * time.Second
	}
	if c.Timeout == 0 {
		c.Timeout = 4 * time.Hour
	}
	if c.RunsWait == 0 {
		c.RunsWait = 10 * time.Minute
	}
	if c.BuildWait == 0 {
		c.BuildWait = 30 * time.Minute
	}
	if c.ReleaseWait == 0 {
		c.ReleaseWait = 5 * time.Minute
	}
	if c.NomadRepo == "" {
		c.NomadRepo = "trustos/oci_nomad_cluster"
	}
	if err := checkRepo(c.NomadRepo); err != nil {
		return err
	}
	if c.NomadURL == "" {
		c.NomadURL = "https://github.com/" + c.NomadRepo + ".git"
	}
	if c.ControlPlane == "" {
		c.ControlPlane = "https://hopssh.com"
	}
	if c.JobWait == 0 {
		c.JobWait = 30 * time.Minute
	}
	if c.VersionWait == 0 {
		c.VersionWait = 15 * time.Minute
	}
	if c.OfferWait == 0 {
		c.OfferWait = 3 * time.Minute
	}
	if c.Out == nil {
		c.Out = os.Stdout
	}
	return nil
}

// Run makes a release. It returns nil once the release is published,
// verified and, with Deploy, deployed, or when origin/main is already released
// and finished. Otherwise the error says why it stopped, in one line.
func Run(ctx context.Context, cfg Config) error {
	if err := cfg.setDefaults(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	r := &releaser{
		cfg:      cfg,
		api:      &api{base: cfg.API, repo: cfg.Repo, token: cfg.Token},
		nomad:    &api{base: cfg.API, repo: cfg.NomadRepo, token: cfg.Token},
		until:    time.Now().Add(cfg.Timeout),
		reruns:   map[int64]int{},
		askedAt:  map[int64]int{},
		approved: map[string]bool{},
		last:     map[string]string{},
		warned:   map[string]bool{},
	}
	return r.release(ctx)
}

type releaser struct {
	cfg      Config
	api      *api
	nomad    *api              // the production job's repository
	until    time.Time         // the release's own deadline: where a step has none of its own
	keys     keySet            // the keys of origin/main's commit, which the release is checked with
	reruns   map[int64]int     // reruns asked of GitHub, per run
	askedAt  map[int64]int     // the attempt a rerun was asked for, per run
	approved map[string]bool   // "run/attempt": the signing of that attempt is approved
	last     map[string]string // the state last logged, per thing watched
	warned   map[string]bool   // the steps whose failed looks were logged
}

// release does the steps in order. A release that stopped is resumed by
// running it again: a tag already on origin/main's commit is finished, not made
// again.
func (r *releaser) release(ctx context.Context) error {
	dir := r.cfg.Dir
	if err := fetch(ctx, dir); err != nil {
		return err
	}
	sha, err := git(ctx, dir, "rev-parse", "--verify", "refs/remotes/origin/main^{commit}")
	if err != nil {
		return err
	}
	subject, err := git(ctx, dir, "log", "-1", "--format=%s", sha)
	if err != nil {
		return err
	}
	r.logf("origin/main is %s: %s", short(sha), subject)

	// Before anything is tagged: a commit without its keys is not released.
	if r.keys, err = keysAt(ctx, dir, sha); err != nil {
		return err
	}
	tag, err := r.tagAt(ctx, sha)
	if err != nil {
		return err
	}
	if tag != "" {
		return r.resume(ctx, tag, sha)
	}
	if err := r.checkPrevious(ctx); err != nil {
		return err
	}
	if err := r.waitCI(ctx, sha); err != nil {
		return err
	}
	if err := r.waitBuild(ctx, sha); err != nil {
		return err
	}
	tag, err = r.tag(ctx, sha)
	if err != nil {
		return err
	}
	return r.finish(ctx, tag, sha)
}

// resume finishes the release of tag, which points at origin/main's commit and
// was not made by this run: a tag of an earlier run, one pushed by hand, or one
// only this checkout has. It is checked as a new tag is: nothing is pushed or
// approved before CI has passed on its commit. A release that is finished is
// reported, and nothing is done.
func (r *releaser) resume(ctx context.Context, tag, sha string) error {
	state, why, err := r.releaseState(ctx, tag, sha, false)
	if err != nil {
		return err
	}
	if state == tagFinished {
		r.logf("origin/main is released as %s: nothing to release", tag)
		return nil
	}
	r.logf("%s already points at %s, not finished (%s): resuming with it", tag, short(sha), why)
	if err := r.finishTag(ctx, tag, sha); err != nil {
		return err
	}
	r.logf("the asked bump (%s) was not applied: %s was resumed, no new tag was made", r.cfg.Bump, tag)
	return nil
}

// checkPrevious looks at the newest release tag before origin/main is tagged.
// A release that is not finished is finished first, and then nothing else is
// released: origin/main has moved on, and the next make release releases it. A
// release whose run failed for real is said so, and origin/main is released
// with a new tag. A tag with no release run predates the release workflows and
// is not checked.
func (r *releaser) checkPrevious(ctx context.Context) error {
	prev, found, err := r.newestTagHere(ctx)
	if err != nil || !found {
		return err
	}
	at, err := git(ctx, r.cfg.Dir, "rev-parse", "--verify", prev+"^{commit}")
	if err != nil {
		return err
	}
	state, why, err := r.releaseState(ctx, prev, at, true)
	if err != nil {
		return err
	}
	switch state {
	case tagFinished:
		r.logf("%s is finished", prev)
	case tagUnknown:
		r.logf("%s is not checked: %s", prev, why)
	case tagFailed:
		r.logf("%s did not pass: %s: origin/main is released with a new tag", prev, why)
	case tagUnfinished:
		r.logf("%s is not finished: %s: finishing it first", prev, why)
		if err := r.finishTag(ctx, prev, at); err != nil {
			return err
		}
		return fmt.Errorf("origin/main has moved since %s: run make release again for the next release", prev)
	}
	return nil
}

// finishTag does what is left of the release of tag at sha: CI must have passed
// on sha, then the tag is on origin, then the release is finished.
func (r *releaser) finishTag(ctx context.Context, tag, sha string) error {
	if err := r.waitCI(ctx, sha); err != nil {
		return err
	}
	if err := r.onOrigin(ctx, tag, sha); err != nil {
		return err
	}
	return r.finish(ctx, tag, sha)
}

// finish runs once tag is on origin, in two parts. The Go part is the server's
// release: its run passes and uploads its files, they are verified, GitHub's
// latest is the tag, and hopssh.com is deployed to it. The desktop part is
// checked after that: its run passes, its updates are verified and, with Deploy,
// /desktop/update offers
// them. The deploy does not wait for the desktop run, so the server and the
// agents get the release as soon as its Go files are up. Until the desktop files
// are up, hopssh.com offers the previous release's desktop files. The release is
// reported when both parts are done.
func (r *releaser) finish(ctx context.Context, tag, sha string) error {
	if err := r.watchRuns(ctx, tag, sha, releaseWorkflow); err != nil {
		return err
	}
	if err := r.filesUploaded(ctx, tag, sha); err != nil {
		return err
	}
	if err := r.verifyGo(ctx, tag); err != nil {
		return err
	}
	if err := r.waitLatest(ctx, tag); err != nil {
		return err
	}
	if r.cfg.Deploy {
		if err := r.deploy(ctx, tag, sha); err != nil {
			return err
		}
	}
	r.logf("the Go part of %s is done: waiting for %s", tag, workflowName(desktopWorkflow))
	updates, err := r.finishDesktop(ctx, tag, sha)
	if err != nil {
		return r.desktopStopped(tag, err)
	}
	r.logf("released %s at %s: https://github.com/%s/releases/tag/%s", tag, short(sha), r.cfg.Repo, tag)
	if r.cfg.Deploy {
		r.logf("hopssh.com runs %s", tag)
		r.logf("desktop apps are offered %s for: %s", tag, strings.Join(updates, ", "))
		r.logf("Devices do not update themselves: run sudo hop-agent update on each machine; desktop apps offer the update.")
	}
	return nil
}

// finishDesktop is the desktop part of tag: its run passes, its updates are
// verified and, with Deploy, /desktop/update offers each of them. It returns
// the names of the updates.
func (r *releaser) finishDesktop(ctx context.Context, tag, sha string) ([]string, error) {
	if err := r.watchRuns(ctx, tag, sha, desktopWorkflow); err != nil {
		return nil, err
	}
	updates, err := r.verifyDesktop(ctx, tag)
	if err != nil {
		return nil, err
	}
	if r.cfg.Deploy {
		if err := r.checkOffers(ctx, tag, updates); err != nil {
			return nil, err
		}
	}
	return updates, nil
}

// desktopStopped says why the desktop part of tag stopped. A stop by the clock or
// by an interrupt is not a failure: no job failed, and making the release again
// goes on. Any other stop is a failure of the desktop part. After a deploy, the
// stop is a failure of the release, and hopssh.com keeps running tag: nothing is
// rolled back, and what to do next is the owner's, which the error says.
func (r *releaser) desktopStopped(tag string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		if r.cfg.Deploy {
			return fmt.Errorf("hopssh.com runs %s, but its desktop part is not finished: %w; %s", tag, err, again)
		}
		return fmt.Errorf("the desktop part of %s is not finished: %w; %s", tag, err, again)
	}
	if r.cfg.Deploy {
		return fmt.Errorf("hopssh.com runs %s, but its desktop part did not pass: %w; the deploy is not rolled back: %s", tag, err, desktopAgain)
	}
	return fmt.Errorf("the desktop part of %s did not pass: %w; %s", tag, err, desktopAgain)
}

// tagState is how far a release got, as GitHub and the control plane show it.
type tagState int

const (
	tagUnknown    tagState = iota // no release run of the tag: it predates the release workflows, or was never released by them
	tagUnfinished                 // a run is going or waiting, or the release is not verified, latest or deployed yet
	tagFailed                     // a run failed for real: GitHub would not run its jobs again
	tagFinished                   // the runs passed, the release is verified and GitHub's latest, deployed, and its desktop offers are right, when DEPLOY is on
)

// releaseState says how far the release of tag at sha got. It changes nothing.
// A release run that passed without its upload job uploaded no Go file: it is
// tagFailed. A release with no signature was made before signed releases: it is
// not checked, and it is tagUnknown. previous is set for checkPrevious: a previous
// release that is GitHub's latest, whose runs passed and which has its
// signature, is not downloaded and verified again. It was verified when it was
// finished, and the release being made is verified in full.
func (r *releaser) releaseState(ctx context.Context, tag, sha string, previous bool) (tagState, string, error) {
	runs, err := pollRead(ctx, r, "the release runs of "+short(sha), r.until, r.cfg.Timeout,
		func(c context.Context) ([]ghRun, error) { return r.releaseRuns(c, sha) })
	if err != nil {
		return tagUnknown, "", err
	}
	var found []ghRun
	for _, path := range []string{releaseWorkflow, desktopWorkflow} {
		if run := findRun(runs, path, tag); run != nil {
			found = append(found, *run)
		}
	}
	if len(found) == 0 {
		return tagUnknown, "no release run of " + tag, nil
	}
	for _, run := range found {
		if run.Status != "completed" {
			return tagUnfinished, fmt.Sprintf("%s: run %d is %s", workflowName(run.Path), run.ID, stateOf(run)), nil
		}
	}
	for _, run := range found {
		if run.Conclusion == "success" {
			if run.Path != releaseWorkflow {
				continue
			}
			gap, err := r.uploadGap(ctx, run)
			if err != nil {
				return tagUnknown, "", err
			}
			if gap != "" {
				return tagFailed, gap, nil
			}
			continue
		}
		jobs, err := r.jobsOf(ctx, run.ID)
		if err != nil {
			return tagUnknown, "", err
		}
		if rerunnable(run, jobs) {
			return tagUnfinished, fmt.Sprintf("%s: run %d had jobs cancelled before a runner took them", workflowName(run.Path), run.ID), nil
		}
		return tagFailed, fmt.Sprintf("%s: run %d did not pass (%s): %s; see %s",
			workflowName(run.Path), run.ID, run.Conclusion, strings.Join(notPassed(jobs), ", "), run.HTMLURL), nil
	}
	rel, err := pollRead(ctx, r, "the release "+tag, r.until, r.cfg.Timeout, func(c context.Context) (ghRelease, error) {
		var rel ghRelease
		err := r.api.get(c, "releases/tags/"+tag, &rel)
		return rel, err
	})
	if notFound(err) {
		return tagUnfinished, "GitHub has no release of " + tag, nil
	}
	if err != nil {
		return tagUnknown, "", err
	}
	if rel.asset(signatureName) == nil {
		return tagUnknown, "its release has no " + signatureName + ": it predates signed releases", nil
	}
	var updates []string
	if !previous {
		if err := r.verifyGo(ctx, tag); err != nil {
			return tagUnfinished, "not verified: " + err.Error(), nil
		}
		if updates, err = r.verifyDesktop(ctx, tag); err != nil {
			return tagUnfinished, "not verified: " + err.Error(), nil
		}
	}
	latest, err := pollRead(ctx, r, "GitHub's latest release", r.until, r.cfg.Timeout, r.latestTag)
	if err != nil {
		return tagUnknown, "", err
	}
	if latest != tag {
		return tagUnfinished, fmt.Sprintf("GitHub's latest release is %q, not %s", latest, tag), nil
	}
	if r.cfg.Deploy {
		cur, err := r.versionNow(ctx)
		if err != nil {
			return tagUnknown, "", err
		}
		if cur != tag {
			return tagUnfinished, fmt.Sprintf("hopssh.com runs %s, not %s", cur, tag), nil
		}
		// The offers name the previous release until the deploy, so they are
		// checked after it, as finishDesktop checks them. A rerun checks them
		// again: a release is not finished while one of them is wrong.
		if !previous {
			if err := r.checkOffers(ctx, tag, updates); err != nil {
				return tagUnfinished, "its desktop offers are not checked: " + err.Error(), nil
			}
		}
	}
	return tagFinished, "", nil
}

// workflowName is the file name of a workflow path.
func workflowName(path string) string { return path[strings.LastIndex(path, "/")+1:] }

// tagAt returns the newest release tag that points at sha, or "".
func (r *releaser) tagAt(ctx context.Context, sha string) (string, error) {
	out, err := git(ctx, r.cfg.Dir, "tag", "--points-at", sha)
	if err != nil {
		return "", err
	}
	tag, _ := newestTag(strings.Fields(out))
	return tag, nil
}

// newestTagHere returns the newest release tag of this checkout, which has
// origin's tags after fetch.
func (r *releaser) newestTagHere(ctx context.Context) (string, bool, error) {
	out, err := git(ctx, r.cfg.Dir, "tag", "--list")
	if err != nil {
		return "", false, err
	}
	tag, found := newestTag(strings.Fields(out))
	return tag, found, nil
}

// tag makes the next release tag at sha and pushes it. The tag must be free
// here and on origin.
func (r *releaser) tag(ctx context.Context, sha string) (string, error) {
	out, err := git(ctx, r.cfg.Dir, "tag", "--list")
	if err != nil {
		return "", err
	}
	tags := strings.Fields(out)
	next, err := NextTag(tags, r.cfg.Bump)
	if err != nil {
		return "", err
	}
	if slices.Contains(tags, next) {
		return "", fmt.Errorf("%s exists in this checkout, but not at origin/main's commit", next)
	}
	_, found, err := remoteTag(ctx, r.cfg.Dir, next)
	if err != nil {
		return "", err
	}
	if found {
		return "", fmt.Errorf("%s already exists on origin, but not at origin/main's commit", next)
	}
	prev, ok := newestTag(tags)
	if !ok {
		prev = "none"
	}
	r.logf("releasing %s at %s (previous: %s)", next, short(sha), prev)
	if _, err := git(ctx, r.cfg.Dir, "tag", next, sha); err != nil {
		return "", err
	}
	if err := push(ctx, r.cfg.Dir, next); err != nil {
		return "", fmt.Errorf("pushing %s: %w; %s", next, err, again)
	}
	r.logf("pushed %s", next)
	return next, nil
}

// onOrigin makes sure origin has tag at sha. A tag that only this checkout
// has is pushed.
func (r *releaser) onOrigin(ctx context.Context, tag, sha string) error {
	at, found, err := remoteTag(ctx, r.cfg.Dir, tag)
	if err != nil {
		return err
	}
	if found {
		if at != sha {
			return fmt.Errorf("origin has %s at %s, not at %s", tag, short(at), short(sha))
		}
		return nil
	}
	if err := push(ctx, r.cfg.Dir, tag); err != nil {
		return fmt.Errorf("pushing %s: %w; %s", tag, err, again)
	}
	r.logf("pushed %s, which only this checkout had", tag)
	return nil
}

func (r *releaser) logf(format string, args ...any) {
	fmt.Fprintf(r.cfg.Out, "%s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// logChange logs what a watched thing is doing, each time that changes.
func (r *releaser) logChange(key, state string) {
	if r.last[key] != state {
		r.last[key] = state
		r.logf("%s: %s", key, state)
	}
}

// sleep waits one poll interval, or until ctx ends.
func (r *releaser) sleep(ctx context.Context) error {
	return r.sleepEvery(ctx, r.cfg.Poll)
}

// sleepEvery waits every, or until ctx ends.
func (r *releaser) sleepEvery(ctx context.Context, every time.Duration) error {
	t := time.NewTimer(every)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
