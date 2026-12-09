package release

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The CI script is given the commit and nothing else. The token travels in its
// environment, where GH_TOKEN carries it: an argument would show in ps, and in
// anything that logs the command line.
func TestCIScriptGetsTheCommitAndTheTokenInItsEnvironment(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	dir := filepath.Dir(f.ciStub)
	argv := filepath.Join(dir, "argv")
	env := filepath.Join(dir, "env")
	f.setCIScript(fmt.Sprintf(`for a in "$@"; do printf '%%s\n' "$a"; done > '%s'
if [ "$GH_TOKEN" = '%s' ]; then echo token > '%s'; else echo none > '%s'; fi
exit 0
`, argv, testToken, env, env))
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}

	got, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	if want := f.sha + "\n"; string(got) != want {
		t.Errorf("CI script was given the arguments %q, want only the commit %q", got, want)
	}
	if strings.Contains(string(got), testToken) {
		t.Error("the token is on the command line of the CI script")
	}
	if b, err := os.ReadFile(env); err != nil || strings.TrimSpace(string(b)) != "token" {
		t.Errorf("CI script did not get the token in GH_TOKEN: %q, %v", b, err)
	}
}
