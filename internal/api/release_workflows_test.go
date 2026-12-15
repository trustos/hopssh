package api

import (
	"fmt"
	"maps"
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
	Name             string            `yaml:"name"`
	Uses             string            `yaml:"uses"`
	WorkingDirectory string            `yaml:"working-directory"`
	Run              string            `yaml:"run"`
	With             map[string]any    `yaml:"with"`
	Env              map[string]string `yaml:"env"`
	If               string            `yaml:"if"`
	ContinueOnError  any               `yaml:"continue-on-error"`
}

type workflowJob struct {
	Needs           any            `yaml:"needs"` // a name or a list of names
	If              string         `yaml:"if"`
	Environment     any            `yaml:"environment"`
	Permissions     any            `yaml:"permissions"`
	ContinueOnError any            `yaml:"continue-on-error"`
	Steps           []workflowStep `yaml:"steps"`
	Strategy        struct {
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

// readWorkflowRaw returns the whole workflow as YAML gives it, for checks that
// must see every key, not only those workflowJob names.
func readWorkflowRaw(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w map[string]any
	if err := yaml.Unmarshal(b, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return w
}

// mentions reports whether v, marshalled back to YAML, contains s anywhere.
func mentions(t *testing.T, v any, s string) bool {
	t.Helper()
	b, err := yaml.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(b), s)
}

// mayBeSkipped reports whether a step or job can be passed over without
// failing the job: an if, or continue-on-error.
func mayBeSkipped(cond string, continueOnError any) bool {
	return cond != "" || (continueOnError != nil && continueOnError != false)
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

func isArtifact(s workflowStep) bool { return strings.HasPrefix(s.Uses, "actions/upload-artifact@") }

// workflowDesktopFiles is what release-desktop.yml uploads to the release
// under stable names.
func workflowDesktopFiles(t *testing.T) []string {
	return workflowFiles(t, func(string) bool { return true }, isUpload, "files")
}

// workflowBuiltFiles is what its build jobs hand over to be signed and
// uploaded.
func workflowBuiltFiles(t *testing.T) []string {
	isBuild := func(job string) bool { return strings.HasPrefix(job, "build-") }
	return workflowFiles(t, isBuild, isArtifact, "path")
}

// workflowFiles is the files with[key] names in the steps of
// release-desktop.yml that match, in the jobs that match, for each entry of
// the job's matrix, less directories, the copies with the version in the
// name (a "*") and the bundles an entry's "bundles" does not build (no
// AppImage on Linux aarch64).
func workflowFiles(t *testing.T, jobs func(string) bool, steps func(workflowStep) bool, key string) []string {
	t.Helper()
	var out []string
	for name, job := range readWorkflow(t, "release-desktop.yml") {
		if !jobs(name) {
			continue
		}
		entries := job.Strategy.Matrix.Include
		if len(entries) == 0 {
			entries = []map[string]any{nil}
		}
		for _, entry := range entries {
			for _, s := range job.Steps {
				if !steps(s) {
					continue
				}
				files, _ := s.With[key].(string)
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
					if line == "" || strings.Contains(base, "*") || strings.HasSuffix(line, "/") {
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
// the only job with the release key (in its env, a step's, or the
// workflow's), in the environment release-signing, whose token can do
// nothing, and which runs only minisign, from Ubuntu's archive, on files it
// did not build; none of its steps may be skipped or fail quietly. The job
// that uploads checks the signature with the agent's own code and keys before
// its first upload, with nothing that could swallow a refusal, then uploads
// the signature after the binaries and before SHA256SUMS (a release with
// SHA256SUMS has it).
func TestReleaseWorkflows_ChecksumsSignedApart(t *testing.T) {
	const secret = "HOPSSH_RELEASE_KEY"
	jobs := readWorkflow(t, "release.yml")
	raw := readWorkflowRaw(t, "release.yml")
	for k, v := range raw {
		if k != "jobs" && mentions(t, v, secret) {
			t.Fatalf("release.yml's %s has the release key: every job would", k)
		}
	}
	rawJobs, _ := raw["jobs"].(map[string]any)
	signer := ""
	for jn, j := range rawJobs {
		// The whole job: its env and its steps' env both reach its steps.
		if mentions(t, j, secret) {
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
	if mayBeSkipped("", sj.ContinueOnError) {
		t.Errorf("job %s: continue-on-error %v: a release must not go on without its signature", signer, sj.ContinueOnError)
	}
	signs := false
	for _, s := range sj.Steps {
		if mayBeSkipped(s.If, s.ContinueOnError) {
			t.Errorf("job %s, step %q: if %q, continue-on-error %v: every step of the signing job must run and succeed", signer, s.Name, s.If, s.ContinueOnError)
		}
		switch {
		case strings.HasPrefix(s.Uses, "actions/download-artifact@"), strings.HasPrefix(s.Uses, "actions/upload-artifact@"):
		case s.Uses != "":
			t.Errorf("job %s runs %s: it may run only minisign", signer, s.Uses)
		case s.Run == "sudo apt-get install -y -qq minisign || { sudo apt-get update -qq && sudo apt-get install -y -qq minisign; }":
			// The runner's index carries minisign; it is refreshed only when the
			// install fails (internal/cigate TestSignInstallsMinisignFromTheIndexFirst).
		case !strings.Contains(s.Run, "minisign -S"):
			t.Errorf("job %s, step %q runs %q: the job with the key runs only minisign (installed from Ubuntu's archive)", signer, s.Name, s.Run)
		default:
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
		return strings.Contains(s.Run, "verify-release")
	})
	if verify >= 0 {
		s := jobs[uploader].Steps[verify]
		// The whole command, so nothing after it (|| true, ; exit 0) can
		// swallow a refusal.
		if strings.TrimSpace(s.Run) != `go run ./scripts/verify-release dist "$TAG"` || s.Env["TAG"] != "${{ github.ref_name }}" {
			t.Errorf("job %s, step %q runs %q with TAG=%q: want exactly go run ./scripts/verify-release dist \"$TAG\" with TAG=${{ github.ref_name }}", uploader, s.Name, s.Run, s.Env["TAG"])
		}
		// The job's own if: may name the needs it runs after (internal/cigate
		// TestServerReleaseRunsTheFullGate); this step is what must not be skipped.
		if mayBeSkipped(s.If, s.ContinueOnError) || mayBeSkipped("", jobs[uploader].ContinueOnError) {
			t.Errorf("job %s, step %q: if %q, continue-on-error %v (job: continue-on-error %v): the check must stop the release when it fails", uploader, s.Name, s.If, s.ContinueOnError, jobs[uploader].ContinueOnError)
		}
	}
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

// Only the job that uploads may write the release. The others build with
// npm, cargo, Go modules and third-party actions; with contents: write one of
// them could replace a file of the release. The signature catches a replaced
// binary, but not a deleted release or a changed install.sh. A job with no
// permissions of its own gets the workflow's, so those must not write.
func TestReleaseWorkflows_OnlyTheUploaderWrites(t *testing.T) {
	for _, name := range []string{"release.yml", "release-desktop.yml"} {
		t.Run(name, func(t *testing.T) { onlyTheUploaderWrites(t, name) })
	}
}

func onlyTheUploaderWrites(t *testing.T, name string) {
	raw := readWorkflowRaw(t, name)
	writes := func(p any) []string {
		var out []string
		switch p := p.(type) {
		case string: // write-all, read-all
			if strings.Contains(p, "write") {
				out = append(out, p)
			}
		case map[string]any:
			for k, v := range p {
				if v == "write" {
					out = append(out, k)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	if w := writes(raw["permissions"]); len(w) > 0 {
		t.Errorf("%s grants %v to every job without permissions of its own", name, w)
	}
	uploaders := 0
	jobs := readWorkflow(t, name)
	for jn, j := range jobs {
		uploads := slices.ContainsFunc(j.Steps, isUpload)
		w := writes(j.Permissions)
		if j.Permissions == nil {
			w = writes(raw["permissions"])
		}
		if uploads {
			uploaders++
		}
		// release-mark-latest.sh edits the release (gh release edit
		// --latest), so its job writes too; it may run nothing else.
		marks := slices.ContainsFunc(j.Steps, func(s workflowStep) bool { return s.Run == markLatest })
		onlyMarks := marks && !slices.ContainsFunc(j.Steps, func(s workflowStep) bool {
			return s.Run != markLatest && !strings.HasPrefix(s.Uses, "actions/checkout@")
		})
		switch {
		case (uploads || marks) && !slices.Equal(w, []string{"contents"}):
			t.Errorf("job %s uploads or marks the release with write access %v, want exactly contents", jn, w)
		case !uploads && !onlyMarks && slices.Contains(w, "contents"):
			t.Errorf("job %s neither uploads nor only marks the release, but may write the repository (%v)", jn, w)
		}
	}
	if uploaders != 1 {
		t.Errorf("%d jobs upload to the release, want one", uploaders)
	}
}

// The desktop app's updates are signed in a job of their own, as SHA256SUMS
// is in release.yml (docs/wiki/decisions/update-signing.md): the only job
// with the desktop key, in the environment release-signing, whose token can
// do nothing, and which runs only minisign, from Ubuntu's archive, on files
// it did not build; none of its steps may be skipped or fail quietly. It
// signs exactly the files /desktop/update offers (selfupdate.DesktopUpdateFiles), with
// the trusted comment the app checks (selfupdate.DesktopUpdateComment). The
// job that uploads checks every signature with the desktop keys of the app's
// source directory (updater.pub, and updater.previous.pub during a key switch)
// before its first upload, and uploads the signatures after the files (the
// control plane offers a file only once it has both).
func TestReleaseWorkflows_DesktopUpdatesSignedApart(t *testing.T) {
	const secret = "HOPSSH_DESKTOP_KEY"
	jobs := readWorkflow(t, "release-desktop.yml")
	raw := readWorkflowRaw(t, "release-desktop.yml")
	for k, v := range raw {
		if k != "jobs" && mentions(t, v, secret) {
			t.Fatalf("release-desktop.yml's %s has the desktop key: every job would", k)
		}
	}
	for _, other := range []string{"HOPSSH_RELEASE_KEY", "TAURI_SIGNING_PRIVATE_KEY", "TAURI_UPDATER_PRIVATE_KEY"} {
		if mentions(t, raw, other) {
			t.Errorf("release-desktop.yml has %s: the desktop app is signed only with the desktop key, in one job", other)
		}
	}
	if mentions(t, readWorkflowRaw(t, "release.yml"), secret) {
		t.Errorf("release.yml has the desktop key")
	}
	rawJobs, _ := raw["jobs"].(map[string]any)
	signer := ""
	for jn, j := range rawJobs {
		if mentions(t, j, secret) {
			if signer != "" {
				t.Fatalf("jobs %s and %s both have the desktop key", signer, jn)
			}
			signer = jn
		}
	}
	if signer == "" {
		t.Fatalf("no job of release-desktop.yml has secrets.%s", secret)
	}
	sj := jobs[signer]
	if sj.Environment != "release-signing" {
		t.Errorf("job %s: environment %v, want release-signing (its secrets are the keys)", signer, sj.Environment)
	}
	if p, ok := sj.Permissions.(map[string]any); !ok || len(p) != 0 {
		t.Errorf("job %s: permissions %v, want {} (a token that can do nothing)", signer, sj.Permissions)
	}
	if mayBeSkipped("", sj.ContinueOnError) {
		t.Errorf("job %s: continue-on-error %v", signer, sj.ContinueOnError)
	}
	var signed []string
	for _, s := range sj.Steps {
		if mayBeSkipped(s.If, s.ContinueOnError) {
			t.Errorf("job %s, step %q: if %q, continue-on-error %v: every step of the signing job must run and succeed", signer, s.Name, s.If, s.ContinueOnError)
		}
		switch {
		case strings.HasPrefix(s.Uses, "actions/download-artifact@"), isArtifact(s):
		case s.Uses != "":
			t.Errorf("job %s runs %s: it may run only minisign", signer, s.Uses)
		case s.Run == "sudo apt-get update -qq && sudo apt-get install -y -qq minisign":
		case !strings.Contains(s.Run, "minisign -S"):
			t.Errorf("job %s, step %q runs %q: the job with the key runs only minisign (installed from Ubuntu's archive)", signer, s.Name, s.Run)
		default:
			const comment = `-t "$(printf 'timestamp:%s\tfile:%s\tversion:%s' "$(date +%s)" "$f" "${TAG#v}")"`
			if !strings.Contains(s.Run, comment) || s.Env["TAG"] != "${{ github.ref_name }}" {
				t.Errorf("job %s signs without %s for TAG=${{ github.ref_name }} (the app checks the version in it): %q %v", signer, comment, s.Run, s.Env)
			}
			if !strings.Contains(s.Run, `base64 -w0 "sigs/$f.minisig" > "sigs/$f.sig"`) {
				t.Errorf("job %s does not write sigs/<file>.sig as the base64 of the signature (what the app reads): %q", signer, s.Run)
			}
			loop, _, ok := strings.Cut(s.Run, "; do")
			_, list, ok2 := strings.Cut(loop, "for f in ")
			if !ok || !ok2 {
				t.Fatalf("job %s: no for f in ...; do in %q", signer, s.Run)
			}
			signed = strings.Fields(strings.ReplaceAll(list, "\\", " "))
		}
	}
	want := slices.Sorted(maps.Values(selfupdate.DesktopUpdateFiles))
	if slices.Sort(signed); !slices.Equal(signed, want) {
		t.Errorf("job %s signs %v; /desktop/update offers %v", signer, signed, want)
	}
	for _, f := range want {
		if !slices.Contains(workflowBuiltFiles(t), f) {
			t.Errorf("%s is offered as an update but no build job hands it over", f)
		}
	}

	uploader := ""
	for jn, j := range jobs {
		if slices.ContainsFunc(j.Steps, isUpload) {
			uploader = jn
		}
	}
	if !runsAfter(jobs, uploader, signer) {
		t.Fatalf("job %s uploads before job %s has signed", uploader, signer)
	}
	uj := jobs[uploader]
	if !strings.Contains(uj.If, "needs."+signer+".result == 'success'") || mayBeSkipped("", uj.ContinueOnError) {
		t.Errorf("job %s: if %q, continue-on-error %v: it must run only after job %s succeeded", uploader, uj.If, uj.ContinueOnError, signer)
	}
	index := func(match func(workflowStep) bool) int { return slices.IndexFunc(uj.Steps, match) }
	uploads := func(file string) func(workflowStep) bool {
		return func(s workflowStep) bool {
			files, _ := s.With["files"].(string)
			return isUpload(s) && slices.Contains(strings.Fields(files), file)
		}
	}
	verify := index(func(s workflowStep) bool { return strings.Contains(s.Run, "verify-desktop-release") })
	if verify >= 0 {
		s := uj.Steps[verify]
		const cmd = `go run ./scripts/verify-desktop-release dist sigs "$TAG" clients/desktop/src-tauri`
		if strings.TrimSpace(s.Run) != cmd || s.Env["TAG"] != "${{ github.ref_name }}" || mayBeSkipped(s.If, s.ContinueOnError) {
			t.Errorf("job %s, step %q runs %q with TAG=%q, if %q, continue-on-error %v: want exactly %s with TAG=${{ github.ref_name }}, always", uploader, s.Name, s.Run, s.Env["TAG"], s.If, s.ContinueOnError, cmd)
		}
	}
	first, files, sigs := index(isUpload), index(uploads("dist/hopssh-macos-aarch64.app.tar.gz")), index(uploads("sigs/*.sig"))
	switch {
	case verify < 0:
		t.Errorf("job %s does not run verify-desktop-release", uploader)
	case verify > first:
		t.Errorf("job %s checks the signatures (step %d) after its first upload (step %d)", uploader, verify, first)
	}
	if !(files >= 0 && files < sigs) {
		t.Errorf("job %s uploads the updates (step %d), their signatures (step %d): want them in that order", uploader, files, sigs)
	}
	if got, built := workflowDesktopFiles(t), workflowBuiltFiles(t); !slices.Equal(got, built) {
		t.Errorf("job %s uploads %v; the builds hand over %v", uploader, got, built)
	}
}

// Every build of the app carries the tag's version
// (clients/desktop/scripts/set-version.mjs, TestDesktopSetVersion) before
// Tauri builds it.
func TestReleaseWorkflows_DesktopBuildsHaveTheTagsVersion(t *testing.T) {
	const setVersion = `node scripts/set-version.mjs "$TAG"`
	builds := 0
	for jn, j := range readWorkflow(t, "release-desktop.yml") {
		set := -1
		for i, s := range j.Steps {
			if strings.TrimSpace(s.Run) == setVersion {
				set = i
				if s.Env["TAG"] != "${{ github.ref_name }}" || s.WorkingDirectory != "clients/desktop" || mayBeSkipped(s.If, s.ContinueOnError) {
					t.Errorf("job %s, step %q: TAG %q, working-directory %q, if %q", jn, s.Name, s.Env["TAG"], s.WorkingDirectory, s.If)
				}
			}
			if strings.Contains(s.Run, "tauri build") || strings.Contains(s.Run, "build:dmg") {
				builds++
				if set < 0 {
					t.Errorf("job %s, step %q builds the app without %s before it", jn, s.Name, setVersion)
				}
			}
		}
	}
	if builds == 0 {
		t.Errorf("release-desktop.yml builds no app")
	}
}
