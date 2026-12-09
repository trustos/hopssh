package release

import "testing"

func TestNextTag(t *testing.T) {
	tags := []string{"main", "v0.9.10", "v0.11.2", "v0.11.35", "v0.12.0-rc1", "v1.0.0-rc.1", "v0.10.0-beta.1"}
	cases := []struct{ bump, want string }{
		{"patch", "v0.11.36"},
		{"minor", "v0.12.0"},
		{"major", "v1.0.0"},
	}
	for _, c := range cases {
		got, err := nextTag(tags, c.bump)
		if err != nil || got != c.want {
			t.Errorf("nextTag(%s) = %q, %v; want %q", c.bump, got, err, c.want)
		}
	}
}

// Tags compare by their numbers: v0.10.0 is newer than v0.9.10.
func TestNewestTagComparesNumbers(t *testing.T) {
	got, ok := newestTag([]string{"v0.9.10", "v0.10.0", "v0.2.0"})
	if !ok || got != "v0.10.0" {
		t.Errorf("newestTag = %q, %v; want v0.10.0", got, ok)
	}
	if got, err := nextTag([]string{"v0.9.10", "v0.10.0"}, "patch"); err != nil || got != "v0.10.1" {
		t.Errorf("nextTag = %q, %v; want v0.10.1", got, err)
	}
}

func TestFirstReleaseIsV010(t *testing.T) {
	for _, tags := range [][]string{nil, {"main"}, {"v0.1.0-rc1"}} {
		if got, err := nextTag(tags, "patch"); err != nil || got != "v0.1.0" {
			t.Errorf("nextTag(%v) = %q, %v; want v0.1.0", tags, got, err)
		}
	}
}

func TestNoReleaseTagIsNewest(t *testing.T) {
	if got, ok := newestTag([]string{"main", "v0.12.0-rc1"}); ok {
		t.Errorf("newestTag = %q, want no release", got)
	}
}

func TestBadBumpIsRefused(t *testing.T) {
	if _, err := nextTag([]string{"v0.1.0"}, "tiny"); err == nil {
		t.Error("nextTag accepted the bump tiny")
	}
}

func TestParseTag(t *testing.T) {
	for _, tag := range []string{"v0.0.1", "v10.20.30"} {
		if _, ok := parseTag(tag); !ok {
			t.Errorf("parseTag(%q) rejected a release tag", tag)
		}
	}
	for _, tag := range []string{"main", "v1.2", "v1.2.3-rc1", "1.2.3", "v1.2.3.4", "V1.2.3"} {
		if _, ok := parseTag(tag); ok {
			t.Errorf("parseTag(%q) accepted a tag that is not a release", tag)
		}
	}
}
