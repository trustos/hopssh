//go:build !windows

package api

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scripts/release-mark-latest.sh makes a release GitHub's latest, which the
// installs without a control plane download from (the README's
// releases/latest/download/install.sh, scripts/install.sh). It must do so
// only when every Go file is up, and never move latest back to an older
// release. It runs here against a gh that answers from files and writes
// down what it was asked; the --jq filters go through the real jq.

// fakeGH stands in for gh: "release view TAG --json assets" answers from
// release.json, "release view --json tagName" from latest.json (no file: no
// release is latest, as gh 2.105 says it; latest.err: that call fails with
// its text), "release download" from SHA256SUMS, and every call is written
// to calls.
const fakeGH = `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_GH/calls"
cmd="$1 $2"; shift 2
tag= json= jq=
while [ $# -gt 0 ]; do
  case "$1" in
    --json) json=$2; shift 2 ;;
    --jq) jq=$2; shift 2 ;;
    --pattern|--output) shift 2 ;;
    --latest) shift ;;
    -*) echo "fake gh: unknown flag $1" >&2; exit 64 ;;
    *) tag=$1; shift ;;
  esac
done
case "$cmd" in
"release view")
  if [ -z "$tag" ]; then
    [ "$json" = tagName ] || exit 64
    [ -f "$FAKE_GH/latest.err" ] && { cat "$FAKE_GH/latest.err" >&2; exit 1; }
    [ -f "$FAKE_GH/latest.json" ] || { echo "release not found" >&2; exit 1; }
    exec jq -r "$jq" "$FAKE_GH/latest.json"
  fi
  [ "$tag" = "$(cat "$FAKE_GH/tag")" ] && [ "$json" = assets ] || exit 64
  exec jq -r "$jq" "$FAKE_GH/release.json" ;;
"release download")
  [ -f "$FAKE_GH/SHA256SUMS" ] || { echo "release asset not found" >&2; exit 1; }
  exec cat "$FAKE_GH/SHA256SUMS" ;;
"release edit")
  exit 0 ;;
esac
echo "fake gh: unexpected call: $cmd" >&2
exit 64
`

type markLatestCase struct {
	tag       string
	uploaded  []string // assets GitHub has
	uploading []string // assets in state "open"
	sums      *string  // SHA256SUMS as downloaded; nil: the download fails
	latest    string   // GitHub's latest now; "" for none
	latestErr string   // asking which release is latest fails with this
}

// runMarkLatest runs the script and reports its output, its exit code and
// whether it made the tag latest.
func runMarkLatest(t *testing.T, c markLatestCase) (string, int, bool) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("jq is needed: GitHub's runners have it")
		}
		t.Skip("jq is not installed")
	}
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	type asset struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	var assets []asset
	for _, f := range c.uploaded {
		assets = append(assets, asset{f, "uploaded"})
	}
	for _, f := range c.uploading {
		assets = append(assets, asset{f, "open"})
	}
	b, _ := json.Marshal(map[string]any{"assets": assets})
	write("release.json", string(b), 0o644)
	write("tag", c.tag, 0o644)
	if c.sums != nil {
		write("SHA256SUMS", *c.sums, 0o644)
	}
	if c.latest != "" {
		b, _ := json.Marshal(map[string]string{"tagName": c.latest})
		write("latest.json", string(b), 0o644)
	}
	if c.latestErr != "" {
		write("latest.err", c.latestErr+"\n", 0o644)
	}
	write("gh", fakeGH, 0o755)

	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "release-mark-latest.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, c.tag) // as the workflows run it: its own mode bits
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_GH="+dir)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	edited := false
	for _, line := range strings.Split(string(calls), "\n") {
		if strings.HasPrefix(line, "release edit") {
			if line != "release edit "+c.tag+" --latest" {
				t.Errorf("unexpected edit: %q", line)
			}
			edited = true
		}
	}
	return string(out), code, edited
}

func binaries() []string { return without(goFiles(), "SHA256SUMS", "SHA256SUMS.minisig", "install.sh") }

func sumsOf(files ...string) *string {
	var b strings.Builder
	for _, f := range files {
		b.WriteString(strings.Repeat("ab", 32) + "  " + f + "\n")
	}
	s := b.String()
	return &s
}

