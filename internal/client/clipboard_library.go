//go:build cgo && windows

package client

// The OS clipboard through golang.design/x/clipboard, on Windows. The library
// is pure Go there, but this build still needs cgo; the next change lifts that.
// macOS has its own board (clipboard_darwin.go). Linux is excluded: the
// library needs the X11 development headers there, and a headless Linux
// server has no clipboard to sync.

import (
	"context"

	xclip "golang.design/x/clipboard"
)

// libraryBoard is the clipboard through golang.design/x/clipboard.
type libraryBoard struct{}

// newClipboardBoard returns the library's board, or nil when the library
// cannot start.
func newClipboardBoard() clipboardBoard {
	if xclip.Init() != nil {
		return nil
	}
	return libraryBoard{}
}

func (libraryBoard) watch(ctx context.Context) <-chan []byte {
	return xclip.Watch(ctx, xclip.FmtText)
}

// write cannot report a failure: the library returns none for a write.
func (libraryBoard) write(content []byte) error {
	xclip.Write(xclip.FmtText, content)
	return nil
}
