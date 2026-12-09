package release

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/trustos/hopssh/internal/selfupdate"
)

// The desktop update files are named once, in selfupdate.DesktopUpdateFiles,
// which the control plane offers and the release checks. release-desktop.yml
// signs each of them and uploads each one. A name changed in the table alone
// would be an update that is offered but never signed, or signed but never
// uploaded, so the table and the workflow must name the same files.
func TestDesktopUpdateFilesAreTheFilesTheWorkflowSignsAndUploads(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", desktopWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string         `yaml:"name"`
				Run  string         `yaml:"run"`
				With map[string]any `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("%s: %v", desktopWorkflow, err)
	}

	// The sign loop is the one "for f in" list of sign-desktop: its names, one
	// per line, continued with a backslash.
	var signed []string
	for _, s := range wf.Jobs["sign-desktop"].Steps {
		if i := strings.Index(s.Run, "for f in "); i >= 0 {
			list, _, _ := strings.Cut(strings.ReplaceAll(s.Run[i+len("for f in "):], "\\\n", " "), "; do")
			signed = append(signed, strings.Fields(list)...)
		}
	}

	// The upload is the step that lists its files as dist/<name>; the signatures
	// are uploaded by another step, from sigs/.
	var uploaded []string
	for _, s := range wf.Jobs["publish-desktop"].Steps {
		if s.Name != "Upload the installers and updates" {
			continue
		}
		files, _ := s.With["files"].(string)
		for _, line := range strings.Split(files, "\n") {
			if name, ok := strings.CutPrefix(strings.TrimSpace(line), "dist/"); ok {
				uploaded = append(uploaded, name)
			}
		}
	}
	if len(signed) == 0 || len(uploaded) == 0 {
		t.Fatalf("read %d files to sign and %d to upload from %s: the workflow has another shape", len(signed), len(uploaded), desktopWorkflow)
	}

	var table []string
	for _, file := range selfupdate.DesktopUpdateFiles {
		table = append(table, file)
	}
	slices.Sort(table)
	want := slices.Clone(signed)
	slices.Sort(want)
	if !slices.Equal(table, want) {
		t.Errorf("DesktopUpdateFiles names %v, but %s signs %v", table, desktopWorkflow, want)
	}
	for _, file := range table {
		if !slices.Contains(uploaded, file) {
			t.Errorf("%s is a desktop update file, but %s does not upload it", file, desktopWorkflow)
		}
	}
	for _, file := range signed {
		if !slices.Contains(uploaded, file) {
			t.Errorf("%s signs %s, but does not upload it", desktopWorkflow, file)
		}
	}
}
