package client

import "testing"

// On a Mac the board is the pasteboard, so the sync has a board and runs.
func TestClipboardBoard_IsThePasteboardOnDarwin(t *testing.T) {
	if _, ok := newClipboardBoard().(pasteboardBoard); !ok {
		t.Fatalf("newClipboardBoard() = %T; want pasteboardBoard", newClipboardBoard())
	}
}
