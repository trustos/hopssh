package cigate

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The promotion graph: build-main.yml builds each push to main, and a tag
// promotes that build (release.yml, release-desktop.yml, scripts/promote-check.sh).
// These checks hold the shape a promotion may ship from: the build is the push's
// alone, holds no signing secret, is stamped with the version the tag will
// have, and is attested; and a release run that can promote builds nothing.

// graphWorkflow is what the graph checks read of a workflow.
type graphWorkflow struct {
	On          map[string]any      `yaml:"on"`
	Permissions any                 `yaml:"permissions"`
	Concurrency map[string]any      `yaml:"concurrency"`
	Jobs        map[string]graphJob `yaml:"jobs"`
}

// graphJob is one job of a workflow, as the graph checks read it.
type graphJob struct {
	Name        string            `yaml:"name"`
	Needs       any               `yaml:"needs"`
	If          string            `yaml:"if"`
	Permissions map[string]string `yaml:"permissions"`
	Environment any               `yaml:"environment"`
	RunsOn      any               `yaml:"runs-on"`
	Outputs     map[string]string `yaml:"outputs"`
	Strategy    struct {
		Matrix struct {
			Include []map[string]string `yaml:"include"`
		} `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []graphStep `yaml:"steps"`
}

// graphStep is one step of a job.
type graphStep struct {
	Name string         `yaml:"name"`
	Uses string         `yaml:"uses"`
	Run  string         `yaml:"run"`
	If   string         `yaml:"if"`
	Env  map[string]any `yaml:"env"`
	With map[string]any `yaml:"with"`
}

func readGraph(t *testing.T, file string) (graphWorkflow, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), ".github", "workflows", file))
	if err != nil {
		t.Fatal(err)
	}
	var w graphWorkflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	return w, string(raw)
}

// needsOf returns the jobs a job needs.
func needsOf(v any) []string {
	switch n := v.(type) {
	case string:
		return []string{n}
	case []any:
		var out []string
		for _, x := range n {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// TestBuildMainBuildsEachPushToMainAndNothingElse: the build is the push's alone.
// It is not started by ci.yml or by a pull request, and it does not wait for CI:
// a promotion needs the push's build whatever CI did on it.
func TestBuildMainBuildsEachPushToMainAndNothingElse(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	if len(w.On) != 1 {
		t.Errorf("build-main.yml has triggers %v, want the push to main only", w.On)
	}
	push, ok := w.On["push"].(map[string]any)
	if !ok {
		t.Fatalf("build-main.yml has no push trigger: %v", w.On)
	}
	if branches := fmtList(push["branches"]); !slices.Equal(branches, []string{"main"}) {
		t.Errorf("build-main.yml builds pushes to %v, want main only", branches)
	}
}

// TestBuildMainGroupsEachRun: a run waits in a group of its own and is never
// cancelled. GitHub keeps one pending run per group and cancels the older
// pending ones, so runs of one group drop builds of main.
func TestBuildMainGroupsEachRun(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	if got := w.Concurrency["group"]; got != "build-main-${{ github.run_id }}" {
		t.Errorf("build-main.yml concurrency group is %v, want one group per run", got)
	}
	if got := w.Concurrency["cancel-in-progress"]; got != false {
		t.Errorf("build-main.yml cancel-in-progress is %v, want false", got)
	}
}

// TestBuildMainHoldsNoSigningSecret: the build of main gets no secret but its own
// token, and no environment: the signing keys and Apple's certificate are
// released only to a tag, through release-signing.
func TestBuildMainHoldsNoSigningSecret(t *testing.T) {
	w, raw := readGraph(t, "build-main.yml")
	for _, m := range regexp.MustCompile(`secrets\.([A-Za-z0-9_]+)`).FindAllStringSubmatch(raw, -1) {
		if m[1] != "GITHUB_TOKEN" {
			t.Errorf("build-main.yml reads secrets.%s: a build of main holds no signing secret", m[1])
		}
	}
	if strings.Contains(raw, "environment:") {
		t.Error("build-main.yml has an environment: only the signing jobs of a tag have one")
	}
	for name, j := range w.Jobs {
		if j.Environment != nil {
			t.Errorf("build-main.yml job %s has an environment: only the signing jobs of a tag have one", name)
		}
	}
	if !slices.Equal(permissionKeys(w.Permissions), []string{"contents"}) {
		t.Errorf("build-main.yml's top-level permissions are %v, want contents only", w.Permissions)
	}
}

// TestBuildMainKeepsEveryUploadFourteenDays: the artifacts a promotion reads are
// kept 14 days (promote-check.sh refuses an expired build, and the tag then
// builds the release itself).
func TestBuildMainKeepsEveryUploadFourteenDays(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	uploads := 0
	for name, j := range w.Jobs {
		for _, st := range j.Steps {
			if !strings.HasPrefix(st.Uses, "actions/upload-artifact") {
				continue
			}
			uploads++
			if got := st.With["retention-days"]; fmtInt(got) != "14" {
				t.Errorf("build-main.yml job %s uploads %v with retention-days %v, want 14", name, st.With["name"], got)
			}
		}
	}
	if uploads < 7 {
		t.Errorf("build-main.yml has %d uploads: the frontend, the binaries, the desktop files and the two manifests are expected", uploads)
	}
}

// TestBuildMainStampsThePredictedVersion: the files carry the version the next
// patch release gets, predicted by the release tool's own bump (scripts/next-tag).
// On main the ref is "main": a file stamped from it would carry no version.
func TestBuildMainStampsThePredictedVersion(t *testing.T) {
	w, raw := readGraph(t, "build-main.yml")
	if strings.Contains(raw, "github.ref_name") {
		t.Error("build-main.yml reads github.ref_name: on main that is \"main\", not the version")
	}
	if !strings.Contains(raw, "go run -mod=mod ./scripts/next-tag") {
		t.Error("build-main.yml does not predict the version with scripts/next-tag")
	}
	for name, j := range w.Jobs {
		if name == "predict" {
			continue
		}
		if !slices.Contains(needsOf(j.Needs), "predict") && name != "frontend" && name != "manifest" {
			t.Errorf("build-main.yml job %s does not need predict: it cannot stamp the version", name)
		}
	}
}

// TestBuildMainHasOneMacJob: a push to main starts one Mac job, this one: ci.yml
// starts none on a push (TestPushStartsNoMacJob). It is the build of main that a
// release promotes.
func TestBuildMainHasOneMacJob(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	var mac []string
	for name, j := range w.Jobs {
		if strings.Contains(fmtAny(j.RunsOn), "macos") {
			mac = append(mac, name)
		}
	}
	if !slices.Equal(mac, []string{"build-mac"}) {
		t.Errorf("build-main.yml runs %v on Mac runners, want build-mac only", mac)
	}
}

// The manifests of a build of main are two, one per group a tag can promote, so a
// group that did not build is never the other's reason to build in full. The
// binaries' manifest (job manifest) covers the Go binaries and the image: it is
// made when they all passed. The desktop manifest (job desktop-manifest) covers the
// desktop files: it is made when the Mac build passed, and the informational
// Windows and Linux jobs may fail. Each is attested by this workflow, which the
// tag verifies (promote-check.sh).

// manifestJobs are the names of the two manifest jobs, and the artifacts each
// uploads. promote-check.sh reads each group's manifest by its artifact name and
// waits for its job by the job's name; TestEachGroupsManifestIsTheOneItsJobUploads
// holds the two to each other.
var manifestJobs = map[string]struct{ job, artifact string }{
	"manifest":         {job: "Manifest of the build", artifact: "build-manifest"},
	"desktop-manifest": {job: "Manifest of the desktop build", artifact: "build-manifest-desktop"},
}

// TestBinaryManifestCoversEveryGoBuild: the binaries' manifest is made only when the
// Go binaries and the image passed, and after every build of them. Nothing of the
// desktop is a reason for it to wait or to skip.
func TestBinaryManifestCoversEveryGoBuild(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	m, ok := w.Jobs["manifest"]
	if !ok {
		t.Fatal("build-main.yml has no manifest job")
	}
	if m.Name != manifestJobs["manifest"].job {
		t.Errorf("the manifest job is named %q, want %q: promote-check.sh waits for that name", m.Name, manifestJobs["manifest"].job)
	}
	needs := needsOf(m.Needs)
	for _, want := range []string{"predict", "build-go", "docker"} {
		if !slices.Contains(needs, want) {
			t.Errorf("manifest does not need %s: its digests would miss that build", want)
		}
	}
	for _, desk := range []string{"build-mac", "build-windows", "build-linux"} {
		if slices.Contains(needs, desk) {
			t.Errorf("manifest needs %s: a desktop job holds up the binaries' manifest, and so the tag", desk)
		}
	}
	for _, want := range []string{"build-go", "docker"} {
		if !strings.Contains(norm(m.If), want+".result=='success'") {
			t.Errorf("manifest runs without %s passing: if: %q", want, m.If)
		}
	}
	if strings.Contains(m.If, "build-mac") || strings.Contains(m.If, "windows") || strings.Contains(m.If, "linux") {
		t.Errorf("manifest's if: %q depends on a desktop job", m.If)
	}
	if m.Permissions["id-token"] != "write" || m.Permissions["attestations"] != "write" {
		t.Errorf("manifest permissions %v: the attestations need id-token and attestations write", m.Permissions)
	}
	attested := false
	for _, st := range m.Steps {
		if strings.HasPrefix(st.Uses, "actions/attest-build-provenance") && fmtAny(st.With["subject-path"]) == "dist/**/*" {
			attested = true
		}
	}
	if !attested {
		t.Error("manifest does not attest the files (actions/attest-build-provenance on dist/**/*)")
	}
	if d := w.Jobs["docker"].Outputs["digest"]; d == "" {
		t.Error("docker has no digest output: the manifest and the tag's retag name the image by it")
	}
}

// TestDesktopManifestCoversEveryDesktopBuild: the desktop manifest is made when the
// macOS build passed (the desktop group cannot go without its files). The Windows
// and Linux jobs are informational: the manifest covers them, and waits for them
// to finish, but does not need them to pass.
func TestDesktopManifestCoversEveryDesktopBuild(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	m, ok := w.Jobs["desktop-manifest"]
	if !ok {
		t.Fatal("build-main.yml has no desktop-manifest job")
	}
	if m.Name != manifestJobs["desktop-manifest"].job {
		t.Errorf("the desktop manifest job is named %q, want %q: promote-check.sh waits for that name", m.Name, manifestJobs["desktop-manifest"].job)
	}
	needs := needsOf(m.Needs)
	for _, want := range []string{"predict", "build-mac", "build-windows", "build-linux"} {
		if !slices.Contains(needs, want) {
			t.Errorf("desktop-manifest does not need %s", want)
		}
	}
	if !strings.Contains(norm(m.If), "build-mac.result=='success'") {
		t.Errorf("desktop-manifest runs without build-mac passing: if: %q", m.If)
	}
	if strings.Contains(m.If, "windows") || strings.Contains(m.If, "linux") {
		t.Errorf("desktop-manifest's if: %q depends on an informational desktop job", m.If)
	}
	if m.Permissions["id-token"] != "write" || m.Permissions["attestations"] != "write" {
		t.Errorf("desktop-manifest permissions %v: the attestations need id-token and attestations write", m.Permissions)
	}
	for _, st := range m.Steps {
		if strings.HasPrefix(st.Uses, "actions/attest-build-provenance") && fmtAny(st.With["subject-path"]) == "dist/**/*" {
			return
		}
	}
	t.Error("desktop-manifest does not attest the desktop files (actions/attest-build-provenance on dist/**/*)")
}

// TestEachGroupsManifestIsTheOneItsJobUploads: promote-check.sh reads each group's
// manifest by the artifact name of its job, and waits for that job by its name; the
// release tool waits for the server job by its name too (internal/release). A rename
// in one place alone leaves a promotion refused, and the tag then builds the group in
// full. An artifact name starts with neither group's prefix, so the group downloads
// (binaries-*, desktop-*) never take a manifest for a file.
func TestEachGroupsManifestIsTheOneItsJobUploads(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "promote-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range manifestJobs {
		j, ok := w.Jobs[key]
		if !ok {
			t.Fatalf("build-main.yml has no %s job", key)
		}
		uploaded := ""
		for _, st := range j.Steps {
			if strings.HasPrefix(st.Uses, "actions/upload-artifact") {
				uploaded = fmtAny(st.With["name"])
			}
		}
		if uploaded != want.artifact {
			t.Errorf("%s uploads %q, want %q", key, uploaded, want.artifact)
		}
		if j.Name != want.job {
			t.Errorf("%s is named %q, want %q", key, j.Name, want.job)
		}
		if strings.HasPrefix(uploaded, "binaries-") || strings.HasPrefix(uploaded, "desktop-") {
			t.Errorf("%s's artifact %q starts with a group's prefix: the group's downloads would take it for a file", key, uploaded)
		}
		// promote-check.sh: the group's line names its job and its artifact.
		group := map[string]string{"manifest": "binaries", "desktop-manifest": "desktop"}[key]
		line := fmt.Sprintf(`%s) job="%s" manifest_art=%s ;;`, group, want.job, want.artifact)
		if !strings.Contains(string(script), line) {
			t.Errorf("promote-check.sh has no line %q: the %s group would wait for another job or read another manifest", line, group)
		}
	}
	release, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "release", "runs.go"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `serverManifestJob = "` + manifestJobs["manifest"].job + `"`; !strings.Contains(string(release), want) {
		t.Errorf("internal/release/runs.go does not have %s: the release waits for the server build by that job's name", want)
	}
}

// TestBuildMainAttestsTheManifests: each manifest names what the tag checks: the
// binaries' manifest the image digest that docker-retag pushes, the desktop one the
// desktop files. Each is attested as the files are; promote-check.sh verifies it.
func TestBuildMainAttestsTheManifests(t *testing.T) {
	w, _ := readGraph(t, "build-main.yml")
	for _, key := range []string{"manifest", "desktop-manifest"} {
		attested := false
		for _, st := range w.Jobs[key].Steps {
			if strings.HasPrefix(st.Uses, "actions/attest-build-provenance") && fmtAny(st.With["subject-path"]) == "manifest/MANIFEST" {
				attested = true
			}
		}
		if !attested {
			t.Errorf("%s does not attest manifest/MANIFEST: the tag checks that attestation", key)
		}
	}
}

// fmtList and fmtInt read the values yaml gives a list or a number.
func fmtList(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		out = append(out, fmtAny(x))
	}
	return out
}

func fmtInt(v any) string { return fmtAny(v) }

func fmtAny(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// permissionKeys returns the scopes of a top-level permissions value that is a map.
func permissionKeys(v any) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// requireFullOnly fails unless the job runs only in mode full: it needs the
// locate job and its if: says so. Its builds are then never queued for a tag
// that promotes.
func requireFullOnly(t *testing.T, file, name string) {
	t.Helper()
	w, _ := readGraph(t, file)
	j, ok := w.Jobs[name]
	if !ok {
		t.Fatalf("%s has no job %s", file, name)
	}
	if !slices.Contains(needsOf(j.Needs), "locate") {
		t.Errorf("%s job %s does not need locate: it would build for a tag that promotes", file, name)
	}
	if !strings.Contains(norm(j.If), "needs.locate.outputs.mode!='promote'") {
		t.Errorf("%s job %s has if: %q: it must run only when locate did not promote", file, name, j.If)
	}
}

// TestTagPathBuildsOnlyWhenItCannotPromote: frontend, build and docker of a tag
// are built here only in mode full; a promoted tag queues no Mac, Windows or
// Linux runner for them.
func TestTagPathBuildsOnlyWhenItCannotPromote(t *testing.T) {
	for _, job := range []string{"frontend", "build", "docker"} {
		requireFullOnly(t, "release.yml", job)
	}
	w, _ := readGraph(t, "release.yml")
	if !strings.Contains(fmtAny(w.Jobs["build"].RunsOn), "matrix.runner") {
		t.Error("release.yml job build no longer picks its runner per target: the macOS builds are in it")
	}
}

// TestLocateOnlyReads: the locate job reads the build of main and its artifacts,
// and writes nothing: the tag's write (release) and signing jobs are the only
// ones that do.
func TestLocateOnlyReads(t *testing.T) {
	w, _ := readGraph(t, "release.yml")
	loc, ok := w.Jobs["locate"]
	if !ok {
		t.Fatal("release.yml has no locate job")
	}
	want := map[string]string{"actions": "read", "attestations": "read", "contents": "read"}
	if !maps.Equal(loc.Permissions, want) {
		t.Errorf("locate permissions are %v, want %v", loc.Permissions, want)
	}
	for name, j := range w.Jobs {
		for scope, level := range j.Permissions {
			if level == "write" && name != "release" && name != "docker" && name != "docker-retag" {
				t.Errorf("release.yml job %s has %s: write", name, scope)
			}
		}
	}
}

// TestSignHoldsNoPermissionAndWaitsForTheGate: sign signs the files the build or
// the promotion made, with no token permission at all (permissions: {}). It runs
// once locate and either the build or a promotion did, and once CI's gate passed:
// it holds the release signing key, so it does not use it for a commit CI has not
// passed. The release waits for it too, so nothing signed is uploaded before that.
func TestSignHoldsNoPermissionAndWaitsForTheGate(t *testing.T) {
	w, _ := readGraph(t, "release.yml")
	s := w.Jobs["sign"]
	if s.Permissions == nil || len(s.Permissions) != 0 {
		t.Errorf("sign permissions are %v, want {} (no token permission)", s.Permissions)
	}
	for _, want := range []string{"locate", "build", "gate"} {
		if !slices.Contains(needsOf(s.Needs), want) {
			t.Errorf("sign does not need %s", want)
		}
	}
	cond := norm(s.If)
	for _, want := range []string{
		"needs.locate.result=='success'",
		"needs.locate.outputs.mode=='promote'",
		"needs.build.result=='success'",
		"needs.gate.result=='success'",
	} {
		if !strings.Contains(cond, want) {
			t.Errorf("sign's if: %q does not require %s", s.If, want)
		}
	}
	rel := needsOf(w.Jobs["release"].Needs)
	if len(rel) != 2 || !slices.Contains(rel, "sign") || !slices.Contains(rel, "gate") {
		t.Errorf("release needs %v, want sign and gate: it uploads only what sign signed, and only once the gate passed", rel)
	}
}

// TestSignInstallsMinisignFromTheIndexFirst: sign installs minisign from the
// runner's package index as it is, and refreshes the index only when that install
// fails: the image's index carries minisign (ci.yml installs it the same way), and a
// refresh on every release is time spent for nothing.
func TestSignInstallsMinisignFromTheIndexFirst(t *testing.T) {
	w, _ := readGraph(t, "release.yml")
	run := ""
	for _, st := range w.Jobs["sign"].Steps {
		if strings.Contains(st.Run, "apt-get install") && strings.Contains(st.Run, "minisign") {
			run = st.Run
		}
	}
	if run == "" {
		t.Fatal("sign installs no minisign")
	}
	if !strings.Contains(run, "apt-get install -y -qq minisign") {
		t.Errorf("sign's install is %q, want apt-get install -y -qq minisign", run)
	}
	fallback := strings.Index(run, "||")
	if fallback < 0 {
		t.Errorf("sign's minisign install has no fallback: a stale index would fail the release at sign (%q)", run)
	}
	if upd := strings.Index(run, "apt-get update"); upd >= 0 && (fallback < 0 || upd < fallback) {
		t.Errorf("sign refreshes the package index before it installs minisign (%q): the refresh is the fallback of a failed install", run)
	}
}

// transitiveNeeds returns every job the job needs, directly or through others.
func transitiveNeeds(w graphWorkflow, job string) []string {
	var out []string
	var walk func(string)
	walk = func(name string) {
		for _, d := range needsOf(w.Jobs[name].Needs) {
			if !slices.Contains(out, d) {
				out = append(out, d)
				walk(d)
			}
		}
	}
	walk(job)
	return out
}

// requireSucceeded fails unless the job needs each of deps and its if: requires
// each to have succeeded (succeededProblems). A job whose if: has !cancelled()
// runs after a failed dependency unless it tests the result itself, so it is
// held to that here.
func requireSucceeded(t *testing.T, file, name string, deps ...string) {
	t.Helper()
	w, _ := readGraph(t, file)
	j, ok := w.Jobs[name]
	if !ok {
		t.Fatalf("%s has no job %s", file, name)
	}
	for _, p := range succeededProblems(j, deps...) {
		t.Errorf("%s job %s: %s", file, name, p)
	}
}

// succeededProblems lists what lets a job run when one of deps did not succeed.
// Each dep must be a conjunct of the if: (split on &&) whose result is success,
// and the if: may not use || or stand for always(), failure() or cancelled().
// Those let the job run after a failed or skipped need. !cancelled() is the one
// status function it may have: it stops GitHub from adding success() to the
// condition, and the conjuncts test the results.
func succeededProblems(j graphJob, deps ...string) []string {
	var out []string
	cond := strings.TrimSuffix(strings.TrimPrefix(norm(j.If), "${{"), "}}")
	conjuncts := strings.Split(cond, "&&")
	for _, d := range deps {
		if !slices.Contains(needsOf(j.Needs), d) {
			out = append(out, fmt.Sprintf("does not need %s (needs %v)", d, needsOf(j.Needs)))
		}
		if !slices.Contains(conjuncts, "needs."+d+".result=='success'") {
			out = append(out, fmt.Sprintf("has if: %q, which does not require %s to have succeeded", j.If, d))
		}
	}
	rest := strings.ReplaceAll(cond, "!cancelled()", "")
	for _, f := range []string{"||", "always()", "failure()", "cancelled()"} {
		if strings.Contains(rest, f) {
			out = append(out, fmt.Sprintf("has if: %q, which uses %s: the job runs after a failed or skipped need", j.If, f))
		}
	}
	return out
}

// TestSucceededProblemsRejectAnAlternative: an if: that can run after a failed
// need is reported, and the one the release job has is not. The release gate
// (requireSucceeded) reads the real files; this checks the rule on shapes.
func TestSucceededProblemsRejectAnAlternative(t *testing.T) {
	cases := []struct {
		name string
		cond string
		want bool // a problem is reported
	}{
		{"the release job's condition", "${{ !cancelled() && needs.sign.result == 'success' && needs.gate.result == 'success' }}", false},
		{"a dep not tested", "${{ !cancelled() && needs.sign.result == 'success' }}", true},
		{"no condition at all", "", true},
		{"an alternative with always()", "${{ !cancelled() && needs.sign.result == 'success' && needs.gate.result == 'success' || always() }}", true},
		{"failure() in front", "${{ failure() || needs.sign.result == 'success' && needs.gate.result == 'success' }}", true},
		{"a status function other than !cancelled()", "${{ cancelled() && needs.sign.result == 'success' && needs.gate.result == 'success' }}", true},
	}
	for _, c := range cases {
		j := graphJob{If: c.cond, Needs: []any{"sign", "gate"}}
		problems := succeededProblems(j, "sign", "gate")
		if got := len(problems) > 0; got != c.want {
			t.Errorf("%s: problems %v, want a problem: %v", c.name, problems, c.want)
		}
	}
}

// writesToReleaseOrImage reports whether a job writes to the release, the image
// or latest: a token with write access, or a step that uploads a release file,
// pushes an image, or marks a release latest.
func writesToReleaseOrImage(j graphJob) bool {
	for _, level := range j.Permissions {
		if level == "write" {
			return true
		}
	}
	for _, st := range j.Steps {
		switch {
		case strings.HasPrefix(st.Uses, "softprops/action-gh-release"):
			return true
		case strings.HasPrefix(st.Uses, "docker/build-push-action") && fmtAny(st.With["push"]) == "true":
			return true
		case strings.Contains(st.Run, "imagetools create"), strings.Contains(st.Run, "release-mark-latest.sh"):
			return true
		}
	}
	return false
}

// signingKey matches the secrets the release signs or notarizes with: the Apple
// certificate and notary credentials (APPLE_*), and the update and checksum keys
// (HOPSSH_*).
var signingKey = regexp.MustCompile(`secrets\.(APPLE_|HOPSSH_)`)

// usesSigningKey: the job is in the release-signing environment, or one of its
// steps passes a signing secret in its env or with. A step that only tests a
// secret for presence (preflight's run) does not use it.
func usesSigningKey(j graphJob) bool {
	if strings.Contains(fmtAny(j.Environment), "release-signing") {
		return true
	}
	for _, st := range j.Steps {
		for _, m := range []map[string]any{st.Env, st.With} {
			for _, v := range m {
				if signingKey.MatchString(fmtAny(v)) {
					return true
				}
			}
		}
	}
	return false
}

// TestWritesAndSigningNeedTheGate: a job that writes to the release, the image or
// latest, or holds a signing key, needs CI's gate, and a condition that runs it
// after a failed dependency (an always(), !cancelled() or failure() in its if:)
// must test the gate's result. Only the builds that hold no key run beside the
// gate: they write and sign nothing.
func TestWritesAndSigningNeedTheGate(t *testing.T) {
	for _, file := range []string{"release.yml", "release-desktop.yml"} {
		w, _ := readGraph(t, file)
		for name, j := range w.Jobs {
			if !writesToReleaseOrImage(j) && !usesSigningKey(j) {
				continue
			}
			if !slices.Contains(needsOf(j.Needs), "gate") {
				t.Errorf("%s job %s writes to the release, the image or latest, or holds a signing key, and does not need gate", file, name)
			}
			cond := norm(j.If)
			for _, f := range []string{"always()", "!cancelled()", "failure()"} {
				if strings.Contains(cond, f) && !strings.Contains(cond, "needs.gate.result=='success'") {
					t.Errorf("%s job %s has if: %q, which runs it after a failed gate", file, name, j.If)
				}
			}
		}
	}
}

// TestPromotedFilesAreUploadedForSign: a promotion re-uploads the binaries it
// verified as binaries-promoted, which sign reads with its binaries-* pattern,
// and only when locate promoted.
func TestPromotedFilesAreUploadedForSign(t *testing.T) {
	w, _ := readGraph(t, "release.yml")
	found := false
	for _, st := range w.Jobs["locate"].Steps {
		if !strings.HasPrefix(st.Uses, "actions/upload-artifact") {
			continue
		}
		found = true
		if fmtAny(st.With["name"]) != "binaries-promoted" {
			t.Errorf("locate uploads %v, want binaries-promoted (sign reads binaries-*)", st.With["name"])
		}
		if !strings.Contains(norm(st.If), "steps.check.outputs.mode=='promote'") {
			t.Errorf("the promoted binaries are uploaded if: %q: only a promotion uploads them", st.If)
		}
	}
	if !found {
		t.Error("locate uploads nothing: a promotion would have no binaries for sign")
	}
}

// TestDockerRetagIsTheDockerJobOfAPromotion: imagePushed (internal/release) finds
// the image's job by its name, docker, and checks it passed. A promoted tag's
// job has that name, and retags the digest build-main pushed.
func TestDockerRetagIsTheDockerJobOfAPromotion(t *testing.T) {
	w, raw := readGraph(t, "release.yml")
	j, ok := w.Jobs["docker-retag"]
	if !ok {
		t.Fatal("release.yml has no docker-retag job")
	}
	if j.Name != "docker" {
		t.Errorf("docker-retag is named %q, want docker: imagePushed looks for that name", j.Name)
	}
	if !slices.Contains(needsOf(j.Needs), "locate") || !slices.Contains(needsOf(j.Needs), "gate") {
		t.Errorf("docker-retag needs %v, want locate and gate", needsOf(j.Needs))
	}
	if !strings.Contains(norm(j.If), "needs.locate.outputs.mode=='promote'") {
		t.Errorf("docker-retag has if: %q, want promote only", j.If)
	}
	if !strings.Contains(raw, "imagetools create") || !strings.Contains(raw, "ghcr.io/trustos/hopssh-build@$DIGEST") {
		t.Error("docker-retag does not tag the image by its digest from hopssh-build (docker buildx imagetools create ...@$DIGEST)")
	}
}

// TestBuildMainPushesToThePrivatePackage: the image of a build of main is pushed
// to hopssh-build, a private package, and never to hopssh, the public one. A
// build of main has passed no test gate yet: its sha- image must not be pullable
// by anyone, and only a tag that passed the gate retags it into hopssh.
func TestBuildMainPushesToThePrivatePackage(t *testing.T) {
	_, raw := readGraph(t, "build-main.yml")
	if public := regexp.MustCompile(`ghcr\.io/trustos/hopssh(:|@|\s|$)`); public.MatchString(raw) {
		t.Error("build-main.yml names the public image ghcr.io/trustos/hopssh: a build of main is pushed to hopssh-build")
	}
	if !strings.Contains(raw, "ghcr.io/trustos/hopssh-build:sha-${{ github.sha }}") {
		t.Error("build-main.yml does not push ghcr.io/trustos/hopssh-build:sha-<commit>")
	}
}

// TestDesktopTagPathBuildsOnlyWhenItCannotPromote: the desktop files of a tag are
// built here only in mode full. A promoted tag queues no Mac or Windows or Linux
// runner for them.
func TestDesktopTagPathBuildsOnlyWhenItCannotPromote(t *testing.T) {
	for _, job := range []string{"build-macos", "build-windows", "build-linux"} {
		requireFullOnly(t, "release-desktop.yml", job)
	}
}

// TestDesktopSignWaitsForTheGate: sign-desktop signs what the build or the
// promotion made, with no token permission. It holds the update key, so it waits
// for CI's gate as the release's own signing does (TestSignHoldsNoPermissionAndWaitsForTheGate).
// The audit gates only publish-desktop (TestDesktopReleaseRunsTheFullGate in
// workflow_test.go).
func TestDesktopSignWaitsForTheGate(t *testing.T) {
	w, _ := readGraph(t, "release-desktop.yml")
	s := w.Jobs["sign-desktop"]
	for _, want := range []string{"locate", "gate", "build-macos", "build-windows", "build-linux"} {
		if !slices.Contains(needsOf(s.Needs), want) {
			t.Errorf("sign-desktop does not need %s", want)
		}
	}
	cond := norm(s.If)
	for _, want := range []string{
		"needs.locate.result=='success'",
		"needs.locate.outputs.mode=='promote'",
		"needs.build-macos.result=='success'",
		"needs.gate.result=='success'",
	} {
		if !strings.Contains(cond, want) {
			t.Errorf("sign-desktop's if: %q does not require %s", s.If, want)
		}
	}
	if s.Permissions == nil || len(s.Permissions) != 0 {
		t.Errorf("sign-desktop permissions are %v, want {} (no token permission)", s.Permissions)
	}
}

// TestDesktopLocateOnlyReads: the desktop locate reads the build of main and its
// artifacts, and writes nothing.
func TestDesktopLocateOnlyReads(t *testing.T) {
	w, _ := readGraph(t, "release-desktop.yml")
	loc, ok := w.Jobs["locate"]
	if !ok {
		t.Fatal("release-desktop.yml has no locate job")
	}
	want := map[string]string{"actions": "read", "attestations": "read", "contents": "read"}
	if !maps.Equal(loc.Permissions, want) {
		t.Errorf("locate permissions are %v, want %v", loc.Permissions, want)
	}
	if !slices.Contains(needsOf(loc.Needs), "preflight") {
		t.Error("locate does not need preflight: it reads whether Apple's secrets are set")
	}
	found := false
	for _, st := range loc.Steps {
		if strings.HasPrefix(st.Uses, "actions/upload-artifact") {
			found = true
			if fmtAny(st.With["name"]) != "desktop-promoted" || !strings.Contains(norm(st.If), "steps.check.outputs.mode=='promote'") {
				t.Errorf("locate's upload is %v if %q, want desktop-promoted on a promotion", st.With["name"], st.If)
			}
		}
	}
	if !found {
		t.Error("locate uploads no desktop files: a promotion would have none for sign-desktop")
	}
}

// TestDesktopAuditIsThePinnedBinary: the release's audit installs the same
// cargo-audit as ci.yml, the release binary whose checksum is checked, and never
// builds it from source; the pinned version is the Makefile's.
func TestDesktopAuditIsThePinnedBinary(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), ".github", "workflows", "release-desktop.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "cargo install") {
		t.Error("release-desktop.yml runs cargo install: the audit's tool is the pinned release binary")
	}
	ver := makeVar(t, "CARGO_AUDIT_VERSION")
	archive := "cargo-audit-x86_64-unknown-linux-gnu-v" + ver + ".tgz"
	if !strings.Contains(text, "rustsec/rustsec/releases/download/cargo-audit/v"+ver+"/") || !strings.Contains(text, archive) {
		t.Errorf("release-desktop.yml does not download %s from rustsec's release", archive)
	}
	if !regexp.MustCompile(`[0-9a-f]{64}  `+regexp.QuoteMeta(archive)).MatchString(text) || !strings.Contains(text, "sha256sum -c") {
		t.Errorf("release-desktop.yml does not check the SHA-256 of %s", archive)
	}
	w, _ := readGraph(t, "release-desktop.yml")
	steps := w.Jobs["desktop-audit"].Steps
	installAt, auditAt := -1, -1
	for i, st := range steps {
		if strings.Contains(st.Run, "sha256sum -c") {
			installAt = i
		}
		if strings.Contains(st.Run, "make desktop-audit") {
			auditAt = i
		}
	}
	if installAt < 0 || auditAt < 0 || installAt > auditAt {
		t.Errorf("desktop-audit installs the tool at step %d and audits at step %d: the install must come first", installAt, auditAt)
	}
}

// TestTagRunsAreNotCancelled: a tag's runs of one workflow queue behind each
// other and none is cancelled. A second run of the same tag waits for the first,
// so two releases of one tag never race for the signing approval.
func TestTagRunsAreNotCancelled(t *testing.T) {
	for _, file := range []string{"release.yml", "release-desktop.yml"} {
		w, _ := readGraph(t, file)
		group, _ := w.Concurrency["group"].(string)
		if !strings.Contains(group, "github.ref_name") || !strings.Contains(group, "github.workflow") {
			t.Errorf("%s concurrency group is %q: it must be per workflow and tag", file, group)
		}
		if w.Concurrency["cancel-in-progress"] != false {
			t.Errorf("%s cancel-in-progress is %v, want false", file, w.Concurrency["cancel-in-progress"])
		}
	}
}

// TestReleaseWorkflowsDefaultToReadOnly: the top level of each release workflow
// grants contents: read and nothing else. A job with no permissions of its own
// (the builds, which run npm, cargo, Go modules and third-party actions) gets
// that, so none of them can write to the release. release-desktop.yml lost the
// block in PR B and no check noticed.
func TestReleaseWorkflowsDefaultToReadOnly(t *testing.T) {
	for _, file := range []string{"release.yml", "release-desktop.yml", "build-main.yml"} {
		w, _ := readGraph(t, file)
		perms, ok := w.Permissions.(map[string]any)
		if !ok || len(perms) != 1 || perms["contents"] != "read" {
			t.Errorf("%s top-level permissions are %v, want contents: read only", file, w.Permissions)
		}
	}
}

// The archive copies of the desktop group: the find and cp lines of the collect
// steps of build-main.yml and release-desktop.yml name each kind of bundle they
// copy to archive/. promote-check.sh must accept every kind, or the tag builds
// the desktop group in full, silently (the RPM copies, hopssh-<version>.rpm, were
// refused by a pattern that knew only hopssh_).
var (
	collectFind    = regexp.MustCompile(`find "\$BUNDLE/[a-z]+" -name "\*(?:-setup)?\.(\w+)"`)
	collectCopyDMG = regexp.MustCompile(`cp "\$BUNDLE"/dmg/hopssh_\*_\w+\.(\w+) "\$OUT/archive/"`)
	archiveAlt     = regexp.MustCompile(`archive/hopssh\[-_\]\[\^/\]\+\\\.\(([^)]*)\)`)
)

func TestDesktopArchiveKindsArePromoted(t *testing.T) {
	kinds := map[string]bool{}
	for _, file := range []string{"build-main.yml", "release-desktop.yml"} {
		_, raw := readGraph(t, file)
		for _, m := range collectFind.FindAllStringSubmatch(raw, -1) {
			kinds[m[1]] = true
		}
		for _, m := range collectCopyDMG.FindAllStringSubmatch(raw, -1) {
			kinds[m[1]] = true
		}
	}
	for _, want := range []string{"AppImage", "deb", "dmg", "exe", "msi", "rpm"} {
		if !kinds[want] {
			t.Fatalf("the collect steps copy no .%s to archive/ (found %v): the scan is out of date", want, slices.Sorted(maps.Keys(kinds)))
		}
	}
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "promote-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := archiveAlt.FindSubmatch(script)
	if m == nil {
		t.Fatal("promote-check.sh has no archive/hopssh[-_][^/]+.(kinds) pattern for the desktop names")
	}
	allowed := strings.Split(string(m[1]), "|")
	for kind := range kinds {
		if !slices.Contains(allowed, kind) {
			t.Errorf("the collect steps copy a .%s to archive/, and promote-check.sh does not accept it (allowed: %v)", kind, allowed)
		}
	}
}

// The names a promotion takes from build-main.yml are the names promote-check.sh
// holds a build's files to. A rename in one place alone (a build line, a collect
// step, an upload path, a loop of the script) leaves the promotion refused, and
// the tag then builds the release in full: nothing says why. These checks read
// both sides and compare them.

// promotedArch is the arch of a desktop file name, as a collect step or an
// upload path writes it: each matrix's own value, written here as <arch>.
var promotedArch = regexp.MustCompile(`\$\{ARCH\}|\$\{\{ matrix\.tauri_arch \}\}`)

// collectedName is a file a collect step writes into the output folder, or copies
// from the Mac bundle's dmg folder under its own name.
var collectedName = regexp.MustCompile(`"\$(?:OUT/|BUNDLE/dmg/)(hopssh-[^"]+)"`)

