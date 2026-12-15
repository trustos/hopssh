package release

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/selfupdate"
)

// approvedHappy is what a release that passes everywhere approves: the signing
// of each release run, once.
var approvedHappy = []string{"101/1", "102/1"}

func TestReleaseHappyPath(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	if head := mustGit(t, f.work, "rev-parse", "HEAD"); head == f.sha {
		t.Fatal("the checkout is at origin/main, so the test cannot show that the tag is not HEAD")
	}
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if got, ok := f.originTag(testTag); !ok || got != f.sha {
		t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
	}
	if got := f.ciAsked(); got != f.sha {
		t.Errorf("CI script was asked about %q, want origin/main's commit %s", got, f.sha)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v: the signing of each release run once, and nothing else", got, approvedHappy)
	}
	if n := f.reruns(); len(n) != 0 {
		t.Errorf("asked GitHub to run jobs again: %v", n)
	}
	for _, want := range []string{
		"origin/main is " + short(f.sha) + ": fourth",
		"releasing " + testTag + " at " + short(f.sha),
		"verified " + testTag + ": SHA256SUMS is signed for it, 2 files match their digests",
		"released " + testTag + " at " + short(f.sha),
	} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("output has no %q:\n%s", want, f.out)
		}
	}
}

func TestReleaseStopsOnCIThatFailed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(ciRunID, []hubFrame{
		{status: "in_progress"},
		{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("test", "failure")}},
	})
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "ci.yml did not pass (failure): test (failure)") || !strings.Contains(err.Error(), again) {
		t.Fatalf("make release: %v, want the failed job named and the way to resume", err)
	}
	if _, ok := f.originTag(testTag); ok {
		t.Errorf("origin got %s although CI failed", testTag)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v, want nothing", got)
	}
	if n := f.reruns(); len(n) != 0 {
		t.Errorf("a real failure was asked to run again: %v", n)
	}
	if got := f.ciAsked(); got != "" {
		t.Errorf("CI script ran (about %q) after CI failed", got)
	}
}

func TestReleaseRerunsJobsGitHubCancelled(t *testing.T) {
	t.Run("CI", func(t *testing.T) {
		f := newFixture(t)
		f.populate(testTag)
		f.setAttempts(ciRunID,
			[]hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{jobCancelled("test")}}},
			[]hubFrame{{status: "in_progress"}, {status: "completed", conclusion: "success", jobs: succeeded("test")}},
		)
		if err := f.run(); err != nil {
			t.Fatalf("make release: %v\n%s", err, f.out)
		}
		if n := f.reruns(); n[ciRunID] != 1 {
			t.Errorf("reruns = %v, want the CI run asked once", n)
		}
		if _, ok := f.originTag(testTag); !ok {
			t.Errorf("origin has no %s after CI passed on the rerun", testTag)
		}
		if got := f.approvals(); !slices.Equal(got, approvedHappy) {
			t.Errorf("approved %v, want %v", got, approvedHappy)
		}
	})

	t.Run("desktop, build-macos before its runner", func(t *testing.T) {
		f := newFixture(t)
		f.populate(testTag)
		f.setAttempts(deskRunID,
			[]hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{jobCancelled("build-macos"), jobSkipped("sign-desktop")}}},
			[]hubFrame{waitingForSigning(), {status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop")}},
		)
		if err := f.run(); err != nil {
			t.Fatalf("make release: %v\n%s", err, f.out)
		}
		if n := f.reruns(); n[deskRunID] != 1 {
			t.Errorf("reruns = %v, want the desktop run asked once", n)
		}
		// The first attempt never reached its signing, so the new attempt is
		// the only one approved.
		if got, want := f.approvals(), []string{"101/1", "102/2"}; !slices.Equal(got, want) {
			t.Errorf("approved %v, want %v", got, want)
		}
	})

	t.Run("desktop, sign-desktop cancelled after its approval", func(t *testing.T) {
		f := newFixture(t)
		f.populate(testTag)
		f.setAttempts(deskRunID,
			[]hubFrame{
				waitingForSigning(),
				{status: "in_progress"},
				{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("build-macos", "success"), jobCancelled("sign-desktop")}},
			},
			[]hubFrame{waitingForSigning(), {status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop")}},
		)
		err := f.run()
		if err == nil || !strings.Contains(err.Error(), "release-desktop.yml did not pass (failure): sign-desktop (cancelled)") {
			t.Fatalf("make release: %v, want the signing job named and no rerun", err)
		}
		if n := f.reruns(); len(n) != 0 {
			t.Errorf("a signing job was asked to run again: %v", n)
		}
		// Only the first attempt was approved: its approval is the one that was
		// given, and the second attempt never ran.
		if got, want := f.approvals(), []string{"101/1", "102/1"}; !slices.Equal(got, want) {
			t.Errorf("approved %v, want %v", got, want)
		}
	})
}

