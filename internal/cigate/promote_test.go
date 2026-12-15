package cigate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The promote tests run scripts/promote-check.sh against a fixture of what
// build-main.yml leaves for a commit: its runs, its jobs, its artifacts with their
// files, the two manifests and their FILES.sha256, and GitHub's attestations. A
// stand-in gh serves the fixture (the calls the script makes, and nothing else).
const (
	promoteSHA    = "0123456789abcdef0123456789abcdef01234567"
	promoteTag    = "v0.11.42"
	promoteDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// The jobs of a build of main that make the two manifests, as the jobs API names
// them: the binaries' manifest and the desktop's.
const (
	binariesJob = "Manifest of the build"
	desktopJob  = "Manifest of the desktop build"
)

// promoteGoFiles are the Go binaries of the six targets, by the artifact of
// each, as build-main.yml uploads them.
var promoteGoFiles = map[string][]string{
	"binaries-linux-amd64":   {"hop-agent-linux-amd64", "hop-server-linux-amd64"},
	"binaries-linux-arm64":   {"hop-agent-linux-arm64", "hop-server-linux-arm64"},
	"binaries-darwin-amd64":  {"hop-agent-darwin-amd64", "hop-server-darwin-amd64"},
	"binaries-darwin-arm64":  {"hop-agent-darwin-arm64", "hop-server-darwin-arm64"},
	"binaries-windows-amd64": {"hop-agent-windows-amd64.exe", "hop-server-windows-amd64.exe"},
	"binaries-windows-arm64": {"hop-agent-windows-arm64.exe", "hop-server-windows-arm64.exe"},
}

// promoteDesktopFiles are the desktop files of the two platforms that have one
// artifact each in the fixture. The archive copies are version-tagged, and the
// RPM's is named hopssh-<version>-1.<arch>.rpm, as Tauri names it.
var promoteDesktopFiles = map[string][]string{
	"desktop-macos":        {"hopssh-macos-aarch64.dmg", "hopssh-macos-aarch64.dmg.sha256", "hopssh-macos-aarch64.app.tar.gz", "archive/hopssh_0.11.42_aarch64.dmg"},
	"desktop-linux-x86_64": {"hopssh-linux-x86_64.deb", "archive/hopssh-0.11.42-1.x86_64.rpm"},
}

// fakeGHPromote is a gh that answers from $CIGATE_PROMOTE: the two API reads of the
// runs and the artifacts, the run's jobs, the two downloads and the attestation
// check, and no other call.
const fakeGHPromote = `#!/bin/sh
fix=$CIGATE_PROMOTE
case "$1" in
api)
	case "$2" in
	repos/*/actions/workflows/build-main.yml/runs\?*)
		case "$2" in *head_sha=$CIGATE_SHA*branch=main*event=push*) ;; *) echo "wrong query: $2" >&2; exit 9 ;; esac
		cat "$fix/runs.json" ;;
	repos/*/actions/runs/*/artifacts\?*) cat "$fix/artifacts.json" ;;
	repos/*/actions/runs/*/jobs\?*) cat "$fix/jobs.json" ;;
	*) echo "unexpected: $*" >&2; exit 9 ;;
	esac ;;
run)
	shift 3
	name= pattern= dir=
	while [ $# -gt 0 ]; do
		case $1 in
		--repo) shift ;;
		--name) name=$2; shift ;;
		--pattern) pattern=$2; shift ;;
		--dir) dir=$2; shift ;;
		esac
		shift
	done
	mkdir -p "$dir" || exit 1
	if [ -n "$name" ]; then
		cp -R "$fix/artifacts/$name/." "$dir/" || exit 1
	else
		for a in "$fix"/artifacts/$pattern; do
			[ -d "$a" ] || continue
			n=$(basename "$a")
			mkdir -p "$dir/$n" && cp -R "$a/." "$dir/$n/" || exit 1
		done
	fi ;;
attestation)
	echo "$*" >>"$fix/attest.log"
	case " $(cat "$fix/attfail" 2>/dev/null) " in *" $(basename "$3") "*) echo "no attestation" >&2; exit 1 ;; esac ;;
*) echo "unexpected: $*" >&2; exit 9 ;;
esac
`

// promoteFix is the fixture: the artifacts as uploaded, FILES.sha256 of each
// group's manifest (the sums, which a change of the artifacts alone does not
// touch), the two manifests, the run's jobs, and the runs and artifact list GitHub
// reports.
type promoteFix struct {
	dir          string
	arts         map[string]map[string]string // artifact -> file in it -> body
	sums         map[string]string            // the files' digests: file -> digest
	manifest     map[string]string            // the binaries' manifest
	deskManifest map[string]string            // the desktop manifest
	jobs         []string                     // the run's jobs, as the jobs API shows them
	runs         []string                     // run objects; the runs reply
	noReply      bool                         // the runs query fails
	expired      map[string]bool
	noManifest   bool // the binaries' manifest artifact is absent
	noDeskMan    bool // the desktop manifest artifact is absent
	attfail      []string
}

func newPromoteFix(t *testing.T) *promoteFix {
	t.Helper()
	fx := &promoteFix{dir: t.TempDir(), arts: map[string]map[string]string{}, sums: map[string]string{}, expired: map[string]bool{}}
	for art, files := range promoteGoFiles {
		for _, f := range files {
			fx.add(art, f, "build of "+f)
		}
	}
	for art, files := range promoteDesktopFiles {
		for _, f := range files {
			fx.add(art, f, "build of "+f)
		}
	}
	fx.manifest = map[string]string{
		"version": promoteTag, "commit": promoteSHA, "run_id": "900", "run_attempt": "1", "image_digest": promoteDigest,
	}
	fx.deskManifest = map[string]string{
		"version": promoteTag, "commit": promoteSHA, "run_id": "900", "run_attempt": "1",
	}
	fx.jobs = []string{jobJSON(binariesJob, "completed", "success"), jobJSON(desktopJob, "completed", "success")}
	fx.runs = []string{promoteRunJSON(900, 1, "completed", "success", time.Now().UTC().Add(-24*time.Hour))}
	return fx
}

func sha256Hex(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// add puts a file in an artifact, and lists it in FILES.sha256 with its digest.
func (fx *promoteFix) add(art, rel, body string) {
	if fx.arts[art] == nil {
		fx.arts[art] = map[string]string{}
	}
	fx.arts[art][rel] = body
	fx.sums[rel] = sha256Hex(body)
}

// remove takes a file out of an artifact and out of FILES.sha256; an artifact
// with no file is gone.
func (fx *promoteFix) remove(art, rel string) {
	delete(fx.arts[art], rel)
	delete(fx.sums, rel)
	if len(fx.arts[art]) == 0 {
		delete(fx.arts, art)
	}
}

// write puts the fixture on disk, where the stand-in gh reads it. Each group's
// manifest lists the files of its own group: the Go binaries (hop-*) in the
// binaries' manifest, the rest in the desktop's, as build-main.yml makes them.
func (fx *promoteFix) write(t *testing.T) {
	t.Helper()
	put := func(name, body string) {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{}
	for art, files := range fx.arts {
		names = append(names, art)
		for rel, body := range files {
			put(filepath.Join(fx.dir, "artifacts", art, rel), body)
		}
	}
	var goLines, deskLines []string
	for _, rel := range sortedKeys(fx.sums) {
		if strings.HasPrefix(rel, "hop-") {
			goLines = append(goLines, fx.sums[rel]+"  "+rel)
		} else {
			deskLines = append(deskLines, fx.sums[rel]+"  "+rel)
		}
	}
	if !fx.noManifest {
		put(filepath.Join(fx.dir, "artifacts", "build-manifest", "FILES.sha256"), strings.Join(goLines, "\n")+"\n")
		put(filepath.Join(fx.dir, "artifacts", "build-manifest", "MANIFEST"),
			manifestText(fx.manifest, "version", "commit", "run_id", "run_attempt", "image_digest"))
		names = append(names, "build-manifest")
	}
	if !fx.noDeskMan {
		put(filepath.Join(fx.dir, "artifacts", "build-manifest-desktop", "FILES.sha256"), strings.Join(deskLines, "\n")+"\n")
		put(filepath.Join(fx.dir, "artifacts", "build-manifest-desktop", "MANIFEST"),
			manifestText(fx.deskManifest, "version", "commit", "run_id", "run_attempt"))
		names = append(names, "build-manifest-desktop")
	}
	var arts []string
	for _, n := range names {
		arts = append(arts, fmt.Sprintf(`{"name":%q,"expired":%t}`, n, fx.expired[n]))
	}
	put(filepath.Join(fx.dir, "artifacts.json"), `{"artifacts":[`+strings.Join(arts, ",")+`]}`)
	put(filepath.Join(fx.dir, "jobs.json"), `{"jobs":[`+strings.Join(fx.jobs, ",")+`]}`)
	if !fx.noReply {
		put(filepath.Join(fx.dir, "runs.json"), `{"workflow_runs":[`+strings.Join(fx.runs, ",")+`]}`)
	}
	put(filepath.Join(fx.dir, "attfail"), strings.Join(fx.attfail, " "))
}

// manifestText is a MANIFEST of the keys, in order, with their values from m.
func manifestText(m map[string]string, keys ...string) string {
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, m[k])
	}
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// promoteRunJSON is a run object of build-main.yml as the runs API shows it. A
// conclusion of "" is null, a run still going.
func promoteRunJSON(id, attempt int, status, conclusion string, created time.Time) string {
	c := "null"
	if conclusion != "" {
		c = fmt.Sprintf("%q", conclusion)
	}
	return fmt.Sprintf(`{"id":%d,"run_attempt":%d,"status":%q,"conclusion":%s,"created_at":%q,"html_url":"https://example.invalid/runs/%d"}`,
		id, attempt, status, c, created.Format(time.RFC3339), id)
}

// jobJSON is a job of the build's run as the jobs API shows it. A conclusion of
// "" is null, a job still going.
func jobJSON(name, status, conclusion string) string {
	c := "null"
	if conclusion != "" {
		c = fmt.Sprintf("%q", conclusion)
	}
	return fmt.Sprintf(`{"name":%q,"status":%q,"conclusion":%s}`, name, status, c)
}

// promoteResult is what promote-check.sh wrote: its mode and, on promote, the
// run, the image digest and the number of files it promoted.
type promoteResult struct {
	mode, runID, digest string
	promoted            int
	out                 string
}

// runPromoteCheck runs the script on the fixture for group, with extra
// environment. The script exits 0 in both modes, so an exit error fails the test.
func runPromoteCheck(t *testing.T, fx *promoteFix, sha, tag, group string, extra ...string) promoteResult {
	t.Helper()
	fx.write(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGHPromote), 0o755); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(t.TempDir(), "github-output")
	work := filepath.Join(t.TempDir(), "promote")
	cmd := exec.Command(filepath.Join(repoRoot(t), "scripts", "promote-check.sh"), sha, tag, group, work)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"CIGATE_PROMOTE="+fx.dir, "CIGATE_SHA="+sha, "GITHUB_REPOSITORY=o/r", "GITHUB_OUTPUT="+outFile)
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("promote-check.sh: %v\n%s", err, out)
	}
	res := promoteResult{out: string(out)}
	b, _ := os.ReadFile(outFile)
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "mode":
			res.mode = v
		case "run-id":
			res.runID = v
		case "digest":
			res.digest = v
		}
	}
	_ = filepath.WalkDir(filepath.Join(work, "promoted"), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			res.promoted++
		}
		return nil
	})
	return res
}

