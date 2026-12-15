package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/blake2b"
)

const (
	testRepo  = "trustos/hopssh"
	testToken = "test-token-never-printed"
	testTag   = "v0.11.36"

	// testKeyFile is the release key committed to origin/main, under releaseKeyDir.
	testKeyFile = "hopssh-test.pub"
)

// The runs of the fixture. Each release run waits for the signing of its
// release, approved by make release. The decoys must never be approved or
// listed as this release's.
const (
	ciRunID    = 1   // ci.yml, a push to main
	macosRunID = 2   // macos.yml, by hand: a release does not wait for it
	prRunID    = 3   // ci.yml of a pull request: newer and failed, but not CI on main
	relRunID   = 101 // release.yml, a push of the tag
	deskRunID  = 102 // release-desktop.yml, a push of the tag
	decoyRunID = 103 // release.yml of a push to main: waits for signing, and is not ours
	signingID  = 88  // the release-signing environment
	prodID     = 77  // another environment, which make release never approves
	buildRunID = 5   // build-main.yml, a push to main: the build a patch release promotes

	ciWorkflow        = ".github/workflows/ci.yml"
	macosWorkflow     = ".github/workflows/macos.yml"
	buildMainWorkflow = ".github/workflows/build-main.yml"
)

// fixture is a release to make: a bare origin with main and the old release
// tags, a checkout whose HEAD is a local commit and not origin/main, a fake
// GitHub, a CI script, and the keys the release is signed with. origin/main
// carries those keys, which is where the release reads them.
type fixture struct {
	t       *testing.T
	origin  string // the bare repository
	seed    string // the repository the commits of origin are made in
	work    string // the checkout that make release runs in
	sha     string // origin/main: the commit the release tags
	prevSha string // the commit prevTag is at on origin
	ciLog   string // the commits the CI script was asked about
	ciStub  string // the CI script
	hub     *hub
	key     testKey // signs SHA256SUMS
	desk    testKey // signs the desktop updates
	out     *bytes.Buffer
	cfg     Config

	nomadOrigin string        // the production job's repository, a bare one
	nomad       *nomadFake    // GitHub's runs of its deploy workflow
	cp          *controlPlane // hopssh.com
}

// newFixture builds the repositories and the fake GitHub. Its config makes
// the release of testTag; tests change cfg or the hub before run.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	skipOnWindows(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_AUTHOR_NAME", "Release Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "release-test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Release Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "release-test@example.invalid")

	root := t.TempDir()
	f := &fixture{
		t:      t,
		origin: filepath.Join(root, "origin.git"),
		seed:   filepath.Join(root, "seed"),
		work:   filepath.Join(root, "work"),
		ciLog:  filepath.Join(root, "ci-asked"),
		ciStub: filepath.Join(root, "ci-passed.sh"),
		key:    newTestKey(1),
		desk:   newTestKey(2),
		out:    &bytes.Buffer{},
	}

	mustGit(t, root, "init", "-q", "--bare", f.origin)
	mustGit(t, f.origin, "symbolic-ref", "HEAD", "refs/heads/main")
	mustGit(t, root, "init", "-q", f.seed)
	mustGit(t, f.seed, "symbolic-ref", "HEAD", "refs/heads/main")
	commit := func(msg string) string {
		mustGit(t, f.seed, "add", "-A")
		mustGit(t, f.seed, "commit", "-q", "--allow-empty", "-m", msg)
		return mustGit(t, f.seed, "rev-parse", "HEAD")
	}
	c1 := commit("first")
	mustGit(t, f.seed, "tag", "v0.9.10", c1)
	c2 := commit("second")
	mustGit(t, f.seed, "tag", "-a", "-m", "release 0.11.2", "v0.11.2", c2)
	mustGit(t, f.seed, "tag", "main", c2) // a tag called main, beside the branch
	c3 := commit("third")
	mustGit(t, f.seed, "tag", "-a", "-m", "release 0.11.35", prevTag, c3)
	mustGit(t, f.seed, "tag", "v0.12.0-rc1", c3) // a pre-release is not a release
	f.prevSha = c3
	writeKeys(t, f.seed, f.key, f.desk)
	f.sha = commit("fourth")
	mustGit(t, f.seed, "push", "-q", f.origin, "refs/heads/main", "--tags")

	mustGit(t, root, "clone", "-q", f.origin, f.work)
	mustGit(t, f.work, "commit", "-q", "--allow-empty", "-m", "local work, not pushed")

	f.hub = newHub(t, testToken)
	f.setCI(0)
	f.nomadOrigin = makeNomadOrigin(t, root)
	f.nomad = newNomadFake(t, testToken, f.nomadOrigin)
	f.hub.with(func() { f.hub.other = f.nomad.serve })
	f.cp = newControlPlane(t, prevTag, testTag)
	f.cfg = Config{
		Dir:          f.work,
		Repo:         testRepo,
		Bump:         "patch",
		Deploy:       true,
		Token:        testToken,
		API:          f.hub.srv.URL,
		CIScript:     f.ciStub,
		NomadRepo:    nomadRepo,
		NomadURL:     f.nomadOrigin,
		ControlPlane: f.cp.srv.URL,
		Poll:         time.Millisecond,
		VersionPoll:  time.Millisecond,
		Timeout:      time.Minute,
		RunsWait:     5 * time.Second,
		BuildWait:    5 * time.Second,
		ReleaseWait:  5 * time.Second,
		JobWait:      5 * time.Second,
		VersionWait:  5 * time.Second,
		OfferWait:    5 * time.Second,
		Out:          f.out,
	}
	return f
}

