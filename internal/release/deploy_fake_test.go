package release

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	nomadRepo  = "trustos/oci_nomad_cluster" // the production job's repository
	nomadRunID = 500                         // its deploy workflow, for the commit of a push
	prevTag    = "v0.11.35"                  // the release before testTag: the job names it at first
)

// jobOf is the production job with its image line naming tag.
func jobOf(tag string) string {
	return "job \"hopssh\" {\n" +
		"  group \"hopssh\" {\n" +
		"    task \"hopssh\" {\n" +
		"      config {\n" +
		"        image = \"ghcr.io/trustos/hopssh:" + tag + "\"\n" +
		"      }\n" +
		"    }\n" +
		"  }\n" +
		"}\n"
}

// makeNomadOrigin makes the production job's repository: a bare repository
// whose main has the job, naming the release before the one under test.
func makeNomadOrigin(t *testing.T, root string) string {
	t.Helper()
	origin := filepath.Join(root, "nomad.git")
	mustGit(t, root, "init", "-q", "--bare", origin)
	mustGit(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	seed := filepath.Join(root, "nomad-seed")
	mustGit(t, root, "init", "-q", seed)
	mustGit(t, seed, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := os.MkdirAll(filepath.Join(seed, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, nomadJob), []byte(jobOf(prevTag)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, seed, "add", nomadJob)
	mustGit(t, seed, "commit", "-q", "-m", "hopssh: deploy "+prevTag)
	mustGit(t, seed, "push", "-q", origin, "refs/heads/main")
	return origin
}

// nomadFake is GitHub's runs of the deploy workflow in the production job's
// repository. A commit on the job's main has a run, which moves through its
// frames as the hub's runs do: each listing moves it on.
type nomadFake struct {
	t      *testing.T
	token  string
	origin string // the bare repository: its main's commits have runs
	mu     sync.Mutex
	frames []hubFrame
	pos    int
	absent bool // no run is ever listed
	calls  []string
	heads  []string // the head_sha of each listing of push runs, in order
}

func newNomadFake(t *testing.T, token, origin string) *nomadFake {
	return &nomadFake{t: t, token: token, origin: origin, frames: []hubFrame{
		{status: "in_progress"},
		{status: "completed", conclusion: "success", jobs: succeeded("deploy")},
	}}
}

// with runs f holding the fake's lock.
func (n *nomadFake) with(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

// serve answers the calls of the production job's repository.
func (n *nomadFake) serve(w http.ResponseWriter, req *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := strings.CutPrefix(req.URL.Path, "/repos/"+nomadRepo+"/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	if req.Header.Get("Authorization") != "Bearer "+n.token {
		http.Error(w, "bad credentials", http.StatusUnauthorized)
		return
	}
	n.calls = append(n.calls, req.Method+" "+p)
	q := req.URL.Query()
	if req.Method != "GET" || p != "actions/runs" {
		n.t.Errorf("unexpected call %s %s", req.Method, p)
		http.NotFound(w, req)
		return
	}
	views := []hubView{}
	sha := q.Get("head_sha")
	n.heads = append(n.heads, sha)
	if !n.absent && q.Get("event") == "push" && n.onMain(sha) {
		f := n.frames[n.pos]
		views = append(views, hubView{
			ID: nomadRunID, RunAttempt: 1, Status: f.status, Conclusion: f.conclusion,
			Event: "push", HeadBranch: "main", HeadSHA: sha, Path: nomadWorkflow,
			CreatedAt: "2026-12-08T13:00:00Z",
			HTMLURL:   fmt.Sprintf("https://github.com/%s/actions/runs/%d", nomadRepo, nomadRunID),
		})
		if n.pos+1 < len(n.frames) {
			n.pos++
		}
	}
	writeJSON(w, map[string]any{"workflow_runs": views})
}

// queriedHeads returns the head commits GitHub was asked for the deploy runs
// of, in order.
func (n *nomadFake) queriedHeads() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.heads...)
}

// onMain reports whether sha is a commit on the job's main.
func (n *nomadFake) onMain(sha string) bool {
	_, err := gitOut(n.origin, "merge-base", "--is-ancestor", sha, "main")
	return err == nil
}

// callsMade returns the calls the fake got, as "METHOD path".
func (n *nomadFake) callsMade() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.calls...)
}