func TestReleaseStopsAfterThreeReruns(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	cancelled := func() []hubFrame {
		return []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{jobCancelled("test")}}}
	}
	f.setAttempts(ciRunID, cancelled(), cancelled(), cancelled(), cancelled())
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "GitHub cancelled its jobs before they started 3 times") {
		t.Fatalf("make release: %v, want the stop after three reruns", err)
	}
	if n := f.reruns()[ciRunID]; n != 3 {
		t.Errorf("reruns = %d, want 3", n)
	}
	if _, ok := f.originTag(testTag); ok {
		t.Errorf("origin got %s although CI never passed", testTag)
	}
}

func TestReleaseStopsOnAJobThatFailed(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{
		waitingForSigning(),
		{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("build", "failure"), jobSkipped("sign"), jobSkipped("release")}},
	})
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "release.yml did not pass (failure): build (failure)") {
		t.Fatalf("make release: %v, want the failed job named", err)
	}
	if n := f.reruns(); len(n) != 0 {
		t.Errorf("a failed release was asked to run again: %v", n)
	}
}

// A release run that passed without its upload job (release) uploaded no Go
// file, and no SHA256SUMS will come: the release stops at once, with the run
// named, and does not wait for the files (v0.11.39, 2026-12-15).
func TestReleaseStopsWhenItsRunUploadedNothing(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	frames := releaseFrames()
	frames[len(frames)-1].jobs = uploadSkippedJobs()
	f.setAttempts(relRunID, frames)
	f.edit(func(h *hub) {
		rel := h.releases[testTag]
		rel.remove(checksumsName)
		rel.remove(signatureName)
	})
	err := f.run()
	want := fmt.Sprintf("release.yml: run %d passed but its release job was skipped: no Go files were uploaded; see https://github.com/%s/actions/runs/%d", relRunID, testRepo, relRunID)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	if got := f.calls(); slices.Contains(got, "GET releases/tags/"+testTag) {
		t.Errorf("the release waited for %s's files after its run passed without them: %v", testTag, got)
	}
	if strings.Contains(f.out.String(), "the Go part of "+testTag+" is done") {
		t.Errorf("the Go part is reported done:\n%s", f.out)
	}
	if _, ok := f.originTag(testTag); !ok {
		t.Error("origin has no tag: the release stops after it is tagged, and the tag is the one a rerun resumes")
	}
}

func TestReleaseStopsWhenItCannotApprove(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(relRunID, []hubFrame{
		{status: "waiting", pending: []hubPending{{envID: signingID, env: signingEnv, canApprove: false}}},
		{status: "completed", conclusion: "success", jobs: succeeded("build")},
	})
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "cannot approve release-signing") {
		t.Fatalf("make release: %v, want the stop for the approval", err)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v, want nothing", got)
	}
}

