// Command next-tag prints the release tag a patch release of the repository
// gets next: the newest release tag read from standard input, one per line,
// bumped with release.NextTag. The build of main (build-main.yml) predicts
// the tag its artifacts are stamped with this way, and the release tool makes
// the same bump, so the two agree while no other tag is made.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/trustos/hopssh/internal/release"
)

func main() {
	var tags []string
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if tag := strings.TrimSpace(sc.Text()); tag != "" {
			tags = append(tags, tag)
		}
	}
	if err := sc.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "next-tag: reading the tags:", err)
		os.Exit(1)
	}
	next, err := release.NextTag(tags, "patch")
	if err != nil {
		fmt.Fprintln(os.Stderr, "next-tag:", err)
		os.Exit(1)
	}
	fmt.Println(next)
}
