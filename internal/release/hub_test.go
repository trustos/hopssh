package release

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/trustos/hopssh/internal/selfupdate"
)

// hub is a fake of the GitHub API for one repository. A run goes through the
// frames of its attempts. A listing shows the frame it is on and moves the run
// on, if it is a listing of the kind that moves runs of its kind (the CI
// workflows are listed by workflow, the release runs by repository), and the
// frame does not wait for an approval. The first listing after a rerun still
// shows the attempt that was rerun, as GitHub can.
type hub struct {
	t         *testing.T
	token     string
	srv       *httptest.Server
	mu        sync.Mutex
	runs      []*hubRun
	releases  map[string]*hubRelease
	latest    string
	approvals []hubApproval
	reruns    map[int64]int
	calls     []string
	downloads []string         // "tag/name" of each release file downloaded
	other     http.HandlerFunc // serves the calls of nomadRepo, when set
	// failures are the status codes the next calls answer, in turn, before
	// they are served. A call is keyed by its path, and by "@" and its head_sha
	// when it names one: "actions/runs@<sha>".
	failures map[string][]int
	// autoLatest makes a release GitHub's latest when its tag is read, as
	// scripts/release-mark-latest.sh does once the release is published.
	autoLatest bool
	// afterApprove runs, holding the lock, each time a run's pending
	// environment is approved. A test uses it to change what GitHub shows next,
	// such as a person's rerun of the whole run.
	afterApprove func(r *hubRun)
}

type hubRun struct {
	id        int64
	path      string
	branch    string
	event     string
	sha       string
	created   string
	advanceBy string // "workflow" or "repo"
	attempts  [][]hubFrame
	cur, pos  int
	// shown is the frame the last listing of the run showed. The run's jobs are
	// that frame's, so a look at the jobs after a look at the run agrees with it.
	shown int
	stale *hubView
}

type hubFrame struct {
	status, conclusion string
	jobs               []hubJob
	pending            []hubPending
}

type hubJob struct {
	name, conclusion string
	started          bool
}

type hubPending struct {
	envID      int64
	env        string
	canApprove bool
	approved   bool
}

type hubApproval struct {
	run     int64
	attempt int
	env     string
	comment string
}