func skipPromoteTests(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in gh is a shell script: CI runs this on Linux and macOS")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI must run this, and it needs jq")
		}
		t.Skip("no jq")
	}
}

// TestPromoteCheck: a tag promotes the build of main for its commit only when
// every check holds; any doubt sends the release to its own build (full). The
// cases change one thing of a good build each. Each group is judged by its own
// manifest and job: a group still going, or failed, is no reason to build the
// other in full.
func TestPromoteCheck(t *testing.T) {
	skipPromoteTests(t)
	cases := []struct {
		name   string
		group  string
		extra  []string
		change func(fx *promoteFix)
		mode   string
		says   string // in the output, when set
		n      int    // files promoted, when promoting
		runID  string // the run promoted from, when promoting
	}{
		{name: "every check passes", group: "binaries", mode: "promote", n: 12, runID: "900"},
		{name: "the desktop group passes", group: "desktop", mode: "promote", n: 6, runID: "900"},
		{name: "a desktop platform whose build failed is absent", group: "desktop", mode: "promote", n: 4, runID: "900",
			change: func(fx *promoteFix) {
				fx.remove("desktop-linux-x86_64", "hopssh-linux-x86_64.deb")
				fx.remove("desktop-linux-x86_64", "archive/hopssh-0.11.42-1.x86_64.rpm")
			}},
		{name: "the newest run is the one promoted", group: "binaries", mode: "promote", n: 12, runID: "901", says: "promoted from run 901",
			change: func(fx *promoteFix) {
				now := time.Now().UTC()
				fx.runs = []string{
					promoteRunJSON(900, 1, "completed", "failure", now.Add(-48*time.Hour)),
					promoteRunJSON(901, 1, "completed", "success", now.Add(-24*time.Hour)),
				}
				fx.manifest["run_id"] = "901"
				fx.deskManifest["run_id"] = "901"
			}},
		{name: "a rerun that passed is promoted, in its attempt", group: "binaries", mode: "promote", n: 12, runID: "900", says: "(attempt 2)",
			change: func(fx *promoteFix) {
				fx.runs = []string{promoteRunJSON(900, 2, "completed", "success", time.Now().UTC().Add(-24*time.Hour))}
				fx.manifest["run_attempt"] = "2"
			}},
		{name: "a build of an older commit, 10 days old, is promoted", group: "binaries", mode: "promote", n: 12, runID: "900",
			change: func(fx *promoteFix) {
				fx.runs = []string{promoteRunJSON(900, 1, "completed", "success", time.Now().UTC().Add(-10*24*time.Hour))}
			}},
		{name: "no run of main for the commit", group: "binaries", mode: "full", says: "has no push run on main",
			change: func(fx *promoteFix) { fx.runs = nil }},
		{name: "the build's manifest job failed", group: "binaries", mode: "full", says: "Manifest of the build of run 900 did not pass (failure)",
			change: func(fx *promoteFix) {
				fx.runs = []string{promoteRunJSON(900, 1, "completed", "failure", time.Now().UTC())}
				fx.jobs[0] = jobJSON(binariesJob, "completed", "failure")
			}},
		{name: "the binaries' manifest job still runs", group: "binaries", mode: "full", says: "Manifest of the build of run 900 is in_progress",
			change: func(fx *promoteFix) {
				fx.runs = []string{promoteRunJSON(900, 1, "in_progress", "", time.Now().UTC())}
				fx.jobs[0] = jobJSON(binariesJob, "in_progress", "")
			}},
		{name: "the desktop jobs still run, and the binaries promote", group: "binaries", mode: "promote", n: 12, runID: "900",
			change: func(fx *promoteFix) {
				fx.runs = []string{promoteRunJSON(900, 1, "in_progress", "", time.Now().UTC().Add(-time.Hour))}
				fx.jobs[1] = jobJSON(desktopJob, "in_progress", "")
			}},
		{name: "a desktop job failed, and the binaries promote", group: "binaries", mode: "promote", n: 12, runID: "900",
			change: func(fx *promoteFix) { fx.jobs[1] = jobJSON(desktopJob, "completed", "failure") }},
		{name: "the desktop manifest job still runs", group: "desktop", mode: "full", says: "Manifest of the desktop build of run 900 is in_progress",
			change: func(fx *promoteFix) {
				fx.runs = []string{promoteRunJSON(900, 1, "in_progress", "", time.Now().UTC())}
				fx.jobs[1] = jobJSON(desktopJob, "in_progress", "")
			}},
		{name: "the desktop manifest job failed", group: "desktop", mode: "full", says: "Manifest of the desktop build of run 900 did not pass (failure)",
			change: func(fx *promoteFix) { fx.jobs[1] = jobJSON(desktopJob, "completed", "failure") }},
		{name: "the runs cannot be read", group: "binaries", mode: "full", says: "could not read the runs",
			change: func(fx *promoteFix) { fx.noReply = true }},
		{name: "the manifest is expired", group: "binaries", mode: "full", says: "have expired",
			change: func(fx *promoteFix) { fx.expired["build-manifest"] = true }},
		{name: "the desktop manifest is expired", group: "desktop", mode: "full", says: "have expired",
			change: func(fx *promoteFix) { fx.expired["build-manifest-desktop"] = true }},
		{name: "a binaries artifact is expired", group: "binaries", mode: "full", says: "have expired",
			change: func(fx *promoteFix) { fx.expired["binaries-linux-amd64"] = true }},
		{name: "there is no manifest", group: "binaries", mode: "full", says: "has no build-manifest",
			change: func(fx *promoteFix) { fx.noManifest = true }},
		{name: "there is no desktop manifest", group: "desktop", mode: "full", says: "has no build-manifest-desktop",
			change: func(fx *promoteFix) { fx.noDeskMan = true }},
		{name: "there are no artifacts of the group", group: "desktop", mode: "full", says: "has no desktop artifacts",
			change: func(fx *promoteFix) {
				for art := range fx.arts {
					if strings.HasPrefix(art, "desktop-") {
						for rel := range fx.arts[art] {
							fx.remove(art, rel)
						}
					}
				}
			}},
		{name: "a file the manifest lists is missing", group: "binaries", mode: "full", says: "do not match",
			change: func(fx *promoteFix) { delete(fx.arts["binaries-linux-arm64"], "hop-server-linux-arm64") }},
		{name: "a file's digest is not the manifest's", group: "binaries", mode: "full", says: "do not match",
			change: func(fx *promoteFix) { fx.arts["binaries-linux-amd64"]["hop-agent-linux-amd64"] = "tampered" }},
		{name: "a file the manifest does not list", group: "binaries", mode: "full", says: "do not match",
			change: func(fx *promoteFix) { fx.arts["binaries-linux-amd64"]["hop-extra-linux-amd64"] = "extra" }},
		{name: "a file the release does not expect", group: "binaries", mode: "full", says: "holds files the release does not expect",
			change: func(fx *promoteFix) { fx.add("binaries-linux-amd64", "hop-extra-linux-amd64", "extra") }},
		{name: "a Go binary is not in the build", group: "binaries", mode: "full", says: "has no hop-server-windows-arm64.exe",
			change: func(fx *promoteFix) { fx.remove("binaries-windows-arm64", "hop-server-windows-arm64.exe") }},
		{name: "the manifest is of another version", group: "binaries", mode: "full", says: "is version v0.11.41, not",
			change: func(fx *promoteFix) { fx.manifest["version"] = "v0.11.41" }},
		{name: "the manifest is of another commit", group: "binaries", mode: "full", says: "is of commit",
			change: func(fx *promoteFix) { fx.manifest["commit"] = strings.Repeat("f", 40) }},
		{name: "the manifest is of another attempt", group: "binaries", mode: "full", says: "the manifest is of run 900 attempt 2",
			change: func(fx *promoteFix) { fx.manifest["run_attempt"] = "2" }},
		{name: "the manifest names no image digest", group: "binaries", mode: "full", says: "names no image digest",
			change: func(fx *promoteFix) { fx.manifest["image_digest"] = "" }},
		{name: "a file has no attestation", group: "binaries", mode: "full", says: "has no attestation",
			change: func(fx *promoteFix) { fx.attfail = []string{"hop-agent-linux-amd64"} }},
		// The manifest names the image digest docker-retag pushes: it must be attested too.
		{name: "the manifest has no attestation", group: "binaries", mode: "full", says: "MANIFEST has no attestation",
			change: func(fx *promoteFix) { fx.attfail = []string{"MANIFEST"} }},
		{name: "the desktop manifest is of another commit", group: "desktop", mode: "full", says: "is of commit",
			change: func(fx *promoteFix) { fx.deskManifest["commit"] = strings.Repeat("f", 40) }},
		{name: "the binaries do not need the desktop manifest to be right", group: "binaries", mode: "promote", n: 12, runID: "900",
			change: func(fx *promoteFix) { fx.deskManifest["commit"] = strings.Repeat("f", 40) }},
		{name: "the macOS app update is missing", group: "desktop", mode: "full", says: "has no hopssh-macos-aarch64.app.tar.gz",
			change: func(fx *promoteFix) { fx.remove("desktop-macos", "hopssh-macos-aarch64.app.tar.gz") }},
		{name: "a desktop file the release does not expect", group: "desktop", mode: "full", says: "holds files the release does not expect",
			change: func(fx *promoteFix) { fx.add("desktop-linux-x86_64", "hopssh-linux-x86_64.snap", "extra") }},
		{name: "an archive copy of a kind the release does not ship", group: "desktop", mode: "full", says: "holds files the release does not expect",
			change: func(fx *promoteFix) { fx.add("desktop-linux-x86_64", "archive/hopssh-0.11.42-1.x86_64.snap", "extra") }},
		{name: "Apple's signing secrets are set", group: "desktop", extra: []string{"APPLE_SIGNING=true"}, mode: "full",
			says: "Apple's signing secrets are set"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newPromoteFix(t)
			if c.change != nil {
				c.change(fx)
			}
			res := runPromoteCheck(t, fx, promoteSHA, promoteTag, c.group, c.extra...)
			if res.mode != c.mode {
				t.Fatalf("mode = %q, want %q:\n%s", res.mode, c.mode, res.out)
			}
			if c.says != "" && !strings.Contains(res.out, c.says) {
				t.Errorf("output does not say %q:\n%s", c.says, res.out)
			}
			if c.mode != "promote" {
				if res.promoted != 0 {
					t.Errorf("a full build promoted %d files", res.promoted)
				}
				return
			}
			if res.runID != c.runID {
				t.Errorf("run-id = %q, want %s", res.runID, c.runID)
			}
			if res.promoted != c.n {
				t.Errorf("promoted %d files, want %d", res.promoted, c.n)
			}
			if c.group == "binaries" && res.digest != promoteDigest {
				t.Errorf("digest = %q, want the manifest's image digest", res.digest)
			}
		})
	}
}

