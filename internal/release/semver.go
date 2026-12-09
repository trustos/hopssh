package release

import (
	"fmt"
	"regexp"
	"strconv"
)

// tagPattern is a release tag. A branch named main, a pre-release such as
// v1.0.0-rc1 and any other tag is not a release.
var tagPattern = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)$`)

// version holds the numbers of a release tag.
type version struct{ major, minor, patch int }

// parseTag reads a release tag. It reports false for any other tag.
func parseTag(tag string) (version, bool) {
	m := tagPattern.FindStringSubmatch(tag)
	if m == nil {
		return version{}, false
	}
	var n [3]int
	for i := range n {
		v, err := strconv.Atoi(m[i+1])
		if err != nil {
			return version{}, false
		}
		n[i] = v
	}
	return version{n[0], n[1], n[2]}, true
}

func (v version) String() string {
	return fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch)
}

func (v version) less(o version) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

// newestTag returns the newest release tag of tags, compared by its numbers.
func newestTag(tags []string) (string, bool) {
	var best string
	var bestV version
	for _, t := range tags {
		v, ok := parseTag(t)
		if ok && (best == "" || bestV.less(v)) {
			best, bestV = t, v
		}
	}
	return best, best != ""
}

// ValidBump reports whether bump is a kind of release make release makes.
func ValidBump(bump string) error {
	switch bump {
	case "patch", "minor", "major":
		return nil
	}
	return fmt.Errorf("bump must be patch, minor or major, not %q", bump)
}

// nextTag is the release after the newest of tags, bumped. With no release
// yet, the first one is v0.1.0.
func nextTag(tags []string, bump string) (string, error) {
	if err := ValidBump(bump); err != nil {
		return "", err
	}
	cur, found := newestTag(tags)
	if !found {
		return "v0.1.0", nil
	}
	v, _ := parseTag(cur)
	switch bump {
	case "patch":
		v.patch++
	case "minor":
		v.minor++
		v.patch = 0
	case "major":
		v.major++
		v.minor, v.patch = 0, 0
	}
	return v.String(), nil
}
