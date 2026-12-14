//go:build windows

package client

// The Windows clipboard through golang.design/x/clipboard. The library's
// Windows code is pure Go (Win32 calls through syscall), so this board
// works in a CGO_ENABLED=0 build too, as the release Windows build is. The
// macOS board is clipboard_darwin.go; Linux has none (clipboard_other.go).
// The library watches the clipboard's sequence number once a second and
// reads the text only when the number moved.

import (
	"context"

	xclip "golang.design/x/clipboard"
)

// libraryBoard is the Windows clipboard through golang.design/x/clipboard.
type libraryBoard struct{}

// newClipboardBoard returns the board, or nil when the library cannot start.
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