// writeKeys puts the public keys of the release into the tree of dir: the
// release keys, and the desktop key the app is built with.
func writeKeys(t *testing.T, dir string, key, desk testKey) {
	t.Helper()
	files := map[string]string{
		filepath.Join(dir, releaseKeyDir, testKeyFile): key.pubFile(),
		filepath.Join(dir, desktopKeyFile):             desk.pubFile(),
	}
	for name, body := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// moveMain puts a commit with the message on origin's main. edit changes the
// tree of the seed repository first.
func (f *fixture) moveMain(msg string, edit func(seed string)) {
	f.t.Helper()
	edit(f.seed)
	mustGit(f.t, f.seed, "add", "-A")
	mustGit(f.t, f.seed, "commit", "-q", "--allow-empty", "-m", msg)
	f.sha = mustGit(f.t, f.seed, "rev-parse", "HEAD")
	mustGit(f.t, f.seed, "push", "-q", f.origin, "refs/heads/main")
}

// setCI makes the CI script exit with code. It writes the commit it is asked
// about to ciLog.
func (f *fixture) setCI(code int) {
	f.setCIScript(fmt.Sprintf("echo \"$1\" >> '%s'\nexit %d\n", f.ciLog, code))
}

// setCIScript replaces the body of the CI script: the shell lines after the
// interpreter line.
func (f *fixture) setCIScript(body string) {
	f.t.Helper()
	if err := os.WriteFile(f.ciStub, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// populate gives the hub a release of tag that is ready to go: CI passed on
// origin/main, the two release runs wait for their signing and then pass, and
// the decoys are there.
func (f *fixture) populate(tag string) {
	f.hub.with(func() {
		h := f.hub
		h.add(ciRunID, ciWorkflow, "main", "push", "2026-12-08T10:00:00Z", f.sha,
			[]hubFrame{{status: "in_progress"}, {status: "completed", conclusion: "success", jobs: succeeded("test")}})
		h.add(macosRunID, macosWorkflow, "main", "workflow_dispatch", "2026-12-08T10:00:00Z", f.sha,
			[]hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("test")}})
		h.add(buildRunID, buildMainWorkflow, "main", "push", "2026-12-08T10:00:00Z", f.sha,
			[]hubFrame{{status: "completed", conclusion: "success", jobs: succeeded(serverManifestJob)}})
		h.add(prRunID, ciWorkflow, "main", "pull_request", "2026-12-08T11:00:00Z", f.sha,
			[]hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("test", "failure")}}})
		h.add(relRunID, releaseWorkflow, tag, "push", "2026-12-08T12:00:00Z", f.sha, releaseFrames())
		h.add(deskRunID, desktopWorkflow, tag, "push", "2026-12-08T12:00:00Z", f.sha, desktopFrames())
		h.add(decoyRunID, releaseWorkflow, "main", "push", "2026-12-08T12:00:00Z", f.sha, []hubFrame{waitingForSigning()})
		h.releases[tag] = goodRelease(tag, f.key, f.desk)
		h.latest = tag
		f.cp.offerRelease(tag, h.releases[tag])
	})
}

// prevState is how far the release before testTag got.
type prevState int

const (
	prevFinished      prevState = iota // its runs passed, and it is GitHub's latest
	prevUnfinished                     // its runs wait for their signing
	prevFailed                         // its release run failed for real
	prevUploadSkipped                  // its release run passed, but its upload job was skipped: no Go file went up
)

