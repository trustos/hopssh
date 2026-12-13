package release

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/trustos/hopssh/internal/selfupdate"
)

const (
	releaseKeyDir   = "internal/selfupdate/keys" // the release keys hop-agent and hop-server are built with
	desktopKeyDir   = "clients/desktop/src-tauri"
	desktopKeyFile  = desktopKeyDir + "/" + selfupdate.DesktopKeyFile         // the key the desktop app is built with
	previousKeyFile = desktopKeyDir + "/" + selfupdate.DesktopPreviousKeyFile // the key a key switch replaces, while it is committed
)

// keySet is what a release is checked with: the keys committed to origin/main's
// commit, read from that commit. The checkout is not read, so a key changed
// there changes nothing that is released.
type keySet struct {
	release []string // the texts of keys/*.pub
	desktop []string // the texts of the desktop keys (selfupdate.DesktopKeys)
}

// keysAt reads the keys of commit sha. A commit without a release key or without
// the desktop key is not released: nothing is tagged for it.
func keysAt(ctx context.Context, dir, sha string) (keySet, error) {
	out, err := git(ctx, dir, "ls-tree", "-r", "--name-only", sha, "--", releaseKeyDir, desktopKeyFile, previousKeyFile)
	if err != nil {
		return keySet{}, err
	}
	var ks keySet
	desktopTexts := map[string]string{} // by file name, as selfupdate.DesktopKeys reads them
	for _, name := range strings.Split(out, "\n") {
		isDesktop := name == desktopKeyFile || name == previousKeyFile
		if !isDesktop && !(path.Dir(name) == releaseKeyDir && strings.HasSuffix(name, ".pub")) {
			continue
		}
		text, err := git(ctx, dir, "show", sha+":"+name)
		if err != nil {
			return keySet{}, err
		}
		if isDesktop {
			desktopTexts[path.Base(name)] = text
		} else {
			ks.release = append(ks.release, text)
		}
	}
	if len(ks.release) == 0 {
		return keySet{}, fmt.Errorf("origin/main has no release key: merge the public keys first")
	}
	if _, ok := desktopTexts[selfupdate.DesktopKeyFile]; !ok {
		return keySet{}, fmt.Errorf("origin/main has no desktop key (%s): merge the public keys first", desktopKeyFile)
	}
	if ks.desktop, err = selfupdate.DesktopKeys(desktopTexts); err != nil {
		return keySet{}, fmt.Errorf("origin/main: %w", err)
	}
	return ks, nil
}