func TestReleaseResumesATag(t *testing.T) {
	t.Run("already on origin", func(t *testing.T) {
		f := newFixture(t)
		f.populate(testTag)
		mustGit(t, f.work, "tag", testTag, f.sha)
		mustGit(t, f.work, "push", "-q", "origin", "refs/tags/"+testTag)
		if err := f.run(); err != nil {
			t.Fatalf("make release: %v\n%s", err, f.out)
		}
		if got := f.ciAsked(); got != f.sha {
			t.Errorf("CI script was asked about %q, want the resumed tag's commit %s", got, f.sha)
		}
		if strings.Contains(f.out.String(), "releasing "+testTag) {
			t.Errorf("made a new tag on resume:\n%s", f.out)
		}
		if !strings.Contains(f.out.String(), testTag+" already points at "+short(f.sha)) {
			t.Errorf("output does not say it resumes:\n%s", f.out)
		}
		if last := lastLine(f.out.String()); last != "the asked bump (patch) was not applied: "+testTag+" was resumed, no new tag was made" {
			t.Errorf("the final line is %q, want it to say the asked bump was not applied", last)
		}
		if got := f.approvals(); !slices.Equal(got, approvedHappy) {
			t.Errorf("approved %v, want %v", got, approvedHappy)
		}
	})

	t.Run("only in the checkout", func(t *testing.T) {
		f := newFixture(t)
		f.populate(testTag)
		mustGit(t, f.work, "tag", testTag, f.sha)
		if err := f.run(); err != nil {
			t.Fatalf("make release: %v\n%s", err, f.out)
		}
		if got, ok := f.originTag(testTag); !ok || got != f.sha {
			t.Errorf("origin has %s at %q (found: %v), want origin/main's commit %s", testTag, got, ok, f.sha)
		}
		if !strings.Contains(f.out.String(), "pushed "+testTag+", which only this checkout had") {
			t.Errorf("output does not say the tag was pushed:\n%s", f.out)
		}
		if got := f.ciAsked(); got != f.sha {
			t.Errorf("CI script was asked about %q, want %s before the tag was pushed", got, f.sha)
		}
	})
}

func TestReleaseNeverMovesATagOnOrigin(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	older := mustGit(t, f.origin, "rev-parse", "refs/tags/v0.11.35^{commit}")
	// The tag lands on origin after this checkout fetched: the CI script runs
	// after the fetch and just before the tag is made.
	f.setCIScript(fmt.Sprintf("git --git-dir '%s' update-ref refs/tags/%s %s\n", f.origin, testTag, older))
	err := f.run()
	want := testTag + " already exists on origin, but not at origin/main's commit"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	if got, _ := f.originTag(testTag); got != older {
		t.Errorf("origin's %s moved to %s", testTag, got)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v, want nothing", got)
	}
}

func TestReleaseStopsWhenCIScriptRefuses(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setCI(1)
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "scripts/ci-passed.sh refused "+short(f.sha)) || !strings.Contains(err.Error(), again) {
		t.Fatalf("make release: %v, want the refusal and the way to resume", err)
	}
	if _, ok := f.originTag(testTag); ok {
		t.Errorf("origin got %s although the CI script refused", testTag)
	}
}

func TestReleaseNamesAPlatformThatFailedInAPassingRun(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.setAttempts(deskRunID, []hubFrame{
		waitingForSigning(),
		{status: "completed", conclusion: "success", jobs: []hubJob{
			jobRan("build-macos", "success"), jobRan("sign-desktop", "success"), jobRan("build-windows", "failure"),
		}},
	})
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	want := "warning: build-windows of " + testTag + " did not pass (failure), though the run did"
	if !strings.Contains(f.out.String(), want) {
		t.Errorf("output has no %q:\n%s", want, f.out)
	}
}

