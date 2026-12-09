package release

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// remoteTag names the commit an annotated tag points at, not the tag object:
// ls-remote prints that commit on a peeled line only when no pattern is given.
func TestRemoteTagNamesTheCommitOfAnAnnotatedTag(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, tag := range []string{prevTag, "v0.9.10"} {
		got, found, err := remoteTag(ctx, f.work, tag)
		if err != nil || !found {
			t.Fatalf("remoteTag(%s) = %q, %v, %v", tag, got, found, err)
		}
		want := mustGit(t, f.origin, "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}")
		if got != want {
			t.Errorf("remoteTag(%s) = %s, want the commit %s, not the tag object", tag, got, want)
		}
	}
	if _, found, err := remoteTag(ctx, f.work, "v9.9.9"); err != nil || found {
		t.Errorf("remoteTag of a tag origin does not have = found %v, err %v", found, err)
	}
}

// A remote that never answers ends its git call at netTimeout, and the
// message says so. The stand-in git sleeps; exec makes sleep the process that
// the kill reaches, so the call returns at once.
func TestRemoteCallsStopAtTheirTimeout(t *testing.T) {
	skipOnWindows(t)
	if netTimeout != 5*time.Minute {
		t.Fatalf("netTimeout is %s, want 5m", netTimeout)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := netTimeout
	netTimeout = 200 * time.Millisecond
	t.Cleanup(func() { netTimeout = old })

	start := time.Now()
	err := fetch(context.Background(), t.TempDir())
	elapsed := time.Since(start)
	want := "the remote gave no answer within 200ms"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("fetch: %v, want %q", err, want)
	}
	if elapsed > 30*time.Second {
		t.Errorf("fetch returned after %s, want about the 200ms timeout", elapsed)
	}
}

// Only the calls that talk to a remote get netTimeout: a local git call is not
// cut short by it, and the verb of a call skips the -c options that nomadGit
// passes before the command.
func TestLocalGitCallsKeepNoRemoteTimeout(t *testing.T) {
	old := netTimeout
	netTimeout = time.Nanosecond
	t.Cleanup(func() { netTimeout = old })

	dir := t.TempDir()
	mustGit(t, dir, "init", "-q")
	if _, err := git(context.Background(), dir, "status", "--porcelain"); err != nil {
		t.Errorf("a local git call was cut short: %v", err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"rev-parse", "HEAD"}, "rev-parse"},
		{[]string{"-c", "credential.helper=", "-c", "credential.helper=!gh auth git-credential", "clone", "--quiet", "u", "d"}, "clone"},
		{[]string{"-c", "credential.helper=", "fetch", "--quiet", "origin"}, "fetch"},
	} {
		if got := verb(c.args); got != c.want {
			t.Errorf("verb(%v) = %q, want %q", c.args, got, c.want)
		}
	}
}
