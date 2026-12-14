package release

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/selfupdate"
)

// deployQueries are the desktop offers the deploy checks, by platform.
var deployQueries = map[string]string{
	"macOS": updaterQueries["hopssh-macos-aarch64.app.tar.gz"],
	"Linux": updaterQueries["hopssh-linux-x86_64.deb"],
}

func TestDeployHappyPath(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	before := f.nomadMain(t)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	after := f.nomadMain(t)
	if after == before {
		t.Fatal("the production job was not pushed")
	}
	if got := mustGit(t, f.nomadOrigin, "log", "-1", "--format=%s", "main"); got != "hopssh: deploy "+testTag {
		t.Errorf("the commit says %q", got)
	}
	if got := mustGit(t, f.nomadOrigin, "rev-parse", "main^"); got != before {
		t.Errorf("the commit sits on %s, want the job as it was, %s", got, before)
	}
	if got := mustGit(t, f.nomadOrigin, "show", "--numstat", "--format=", "main"); got != "1\t1\t"+nomadJob {
		t.Errorf("the commit changes %q, want exactly one line of the job", got)
	}
	if want := `image = "ghcr.io/trustos/hopssh:` + testTag + `"`; !strings.Contains(f.nomadJobOnMain(t), want) {
		t.Errorf("main's job does not name %s:\n%s", testTag, f.nomadJobOnMain(t))
	}
	if got := f.nomad.callsMade(); len(got) == 0 {
		t.Error("the deploy workflow was not waited for")
	}
	if got := f.cp.polled(); got < 2 {
		t.Errorf("GET /version was asked %d time(s): the rollout was not waited for", got)
	}
	asked := f.cp.askedQueries()
	for _, name := range []string{"macOS", "Linux"} {
		if !slices.Contains(asked, deployQueries[name]) {
			t.Errorf("the %s desktop offer was not checked; asked: %v", name, asked)
		}
	}
	for _, want := range []string{
		"hopssh.com runs " + testTag,
		"desktop apps are offered " + testTag + " for: hopssh-linux-x86_64.deb, hopssh-macos-aarch64.app.tar.gz",
		"Devices do not update themselves: run sudo hop-agent update on each machine; desktop apps offer the update.",
	} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("output has no %q:\n%s", want, f.out)
		}
	}
}

func TestDeployAlreadyRunningTheTag(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cp.setCurrent(testTag)
	before := f.nomadMain(t)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.nomadMain(t); got != before {
		t.Errorf("main moved to %s although hopssh.com already runs %s", got, testTag)
	}
	if got := f.nomad.callsMade(); len(got) != 0 {
		t.Errorf("GitHub was asked about the deploy: %v", got)
	}
	if !strings.Contains(f.out.String(), "hopssh.com already runs "+testTag) {
		t.Errorf("output does not say so:\n%s", f.out)
	}
	if len(f.cp.askedQueries()) == 0 {
		t.Error("the desktop offers were not checked")
	}
}

func TestDeployStopsBeforeReplacingWhatHopsshRuns(t *testing.T) {
	cases := []struct{ name, running, want string }{
		{"a newer release", "v0.11.37", "hopssh.com runs v0.11.37, newer than " + testTag + ": nothing is deployed"},
		{"a development build", "dev", `hopssh.com runs "dev", which is not a release: nothing is deployed`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.populate(testTag)
			f.cp.setCurrent(c.running)
			before := f.nomadMain(t)
			err := f.run()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("make release: %v, want %q", err, c.want)
			}
			if got := f.nomadMain(t); got != before {
				t.Errorf("main moved to %s", got)
			}
			if got := f.nomad.callsMade(); len(got) != 0 {
				t.Errorf("GitHub was asked about the deploy: %v", got)
			}
		})
	}
}

func TestDeployStopsBeforeCloningWhenTheImageWasNotPushed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{
		waitingForSigning(),
		{status: "completed", conclusion: "success", jobs: []hubJob{
			jobRan("build", "success"), jobRan("docker", "failure"), jobRan("sign", "success"), jobRan("release", "success"),
		}},
	})
	// A clone from here would fail, so the error below shows the check came first.
	f.cfg.NomadURL = filepath.Join(t.TempDir(), "no-such-repo.git")
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "the image of "+testTag+" was not pushed") {
		t.Fatalf("make release: %v, want the image that was not pushed", err)
	}
	if n := f.cp.polled(); n != 0 {
		t.Errorf("GET /version was asked %d time(s) before the image was checked", n)
	}
}

func TestDeployStopsOnAnImageLineThatIsNotOne(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"none", strings.ReplaceAll(jobOf(prevTag), "image = ", "# image = "), "has 0 lines"},
		{"two", jobOf(prevTag) + jobOf(prevTag), "has 2 lines"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.populate(testTag)
			before := f.pushNomad(t, c.body, "edit the job by hand")
			err := f.run()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("make release: %v, want %q", err, c.want)
			}
			if got := f.nomadMain(t); got != before {
				t.Errorf("main moved to %s: a job with %s was pushed over", got, c.want)
			}
		})
	}
}