// TestReleaseVerificationStops breaks one thing of a published release at a
// time. Each must stop the release with its reason, after the tag went out.
func TestReleaseVerificationStops(t *testing.T) {
	cases := []struct {
		name    string
		desktop bool // a check of the desktop updates, which runs after the deploy
		breakIt func(f *fixture, rel *hubRelease)
		want    string
	}{
		{
			name: "SHA256SUMS signed by a key this build does not trust",
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.set(signatureName, []byte(newTestKey(3).sign(rel.body(checksumsName), selfupdate.ChecksumsComment(testTag))))
			},
			want: "does not trust",
		},
		{
			name: "SHA256SUMS signed for another release",
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.set(signatureName, []byte(f.key.sign(rel.body(checksumsName), selfupdate.ChecksumsComment("v0.11.35"))))
			},
			want: "are signed as",
		},
		{
			name: "SHA256SUMS changed after it was signed",
			breakIt: func(f *fixture, rel *hubRelease) {
				changed := append(append([]byte(nil), rel.body(checksumsName)...), "0000  hop-extra\n"...)
				rel.set(checksumsName, changed)
			},
			want: "not signed with a release key",
		},
		{
			name: "the digest GitHub gives is not the hash SHA256SUMS names",
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.get("hop-agent-linux-amd64").digest = digestOf([]byte("tampered"))
			},
			want: "GitHub's digest is not the hash",
		},
		{
			name: "a hop-* file that SHA256SUMS does not name",
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.add("hop-extra-linux-amd64", []byte("extra"))
			},
			want: "is not in SHA256SUMS",
		},
		{
			name: "no install.sh",
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.remove(installScript)
			},
			want: "the release has no install.sh",
		},
		{
			name: "no SHA256SUMS",
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.remove(checksumsName)
			},
			want: "has no SHA256SUMS",
		},
		{
			name:    "a desktop update signed for another release",
			desktop: true,
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.set(macOSUpdateKey+".sig", signDesktop(f.desk, rel.body(macOSUpdateKey), macOSUpdateKey, "v0.11.35"))
			},
			want: "is of version",
		},
		{
			name:    "a desktop update changed after it was signed",
			desktop: true,
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.set(macOSUpdateKey, []byte("tampered"))
			},
			want: "does not match the file",
		},
		{
			name:    "a desktop update signed by a key this build does not trust",
			desktop: true,
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.set(macOSUpdateKey+".sig", signDesktop(newTestKey(3), rel.body(macOSUpdateKey), macOSUpdateKey, testTag))
			},
			want: "does not trust",
		},
		{
			name:    "no signed macOS update",
			desktop: true,
			breakIt: func(f *fixture, rel *hubRelease) {
				rel.remove(macOSUpdateKey)
				rel.remove(macOSUpdateKey + ".sig")
			},
			want: "has no signed macOS update",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.populate(testTag)
			f.cfg.ReleaseWait = 50 * time.Millisecond
			f.edit(func(h *hub) { c.breakIt(f, h.releases[testTag]) })
			before := f.nomadMain(t)
			err := f.run()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("make release: %v, want %q", err, c.want)
			}
			// A Go file that fails its check stops before hopssh.com is deployed to
			// it; a desktop update that fails its check is found after the deploy.
			if deployed := f.nomadMain(t) != before; deployed != c.desktop {
				t.Errorf("deployed = %v, want %v: a check of the desktop updates runs after the deploy, the Go checks before it", deployed, c.desktop)
			}
		})
	}
}

func TestReleaseLatestMustMove(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	f.edit(func(h *hub) { h.latest = "v0.11.35" })
	f.cfg.ReleaseWait = 50 * time.Millisecond
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), testTag+" is not GitHub's latest release") {
		t.Fatalf("make release: %v, want the release that is not latest", err)
	}
}

func TestRunRefusesBadConfig(t *testing.T) {
	base := Config{Dir: t.TempDir(), Repo: testRepo, Bump: "patch", Token: testToken}
	cases := map[string]func(c *Config){
		"no token": func(c *Config) { c.Token = "" },
		"bad bump": func(c *Config) { c.Bump = "tiny" },
		"bad repo": func(c *Config) { c.Repo = "hopssh" },
	}
	for name, change := range cases {
		c := base
		change(&c)
		if err := Run(context.Background(), c); err == nil {
			t.Errorf("%s: Run returned nil, want a refusal before anything is tagged", name)
		}
	}
}

// lastLine returns the last line of the progress output, without its time.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	_, msg, _ := strings.Cut(lines[len(lines)-1], " ")
	return msg
}
