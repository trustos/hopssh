//go:build !(cgo && (darwin || windows))

package client

// An OS with no clipboard board here: Linux (a display tool would have to
// be wired in: X11 or Wayland), and the builds without cgo on macOS.
// startClipboardSync logs it as unavailable and runs no sync.

func newClipboardBoard() clipboardBoard { return nil }
