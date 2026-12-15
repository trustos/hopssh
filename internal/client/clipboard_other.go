//go:build !darwin

package client

// An OS with no clipboard board here: Linux (a display tool, X11 or Wayland,
// would have to be wired in) and Windows. The Windows board was taken out:
// it sends password-manager copies, since nothing filters them there, and it
// has not run on a Windows machine. clipboardOffReason says which, for the log.

func newClipboardBoard() clipboardBoard { return nil }
