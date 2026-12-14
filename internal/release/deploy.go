package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/trustos/hopssh/internal/selfupdate"
)

const (
	nomadJob      = "jobs/hopssh.nomad.hcl"        // the production job, in NomadRepo
	nomadWorkflow = ".github/workflows/hopssh.yml" // deploys the job when it is pushed to main
	dockerJob     = "docker"                       // the job of releaseWorkflow that pushes the image
	maxPushes     = 3                              // pushes of the job, each rebased on main after a refusal
	// oldVersion is older than any release: /desktop/update offers an update
	// to an app that runs it.
	oldVersion = "0.0.1"
)

// imageLine is a line of the production job that names the hopssh image.
// Group 1 is what comes before the tag, group 2 is the tag.
var imageLine = regexp.MustCompile(`(?m)^([ \t]*image[ \t]*=[ \t]*)"ghcr\.io/trustos/hopssh:([^"\n]*)"`)

// updaterQueries is the query /desktop/update takes for each file the desktop
// updater installs: selfupdate.DesktopUpdateFiles turned round, so the control
// plane and this command read one table.
var updaterQueries = func() map[string]string {
	queries := map[string]string{}
	for key, file := range selfupdate.DesktopUpdateFiles {
		target, rest, _ := strings.Cut(key, "-")
		arch, bundle, _ := strings.Cut(rest, "-")
		queries[file] = "target=" + target + "&arch=" + arch + "&bundle=" + bundle
	}
	return queries
}()

// updateOffer is what /desktop/update answers for one query.
type updateOffer struct {
	Version   string `json:"version"`
	Signature string `json:"signature"`
}

// deploy makes hopssh.com run tag. Each step looks first and does nothing that
// is done already, so making the release again after a stop finishes the deploy:
// the image of tag was pushed, the production job names it, its deploy workflow
// passed, and /version says so. The desktop offers are checked by finishDesktop,
// after the desktop run: until then hopssh.com offers the previous release's.
func (r *releaser) deploy(ctx context.Context, tag, sha string) error {
	if err := r.imagePushed(ctx, tag, sha); err != nil {
		return err
	}
	cur, err := r.versionNow(ctx)
	if err != nil {
		return err
	}
	if cur == tag {
		r.logf("hopssh.com already runs %s", tag)
	} else if err := r.rollOut(ctx, tag, cur); err != nil {
		return err
	}
	return r.waitVersion(ctx, tag)
}

// imagePushed checks that the Release run of tag pushed the image: its docker
// job passed in the latest attempt.
func (r *releaser) imagePushed(ctx context.Context, tag, sha string) error {
	runs, err := pollRead(ctx, r, "the release runs of "+short(sha), r.until, r.cfg.Timeout,
		func(c context.Context) ([]ghRun, error) { return r.releaseRuns(c, sha) })
	if err != nil {
		return err
	}
	run := findRun(runs, releaseWorkflow, tag)
	if run == nil {
		return fmt.Errorf("the image of %s was not pushed: no run of %s for it", tag, releaseWorkflow)
	}
	jobs, err := r.jobsOf(ctx, run.ID)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.Name == dockerJob && j.Conclusion == "success" {
			return nil
		}
	}
	return fmt.Errorf("the image of %s was not pushed: no %s job of %s passed; see %s", tag, dockerJob, releaseWorkflow, run.HTMLURL)
}

// controlPlaneVersion returns the release hopssh.com runs: "current" of GET /version.
func (r *releaser) controlPlaneVersion(ctx context.Context) (string, error) {
	var out struct {
		Current string `json:"current"`
	}
	if err := getJSON(ctx, r.cfg.ControlPlane+"/version", &out); err != nil {
		return "", err
	}
	return out.Current, nil
}

// versionNow returns the release hopssh.com runs, read until the control plane
// answers, within VersionWait; its looks are VersionPoll apart.
func (r *releaser) versionNow(ctx context.Context) (string, error) {
	return pollReadEvery(ctx, r, r.cfg.VersionPoll, "hopssh.com /version", time.Now().Add(r.cfg.VersionWait), r.cfg.VersionWait, r.controlPlaneVersion)
}