// cpOffer is what GET /desktop/update answers for one query.
type cpOffer struct {
	version, signature string
}

// controlPlane is hopssh.com as the deploy reads it: GET /version answers the
// versions in turn, the last one again after them. GET /desktop/update
// answers the offers it has, and 404 for the others.
type controlPlane struct {
	srv     *httptest.Server
	mu      sync.Mutex
	current []string             // what each GET /version answers, in turn
	polls   int                  // the GET /version calls so far
	hang    bool                 // GET /version answers nothing until the request ends
	offers  map[string]cpOffer   // by query: "target=&arch=&bundle="
	asked   []string             // the queries of GET /desktop/update, in order
	codes   map[string][]int     // GET /desktop/update of a query answers these codes first, in turn
	stuck   map[string]int       // GET /desktop/update of a query answers this code every time
	stale   map[string][]cpOffer // GET /desktop/update of a query answers these offers first, in turn
}

func newControlPlane(t *testing.T, current ...string) *controlPlane {
	t.Helper()
	c := &controlPlane{current: current, offers: map[string]cpOffer{}, codes: map[string][]int{}, stuck: map[string]int{}, stale: map[string][]cpOffer{}}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *controlPlane) serve(w http.ResponseWriter, req *http.Request) {
	c.mu.Lock()
	if req.URL.Path == "/version" && c.hang {
		// Not under the lock: the other calls must go on while this one waits.
		c.mu.Unlock()
		<-req.Context().Done()
		return
	}
	defer c.mu.Unlock()
	switch req.URL.Path {
	case "/version":
		cur := c.current[min(c.polls, len(c.current)-1)]
		c.polls++
		if cur == "" { // a look that the control plane fails, as while its container is swapped
			http.Error(w, "restarting", http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]any{"version": cur, "current": cur})
	case "/desktop/update":
		q := req.URL.Query()
		key := "target=" + q.Get("target") + "&arch=" + q.Get("arch") + "&bundle=" + q.Get("bundle")
		c.asked = append(c.asked, key)
		if codes := c.codes[key]; len(codes) > 0 {
			c.codes[key] = codes[1:]
			w.WriteHeader(codes[0])
			return
		}
		if code, ok := c.stuck[key]; ok {
			w.WriteHeader(code)
			return
		}
		if old := c.stale[key]; len(old) > 0 {
			c.stale[key] = old[1:]
			writeOffer(w, key, old[0])
			return
		}
		o, ok := c.offers[key]
		if !ok || q.Get("current") == "" {
			http.NotFound(w, req)
			return
		}
		writeOffer(w, key, o)
	default:
		http.NotFound(w, req)
	}
}

// offerRelease makes the control plane offer every desktop update of rel,
// for tag, with the signature the release has.
func (c *controlPlane) offerRelease(tag string, rel *hubRelease) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, query := range updaterQueries {
		file, sig := rel.get(name), rel.get(name+".sig")
		if file == nil || sig == nil {
			continue
		}
		c.offers[query] = cpOffer{version: tag, signature: strings.TrimSpace(string(sig.body))}
	}
}

// setCurrent makes GET /version answer versions in turn, from the first. ""
// answers a failure.
func (c *controlPlane) setCurrent(versions ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current, c.polls = versions, 0
}

// setOffer changes what GET /desktop/update answers for query.
func (c *controlPlane) setOffer(query string, o cpOffer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offers[query] = o
}

// setHang makes GET /version answer nothing until the request ends, as a
// control plane that never answers does.
func (c *controlPlane) setHang(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hang = on
}

// setFirst makes GET /desktop/update of query answer the codes, in turn,
// before its offer.
func (c *controlPlane) setFirst(query string, codes ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.codes[query] = codes
}

// setStuck makes GET /desktop/update of query answer code every time.
func (c *controlPlane) setStuck(query string, code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stuck[query] = code
}

