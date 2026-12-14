package cigate

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A patch that adds a test to a vendored Nebula package adds a test that ./...
// does not reach (vendor/ is not in it). CLAUDE.md: the vendored patch tests
// run under the race detector, on Linux and on a Mac. The packages are the
// ones the patches name, so a new patch with a new test package fails here
// until the race lists take it. control-api.patch added cert's
// TestCAPoolBlocklist, and no job ran it until this check.
func TestPatchedVendorTestsRunUnderRace(t *testing.T) {
	root := repoRoot(t)
	patches, err := filepath.Glob(filepath.Join(root, "patches", "*.patch"))
	if err != nil {
		t.Fatal(err)
	}
	header := regexp.MustCompile(`(?m)^\+\+\+ b/(github\.com/slackhq/nebula/\S+_test\.go)$`)
	pkgs := map[string]bool{}
	for _, p := range patches {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range header.FindAllSubmatch(b, -1) {
			pkgs[path.Dir(string(m[1]))] = true
		}
	}
	if !pkgs["github.com/slackhq/nebula/cert"] {
		t.Fatalf("the patches add tests to %v, not to cert: the search missed control-api.patch", slices.Sorted(maps.Keys(pkgs)))
	}

	raceLinux := strings.Fields(makeVar(t, "RACE_PKGS"))
	var raceMac []string
	for _, st := range readJob(t, "ci.yml", "darwin").Steps {
		if strings.Contains(st.Run, "-race") {
			raceMac = append(raceMac, strings.Fields(st.Run)...)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(pkgs)) {
		if !slices.Contains(raceLinux, p) {
			t.Errorf("a patch adds a test to %s, and RACE_PKGS (Makefile) does not have it: no job runs it under -race on Linux", p)
		}
		if !slices.Contains(raceMac, p) {
			t.Errorf("a patch adds a test to %s, and the darwin gate's race step (ci.yml) does not run it: no Mac runs it under -race", p)
		}
	}
}
