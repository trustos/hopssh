package release

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The release is checked with the keys committed to origin/main's commit, not
// with the checkout's: a key changed in the checkout changes nothing released.
func TestReleaseUsesTheKeysOfOriginMain(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	writeKeys(t, f.work, newTestKey(9), newTestKey(8))
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if _, ok := f.originTag(testTag); !ok {
		t.Errorf("origin has no %s: the release was checked with the checkout's keys", testTag)
	}
	if got := f.approvals(); len(got) != 2 {
		t.Errorf("approved %v, want both release runs", got)
	}
}

// The keys are read from origin/main's commit, not from HEAD: a local commit
// that changes the keys and is never pushed is not what is released. The
// checkout's HEAD is a commit of its own here, so HEAD and origin/main differ.
func TestReleaseUsesOriginMainsKeysNotHEADs(t *testing.T) {
	f := newFixture(t)
	f.populate(testTag)
	writeKeys(t, f.work, newTestKey(9), newTestKey(8))
	mustGit(t, f.work, "add", "-A")
	mustGit(t, f.work, "commit", "-q", "-m", "local keys, not pushed")
	if head := mustGit(t, f.work, "rev-parse", "HEAD"); head == f.sha {
		t.Fatal("HEAD is origin/main, so the test cannot show which keys are read")
	}
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if _, ok := f.originTag(testTag); !ok {
		t.Errorf("origin has no %s: the release was checked with HEAD's keys", testTag)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
}

func TestReleaseStopsWithoutAReleaseKey(t *testing.T) {
	f := newFixture(t)
	f.moveMain("remove the release keys", func(seed string) {
		if err := os.RemoveAll(filepath.Join(seed, releaseKeyDir)); err != nil {
			t.Fatal(err)
		}
	})
	f.populate(testTag)
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "origin/main has no release key: merge the public keys first") {
		t.Fatalf("make release: %v, want the missing key named", err)
	}
	f.requireNothingTagged(t)
}

func TestReleaseStopsWithoutTheDesktopKey(t *testing.T) {
	f := newFixture(t)
	f.moveMain("remove the desktop key", func(seed string) {
		if err := os.Remove(filepath.Join(seed, desktopKeyFile)); err != nil {
			t.Fatal(err)
		}
	})
	f.populate(testTag)
	err := f.run()
	want := "origin/main has no desktop key (" + desktopKeyFile + "): merge the public keys first"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("make release: %v, want %q", err, want)
	}
	f.requireNothingTagged(t)
}

// retiredDesktopKeyPath is where a key switch keeps the key it replaces
// (docs/wiki/decisions/update-signing.md, "Replacing a key after a signed release").
const retiredDesktopKeyPath = "clients/desktop/src-tauri/updater.previous.pub"

// In a key switch, release N is signed with the key it replaces, which
// origin/main keeps as updater.previous.pub, while the app is built with the
// new updater.pub. make release checks the desktop updates with both keys.
func TestReleaseAcceptsTheDesktopKeyItReplaces(t *testing.T) {
	f := newFixture(t)
	next := newTestKey(3)
	f.moveMain("switch the desktop key, keeping the one it replaces", func(seed string) {
		if err := os.WriteFile(filepath.Join(seed, desktopKeyFile), []byte(next.pubFile()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seed, retiredDesktopKeyPath), []byte(f.desk.pubFile()), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	f.populate(testTag) // the release is signed with f.desk, the key it replaces
	if err := f.run(); err != nil {
		t.Fatalf("make release: %v\n%s", err, f.out)
	}
	if _, ok := f.originTag(testTag); !ok {
		t.Errorf("origin has no %s: the release was refused", testTag)
	}
	if got := f.approvals(); !slices.Equal(got, approvedHappy) {
		t.Errorf("approved %v, want %v", got, approvedHappy)
	}
}

// Without updater.previous.pub, the key a release is signed with is not one
// origin/main trusts: the release is refused.
func TestReleaseRefusesTheDesktopKeyItReplacesWhenNotKept(t *testing.T) {
	f := newFixture(t)
	next := newTestKey(3)
	f.moveMain("switch the desktop key without keeping the one it replaces", func(seed string) {
		if err := os.WriteFile(filepath.Join(seed, desktopKeyFile), []byte(next.pubFile()), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	f.populate(testTag)
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "does not trust") {
		t.Fatalf("make release: %v, want the release refused: its updates are signed by a key origin/main does not trust", err)
	}
}

// A previous key that is not a key stops the release before anything is
// tagged, as a missing desktop key does.
func TestReleaseStopsWithAPreviousDesktopKeyThatIsNotAKey(t *testing.T) {
	f := newFixture(t)
	f.moveMain("a previous desktop key that is not a key", func(seed string) {
		if err := os.WriteFile(filepath.Join(seed, retiredDesktopKeyPath), []byte("hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	f.populate(testTag)
	err := f.run()
	if err == nil || !strings.Contains(err.Error(), "updater.previous.pub") {
		t.Fatalf("make release: %v, want the previous key named", err)
	}
	f.requireNothingTagged(t)
}

// requireNothingTagged checks that a stopped release tagged nothing, pushed
// nothing, asked CI nothing and approved nothing.
func (f *fixture) requireNothingTagged(t *testing.T) {
	t.Helper()
	if _, ok := f.originTag(testTag); ok {
		t.Errorf("origin got %s although the release stopped", testTag)
	}
	if got := f.ciAsked(); got != "" {
		t.Errorf("CI script ran (about %q) before the keys were read", got)
	}
	if got := f.approvals(); len(got) != 0 {
		t.Errorf("approved %v, want nothing", got)
	}
}

// TestSigningJobs holds signingJobs to the workflows: the jobs that wait for
// release-signing are exactly the ones listed, so a new signing job cannot be
// left out of the rule that never runs one again.
func TestSigningJobs(t *testing.T) {
	for path, want := range signingJobs {
		raw, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Jobs map[string]struct {
				Environment any `yaml:"environment"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var got []string
		for name, job := range wf.Jobs {
			if environmentName(job.Environment) == signingEnv {
				got = append(got, name)
			}
		}
		slices.Sort(got)
		w := slices.Clone(want)
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s: the jobs that wait for %s are %v, signingJobs says %v", path, signingEnv, got, w)
		}
	}
}

// environmentName is the name of a job's environment, which a workflow writes
// as a string or as a map with a name.
func environmentName(env any) string {
	switch e := env.(type) {
	case string:
		return e
	case map[string]any:
		name, _ := e["name"].(string)
		return name
	}
	return ""
}