// populatePrev gives the hub the release before testTag, prevTag, made from
// f.prevSha: its CI passed on main, its two release runs (201, 202) are in the
// state given, and it is GitHub's latest release until a release is verified
// (autoLatest). The release under test, and what the control plane offers, are
// not touched.
func (f *fixture) populatePrev(state prevState) {
	var rel, desk []hubFrame
	switch state {
	case prevFinished:
		rel = []hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("build", "sign", "release")}}
		desk = []hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop")}}
	case prevUnfinished:
		rel, desk = releaseFrames(), desktopFrames()
	case prevFailed:
		rel = []hubFrame{{status: "completed", conclusion: "failure", jobs: []hubJob{jobRan("build", "failure")}}}
		desk = []hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop")}}
	case prevUploadSkipped:
		rel = []hubFrame{{status: "completed", conclusion: "success", jobs: uploadSkippedJobs()}}
		desk = []hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop")}}
	}
	f.hub.with(func() {
		h := f.hub
		h.add(203, ciWorkflow, "main", "push", "2026-12-07T10:00:00Z", f.prevSha,
			[]hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("test")}})
		h.add(204, macosWorkflow, "main", "workflow_dispatch", "2026-12-07T10:00:00Z", f.prevSha,
			[]hubFrame{{status: "completed", conclusion: "success", jobs: succeeded("test")}})
		h.add(201, releaseWorkflow, prevTag, "push", "2026-12-07T12:00:00Z", f.prevSha, rel)
		h.add(202, desktopWorkflow, prevTag, "push", "2026-12-07T12:00:00Z", f.prevSha, desk)
		h.releases[prevTag] = goodRelease(prevTag, f.key, f.desk)
		h.latest = prevTag
		h.autoLatest = true
	})
}

// setAttempts replaces the attempts of run id. Each attempt is a list of the
// states GitHub shows for it, one per listing.
func (f *fixture) setAttempts(id int64, attempts ...[]hubFrame) {
	f.hub.with(func() {
		r := f.hub.run(id)
		if r == nil {
			f.t.Fatalf("the hub has no run %d", id)
		}
		r.attempts = attempts
	})
}

// dropRuns removes the runs from the hub: GitHub never lists them.
func (f *fixture) dropRuns(ids ...int64) {
	f.hub.with(func() {
		kept := f.hub.runs[:0]
		for _, r := range f.hub.runs {
			if !slices.Contains(ids, r.id) {
				kept = append(kept, r)
			}
		}
		f.hub.runs = kept
	})
}

// edit changes the hub or its releases while no request is in flight.
func (f *fixture) edit(change func(h *hub)) {
	f.hub.with(func() { change(f.hub) })
}

// tagByHand makes tag at sha in the checkout and pushes it to origin, as
// someone does by hand.
func (f *fixture) tagByHand(tag, sha string) {
	f.t.Helper()
	mustGit(f.t, f.work, "tag", tag, sha)
	mustGit(f.t, f.work, "push", "-q", "origin", "refs/tags/"+tag)
}

// run makes the release with f.cfg. It fails the test if the token was printed.
func (f *fixture) run() error {
	f.t.Helper()
	err := Run(context.Background(), f.cfg)
	if strings.Contains(f.out.String(), testToken) || (err != nil && strings.Contains(err.Error(), testToken)) {
		f.t.Error("the token was printed")
	}
	return err
}

// approvals returns the attempts whose signing was approved, as "run/attempt",
// sorted. It fails the test for an approval of any other environment.
func (f *fixture) approvals() []string {
	var out []string
	f.hub.with(func() {
		for _, a := range f.hub.approvals {
			if a.env != signingEnv {
				f.t.Errorf("approved %q of run %d: only %s may be approved", a.env, a.run, signingEnv)
			}
			out = append(out, fmt.Sprintf("%d/%d", a.run, a.attempt))
		}
	})
	slices.Sort(out)
	return out
}

// reruns returns how many times each run was asked to run its failed jobs again.
func (f *fixture) reruns() map[int64]int {
	out := map[int64]int{}
	f.hub.with(func() {
		for id, n := range f.hub.reruns {
			out[id] = n
		}
	})
	return out
}

// downloads returns the release files the hub served, as "tag/name".
func (f *fixture) downloads() []string {
	var out []string
	f.hub.with(func() { out = append(out, f.hub.downloads...) })
	return out
}

// calls returns the API calls the hub got, as "METHOD path".
func (f *fixture) calls() []string {
	var out []string
	f.hub.with(func() { out = append(out, f.hub.calls...) })
	return out
}

