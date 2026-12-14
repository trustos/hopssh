package release

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trustos/hopssh/internal/selfupdate"
)

const (
	checksumsName  = "SHA256SUMS"
	signatureName  = "SHA256SUMS.minisig"
	installScript  = "install.sh"
	macOSUpdateKey = "hopssh-macos-aarch64.app.tar.gz"
)

// sumLine is a line of SHA256SUMS as sha256sum writes it.
var sumLine = regexp.MustCompile(`^([0-9a-f]{64})  ([A-Za-z0-9._-]+)$`)

// verifyGo checks the Go files of tag, which release.yml published, with the
// code and keys hop-agent update uses: SHA256SUMS is signed for the tag, each
// file it names has the digest GitHub gives it, every hop-* file is in it, and
// install.sh is there. It runs before the deploy: the server and the agents
// update from these files.
func (r *releaser) verifyGo(ctx context.Context, tag string) error {
	rel, err := r.waitRelease(ctx, tag)
	if err != nil {
		return err
	}
	sums, err := download(ctx, *rel.asset(checksumsName))
	if err != nil {
		return err
	}
	sig, err := download(ctx, *rel.asset(signatureName))
	if err != nil {
		return err
	}
	if err := selfupdate.VerifyChecksumsWith(r.keys.release, sums, sig, tag); err != nil {
		return fmt.Errorf("%s is not verified: %v", tag, err)
	}
	listed, err := checkSums(sums, rel)
	if err != nil {
		return fmt.Errorf("%s is not verified: %v", tag, err)
	}
	if rel.asset(installScript) == nil {
		return fmt.Errorf("%s is not verified: the release has no %s", tag, installScript)
	}
	r.logf("verified %s: SHA256SUMS is signed for it, %d files match their digests", tag, len(listed))
	return nil
}

// verifyDesktop checks the desktop updates of tag once the desktop run has
// passed: each is signed for this tag and file name by one of the desktop keys
// of origin/main, and the macOS update is among them. It returns their names.
// A look at the release that fails is tried again until ReleaseWait has passed.
func (r *releaser) verifyDesktop(ctx context.Context, tag string) ([]string, error) {
	rel, err := pollRead(ctx, r, "the release "+tag, time.Now().Add(r.cfg.ReleaseWait), r.cfg.ReleaseWait, func(c context.Context) (ghRelease, error) {
		var rel ghRelease
		err := r.api.get(c, "releases/tags/"+tag, &rel)
		return rel, err
	})
	if err != nil {
		return nil, err
	}
	updates, err := r.checkUpdates(ctx, rel, tag)
	if err != nil {
		return nil, fmt.Errorf("%s is not verified: %v", tag, err)
	}
	r.logf("verified %s desktop: %d updates are signed for it: %s", tag, len(updates), strings.Join(updates, ", "))
	return updates, nil
}

// waitRelease returns the release of tag once its SHA256SUMS and the signature
// of it are up. The files of a release come in over minutes. A look that fails
// is tried again until ReleaseWait has passed (see failedLook).
func (r *releaser) waitRelease(ctx context.Context, tag string) (ghRelease, error) {
	deadline := time.Now().Add(r.cfg.ReleaseWait)
	for {
		var rel ghRelease
		err := r.api.get(ctx, "releases/tags/"+tag, &rel)
		if err != nil && !notFound(err) {
			if err := r.failedLook(ctx, "the release "+tag, err, deadline, r.cfg.ReleaseWait); err != nil {
				return ghRelease{}, err
			}
		} else if err == nil && rel.asset(checksumsName) != nil && rel.asset(signatureName) != nil {
			return rel, nil
		}
		if time.Now().After(deadline) {
			return ghRelease{}, fmt.Errorf("%s has no %s and its signature after %s", tag, checksumsName, r.cfg.ReleaseWait)
		}
		if err := r.sleep(ctx); err != nil {
			return ghRelease{}, err
		}
	}
}

// checkSums reads SHA256SUMS. Each line names an uploaded file whose digest
// GitHub gives is the hash on the line, and every hop-* file is on it. It
// returns the lines by file name.
func checkSums(sums []byte, rel ghRelease) (map[string]string, error) {
	listed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
		m := sumLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("%s: %q is not a line of sha256sum", checksumsName, line)
		}
		name, hash := m[2], m[1]
		if _, twice := listed[name]; twice {
			return nil, fmt.Errorf("%s names %s twice", checksumsName, name)
		}
		a := rel.asset(name)
		if a == nil {
			return nil, fmt.Errorf("%s names %s, which the release does not have", checksumsName, name)
		}
		if a.Digest != "sha256:"+hash {
			return nil, fmt.Errorf("%s: GitHub's digest is not the hash %s gives", name, checksumsName)
		}
		listed[name] = hash
	}
	if len(listed) == 0 {
		return nil, fmt.Errorf("%s names no file", checksumsName)
	}
	for _, a := range rel.Assets {
		if _, ok := listed[a.Name]; strings.HasPrefix(a.Name, "hop-") && !ok {
			return nil, fmt.Errorf("%s is not in %s", a.Name, checksumsName)
		}
	}
	return listed, nil
}

// checkUpdates checks each desktop update: a file X with a signature X.sig is
// in the release, and the signature is by one of the desktop keys of origin/main
// (selfupdate.DesktopKeys), for this tag and this file name. It returns the
// names, sorted. The macOS update must be among them.
func (r *releaser) checkUpdates(ctx context.Context, rel ghRelease, tag string) ([]string, error) {
	pubs := r.keys.desktop
	var names []string
	for _, sig := range rel.Assets {
		name, ok := strings.CutSuffix(sig.Name, ".sig")
		if !ok || sig.State != "uploaded" {
			continue
		}
		file := rel.asset(name)
		if file == nil {
			return nil, fmt.Errorf("%s has a signature but is not in the release", name)
		}
		body, err := download(ctx, *file)
		if err != nil {
			return nil, err
		}
		sigBody, err := download(ctx, sig)
		if err != nil {
			return nil, err
		}
		if err := selfupdate.VerifyDesktopUpdate(pubs, body, sigBody, name, tag); err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		names = append(names, name)
	}
	if !slices.Contains(names, macOSUpdateKey) {
		return nil, fmt.Errorf("the release has no signed macOS update (%s)", macOSUpdateKey)
	}
	slices.Sort(names)
	return names, nil
}

// waitLatest waits until GitHub's latest release is tag. The last workflow to
// finish makes it so (scripts/release-mark-latest.sh).
func (r *releaser) waitLatest(ctx context.Context, tag string) error {
	deadline := time.Now().Add(r.cfg.ReleaseWait)
	for {
		latest, err := r.latestTag(ctx)
		if err != nil {
			if err := r.failedLook(ctx, "GitHub's latest release", err, deadline, r.cfg.ReleaseWait); err != nil {
				return err
			}
		} else if latest == tag {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s is not GitHub's latest release after %s (latest: %q)", tag, r.cfg.ReleaseWait, latest)
		}
		if err := r.sleep(ctx); err != nil {
			return err
		}
	}
}

// latestTag returns the tag of GitHub's latest release, or "" when there is none.
func (r *releaser) latestTag(ctx context.Context) (string, error) {
	var latest struct {
		TagName string `json:"tag_name"`
	}
	err := r.api.get(ctx, "releases/latest", &latest)
	if notFound(err) {
		return "", nil
	}
	return latest.TagName, err
}
