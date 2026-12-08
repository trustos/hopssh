package api

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trustos/hopssh/internal/selfupdate"
	"gopkg.in/yaml.v3"
)

// How the release workflows upload decides what the downloads find while a
// release is half up (internal/api/distribution.go and
// scripts/release-mark-latest.sh count on it):
//   - no upload makes the release GitHub's latest (softprops makes a newly
//     published release latest unless make_latest is false; on 2026-12-01
//     the desktop build of v0.11.34 did, 43 minutes before its binaries);
//   - SHA256SUMS goes up after the binaries, so a release that has it has
//     them all;
//   - each workflow ends with release-mark-latest.sh, after all its uploads.

type workflowStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]any    `yaml:"with"`
	Env  map[string]string `yaml:"env"`
}

type workflowJob struct {
	Needs       any            `yaml:"needs"` // a name or a list of names
	If          string         `yaml:"if"`
	Environment any            `yaml:"environment"`
	Permissions any            `yaml:"permissions"`
	Steps       []workflowStep `yaml:"steps"`
	Strategy struct {
		Matrix struct {
			Include []map[string]any `yaml:"include"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
}

func readWorkflow(t *testing.T, name string) map[string]workflowJob {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Jobs map[string]workflowJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(w.Jobs) == 0 {
		t.Fatalf("%s has no jobs", name)
	}
	return w.Jobs
}

func (j workflowJob) needs() []string {
	switch n := j.Needs.(type) {
	case string:
		return []string{n}
	case []any:
		var out []string
		for _, v := range n {
			s, _ := v.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

// runsAfter reports whether job a runs only after job b has finished.
func runsAfter(jobs map[string]workflowJob, a, b string) bool {
	for _, n := range jobs[a].needs() {
		if n == b || runsAfter(jobs, n, b) {
			return true
		}
	}
	return false
}

func isUpload(s workflowStep) bool { return strings.HasPrefix(s.Uses, "softprops/action-gh-release@") }

// workflowDesktopFiles is what release-desktop.yml uploads under stable
// names: the files of its upload steps, for each entry of the job's
// matrix, less the copies with the version in the name (a "*") and the
// bundles an entry's "bundles" does not build (no AppImage on Linux
// aarch64).
func workflowDesktopFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for name, job := range readWorkflow(t, "release-desktop.yml") {
		entries := job.Strategy.Matrix.Include
		if len(entries) == 0 {
			entries = []map[string]any{nil}
		}
		for _, entry := range entries {
			for _, s := range job.Steps {
				if !isUpload(s) {
					continue
				}
				files, _ := s.With["files"].(string)
				for _, line := range strings.Split(files, "\n") {
					line = strings.TrimSpace(line)
					for k, v := range entry {
						line = strings.ReplaceAll(line, "${{ matrix."+k+" }}", fmt.Sprint(v))
					}
					if strings.Contains(line, "${{") {
						t.Errorf("job %s: %s names a value its matrix entry does not have", name, line)
						continue
					}
					base := path.Base(line)
					if line == "" || strings.Contains(base, "*") {
						continue
					}
					if b, ok := entry["bundles"].(string); ok {
						ext := strings.ToLower(strings.TrimPrefix(path.Ext(base), "."))
						if !slices.Contains(strings.Split(strings.ToLower(b), ","), ext) {
							continue
						}
					}
					out = append(out, base)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

const markLatest = `scripts/release-mark-latest.sh "$TAG"`

func TestReleaseWorkflows_LatestOnlyOnceComplete(t *testing.T) {
	for _, name := range []string{"release.yml", "release-desktop.yml"} {
		t.Run(name, func(t *testing.T) {
			jobs := readWorkflow(t, name)
			markJob, markStep := "", -1
			for jn, j := range jobs {
				for i, s := range j.Steps {
					if strings.TrimSpace(s.Run) == markLatest {
						if markJob != "" {
							t.Fatalf("release-mark-latest.sh runs twice: in %s and %s", markJob, jn)
						}
						markJob, markStep = jn, i
						if s.Env["TAG"] != "${{ github.ref_name }}" || s.Env["GH_TOKEN"] == "" || s.Env["GH_REPO"] == "" {
							t.Errorf("the step that runs release-mark-latest.sh needs TAG, GH_TOKEN and GH_REPO: %v", s.Env)
						}
					}
				}
			}
			if markJob == "" {
				t.Fatalf("%s does not run %s", name, markLatest)
			}
			uploads := 0
			for jn, j := range jobs {
				for i, s := range j.Steps {
					if !isUpload(s) {
						continue
					}
					uploads++
					if v := s.With["make_latest"]; v != false && v != "false" {
						t.Errorf("%s step %q: make_latest is %v, want false", jn, s.Name, v)
					}
					if jn == markJob && i > markStep || jn != markJob && !runsAfter(jobs, markJob, jn) {
						t.Errorf("%s step %q uploads after release-mark-latest.sh may have run", jn, s.Name)
					}
				}
			}
			if uploads == 0 {
				t.Errorf("%s uploads nothing to the release", name)
			}
		})
	}
}

// A failed desktop build (Windows and Linux are informational) must not
// keep a release whose Go files are all up from becoming latest; the
// script itself checks that the Go files are there.
func TestReleaseWorkflows_DesktopMarksLatestAfterAFailedBuild(t *testing.T) {
	for jn, j := range readWorkflow(t, "release-desktop.yml") {
		for _, s := range j.Steps {
			if strings.TrimSpace(s.Run) != markLatest {
				continue
			}
			if !strings.Contains(j.If, "!cancelled()") || !strings.Contains(j.If, "startsWith(github.ref, 'refs/tags/v')") {
				t.Errorf("job %s: if is %q, want it to run after failed builds, for a tag only", jn, j.If)
			}
		}
	}
}

// SHA256SUMS goes up in a later step than the binaries: the control plane
// takes a release with SHA256SUMS to have all its binaries.
func TestReleaseWorkflows_ChecksumsAfterTheBinaries(t *testing.T) {
	jobs := readWorkflow(t, "release.yml")
	binaries, sums := "", ""
	var steps []workflowStep
	for jn, j := range jobs {
		for _, s := range j.Steps {
			if !isUpload(s) {
				continue
			}
			files, _ := s.With["files"].(string)
			lines := strings.Fields(files)
			if slices.Contains(lines, "dist/hop-*") {
				binaries = jn + "/" + s.Name
			}
			if slices.Contains(lines, "dist/SHA256SUMS") {
				sums = jn + "/" + s.Name
			}
			if slices.Contains(lines, "dist/hop-*") && slices.Contains(lines, "dist/SHA256SUMS") {
				t.Errorf("step %q uploads the binaries and SHA256SUMS at once", s.Name)
			}
			steps = append(steps, s)
		}
		if binaries != "" || sums != "" {
			if binaries == "" || sums == "" {
				t.Fatalf("job %s uploads only one of the binaries (%q) and SHA256SUMS (%q)", jn, binaries, sums)
			}
			if !strings.HasPrefix(sums, jn+"/") || !strings.HasPrefix(binaries, jn+"/") {
				t.Fatalf("the binaries (%q) and SHA256SUMS (%q) are uploaded by different jobs", binaries, sums)
			}
			bi := slices.IndexFunc(j.Steps, func(s workflowStep) bool { return jn+"/"+s.Name == binaries })
			si := slices.IndexFunc(j.Steps, func(s workflowStep) bool { return jn+"/"+s.Name == sums })
			if si <= bi {
				t.Errorf("SHA256SUMS (step %d) must go up after the binaries (step %d)", si, bi)
			}
			return
		}
	}
	t.Fatalf("release.yml uploads neither dist/hop-* nor dist/SHA256SUMS (%d uploads)", len(steps))
}

// SHA256SUMS is signed in a job of its own (docs/wiki/decisions/update-signing.md):
// the only job with the release key, whose token can do nothing and which
// runs no code of the repository, only minisign on files it did not build.
// The job that uploads checks the signature with the agent's own code and
// keys before its first upload, then uploads the signature after the
// binaries and before SHA256SUMS (a release with SHA256SUMS has it).
func TestReleaseWorkflows_ChecksumsSignedApart(t *testing.T) {
	const secret = "HOPSSH_RELEASE_KEY"
	jobs := readWorkflow(t, "release.yml")
	signer := ""
	for jn, j := range jobs {
		b, err := yaml.Marshal(j.Steps)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secret) {
			if signer != "" {
				t.Fatalf("jobs %s and %s both have the release key", signer, jn)
			}
			signer = jn
		}
	}
	if signer == "" {
		t.Fatalf("no job of release.yml has secrets.%s", secret)
	}
	sj := jobs[signer]
	if sj.Environment != "release-signing" {
		t.Errorf("job %s: environment %v, want release-signing (its secrets are the release key)", signer, sj.Environment)
	}
	if p, ok := sj.Permissions.(map[string]any); !ok || len(p) != 0 {
		t.Errorf("job %s: permissions %v, want {} (a token that can do nothing)", signer, sj.Permissions)
	}
	signs := false
	for _, s := range sj.Steps {
		switch {
		case strings.HasPrefix(s.Uses, "actions/download-artifact@"), strings.HasPrefix(s.Uses, "actions/upload-artifact@"):
		case s.Uses != "":
			t.Errorf("job %s runs %s: it may run only minisign", signer, s.Uses)
		case strings.Contains(s.Run, "minisign -S"):
			signs = true
			if want := `-t "` + selfupdate.ChecksumsComment("$TAG") + `"`; !strings.Contains(s.Run, want) || s.Env["TAG"] != "${{ github.ref_name }}" {
				t.Errorf("job %s signs without %s for TAG=${{ github.ref_name }} (hop-agent update wants that comment): %q %v", signer, want, s.Run, s.Env)
			}
			if !strings.Contains(s.Run, "-m SHA256SUMS") || !strings.Contains(s.Run, "-x SHA256SUMS.minisig") {
				t.Errorf("job %s does not sign SHA256SUMS into SHA256SUMS.minisig: %q", signer, s.Run)
			}
		}
	}
	if !signs {
		t.Errorf("job %s does not run minisign -S", signer)
	}

	uploader := ""
	for jn, j := range jobs {
		for _, s := range j.Steps {
			if isUpload(s) {
				uploader = jn
			}
		}
	}
	if !runsAfter(jobs, uploader, signer) {
		t.Fatalf("job %s uploads before job %s has signed", uploader, signer)
	}
	index := func(match func(workflowStep) bool) int {
		return slices.IndexFunc(jobs[uploader].Steps, match)
	}
	uploads := func(file string) func(workflowStep) bool {
		return func(s workflowStep) bool {
			files, _ := s.With["files"].(string)
			return isUpload(s) && slices.Contains(strings.Fields(files), file)
		}
	}
	verify := index(func(s workflowStep) bool {
		return strings.Contains(s.Run, "go run ./scripts/verify-release dist") && s.Env["TAG"] == "${{ github.ref_name }}"
	})
	first := index(isUpload)
	binaries, sig, sums := index(uploads("dist/hop-*")), index(uploads("dist/SHA256SUMS.minisig")), index(uploads("dist/SHA256SUMS"))
	switch {
	case verify < 0:
		t.Errorf("job %s does not run go run ./scripts/verify-release dist \"$TAG\"", uploader)
	case verify > first:
		t.Errorf("job %s checks the signature (step %d) after its first upload (step %d)", uploader, verify, first)
	}
	if !(binaries >= 0 && binaries < sig && sig < sums) {
		t.Errorf("job %s uploads the binaries (step %d), the signature (step %d), SHA256SUMS (step %d): want them in that order", uploader, binaries, sig, sums)
	}
}