// ciAsked returns the commit the CI script was last asked about, or "" if it
// was never asked.
func (f *fixture) ciAsked() string {
	b, err := os.ReadFile(f.ciLog)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// originTag returns the commit origin has tag at, and whether it has the tag.
func (f *fixture) originTag(tag string) (string, bool) {
	out, err := gitOut(f.origin, "rev-parse", "--verify", "--quiet", "refs/tags/"+tag+"^{commit}")
	return out, err == nil && out != ""
}

// jobRan is a job that ran and ended with conclusion.
func jobRan(name, conclusion string) hubJob {
	return hubJob{name: name, conclusion: conclusion, started: true}
}

// jobRunning is a job that is still going.
func jobRunning(name string) hubJob {
	return hubJob{name: name}
}

// jobCancelled is a job GitHub cancelled before any of its steps started, as
// when no runner comes for it.
func jobCancelled(name string) hubJob {
	return hubJob{name: name, conclusion: "cancelled"}
}

func jobSkipped(name string) hubJob {
	return hubJob{name: name, conclusion: "skipped"}
}

// succeeded is a list of jobs that all passed.
func succeeded(names ...string) []hubJob {
	var jobs []hubJob
	for _, n := range names {
		jobs = append(jobs, jobRan(n, "success"))
	}
	return jobs
}

// waitingForSigning is a run that waits for the release-signing environment.
func waitingForSigning() hubFrame {
	return hubFrame{status: "waiting", pending: []hubPending{{envID: signingID, env: signingEnv, canApprove: true}}}
}

// releaseFrames are the states of release.yml for a tag: it waits for its
// signing, runs, and passes. Another environment waits with it.
func releaseFrames() []hubFrame {
	return []hubFrame{
		{status: "waiting", pending: []hubPending{
			{envID: prodID, env: "production", canApprove: true},
			{envID: signingID, env: signingEnv, canApprove: true},
		}},
		{status: "in_progress"},
		{status: "completed", conclusion: "success", jobs: succeeded("build", "docker", "sign", "release")},
	}
}

// uploadSkippedJobs are the jobs of release.yml in a promotion that passed
// without its upload: as on v0.11.39, the builds and the upload (release) are
// skipped, and sign and the gate passed.
func uploadSkippedJobs() []hubJob {
	return append(succeeded("locate", "gate", "sign", "docker"), jobSkipped("frontend"), jobSkipped("build"), jobSkipped("release"))
}

// desktopFrames are the states of release-desktop.yml for a tag: it waits for
// its signing, runs, and passes.
func desktopFrames() []hubFrame {
	return []hubFrame{
		waitingForSigning(),
		{status: "in_progress"},
		{status: "completed", conclusion: "success", jobs: succeeded("build-macos", "sign-desktop", "build-linux")},
	}
}

// testKey is a minisign key for the tests: the signatures and the .pub text
// are made the way minisign makes them.
type testKey struct {
	id   [8]byte
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
}

func newTestKey(seed byte) testKey {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	k := testKey{priv: priv, pub: priv.Public().(ed25519.PublicKey)}
	copy(k.id[:], bytes.Repeat([]byte{seed}, len(k.id)))
	return k
}

// pubFile is the text of the minisign .pub file of k.
func (k testKey) pubFile() string {
	raw := append([]byte("Ed"), k.id[:]...)
	raw = append(raw, k.pub...)
	return "untrusted comment: minisign public key TEST\n" + base64.StdEncoding.EncodeToString(raw) + "\n"
}

// sign returns the minisign signature of data with the trusted comment, as
// the .minisig file holds it: the hash of data is signed (the BLAKE2b kind),
// and the comment is signed too.
func (k testKey) sign(data []byte, comment string) string {
	hash := blake2b.Sum512(data)
	sig := ed25519.Sign(k.priv, hash[:])
	sigLine := append([]byte("ED"), k.id[:]...)
	sigLine = append(sigLine, sig...)
	global := ed25519.Sign(k.priv, append(append([]byte(nil), sig...), comment...))
	return "untrusted comment: signature from minisign secret key\n" +
		base64.StdEncoding.EncodeToString(sigLine) + "\n" +
		"trusted comment: " + comment + "\n" +
		base64.StdEncoding.EncodeToString(global) + "\n"
}

// gitOut runs git in dir and returns its output, trimmed.
func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// mustGit is gitOut for setting up a fixture.
func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitOut(dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// skipOnWindows skips a test that starts shell scripts (the CI script, a git
// stand-in). make release runs from the owner's Mac or a Linux machine, and
// Windows cannot start a shell script.
func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("make release starts shell scripts: not on Windows")
	}
}
