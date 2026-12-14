// Command next-tag prints the release tag a patch release of the repository
// gets next: the newest release tag read from standard input, one per line,
// bumped with release.NextTag. The build of main (build-main.yml) predicts
// the tag its artifacts are stamped with this way, and the release tool makes
// the same bump, so the two agree while no other tag is made.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/trustos/hopssh/internal/release"
)

func main() {
	next, err := nextTag(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "next-tag:", err)
		os.Exit(1)
	}
	fmt.Println(next)
}

// nextTag returns the tag a patch release gets after the tags read from in.
func nextTag(in io.Reader) (string, error) {
	var tags []string
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		if tag := strings.TrimSpace(sc.Text()); tag != "" {
			tags = append(tags, tag)
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("reading the tags: %w", err)
	}
	return release.NextTag(tags, "patch")
}