// TestPromoteCheckAttestsTheBuild: each file is verified as built by build-main.yml
// on main, for this commit, so a file of another workflow or commit fails. The
// binaries' group is checked with its twelve files and its manifest, the desktop
// group with its six and its manifest.
func TestPromoteCheckAttestsTheBuild(t *testing.T) {
	skipPromoteTests(t)
	for _, c := range []struct {
		group string
		want  int
	}{{"binaries", 13}, {"desktop", 7}} {
		fx := newPromoteFix(t)
		res := runPromoteCheck(t, fx, promoteSHA, promoteTag, c.group)
		if res.mode != "promote" {
			t.Fatalf("%s: mode = %q:\n%s", c.group, res.mode, res.out)
		}
		log, err := os.ReadFile(filepath.Join(fx.dir, "attest.log"))
		if err != nil {
			t.Fatal(err)
		}
		checked := strings.Split(strings.TrimSpace(string(log)), "\n")
		if len(checked) != c.want {
			t.Errorf("%s: %d files were attested, want %d", c.group, len(checked), c.want)
		}
		for _, line := range checked {
			args := strings.Fields(line)
			for _, want := range [][2]string{
				{"--signer-workflow", "o/r/.github/workflows/build-main.yml"},
				{"--source-ref", "refs/heads/main"},
				{"--source-digest", promoteSHA},
			} {
				if !hasArg(args, want[0], want[1]) {
					t.Errorf("attestation check %q does not have %s %s", line, want[0], want[1])
				}
			}
		}
	}
}

