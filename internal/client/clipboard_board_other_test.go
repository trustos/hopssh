//go:build !darwin

package client

import (
	"runtime"
	"testing"
)

// Off a Mac there is no board: none on Linux, and none on Windows until a
// filter for password-manager copies exists and the board has run there.
func TestClipboardBoard_IsNilOffDarwin(t *testing.T) {
	if b := newClipboardBoard(); b != nil {
		t.Fatalf("newClipboardBoard() = %T on %s; want nil", b, runtime.GOOS)
	}
}