// rollOut names tag in the production job, pushes it and waits for the deploy
// workflow to pass. It changes nothing when hopssh.com runs a newer release, or
// something that is not a release.
func (r *releaser) rollOut(ctx context.Context, tag, cur string) error {
	running, ok := parseTag(cur)
	if !ok {
		return fmt.Errorf("hopssh.com runs %q, which is not a release: nothing is deployed", cur)
	}
	if want, _ := parseTag(tag); want.less(running) {
		return fmt.Errorf("hopssh.com runs %s, newer than %s: nothing is deployed", cur, tag)
	}
	dir, err := os.MkdirTemp("", "hopssh-deploy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	clone := filepath.Join(dir, "nomad")
	if _, err := nomadGit(ctx, dir, r.cfg.NomadURL, "clone", "--quiet", r.cfg.NomadURL, clone); err != nil {
		return fmt.Errorf("cloning %s: %w", r.cfg.NomadRepo, err)
	}
	sha, err := r.editJob(ctx, clone, tag)
	if err != nil {
		return err
	}
	return r.waitDeploy(ctx, tag, sha)
}

// editJob makes the production job of clone name tag, and commits and pushes
// it. A job that already names tag was pushed by an earlier make release:
// nothing is committed then. It returns the commit that names tag.
func (r *releaser) editJob(ctx context.Context, clone, tag string) (string, error) {
	file := filepath.Join(clone, nomadJob)
	body, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	lines := imageLine.FindAllSubmatch(body, -1)
	if len(lines) != 1 {
		return "", fmt.Errorf("%s has %d lines that name the hopssh image, want one: nothing is deployed; %s", nomadJob, len(lines), again)
	}
	if string(lines[0][2]) == tag {
		r.logf("%s already names %s: an earlier run pushed it, so nothing is committed", nomadJob, tag)
		return git(ctx, clone, "log", "-1", "--format=%H", "--", nomadJob)
	}
	r.logf("%s names %s: changing it to %s", nomadJob, lines[0][2], tag)
	edited := imageLine.ReplaceAll(body, []byte("${1}\"ghcr.io/trustos/hopssh:"+tag+"\""))
	if err := os.WriteFile(file, edited, 0o644); err != nil {
		return "", err
	}
	if _, err := git(ctx, clone, "add", nomadJob); err != nil {
		return "", err
	}
	if _, err := git(ctx, clone, "commit", "--quiet", "-m", "hopssh: deploy "+tag); err != nil {
		return "", err
	}
	if err := r.pushJob(ctx, clone); err != nil {
		return "", fmt.Errorf("pushing the deploy of %s: %w; %s", tag, err, again)
	}
	return git(ctx, clone, "rev-parse", "HEAD")
}

// pushJob pushes the commit of clone to main. When main moved on since the
// clone, the push is refused: the commit is then rebased on main and pushed
// again, maxPushes times in all.
func (r *releaser) pushJob(ctx context.Context, clone string) error {
	for n := 1; ; n++ {
		_, err := nomadGit(ctx, clone, r.cfg.NomadURL, "push", "--quiet", "origin", "HEAD:refs/heads/main")
		if err == nil {
			return nil
		}
		if n == maxPushes {
			return err
		}
		r.logf("the push to %s was refused: rebasing on its main (attempt %d of %d)", r.cfg.NomadRepo, n, maxPushes)
		if _, err := nomadGit(ctx, clone, r.cfg.NomadURL, "fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
			return err
		}
		if _, err := nomadGit(ctx, clone, r.cfg.NomadURL, "rebase", "--quiet", "refs/remotes/origin/main"); err != nil {
			_, _ = nomadGit(ctx, clone, r.cfg.NomadURL, "rebase", "--abort")
			return err
		}
	}
}

// waitDeploy waits until the deploy workflow passed on commit sha of the
// production job's repository. A look that fails is tried again: until the run
// has appeared, within RunsWait, and after that until JobWait has passed.
func (r *releaser) waitDeploy(ctx context.Context, tag, sha string) error {
	appearBy := time.Now().Add(r.cfg.RunsWait)
	finishBy := time.Now().Add(r.cfg.JobWait)
	seen := false
	for {
		runs, err := r.deployRuns(ctx, sha)
		if err != nil {
			deadline, wait := appearBy, r.cfg.RunsWait
			if seen {
				deadline, wait = finishBy, r.cfg.JobWait
			}
			if err := r.failedLook(ctx, "the runs of "+nomadWorkflow+" in "+r.cfg.NomadRepo, err, deadline, wait); err != nil {
				return err
			}
		} else if run := findRun(runs, nomadWorkflow, "main"); run == nil {
			if time.Now().After(appearBy) {
				return fmt.Errorf("no run of %s for %s appeared within %s: see https://github.com/%s/actions; %s",
					nomadWorkflow, short(sha), r.cfg.RunsWait, r.cfg.NomadRepo, again)
			}
		} else {
			seen = true
			r.logChange("hopssh.yml", fmt.Sprintf("run %d: %s", run.ID, stateOf(*run)))
			if run.Status == "completed" {
				if run.Conclusion == "success" {
					return nil
				}
				return fmt.Errorf("%s did not pass (%s): see %s; fix it, then make release again", nomadWorkflow, run.Conclusion, run.HTMLURL)
			}
			if time.Now().After(finishBy) {
				return fmt.Errorf("%s has not finished within %s: see %s", nomadWorkflow, r.cfg.JobWait, run.HTMLURL)
			}
		}
		if err := r.sleep(ctx); err != nil {
			return fmt.Errorf("waiting for %s of %s: %w", nomadWorkflow, short(sha), err)
		}
	}
}

// deployRuns lists the runs of the production job's repository for a push of sha.
func (r *releaser) deployRuns(ctx context.Context, sha string) ([]ghRun, error) {
	var out struct {
		WorkflowRuns []ghRun `json:"workflow_runs"`
	}
	if err := r.nomad.get(ctx, "actions/runs?head_sha="+sha+"&event=push&per_page=100", &out); err != nil {
		return nil, err
	}
	return out.WorkflowRuns, nil
}

// waitVersion waits until hopssh.com runs tag, looking every VersionPoll. The
// control plane may fail a look while its container is swapped: a look that
// fails is tried again until VersionWait has passed. Once it has answered, a
// look that fails ends the wait the same way the next look would: the wait names
// what it last answered.
func (r *releaser) waitVersion(ctx context.Context, tag string) error {
	passBy := time.Now().Add(r.cfg.VersionWait)
	answer := "" // what the control plane last answered, "" when it has not
	for {
		lctx, cancel := context.WithDeadline(ctx, passBy)
		cur, err := r.controlPlaneVersion(lctx)
		cancel()
		switch {
		case err == nil:
			r.logChange("hopssh.com", "runs "+cur)
			if cur == tag {
				return nil
			}
			answer = "runs " + cur
		case answer == "":
			if err := r.failedLook(ctx, "hopssh.com /version", err, passBy, r.cfg.VersionWait); err != nil {
				return err
			}
		case ctx.Err() != nil || !transient(err):
			return err
		}
		if time.Now().After(passBy) {
			if answer == "" {
				return fmt.Errorf("hopssh.com /version did not answer within %s; %s", r.cfg.VersionWait, again)
			}
			return fmt.Errorf("hopssh.com still %s, not %s, after %s", answer, tag, r.cfg.VersionWait)
		}
		if err := r.sleepEvery(ctx, r.cfg.VersionPoll); err != nil {
			return err
		}
	}
}

// staleOffer is an answer of /desktop/update that names another version than
// the release's. hopssh.com keeps its list of releases for up to 60 s
// (versionCacheTTL), and until it is read again, an offer names the newest
// release that has the file: the previous release's, while this one's desktop
// files are not in its list. So it is tried again, as a transient answer, until
// OfferWait has passed.
type staleOffer struct {
	file, version, tag string
}

func (e *staleOffer) Error() string {
	return fmt.Sprintf("/desktop/update offers %s version %q, not %s", e.file, e.version, e.tag)
}

// checkOffers checks what /desktop/update offers for each desktop update of tag:
// the version of tag, and the signature of the release's own file. The control
// plane names the version as the release does, with its "v"; the "v" is not
// compared, so that either form is taken for the tag. An offer of another
// version is a staleOffer, and a look that fails, or answers 204 or 5xx, is
// tried again the same way, until OfferWait has passed: each read of the release
// and of each offer has its own OfferWait.
func (r *releaser) checkOffers(ctx context.Context, tag string, files []string) error {
	rel, err := pollRead(ctx, r, "the release "+tag, time.Now().Add(r.cfg.OfferWait), r.cfg.OfferWait, func(c context.Context) (ghRelease, error) {
		var rel ghRelease
		err := r.api.get(c, "releases/tags/"+tag, &rel)
		return rel, err
	})
	if err != nil {
		return err
	}
	for _, file := range files {
		query, ok := updaterQueries[file]
		if !ok {
			return fmt.Errorf("%s is signed, but no desktop app asks for it", file)
		}
		sig := rel.asset(file + ".sig")
		if sig == nil {
			return fmt.Errorf("%s has no signature in the release", file)
		}
		want, err := download(ctx, *sig)
		if err != nil {
			return err
		}
		var last error // the last answer that was not an offer of the release
		offer, err := pollRead(ctx, r, "/desktop/update for "+file, time.Now().Add(r.cfg.OfferWait), r.cfg.OfferWait, func(c context.Context) (updateOffer, error) {
			var o updateOffer
			err := getJSON(c, r.cfg.ControlPlane+"/desktop/update?"+query+"&current="+oldVersion, &o)
			var ne *netError
			switch {
			case err == nil && strings.TrimPrefix(o.Version, "v") != strings.TrimPrefix(tag, "v"):
				last = &staleOffer{file: file, version: o.Version, tag: tag}
				return o, last
			case errors.As(err, &ne) && last != nil:
				// This look got no answer, after one that named another release:
				// that answer is what the wait ends on, not the timeout of this look.
				return o, last
			case err != nil && !errors.As(err, &ne):
				last = err
			}
			return o, err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if offer.Signature != strings.TrimSpace(string(want)) {
			return fmt.Errorf("/desktop/update offers %s with a signature that is not the release's", file)
		}
	}
	return nil
}

// nomadGit runs git in dir for the production job's repository. For an https
// URL it uses the login of gh, whatever the user's git config says.
func nomadGit(ctx context.Context, dir, remote string, args ...string) (string, error) {
	if strings.HasPrefix(remote, "https://") {
		args = append([]string{"-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential"}, args...)
	}
	return git(ctx, dir, args...)
}

// getJSON decodes the answer to GET url into out. It sends no token: the
// control plane is not GitHub.
func getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return &netError{http.MethodGet, url, err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return &statusError{http.MethodGet, url, resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
