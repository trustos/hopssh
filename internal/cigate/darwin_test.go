package cigate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The darwin server and agent of a release are cross-compiled on Linux with
// CGO_ENABLED=0, as the Linux and Windows ones are. A Mac runner is the scarce
// one: it builds the desktop app's agent (bundled in the app, built there with cgo)
// and the app's DMG, and no server or agent of the release. A release that waits
// for a Mac runner for a server file waits for a queue it does not need.

// TestDarwinGoBinariesAreCrossBuiltWithoutCgo: the darwin rows of release.yml's
// build matrix and of build-main.yml's build-go run on Linux, and their builds
// have cgo off. The step that builds takes the value from its matrix row (release.yml)
// or sets it to 0 (build-main.yml).
func TestDarwinGoBinariesAreCrossBuiltWithoutCgo(t *testing.T) {
	rel, _ := readGraph(t, "release.yml")
	darwinRows := 0
	for _, row := range rel.Jobs["build"].Strategy.Matrix.Include {
		if row["goos"] != "darwin" {
			continue
		}
		darwinRows++
		if row["runner"] != "ubuntu-latest" {
			t.Errorf("release.yml builds darwin/%s on %q, want ubuntu-latest", row["goarch"], row["runner"])
		}
		if row["cgo"] != "0" {
			t.Errorf("release.yml builds darwin/%s with cgo %q, want 0", row["goarch"], row["cgo"])
		}
	}
	if darwinRows != 2 {
		t.Errorf("release.yml's build matrix has %d darwin rows, want 2 (amd64 and arm64)", darwinRows)
	}
	built := 0
	for _, st := range rel.Jobs["build"].Steps {
		if strings.Contains(st.Run, "go build") {
			built++
			if fmtAny(st.Env["CGO_ENABLED"]) != "${{ matrix.cgo }}" {
				t.Errorf("release.yml step %q builds with CGO_ENABLED %v, want the matrix row's cgo", st.Name, st.Env["CGO_ENABLED"])
			}
		}
	}
	if built == 0 {
		t.Error("release.yml's build job has no step that runs go build: no step's CGO_ENABLED is checked")
	}

	bm, _ := readGraph(t, "build-main.yml")
	goJob := bm.Jobs["build-go"]
	if got := fmtAny(goJob.RunsOn); got != "ubuntu-latest" {
		t.Errorf("build-main.yml's build-go runs on %q, want ubuntu-latest", got)
	}
	darwinRows = 0
	for _, row := range goJob.Strategy.Matrix.Include {
		if row["goos"] == "darwin" {
			darwinRows++
		}
	}
	if darwinRows != 2 {
		t.Errorf("build-main.yml's build-go has %d darwin rows, want 2: the darwin server and agent are built there", darwinRows)
	}
	built = 0
	for _, st := range goJob.Steps {
		if strings.Contains(st.Run, "go build") {
			built++
			if fmtAny(st.Env["CGO_ENABLED"]) != "0" {
				t.Errorf("build-main.yml step %q builds with CGO_ENABLED %v, want 0", st.Name, st.Env["CGO_ENABLED"])
			}
		}
	}
	if built == 0 {
		t.Error("build-main.yml's build-go has no step that runs go build: no step's CGO_ENABLED is checked")
	}
}

// hopBuildOutput matches a build whose output is one of the release's own
// binaries (-o hop-...).
var hopBuildOutput = regexp.MustCompile(`-o\s+"?hop-`)