type hubView struct {
	ID         int64  `json:"id"`
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Event      string `json:"event"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
	Path       string `json:"path"`
	CreatedAt  string `json:"created_at"`
	HTMLURL    string `json:"html_url"`
}

type hubAsset struct {
	name, digest, state string
	body                []byte
}

type hubRelease struct {
	tag    string
	assets []*hubAsset
}

func newHub(t *testing.T, token string) *hub {
	t.Helper()
	h := &hub{t: t, token: token, releases: map[string]*hubRelease{}, reruns: map[int64]int{}, failures: map[string][]int{}}
	h.srv = httptest.NewServer(http.HandlerFunc(h.route))
	t.Cleanup(h.srv.Close)
	return h
}

// with runs f holding the hub's lock: the server reads the hub under it.
func (h *hub) with(f func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f()
}

// route sends the calls of the production job's repository to other, and the
// rest to serve.
func (h *hub) route(w http.ResponseWriter, req *http.Request) {
	h.mu.Lock()
	other := h.other
	h.mu.Unlock()
	if other != nil && strings.HasPrefix(req.URL.Path, "/repos/"+nomadRepo+"/") {
		other(w, req)
		return
	}
	h.serve(w, req)
}

func (h *hub) add(id int64, path, branch, event, created, sha string, attempts ...[]hubFrame) {
	by := "repo"
	if strings.HasSuffix(path, "/ci.yml") || strings.HasSuffix(path, "/macos.yml") || strings.HasSuffix(path, "/build-main.yml") {
		by = "workflow"
	}
	h.runs = append(h.runs, &hubRun{id: id, path: path, branch: branch, event: event, created: created, sha: sha, advanceBy: by, attempts: attempts, shown: -1})
}

func (h *hub) run(id int64) *hubRun {
	for _, r := range h.runs {
		if r.id == id {
			return r
		}
	}
	return nil
}

func (r *hubRun) frame() *hubFrame { return &r.attempts[r.cur][r.pos] }

// shownFrame is the frame the last listing showed, or the current one before any.
func (r *hubRun) shownFrame() *hubFrame {
	if r.shown >= 0 && r.shown < len(r.attempts[r.cur]) {
		return &r.attempts[r.cur][r.shown]
	}
	return r.frame()
}

// blocked reports whether the frame waits for a release-signing approval
// nobody has given.
func (f *hubFrame) blocked() bool {
	for _, p := range f.pending {
		if p.env == signingEnv && !p.approved {
			return true
		}
	}
	return false
}

func (r *hubRun) describe() hubView {
	f := r.frame()
	return hubView{
		ID: r.id, RunAttempt: r.cur + 1, Status: f.status, Conclusion: f.conclusion,
		Event: r.event, HeadBranch: r.branch, HeadSHA: r.sha, Path: r.path, CreatedAt: r.created,
		HTMLURL: "https://github.com/" + testRepo + "/actions/runs/" + strconv.FormatInt(r.id, 10),
	}
}

// list is the run as a listing of the given kind shows it.
func (h *hub) list(r *hubRun, kind string) hubView {
	if r.stale != nil {
		v := *r.stale
		r.stale = nil
		r.shown = r.pos
		return v
	}
	v := r.describe()
	r.shown = r.pos
	if r.advanceBy == kind && r.pos+1 < len(r.attempts[r.cur]) && !r.frame().blocked() {
		r.pos++
	}
	return v
}

func (h *hub) serve(w http.ResponseWriter, req *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if rest, ok := strings.CutPrefix(req.URL.Path, "/download/"); ok {
		tag, name, _ := strings.Cut(rest, "/")
		h.downloads = append(h.downloads, tag+"/"+name)
		if rel := h.releases[tag]; rel != nil {
			if a := rel.get(name); a != nil {
				_, _ = w.Write(a.body)
				return
			}
		}
		http.NotFound(w, req)
		return
	}
	if req.Header.Get("Authorization") != "Bearer "+h.token {
		http.Error(w, "bad credentials", http.StatusUnauthorized)
		return
	}
	p, ok := strings.CutPrefix(req.URL.Path, "/repos/"+testRepo+"/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	h.calls = append(h.calls, req.Method+" "+p)
	q := req.URL.Query()
	key := p
	if sha := q.Get("head_sha"); sha != "" {
		key += "@" + sha
	}
	if codes := h.failures[key]; len(codes) > 0 {
		h.failures[key] = codes[1:]
		w.WriteHeader(codes[0])
		return
	}
	parts := strings.Split(p, "/")
	switch {
	case req.Method == "GET" && strings.HasPrefix(p, "actions/workflows/"):
		file := strings.TrimSuffix(strings.TrimPrefix(p, "actions/workflows/"), "/runs")
		views := []hubView{}
		for _, r := range h.runs {
			if r.path == ".github/workflows/"+file && r.sha == q.Get("head_sha") && r.branch == q.Get("branch") {
				views = append(views, h.list(r, "workflow"))
			}
		}
		writeJSON(w, map[string]any{"workflow_runs": views})

	case req.Method == "GET" && p == "actions/runs":
		views := []hubView{}
		for _, r := range h.runs {
			if r.sha == q.Get("head_sha") && (q.Get("event") == "" || r.event == q.Get("event")) {
				views = append(views, h.list(r, "repo"))
			}
		}
		writeJSON(w, map[string]any{"workflow_runs": views})

	case strings.HasPrefix(p, "actions/runs/"):
		r := h.run(runID(parts))
		if r == nil {
			h.t.Errorf("call %s %s names no run", req.Method, p)
			http.NotFound(w, req)
			return
		}
		switch {
		case req.Method == "GET" && strings.HasSuffix(p, "/jobs"):
			writeJSON(w, map[string]any{"jobs": jobsJSON(r.shownFrame().jobs)})

		case req.Method == "POST" && strings.HasSuffix(p, "/rerun-failed-jobs"):
			if r.frame().conclusion == "" {
				http.Error(w, "the run is not finished", http.StatusConflict)
				return
			}
			if r.cur+1 >= len(r.attempts) {
				h.t.Errorf("run %d was asked to run again %d times, but its script has %d attempts", r.id, r.cur+1, len(r.attempts))
				http.Error(w, "no attempt", http.StatusConflict)
				return
			}
			h.reruns[r.id]++
			old := r.describe()
			r.stale = &old
			r.cur++
			r.pos = 0
			w.WriteHeader(http.StatusCreated)

		case req.Method == "GET" && strings.HasSuffix(p, "/pending_deployments"):
			out := []map[string]any{}
			for _, pd := range r.frame().pending {
				if !pd.approved {
					out = append(out, map[string]any{
						"environment":              map[string]any{"id": pd.envID, "name": pd.env},
						"current_user_can_approve": pd.canApprove,
					})
				}
			}
			writeJSON(w, out)

		case req.Method == "POST" && strings.HasSuffix(p, "/pending_deployments"):
			var body struct {
				EnvironmentIDs []int64 `json:"environment_ids"`
				State          string  `json:"state"`
				Comment        string  `json:"comment"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f := r.frame()
			for i := range f.pending {
				pd := &f.pending[i]
				if pd.approved || body.State != "approved" || !contains(body.EnvironmentIDs, pd.envID) {
					continue
				}
				pd.approved = true
				h.approvals = append(h.approvals, hubApproval{run: r.id, attempt: r.cur + 1, env: pd.env, comment: body.Comment})
				if h.afterApprove != nil {
					h.afterApprove(r) // a test moves the run on as GitHub would, once it is approved
				}
			}
			writeJSON(w, []any{})

		default:
			h.t.Errorf("unexpected call %s %s", req.Method, p)
			http.NotFound(w, req)
		}

	case req.Method == "GET" && strings.HasPrefix(p, "releases/tags/"):
		tag := strings.TrimPrefix(p, "releases/tags/")
		rel := h.releases[tag]
		if rel == nil {
			http.NotFound(w, req)
			return
		}
		if h.autoLatest {
			h.latest = tag
		}
		writeJSON(w, h.releaseJSON(rel))

	case req.Method == "GET" && p == "releases/latest":
		if h.latest == "" {
			http.NotFound(w, req)
			return
		}
		writeJSON(w, map[string]any{"tag_name": h.latest})

	default:
		h.t.Errorf("unexpected call %s %s", req.Method, p)
		http.NotFound(w, req)
	}
}