// setStale makes GET /desktop/update of query answer offers in turn, before its
// offer: what a control plane answers while its list of releases predates the
// release's desktop files.
func (c *controlPlane) setStale(query string, offers ...cpOffer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stale[query] = offers
}

// writeOffer answers GET /desktop/update of key with o.
func writeOffer(w http.ResponseWriter, key string, o cpOffer) {
	writeJSON(w, map[string]string{
		"version":   o.version,
		"url":       "https://hopssh.com/download/desktop/" + key,
		"signature": o.signature,
	})
}

// offersCalled returns how many times GET /desktop/update was asked for query.
func (c *controlPlane) offersCalled(query string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, q := range c.asked {
		if q == query {
			n++
		}
	}
	return n
}

// polled returns how many times GET /version was asked.
func (c *controlPlane) polled() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.polls
}

// askedQueries returns the queries GET /desktop/update was asked, in order.
func (c *controlPlane) askedQueries() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.asked...)
}

// nomadMain returns the commit the production job's main is at.
func (f *fixture) nomadMain(t *testing.T) string {
	t.Helper()
	return mustGit(t, f.nomadOrigin, "rev-parse", "--verify", "refs/heads/main")
}

// nomadJobOnMain returns the production job as main has it.
func (f *fixture) nomadJobOnMain(t *testing.T) string {
	t.Helper()
	return mustGit(t, f.nomadOrigin, "show", "main:"+nomadJob)
}

// releaseSignature returns the signature the release of testTag has for file,
// trimmed, as the control plane offers it.
func (f *fixture) releaseSignature(t *testing.T, file string) string {
	t.Helper()
	var sig string
	f.hub.with(func() { sig = strings.TrimSpace(string(f.hub.releases[testTag].body(file + ".sig"))) })
	if sig == "" {
		t.Fatalf("the release has no signature of %s", file)
	}
	return sig
}

// pushNomad pushes a commit to the production job's main that sets the job to
// body, and returns that commit.
func (f *fixture) pushNomad(t *testing.T, body, msg string) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	mustGit(t, filepath.Dir(clone), "clone", "-q", f.nomadOrigin, clone)
	if err := os.WriteFile(filepath.Join(clone, nomadJob), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, clone, "commit", "-q", "-am", msg)
	mustGit(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
	return mustGit(t, clone, "rev-parse", "HEAD")
}

// pushNomadFile pushes a commit to the production job's main that adds file
// with body, and returns that commit. The job itself is not changed.
func (f *fixture) pushNomadFile(t *testing.T, file, body, msg string) string {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	mustGit(t, filepath.Dir(clone), "clone", "-q", f.nomadOrigin, clone)
	if err := os.WriteFile(filepath.Join(clone, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, clone, "add", file)
	mustGit(t, clone, "commit", "-q", "-m", msg)
	mustGit(t, clone, "push", "-q", "origin", "HEAD:refs/heads/main")
	return mustGit(t, clone, "rev-parse", "HEAD")
}

// refuseFirstPush makes the first push to the production job's main fail the
// way a concurrent push does: main moves on, and the push is refused. Later
// pushes go through.
func (f *fixture) refuseFirstPush(t *testing.T) {
	t.Helper()
	marker := filepath.Join(filepath.Dir(f.nomadOrigin), "refused-once")
	hook := "#!/bin/sh\n" +
		"if [ ! -e '" + marker + "' ]; then\n" +
		"  touch '" + marker + "'\n" +
		"  # A hook runs in git's quarantine, where no ref can move. The commit\n" +
		"  # goes to the real object store, and main moves on, before the refusal.\n" +
		"  unset GIT_QUARANTINE_PATH GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES\n" +
		"  tree=$(git rev-parse 'main^{tree}') || exit 1\n" +
		"  parent=$(git rev-parse main) || exit 1\n" +
		"  other=$(git commit-tree \"$tree\" -p \"$parent\" -m 'someone else') || exit 1\n" +
		"  git update-ref refs/heads/main \"$other\" || exit 1\n" +
		"  exit 1\n" +
		"fi\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(f.nomadOrigin, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
}
