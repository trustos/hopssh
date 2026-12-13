// Command verify-desktop-release checks the desktop app's updates before
// release-desktop.yml uploads them: every <file>.sig in SIGDIR must sign
// DIR/<file> for this tag, with a desktop key in KEYDIR. Those are updater.pub,
// the key the app is built with, and updater.previous.pub while a key switch
// keeps the key it replaces (internal/selfupdate.DesktopKeys).
//
//	go run ./scripts/verify-desktop-release DIR SIGDIR TAG KEYDIR
package main

import (
	"fmt"
	"os"

	"github.com/trustos/hopssh/internal/selfupdate"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: verify-desktop-release DIR SIGDIR TAG KEYDIR")
		os.Exit(2)
	}
	dir, sigDir, tag, keyDir := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	if err := selfupdate.CheckDesktopDir(dir, sigDir, tag, keyDir); err != nil {
		fmt.Fprintf(os.Stderr, "verify-desktop-release: %s: %v\n", tag, err)
		os.Exit(1)
	}
	fmt.Printf("%s: every update in %s is signed with a desktop key in %s for this tag.\n", tag, sigDir, keyDir)
}