func TestDeployStopsWhenTheDeployWorkflowFails(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.nomad.with(func() {
		f.nomad.frames = []hubFrame{
			{status: "in_progress"},
			{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("deploy", "failure")}},
		}
	})
	err := f.run()
	url := fmt.Sprintf("https://github.com/%s/actions/runs/%d", nomadRepo, nomadRunID)
	if err == nil || !strings.Contains(err.Error(), "hopssh.yml did not pass (failure)") || !strings.Contains(err.Error(), url) {
		t.Fatalf("make release: %v, want the failed run and its URL", err)
	}
	if n := f.cp.polled(); n != 1 {
		t.Errorf("GET /version was asked %d time(s): nothing may wait for a failed deploy", n)
	}
}

func TestDeployStopsWhenTheVersionNeverFlips(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cp.setCurrent(prevTag)
	f.cfg.VersionWait = 200 * time.Millisecond
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "hopssh.com still runs "+prevTag+", not "+testTag) {
		t.Fatalf("make release: %v, want the version that did not flip", err)
	}
}

func TestDeployWaitsOutAFailedLook(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	// The control plane fails one look while its container is swapped.
	f.cp.setCurrent(prevTag, "", testTag)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := f.cp.polled(); n != 3 {
		t.Errorf("GET /version was asked %d times, want 3", n)
	}
}

func TestDeployStopsOnADesktopOfferThatIsNotTheRelease(t *testing.T) {
	const macOS = "hopssh-macos-aarch64.app.tar.gz"
	cases := []struct {
		name    string
		version string
		sig     string // "" is the signature of the release
		want    string
	}{
		{"wrong signature", testTag, "not the signature of the release", "offers " + macOS + " with a signature that is not the release's"},
		// Another version is tried again until OfferWait, then named: see TestDeployWaitsForAnOfferThatStillNamesThePreviousRelease.
		{"wrong version", "v0.11.35", "", "offers " + macOS + " version \"v0.11.35\", not " + testTag},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.populate(testTag)
			f.cfg.OfferWait = 100 * time.Millisecond
			sig := c.sig
			if sig == "" {
				sig = f.releaseSignature(t, macOS)
			}
			f.cp.setOffer(deployQueries["macOS"], cpOffer{version: c.version, signature: sig})
			err := f.run()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("make release: %v, want %q", err, c.want)
			}
			if strings.Contains(f.out.String(), "released ") {
				t.Errorf("the release was reported as done:\n%s", f.out)
			}
		})
	}
}

func TestDeployIsSkippedWithoutDeploy(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cfg.Deploy = false
	// Nothing listens here: any call of the deploy would fail.
	f.cfg.ControlPlane = "http://127.0.0.1:1"
	f.cfg.NomadURL = filepath.Join(t.TempDir(), "no-such-repo.git")
	before := f.nomadMain(t)
	if err := f.run(); err != nil {
		t.Fatalf("make release -deploy=no: %v\n%s", err, f.out)
	}
	if got := f.nomadMain(t); got != before {
		t.Errorf("main moved to %s", got)
	}
	if got := f.nomad.callsMade(); len(got) != 0 {
		t.Errorf("GitHub was asked about the deploy: %v", got)
	}
	if !strings.Contains(f.out.String(), "released "+testTag) || strings.Contains(f.out.String(), "hopssh.com") {
		t.Errorf("output:\n%s", f.out)
	}
}

func TestDeployRebasesARefusedPush(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.refuseFirstPush(t)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := mustGit(t, f.nomadOrigin, "log", "--format=%s", "-2", "main"); got != "hopssh: deploy "+testTag+"\nsomeone else" {
		t.Errorf("main's last commits are %q, want the deploy on top of the commit that moved main", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.nomadOrigin), "refused-once")); err != nil {
		t.Errorf("the first push was not refused: %v", err)
	}
}

// An edit that an earlier make release pushed, and the deploy did not finish,
// is waited for. Nothing is committed again.
func TestDeployResumesAnEditThatWasPushed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	pushed := f.pushNomad(t, jobOf(testTag), "hopssh: deploy "+testTag)
	f.cp.setCurrent(prevTag, testTag)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.nomadMain(t); got != pushed {
		t.Errorf("main moved to %s, want the pushed edit %s", got, pushed)
	}
	if !strings.Contains(f.out.String(), nomadJob+" already names "+testTag) {
		t.Errorf("output does not say the edit was pushed before:\n%s", f.out)
	}
	if got := f.nomad.callsMade(); len(got) == 0 {
		t.Error("the deploy workflow of the pushed edit was not waited for")
	}
}