// hasArg reports whether args holds flag and then value as two whole arguments:
// refs/heads/mainx does not satisfy refs/heads/main.
func hasArg(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

// TestPromoteCheckUsage: the script refuses what is not a commit, a release tag
// or a group, before it asks GitHub anything.
func TestPromoteCheckUsage(t *testing.T) {
	skipPromoteTests(t)
	script := filepath.Join(repoRoot(t), "scripts", "promote-check.sh")
	for _, args := range [][]string{
		{},
		{"not-a-commit", promoteTag, "binaries", "d"},
		{promoteSHA, promoteTag, "windows", "d"},
	} {
		cmd := exec.Command(script, args...)
		cmd.Env = append(os.Environ(), "GITHUB_REPOSITORY=o/r")
		err := cmd.Run()
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
			t.Errorf("promote-check.sh %v: %v, want exit status 2", args, err)
		}
	}
}

// TestPromoteCheckBuildsANonReleaseTag: a tag that is not a release (a
// pre-release) is built as before, without any lookup: the script says full and
// exits 0, so the release does not stop at the check.
func TestPromoteCheckBuildsANonReleaseTag(t *testing.T) {
	skipPromoteTests(t)
	fx := newPromoteFix(t)
	res := runPromoteCheck(t, fx, promoteSHA, "v0.12.0-rc1", "binaries")
	if res.mode != "full" || res.promoted != 0 {
		t.Errorf("mode = %q, promoted = %d, want full and nothing promoted:\n%s", res.mode, res.promoted, res.out)
	}
}