// commands returns the lines of a run script that are not comments: a comment
// may name a command (make build) that the step does not run.
func commands(run string) string {
	var out []string
	for _, line := range strings.Split(run, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// TestMacJobsBuildOnlyTheDesktopAgent: no job on a Mac runner, in any workflow,
// builds the server or the agent of the release, except the desktop app's agent
// (clients/desktop/src-tauri/binaries/hop-agent), which the app bundles. A matrix
// row on a Mac runner in a job that builds those binaries is the same mistake.
func TestMacJobsBuildOnlyTheDesktopAgent(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(repoRoot(t), ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		w, _ := readGraph(t, e.Name())
		for name, j := range w.Jobs {
			if strings.Contains(fmtAny(j.RunsOn), "matrix.runner") {
				for _, row := range j.Strategy.Matrix.Include {
					if strings.Contains(row["runner"], "macos") {
						t.Errorf("%s job %s has a matrix row on %s: a Mac runner builds no server or agent of the release", e.Name(), name, row["runner"])
					}
				}
			}
			if !strings.Contains(fmtAny(j.RunsOn), "macos") {
				continue
			}
			for _, st := range j.Steps {
				run := commands(st.Run)
				switch {
				case strings.Contains(run, "./cmd/server"):
					t.Errorf("%s job %s (a Mac runner) builds the server in step %q", e.Name(), name, st.Name)
				case strings.Contains(run, "./cmd/agent") && !strings.Contains(run, "binaries/hop-agent"):
					t.Errorf("%s job %s (a Mac runner) builds an agent other than the desktop app's in step %q", e.Name(), name, st.Name)
				case hopBuildOutput.MatchString(run):
					t.Errorf("%s job %s (a Mac runner) writes a hop-* binary in step %q", e.Name(), name, st.Name)
				case strings.Contains(run, "make build"):
					t.Errorf("%s job %s (a Mac runner) runs make build in step %q, which builds the server and the agent", e.Name(), name, st.Name)
				}
			}
		}
	}
}

// TestBinariesAreUploadedFromLinuxPerTarget: a Mac job uploads no Go binary of the
// release. build-go uploads one artifact per matrix row, binaries-<goos>-<goarch>
// (the names promote-check.sh reads), and its matrix has all six targets.
func TestBinariesAreUploadedFromLinuxPerTarget(t *testing.T) {
	bm, _ := readGraph(t, "build-main.yml")
	for name, j := range bm.Jobs {
		if !strings.Contains(fmtAny(j.RunsOn), "macos") {
			continue
		}
		for _, st := range j.Steps {
			if strings.HasPrefix(st.Uses, "actions/upload-artifact") && strings.HasPrefix(fmtAny(st.With["name"]), "binaries-") {
				t.Errorf("build-main.yml job %s (a Mac runner) uploads %v: the Go binaries are built by build-go", name, st.With["name"])
			}
		}
	}
	rows := bm.Jobs["build-go"].Strategy.Matrix.Include
	if len(rows) != 6 {
		t.Errorf("build-go's matrix has %d targets, want 6: linux, windows and darwin, each amd64 and arm64", len(rows))
	}
	for _, st := range bm.Jobs["build-go"].Steps {
		if strings.HasPrefix(st.Uses, "actions/upload-artifact") {
			if n := fmtAny(st.With["name"]); n != "binaries-${{ matrix.goos }}-${{ matrix.goarch }}" {
				t.Errorf("build-go uploads %q, want binaries-${{ matrix.goos }}-${{ matrix.goarch }} (one artifact per target)", n)
			}
		}
	}
}

// TestDarwinAgentWithoutCgoKeepsQoSAndClipboard: the darwin agent the release ships
// is built with CGO_ENABLED=0 (release.yml's build, build-go). Two things the agent
// used to get from cgo must still be in that build, and a cgo-free build that lacks
// them loses both without an error:
//   - the QoS class of the packet threads: the import of pthread_set_qos_class_self_np,
//     which perf/qos-nocgo adds without cgo (cgo=1 has it, cgo=0 does not);
//   - the clipboard: the pasteboard board through /usr/bin/pbpaste, which
//     perf/clipboard-nocgo adds (the stub that cgo=0 gets now does nothing).
//
// THIS TEST CANNOT PASS ON THIS BRANCH until perf/qos-nocgo and perf/clipboard-nocgo
// are merged: that merge is the gate, and the test is not weakened to pass without
// them. The check reads the built binary's undefined symbols (go tool nm: the
// dynamic imports survive -s -w) and its bytes.
func TestDarwinAgentWithoutCgoKeepsQoSAndClipboard(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "hop-agent-darwin-arm64")
	build := exec.Command("go", "build", "-mod=vendor", "-trimpath", "-ldflags=-s -w", "-o", bin, "./cmd/agent")
	build.Dir = repoRoot(t)
	build.Env = append(os.Environ(), "GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("cross-build of the darwin agent with CGO_ENABLED=0: %v\n%s", err, out)
	}
	nm, err := exec.Command("go", "tool", "nm", bin).CombinedOutput()
	if err != nil {
		t.Fatalf("go tool nm: %v\n%s", err, nm)
	}
	if !regexp.MustCompile(`(?m)^\s+U _pthread_set_qos_class_self_np$`).Match(nm) {
		t.Error("the darwin agent built with CGO_ENABLED=0 does not import _pthread_set_qos_class_self_np: the packet threads lose their QoS class (perf/qos-nocgo is not merged)")
	}
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("/usr/bin/pbpaste")) {
		t.Error("the darwin agent built with CGO_ENABLED=0 has no pasteboard board through /usr/bin/pbpaste: the clipboard sync is a no-op (perf/clipboard-nocgo is not merged)")
	}
}
