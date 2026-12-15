//go:build darwin

package client

// The macOS pasteboard through /usr/bin/pbcopy and /usr/bin/pbpaste, so the
// build needs no cgo. The library this replaces (golang.design/x/clipboard)
// read NSPasteboard through cgo. The release darwin build is moving to
// CGO_ENABLED=0; release.yml and build-main.yml still build it with cgo on
// this branch.
//
// pbpaste reads the pasteboard of its own login session, the same as the
// agent does. A user's own run of the agent is in that session, and the tests
// here run that way. The bundled agent (a child of the app) is expected to be
// in it too; it is not run here. A root LaunchDaemon (system mode) is in the
// system session: whether it reaches the user's pasteboard is not verified
// (clipboardRootNote says so).
//
// NSPasteboard has a change counter, but pbpaste does not show it. So the
// watch reads the text once a second and sends it when it differs from the
// last reading (clipboardPoll). The library read the counter in-process, once
// a second, and read the text only on a change. Here each second spawns one
// pbpaste for the whole agent: every watching network shares that read.
// Measured on an M5 Max under a load average of about 35: a pbpaste costs
// about 7 ms of CPU, and a bare process start about 2 ms of that.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"
)

// The two tools. Variables so a test can put a stand-in in their place.
var (
	pbpasteBin = "/usr/bin/pbpaste"
	pbcopyBin  = "/usr/bin/pbcopy"
)

// clipboardWatchInterval is the change check: once a second, as the library
// checked the counter.
const clipboardWatchInterval = time.Second

// pasteboardTimeout bounds one pbpaste or pbcopy, so a stuck pasteboard
// server cannot hold the watcher forever.
const pasteboardTimeout = 5 * time.Second

// pasteboardBoard is the macOS clipboard, through pbpaste and pbcopy.
type pasteboardBoard struct{}

func newClipboardBoard() clipboardBoard { return pasteboardBoard{} }

// pasteboardPoll is the one pasteboard reader of the process. Every watch of
// every network reads through it, so a tick costs one pbpaste however many
// networks have sync on.
var pasteboardPoll = newClipboardPoll(clipboardWatchInterval, readPasteboardLogged)

// pasteboardFailing is the state readPasteboardLogged last saw. It is logged on
// a change of state only: a pasteboard that cannot be read would otherwise log
// every second.
var pasteboardFailing struct {
	sync.Mutex
	failing bool
}

// readPasteboardLogged is readPasteboard with the state logged.
func readPasteboardLogged(ctx context.Context) ([]byte, error) {
	content, err := readPasteboard(ctx)
	pasteboardFailing.Lock()
	defer pasteboardFailing.Unlock()
	if err != nil && !pasteboardFailing.failing {
		log.Printf("[clipboard] pasteboard read failed (sync sends nothing until it reads again): %v", err)
	}
	if err == nil && pasteboardFailing.failing {
		log.Printf("[clipboard] pasteboard reads again")
	}
	pasteboardFailing.failing = err != nil
	return content, err
}

func (pasteboardBoard) watch(ctx context.Context) <-chan []byte {
	return pasteboardPoll.watch(ctx)
}

// richHeader reports whether content starts with an RTF or PostScript (EPS)
// file header. pbcopy(1) stores input that starts with one as rich text, not
// as plain text, and pbpaste(1) returns that data when the pasteboard holds no
// plain text. So the board neither writes nor reads such content: the sync
// carries plain text only. The EPS check takes any "%!PS-Adobe-" start, which
// is wider than EPS; that is the conservative side.
func richHeader(content []byte) bool {
	return bytes.HasPrefix(content, []byte(`{\rtf`)) || bytes.HasPrefix(content, []byte("%!PS-Adobe-"))
}

func (pasteboardBoard) write(content []byte) error {
	if richHeader(content) {
		return fmt.Errorf("not written: it starts with an RTF or PostScript header, which pbcopy would store as rich text")
	}
	ctx, cancel := context.WithTimeout(context.Background(), pasteboardTimeout)
	defer cancel()
	return pbcopy(ctx, content)
}

// pbcopy puts content on the pasteboard as its text.
func pbcopy(ctx context.Context, content []byte) error {
	cmd := exec.CommandContext(ctx, pbcopyBin)
	cmd.Stdin = bytes.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pbcopy: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// readPasteboard returns the pasteboard's text, nil when it holds none, or
// holds only rich text (richHeader). At most clipboardSendMaxBytes+1 bytes are
// read: a longer text is cut there and comes back one byte over the limit,
// which the watcher skips as too big. The rest is not read, so a huge
// clipboard costs the same each second.
func readPasteboard(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, pasteboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, pbpasteBin)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	buf, readErr := io.ReadAll(io.LimitReader(stdout, clipboardSendMaxBytes+1))
	cut := len(buf) > clipboardSendMaxBytes
	if cut {
		cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, fmt.Errorf("pbpaste: %w", readErr)
	}
	if cut {
		return buf, nil
	}
	if waitErr != nil {
		return nil, fmt.Errorf("pbpaste: %w", waitErr)
	}
	if richHeader(buf) {
		return nil, nil
	}
	return buf, nil
}
