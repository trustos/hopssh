package cigate

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The vendor tree is generated (make setup), and only two of its files are
// committed. A job that runs go before `make setup` has no vendor tree, so a go
// command there must say -mod=mod (or set GOFLAGS to it): -mod=vendor fails with
// "inconsistent vendoring". The predict job of build-main.yml did exactly that
// on its first run, and no test ran it.

type modStep struct {
	Run string         `yaml:"run"`
	Env map[string]any `yaml:"env"`
}

type modJob struct {
	Env   map[string]any `yaml:"env"`
	Steps []modStep      `yaml:"steps"`
}

type modWorkflow struct {
	Env  map[string]any    `yaml:"env"`
	Jobs map[string]modJob `yaml:"jobs"`
}

var (
	goModCommand = regexp.MustCompile(`\bgo (run|build|test|vet)\b`)
	goModFlag    = regexp.MustCompile(`-mod=(\S+)`)
	makeSetup    = regexp.MustCompile(`\bmake (setup|vendor)\b`)
)

// TestGoCommandsInUnvendoredJobsSayMod: in every workflow, a go run, build, test
// or vet that comes before the job's first make setup names -mod=mod, and
// -mod=vendor is not used there at all.
func TestGoCommandsInUnvendoredJobsSayMod(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot(t), ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var w modWorkflow
		if err := yaml.Unmarshal(raw, &w); err != nil {
			t.Fatalf("parse %s: %v", filepath.Base(f), err)
		}
		for name, j := range w.Jobs {
			vendored := false
			for _, st := range j.Steps {
				gomodOK := strings.Contains(fmt.Sprint(st.Env["GOFLAGS"]), "-mod=mod") ||
					strings.Contains(fmt.Sprint(j.Env["GOFLAGS"]), "-mod=mod") ||
					strings.Contains(fmt.Sprint(w.Env["GOFLAGS"]), "-mod=mod")
				for _, line := range strings.Split(st.Run, "\n") {
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "#") || !goModCommand.MatchString(line) {
						continue
					}
					checked++
					flag := goModFlag.FindStringSubmatch(line)
					mode := ""
					if flag != nil {
						mode = flag[1]
					}
					switch {
					case vendored:
						// The tree is there: any flag is right.
					case mode == "mod" || gomodOK:
						// Before make setup, -mod=mod is the only one that works.
					default:
						t.Errorf("%s job %s runs %q before make setup: name -mod=mod (no vendor tree yet)", filepath.Base(f), name, line)
					}
				}
				if makeSetup.MatchString(st.Run) {
					vendored = true
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no go command in any workflow: the check would pass on nothing")
	}
}
