// Command verify-release checks a release's files before release.yml uploads
// them, with the code and the keys hop-agent update checks them with
// (internal/selfupdate): SHA256SUMS.minisig must sign SHA256SUMS with a key in
// internal/selfupdate/keys, for this tag, and SHA256SUMS must list every
// hop-* file in the directory with its hash.
//
//	go run ./scripts/verify-release DIR TAG
package main

import (
	"fmt"
	"os"

	"github.com/trustos/hopssh/internal/selfupdate"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: verify-release DIR TAG")
		os.Exit(2)
	}
	dir, tag := os.Args[1], os.Args[2]
	if err := selfupdate.CheckReleaseDir(dir, tag); err != nil {
		fmt.Fprintf(os.Stderr, "verify-release: %s: %v\n", tag, err)
		os.Exit(1)
	}
	fmt.Printf("%s: SHA256SUMS is signed with a release key for this tag and lists every binary in %s.\n", tag, dir)
}
