package release

import (
	"context"
	"fmt"
	"path"
	"strings"
)

const (
	releaseKeyDir  = "internal/selfupdate/keys"              // the release keys hop-agent and hop-server are built with
	desktopKeyFile = "clients/desktop/src-tauri/updater.pub" // the key the desktop app is built with
)

// keySet is what a release is checked with: the keys committed to origin/main's
// commit, read from that commit. The checkout is not read, so a key changed
// there changes nothing that is released.
type keySet struct {
	release []string // the texts of keys/*.pub
	desktop string   // the text of updater.pub
}

// keysAt reads the keys of commit sha. A commit without a release key or without
// the desktop key is not released: nothing is tagged for it.
func keysAt(ctx context.Context, dir, sha string) (keySet, error) {
	out, err := git(ctx, dir, "ls-tree", "-r", "--name-only", sha, "--", releaseKeyDir, desktopKeyFile)
	if err != nil {
		return keySet{}, err
	}
	var ks keySet
	hasDesktop := false
	for _, name := range strings.Split(out, "\n") {
		isDesktop := name == desktopKeyFile
		if !isDesktop && !(path.Dir(name) == releaseKeyDir && strings.HasSuffix(name, ".pub")) {
			continue
		}
		text, err := git(ctx, dir, "show", sha+":"+name)
		if err != nil {
			return keySet{}, err
		}
		if isDesktop {
			ks.desktop, hasDesktop = text, true
		} else {
			ks.release = append(ks.release, text)
		}
	}
	if len(ks.release) == 0 {
		return keySet{}, fmt.Errorf("origin/main has no release key: merge the public keys first")
	}
	if !hasDesktop {
		return keySet{}, fmt.Errorf("origin/main has no desktop key (%s): merge the public keys first", desktopKeyFile)
	}
	return ks, nil
}