func TestReleaseMarkLatest(t *testing.T) {
	complete := sumsOf(binaries()...)
	binaryMode := strings.ReplaceAll(*complete, "  hop-", " *hop-")
	empty := ""
	for _, tc := range []struct {
		name string
		markLatestCase
		latest bool // whether the tag is made latest
	}{
		{"complete, an older release is latest",
			markLatestCase{tag: "v0.11.34", uploaded: goFiles(), sums: complete, latest: "v0.11.33"}, true},
		{"complete, with the desktop files too",
			markLatestCase{tag: "v0.11.34", uploaded: allFiles(), sums: complete, latest: "v0.11.33"}, true},
		{"complete, no release is latest",
			markLatestCase{tag: "v0.11.34", uploaded: goFiles(), sums: complete}, true},
		{"by number, not by text: v0.11.34 is newer than v0.11.4",
			markLatestCase{tag: "v0.11.34", uploaded: goFiles(), sums: complete, latest: "v0.11.4"}, true},
		{"checksums written in binary mode",
			markLatestCase{tag: "v0.11.34", uploaded: goFiles(), sums: &binaryMode, latest: "v0.11.33"}, true},

		// 2026-12-01: the desktop build of v0.11.34 published the release
		// and made it latest 43 minutes before its binaries were up.
		{"only the desktop files",
			markLatestCase{tag: "v0.11.34", uploaded: desktopFiles(), latest: "v0.11.33"}, false},
		{"no SHA256SUMS",
			markLatestCase{tag: "v0.11.34", uploaded: without(goFiles(), "SHA256SUMS"), latest: "v0.11.33"}, false},
		{"SHA256SUMS still uploading",
			markLatestCase{tag: "v0.11.34", uploaded: without(goFiles(), "SHA256SUMS"), uploading: []string{"SHA256SUMS"}, sums: complete, latest: "v0.11.33"}, false},
		{"no signature of SHA256SUMS",
			markLatestCase{tag: "v0.11.34", uploaded: without(goFiles(), "SHA256SUMS.minisig"), sums: complete, latest: "v0.11.33"}, false},
		{"no install.sh",
			markLatestCase{tag: "v0.11.34", uploaded: without(goFiles(), "install.sh"), sums: complete, latest: "v0.11.33"}, false},
		{"a binary SHA256SUMS names is missing",
			markLatestCase{tag: "v0.11.34", uploaded: without(goFiles(), "hop-agent-linux-arm64"), sums: complete, latest: "v0.11.33"}, false},
		{"a binary SHA256SUMS names is still uploading",
			markLatestCase{tag: "v0.11.34", uploaded: without(goFiles(), "hop-agent-windows-amd64.exe"), uploading: []string{"hop-agent-windows-amd64.exe"}, sums: complete, latest: "v0.11.33"}, false},
		{"SHA256SUMS names no file",
			markLatestCase{tag: "v0.11.34", uploaded: goFiles(), sums: &empty, latest: "v0.11.33"}, false},

		// A rerun of an old release's workflow must not move latest back.
		{"a newer release is latest",
			markLatestCase{tag: "v0.11.33", uploaded: goFiles(), sums: complete, latest: "v0.11.34"}, false},
		{"it is latest already",
			markLatestCase{tag: "v0.11.34", uploaded: goFiles(), sums: complete, latest: "v0.11.34"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, code, edited := runMarkLatest(t, tc.markLatestCase)
			if code != 0 || edited != tc.latest {
				t.Errorf("exit %d, made latest %v, want exit 0 and %v\n%s", code, edited, tc.latest, out)
			}
		})
	}
}

// A failed answer from GitHub stops the script without a change.
func TestReleaseMarkLatest_Failures(t *testing.T) {
	complete := sumsOf(binaries()...)
	for _, tc := range []struct {
		name string
		markLatestCase
		code int
	}{
		{"not a release tag", markLatestCase{tag: "main", uploaded: goFiles(), sums: complete}, 2},
		{"a tag with a suffix", markLatestCase{tag: "v0.11.34-rc1", uploaded: goFiles(), sums: complete}, 2},
		{"SHA256SUMS listed but cannot be downloaded", markLatestCase{tag: "v0.11.34", uploaded: goFiles(), latest: "v0.11.33"}, 1},
		// Not knowing which release is latest is not "none is": a rerun of
		// v0.11.33 would move latest back from v0.11.34.
		{"GitHub fails to say which release is latest", markLatestCase{tag: "v0.11.33", uploaded: goFiles(), sums: complete, latest: "v0.11.34", latestErr: "HTTP 502: Bad Gateway (https://api.github.com/repos/trustos/hopssh/releases/latest)"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, code, edited := runMarkLatest(t, tc.markLatestCase)
			if code != tc.code || edited {
				t.Errorf("exit %d, made latest %v, want exit %d and no change\n%s", code, edited, tc.code, out)
			}
		})
	}
}
