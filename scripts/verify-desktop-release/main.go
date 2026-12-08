// Command verify-desktop-release checks the desktop app's updates before
// release-desktop.yml uploads them, with the desktop key the app is built
// with: every <file>.sig in SIGDIR must sign DIR/<file> with the key in
// PUBFILE, for this tag (internal/selfupdate.CheckDesktopDir).
//
//	go run ./scripts/verify-desktop-release DIR SIGDIR TAG PUBFILE
package main

import (
	"fmt"
	"os"

	"github.com/trustos/hopssh/internal/selfupdate"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: verify-desktop-release DIR SIGDIR TAG PUBFILE")
		os.Exit(2)
	}
	dir, sigDir, tag, pub := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	if err := selfupdate.CheckDesktopDir(dir, sigDir, tag, pub); err != nil {
		fmt.Fprintf(os.Stderr, "verify-desktop-release: %s: %v\n", tag, err)
		os.Exit(1)
	}
	fmt.Printf("%s: every update in %s is signed with the key in %s for this tag.\n", tag, sigDir, pub)
}
