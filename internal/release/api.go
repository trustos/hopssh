package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Every request has a timeout, so a look that hangs ends and its step can say
// so: 60 s for the API and for JSON, 10 min for a download.
var (
	apiClient      = &http.Client{Timeout: 60 * time.Second}
	downloadClient = &http.Client{Timeout: 10 * time.Minute}
)

// api is the part of the GitHub REST API that make release uses, for one
// repository. The token goes to the API only, never to a download.
type api struct {
	base  string // https://api.github.com
	repo  string // owner/name
	token string
}

// statusError is an answer that is not 2xx.
type statusError struct {
	method, path string
	code         int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d", e.method, e.path, e.code)
}

// netError is a request that got no answer: a network error, or a timeout.
type netError struct {
	method, path string
	err          error
}

func (e *netError) Error() string { return fmt.Sprintf("%s %s: %v", e.method, e.path, e.err) }

func (e *netError) Unwrap() error { return e.err }

// notFound reports whether err is a 404: a release or run that is not there yet.
func notFound(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusNotFound
}

// get decodes the answer to GET repos/<repo>/<p> into out.
func (a *api) get(ctx context.Context, p string, out any) error {
	return a.call(ctx, http.MethodGet, p, nil, out)
}

// post sends body to POST repos/<repo>/<p>. out may be nil.
func (a *api) post(ctx context.Context, p string, body, out any) error {
	return a.call(ctx, http.MethodPost, p, body, out)
}

func (a *api) call(ctx context.Context, method, p string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+"/repos/"+a.repo+"/"+p, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return &netError{method, p, err}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return &statusError{method, p, resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

// download reads a file of a release. It sends no token.
func download(ctx context.Context, a ghAsset) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", a.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d", a.Name, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// The parts of GitHub's answers that make release reads.

type ghRun struct {
	ID         int64  `json:"id"`
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Event      string `json:"event"`
	HeadBranch string `json:"head_branch"`
	Path       string `json:"path"`
	CreatedAt  string `json:"created_at"`
	HTMLURL    string `json:"html_url"`
}

type ghJob struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunnerName string `json:"runner_name"`
	Steps      []struct {
		StartedAt string `json:"started_at"`
	} `json:"steps"`
}

// done reports whether the job has ended (GitHub's status is completed).
func (j ghJob) done() bool { return j.Status == "completed" }

// started reports whether a step of the job ran.
func (j ghJob) started() bool {
	for _, s := range j.Steps {
		if s.StartedAt != "" {
			return true
		}
	}
	return false
}

// unstarted reports whether GitHub cancelled the job before a runner took it:
// no runner, and no step started. Only such a job may be asked to run again.
func (j ghJob) unstarted() bool {
	return j.Conclusion == "cancelled" && j.RunnerName == "" && !j.started()
}

// ghPending is a deployment that waits for an approval of a run.
type ghPending struct {
	Environment struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"environment"`
	CanApprove bool `json:"current_user_can_approve"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Digest string `json:"digest"`
	URL    string `json:"browser_download_url"`
}

// asset returns the uploaded asset called name, or nil.
func (rel ghRelease) asset(name string) *ghAsset {
	for i := range rel.Assets {
		if a := &rel.Assets[i]; a.Name == name && a.State == "uploaded" {
			return a
		}
	}
	return nil
}