// A release that resumes with the production job already naming the tag waits
// for the deploy of the commit that named it. A commit on the job's main after
// that one, which does not touch the job, is not what hopssh.com was given, so
// its deploy is not the one waited for, and nothing is committed.
func TestDeployResumeWaitsForTheCommitThatNamedTheTag(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	named := f.pushNomad(t, jobOf(testTag), "hopssh: deploy "+testTag)
	unrelated := f.pushNomadFile(t, "NOTES.md", "an unrelated change\n", "notes, not the job")
	if unrelated == named {
		t.Fatal("the unrelated commit is the one that named the tag")
	}
	f.tagByHand(testTag, f.sha)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got := f.nomadMain(t); got != unrelated {
		t.Errorf("main moved to %s: the job already names %s, so nothing is committed", got, testTag)
	}
	heads := f.nomad.queriedHeads()
	if !slices.Contains(heads, named) {
		t.Errorf("the deploy of %s, the commit that named %s, was not waited for; asked about %v", named, testTag, heads)
	}
	if slices.Contains(heads, unrelated) {
		t.Errorf("waited for the deploy of %s, the commit after the one that named %s", unrelated, testTag)
	}
}

func TestDeployStopsWhenTheWorkflowRunNeverAppears(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.nomad.with(func() { f.nomad.absent = true })
	f.cfg.RunsWait = 50 * time.Millisecond
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "no run of "+nomadWorkflow+" for ") || !strings.Contains(err.Error(), "appeared within") {
		t.Fatalf("make release: %v, want the run that never appeared", err)
	}
}

// A control plane that never answers /version ends the step at its own
// deadline, not after the client's timeout.
func TestDeployStopsWhenTheControlPlaneHangs(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cp.setHang(true)
	f.cfg.VersionWait = time.Second
	start := time.Now()
	err := f.run()
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "hopssh.com /version did not answer within 1s") {
		t.Fatalf("make release: %v, want the step that did not answer within its deadline", err)
	}
	if elapsed > 10*time.Second {
		t.Errorf("the step ended after %s, want about its 1s deadline", elapsed)
	}
}

// An offer that answers 204 or 5xx is tried again: the release goes on.
func TestDeployRetriesAnOfferThatAnswers204Or5xx(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cp.setFirst(deployQueries["macOS"], 204, 502)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := f.cp.offersCalled(deployQueries["macOS"]); n != 3 {
		t.Errorf("the macOS offer was asked %d time(s), want 3: 204, 502, then the offer", n)
	}
}

// /version is looked at every VersionPoll, not at every Poll: GitHub's looks are
// 5 s apart, hopssh.com's 3 s. Here each is 100 ms, so two looks that wait take
// at least 200 ms and the count of the looks shows the interval.
func TestVersionIsLookedAtEveryVersionPoll(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cfg.VersionPoll = 100 * time.Millisecond
	f.cp.setCurrent(prevTag, prevTag, prevTag, testTag)
	start := time.Now()
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if elapsed := time.Since(start); elapsed < 2*f.cfg.VersionPoll {
		t.Errorf("the deploy ended after %s: /version was not waited for at its interval of %s", elapsed, f.cfg.VersionPoll)
	}
	if n := f.cp.polled(); n != 4 {
		t.Errorf("GET /version was asked %d times, want 4", n)
	}
}

// hopssh.com keeps its list of releases for up to 60 s. Until it is read again,
// an offer names the previous release's update, though this release's desktop
// files are up: that answer is asked again, and is not taken for the release.
func TestDeployWaitsForAnOfferThatStillNamesThePreviousRelease(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	previous := cpOffer{version: prevTag, signature: "the signature of the previous release"}
	f.cp.setStale(deployQueries["macOS"], previous, previous)
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if n := f.cp.offersCalled(deployQueries["macOS"]); n != 3 {
		t.Errorf("the macOS offer was asked %d time(s), want 3: the previous release twice, then this one", n)
	}
	if !strings.Contains(f.out.String(), "released "+testTag) {
		t.Errorf("the release was not reported as done:\n%s", f.out)
	}
}

// An offer that keeps answering 204 fails once its own OfferWait has passed.
func TestDeployStopsWhenAnOfferNeverComes(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.cp.setStuck(deployQueries["macOS"], 204)
	f.cfg.OfferWait = 100 * time.Millisecond
	err := f.run()
	want := "/desktop/update for hopssh-macos-aarch64.app.tar.gz did not answer within 100ms"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	if strings.Contains(f.out.String(), "released "+testTag) {
		t.Errorf("the release was reported as done:\n%s", f.out)
	}
}

// The desktop offers the deploy asks for are the table the release signs with:
// updaterQueries is read from selfupdate.DesktopUpdateFiles, not kept apart.
func TestUpdaterQueriesFollowDesktopUpdateFiles(t *testing.T) {
	if len(updaterQueries) != len(selfupdate.DesktopUpdateFiles) {
		t.Fatalf("%d queries for %d desktop update files", len(updaterQueries), len(selfupdate.DesktopUpdateFiles))
	}
	for key, file := range selfupdate.DesktopUpdateFiles {
		target, rest, _ := strings.Cut(key, "-")
		arch, bundle, _ := strings.Cut(rest, "-")
		want := "target=" + target + "&arch=" + arch + "&bundle=" + bundle
		if got := updaterQueries[file]; got != want {
			t.Errorf("query for %s = %q, want %q", file, got, want)
		}
	}
}
