//go:build !darwin && !(cgo && windows)

package client

// An OS with no clipboard board here: Linux (a display tool would have to
// be wired in: X11 or Wayland), and Windows without cgo. runClipboardSync
// logs it as unavailable and runs no sync.

func newClipboardBoard() clipboardBoard { return nil }
