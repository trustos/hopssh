package main

import (
	"strings"
	"testing"
)

// The build of main predicts the tag a patch release gets, and a promotion
// refuses a build whose version is not that tag: a minor or major bump here
// would predict a tag no patch release makes.
func TestNextTagIsAPatchBump(t *testing.T) {
	for _, c := range []struct{ name, tags, want string }{
		{"the newest tag gets one more patch", "v0.11.41\nv0.11.42\n", "v0.11.43"},
		{"versions compare as numbers, not text", "v0.9.9\nv0.11.42\n", "v0.11.43"},
		{"blank lines are skipped", "\nv0.11.42\n\n", "v0.11.43"},
		{"without a tag the first release is v0.1.0", "", "v0.1.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := nextTag(strings.NewReader(c.tags))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("nextTag(%q) = %s, want %s", c.tags, got, c.want)
			}
		})
	}
}