// desktopAcceptedPattern is the pattern promote-check.sh takes the desktop names
// it does not expect from (its grep -vxE of the desktop names).
var desktopAcceptedPattern = regexp.MustCompile(`grep -vxE '([^']*hopssh[^']*)'`)

// loopNames returns the names of the for loop of promote-check.sh that starts
// with first: the names the release expects of a group.
func loopNames(t *testing.T, script, first string) []string {
	t.Helper()
	for _, m := range regexp.MustCompile(`for f in ([^;]+); do`).FindAllStringSubmatch(script, -1) {
		words := strings.Fields(strings.ReplaceAll(m[1], `\`, " "))
		if len(words) > 0 && words[0] == first {
			return words
		}
	}
	t.Fatalf("promote-check.sh has no loop over the names that starts with %s", first)
	return nil
}

// goBinaryNames returns the Go binaries build-main.yml builds: an agent and a
// server for each target of build-go's matrix (the darwin ones included: they are
// cross-built on Linux). Each build line must name them so; if a line does not,
// the names it makes are not the ones checked, and the test fails.
func goBinaryNames(t *testing.T, w graphWorkflow, raw string) []string {
	t.Helper()
	for _, line := range []string{
		`-o "hop-agent-${GOOS}-${GOARCH}${EXT}"`,
		`-o "hop-server-${GOOS}-${GOARCH}${EXT}"`,
		`EXT=".exe"`,
	} {
		if !strings.Contains(raw, line) {
			t.Errorf("build-main.yml has no build line %s: the Go binaries are not named as checked here", line)
		}
	}
	var names []string
	for _, row := range w.Jobs["build-go"].Strategy.Matrix.Include {
		ext := ""
		if row["goos"] == "windows" {
			ext = ".exe"
		}
		names = append(names, "hop-agent-"+row["goos"]+"-"+row["goarch"]+ext, "hop-server-"+row["goos"]+"-"+row["goarch"]+ext)
	}
	return names
}

// desktopNames returns the desktop files build-main.yml writes (its collect
// steps) and the files its desktop artifacts upload, each sorted, without repeats.
func desktopNames(w graphWorkflow) (written, uploaded []string) {
	for _, j := range w.Jobs {
		for _, st := range j.Steps {
			if strings.HasPrefix(st.Name, "Collect the files") {
				for _, m := range collectedName.FindAllStringSubmatch(st.Run, -1) {
					written = append(written, promotedArch.ReplaceAllString(m[1], "<arch>"))
				}
			}
			if strings.HasPrefix(st.Uses, "actions/upload-artifact") && strings.HasPrefix(fmtAny(st.With["name"]), "desktop-") {
				for _, p := range strings.Split(fmtAny(st.With["path"]), "\n") {
					rest, ok := strings.CutPrefix(strings.TrimSpace(p), "clients/desktop/out/")
					if ok && !strings.HasSuffix(rest, "/") {
						uploaded = append(uploaded, promotedArch.ReplaceAllString(rest, "<arch>"))
					}
				}
			}
		}
	}
	return sortedSet(written), sortedSet(uploaded)
}

// sortedSet returns xs sorted, without repeats.
func sortedSet(xs []string) []string {
	s := slices.Clone(xs)
	slices.Sort(s)
	return slices.Compact(s)
}

// TestPromotedNamesAreTheOnesBuildMainWrites: the Go binaries build-main.yml
// builds are the twelve promote-check.sh requires, and the desktop files its
// collect steps write are the ones its desktop artifacts upload. The release
// accepts each uploaded desktop name, and the macOS files it cannot go without
// are among them.
func TestPromotedNamesAreTheOnesBuildMainWrites(t *testing.T) {
	w, raw := readGraph(t, "build-main.yml")
	scriptBytes, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "promote-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(scriptBytes)

	built := sortedSet(goBinaryNames(t, w, raw))
	if want := sortedSet(loopNames(t, script, "hop-agent-linux-amd64")); !slices.Equal(built, want) {
		t.Errorf("build-main.yml builds %v, but promote-check.sh holds the release to %v", built, want)
	}

	written, uploaded := desktopNames(w)
	if len(uploaded) == 0 {
		t.Fatal("build-main.yml's desktop artifacts upload no file under clients/desktop/out/")
	}
	if !slices.Equal(written, uploaded) {
		t.Errorf("the collect steps write %v, and the desktop artifacts upload %v: a file written but not uploaded is not promoted", written, uploaded)
	}
	for _, name := range loopNames(t, script, "hopssh-macos-aarch64.app.tar.gz") {
		if !slices.Contains(uploaded, name) {
			t.Errorf("build-main.yml's desktop artifacts do not upload %s, which promote-check.sh requires", name)
		}
	}
	m := desktopAcceptedPattern.FindStringSubmatch(script)
	if m == nil {
		t.Fatal("promote-check.sh has no grep -vxE pattern for the desktop names")
	}
	accepted := regexp.MustCompile("^(?:" + m[1] + ")$")
	for _, name := range uploaded {
		if !accepted.MatchString(strings.ReplaceAll(name, "<arch>", "x86_64")) {
			t.Errorf("build-main.yml uploads %s, and promote-check.sh does not accept it", name)
		}
	}
}

// TestPromoteModeRunsTheUpload: in a promotion (mode promote) release.yml skips
// the builds, and the upload job (release) still runs with sign, the gate and the
// image's retag. The model (jobsRunIn) reads each condition as GitHub does; see
// skipped_jobs_test.go. Full mode runs everything but the retag.
func TestPromoteModeRunsTheUpload(t *testing.T) {
	w, _ := readGraph(t, "release.yml")
	ran := jobsRunIn(t, w, "promote")
	if got, want := notRun(ran), []string{"build", "docker", "frontend"}; !slices.Equal(got, want) {
		t.Errorf("in mode promote release.yml skips %v, want %v", got, want)
	}
	for _, job := range []string{"locate", "gate", "sign", "docker-retag", "release"} {
		if !ran[job] {
			t.Errorf("in mode promote job %s does not run: the tag's files are not uploaded", job)
		}
	}
	full := jobsRunIn(t, w, "full")
	if got, want := notRun(full), []string{"docker-retag"}; !slices.Equal(got, want) {
		t.Errorf("in mode full release.yml skips %v, want %v", got, want)
	}
}

// TestPromoteModeRunsThePublish: the same for release-desktop.yml: a promotion
// skips the three builds, and sign-desktop, publish-desktop and mark-latest run.
func TestPromoteModeRunsThePublish(t *testing.T) {
	w, _ := readGraph(t, "release-desktop.yml")
	ran := jobsRunIn(t, w, "promote")
	if got, want := notRun(ran), []string{"build-linux", "build-macos", "build-windows"}; !slices.Equal(got, want) {
		t.Errorf("in mode promote release-desktop.yml skips %v, want %v", got, want)
	}
	for _, job := range []string{"locate", "gate", "desktop-audit", "sign-desktop", "publish-desktop", "mark-latest"} {
		if !ran[job] {
			t.Errorf("in mode promote job %s does not run: the desktop files are not uploaded or not marked latest", job)
		}
	}
	if got := notRun(jobsRunIn(t, w, "full")); len(got) != 0 {
		t.Errorf("in mode full release-desktop.yml skips %v, want nothing", got)
	}
}