// runID reads the run id of a path actions/runs/<id>/...
func runID(parts []string) int64 {
	if len(parts) < 3 {
		return -1
	}
	id, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return -1
	}
	return id
}

func jobsJSON(jobs []hubJob) []map[string]any {
	out := []map[string]any{}
	for _, j := range jobs {
		steps := []map[string]any{}
		runner := ""
		if j.started {
			steps = append(steps, map[string]any{"name": "Set up job", "started_at": "2026-12-08T11:00:00Z"})
			runner = "runner-1" // a job that ran had a runner; one GitHub cancelled before it started had none
		}
		// A job with no conclusion is still going.
		status := "completed"
		if j.conclusion == "" {
			status = "in_progress"
		}
		out = append(out, map[string]any{"name": j.name, "status": status, "conclusion": j.conclusion, "runner_name": runner, "steps": steps})
	}
	return out
}

func (h *hub) releaseJSON(rel *hubRelease) map[string]any {
	assets := []map[string]any{}
	for _, a := range rel.assets {
		assets = append(assets, map[string]any{
			"name":                 a.name,
			"state":                a.state,
			"digest":               a.digest,
			"size":                 len(a.body),
			"browser_download_url": h.srv.URL + "/download/" + rel.tag + "/" + a.name,
		})
	}
	return map[string]any{"tag_name": rel.tag, "assets": assets}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func contains(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// add uploads a file to the release, with the digest GitHub gives it.
func (rel *hubRelease) add(name string, body []byte) *hubAsset {
	a := &hubAsset{name: name, state: "uploaded", body: body}
	a.digest = digestOf(body)
	rel.assets = append(rel.assets, a)
	return a
}

func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (rel *hubRelease) get(name string) *hubAsset {
	for _, a := range rel.assets {
		if a.name == name {
			return a
		}
	}
	return nil
}

func (rel *hubRelease) remove(name string) {
	kept := rel.assets[:0]
	for _, a := range rel.assets {
		if a.name != name {
			kept = append(kept, a)
		}
	}
	rel.assets = kept
}

// body returns the content of a file of the release.
func (rel *hubRelease) body(name string) []byte { return rel.get(name).body }

// set replaces a file's content and digest.
func (rel *hubRelease) set(name string, body []byte) {
	rel.get(name).body = body
	rel.get(name).digest = digestOf(body)
}

// goodRelease is what the two release workflows publish for tag: the Go
// files and SHA256SUMS signed by key, install.sh, and the desktop updates and
// their signatures made with desk.
func goodRelease(tag string, key, desk testKey) *hubRelease {
	rel := &hubRelease{tag: tag}
	var sums strings.Builder
	for _, f := range []struct{ name, body string }{{"hop-agent-linux-amd64", "agent"}, {"hop-server-linux-amd64", "server"}} {
		rel.add(f.name, []byte(f.body))
		sum := sha256.Sum256([]byte(f.body))
		sums.WriteString(hex.EncodeToString(sum[:]) + "  " + f.name + "\n")
	}
	rel.add("install.sh", []byte("#!/bin/sh\n"))
	rel.add(checksumsName, []byte(sums.String()))
	rel.add(signatureName, []byte(key.sign([]byte(sums.String()), selfupdate.ChecksumsComment(tag))))
	for _, name := range []string{macOSUpdateKey, "hopssh-linux-x86_64.deb"} {
		body := []byte("update " + name)
		rel.add(name, body)
		rel.add(name+".sig", signDesktop(desk, body, name, tag))
	}
	return rel
}

// signDesktop is the .sig of a desktop update: the base64 of a minisign
// signature, as Tauri writes it.
func signDesktop(k testKey, body []byte, name, tag string) []byte {
	sig := k.sign(body, selfupdate.DesktopUpdateComment(name, tag, 1700000000))
	return []byte(base64.StdEncoding.EncodeToString([]byte(sig)))
}
