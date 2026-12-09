package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// netTimeout bounds each git call that talks to a remote. A remote that never
// answers ends that call, and so the release, with a message that says so.
var netTimeout = 5 * time.Minute

// remoteVerbs are the git commands that talk to a remote.
var remoteVerbs = []string{"clone", "fetch", "ls-remote", "push"}

// git runs git in dir and returns what it printed, trimmed. On failure the
// error holds what git said. A command that talks to a remote gets netTimeout.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	remote := slices.Contains(remoteVerbs, verb(args))
	cctx := ctx
	if remote {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, netTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(cctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if remote && ctx.Err() == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("git %s: the remote gave no answer within %s; %s", verb(args), netTimeout, again)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// verb is the git command of args: the first word that is neither an option
// nor the value of a -c option.
func verb(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
	}
	return ""
}

// fetch gets origin's main and its release tags. Full ref names only: the
// repository has a tag called main as well as a branch.
func fetch(ctx context.Context, dir string) error {
	for _, spec := range []string{"+refs/heads/main:refs/remotes/origin/main", "+refs/tags/v*:refs/tags/v*"} {
		if _, err := git(ctx, dir, "fetch", "--quiet", "origin", spec); err != nil {
			return err
		}
	}
	return nil
}

// remoteTag returns the commit origin has tag at, and whether it has the tag.
// An annotated tag names its commit on the peeled line, and git leaves that
// line out when a pattern is given: so every tag is listed, and the name is
// matched here.
func remoteTag(ctx context.Context, dir, tag string) (string, bool, error) {
	out, err := git(ctx, dir, "ls-remote", "--tags", "origin")
	if err != nil {
		return "", false, err
	}
	var sha string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		switch f[1] {
		case "refs/tags/" + tag + "^{}": // an annotated tag: the commit it names
			return f[0], true, nil
		case "refs/tags/" + tag:
			sha = f[0]
		}
	}
	return sha, sha != "", nil
}

// push sends the local tag to origin.
func push(ctx context.Context, dir, tag string) error {
	_, err := git(ctx, dir, "push", "--quiet", "origin", "refs/tags/"+tag)
	return err
}

// short is the first seven characters of a commit.
func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
