package client

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePbpaste writes a stand-in for pbpaste that runs body, and points
// pbpasteBin at it for the rest of the test.
func fakePbpaste(t *testing.T, body string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pbpaste")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := pbpasteBin
	pbpasteBin = p
	t.Cleanup(func() { pbpasteBin = saved })
}

func TestReadPasteboard_CutsALongTextAtTheLimit(t *testing.T) {
	fakePbpaste(t, "head -c 300000 /dev/zero")
	got, err := readPasteboard(context.Background())
	if err != nil {
		t.Fatalf("readPasteboard: %v", err)
	}
	// One byte over the limit: the watcher sees it as too big to send.
	if len(got) != clipboardSendMaxBytes+1 {
		t.Fatalf("read %d bytes; want %d", len(got), clipboardSendMaxBytes+1)
	}
}

func TestReadPasteboard_NoTextIsEmptyNotAnError(t *testing.T) {
	fakePbpaste(t, "exit 0")
	got, err := readPasteboard(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("readPasteboard = %d bytes, %v; want no text and no error", len(got), err)
	}
}

func TestReadPasteboard_AFailingPbpasteIsAnError(t *testing.T) {
	fakePbpaste(t, "echo 'no pasteboard' >&2; exit 3")
	if _, err := readPasteboard(context.Background()); err == nil {
		t.Fatal("a pbpaste that exits 3 read as no error")
	}
}

// pasteboardSkip ends a test that needs the real pasteboard and cannot run
// here. On CI (CI=true, which GitHub Actions sets) it fails instead: the Mac job
// runs these tests, and a skip there would pass with nothing checked.
func pasteboardSkip(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	if os.Getenv("CI") == "true" {
		t.Fatalf("NOT RUN on CI, where the pasteboard tests must run: %s", msg)
	}
	t.Skip(msg)
}

// keepUsersClipboard is the guard of the tests that write the user's own
// pasteboard. They run only in user mode: a root process runs in the system
// session, whose reach to the logged-in user's pasteboard is not verified. The clipboard's
// text is saved and put back when the test ends, also when it fails. A
// clipboard that holds anything but text is not touched, because the put-back
// would lose it. A copy the user makes while the test runs can be overwritten
// by the put-back.
func keepUsersClipboard(t *testing.T, ctx context.Context) {
	t.Helper()
	if os.Geteuid() == 0 {
		pasteboardSkip(t, "system mode (root): these tests run in the user's session; a root process's pasteboard is not verified")
	}
	if !onlyTextOnPasteboard(ctx) {
		pasteboardSkip(t, "the clipboard holds more than text; the test would not put it back")
	}
	saved, err := runPbpasteUncapped(ctx)
	if err != nil {
		pasteboardSkip(t, "no pasteboard in this session: %v", err)
	}
	t.Cleanup(func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer rcancel()
		if err := pbcopy(rctx, saved); err != nil {
			t.Errorf("RESTORE FAILED: the clipboard's text was not put back: %v", err)
			return
		}
		back, err := runPbpasteUncapped(rctx)
		if err != nil || !bytes.Equal(back, saved) {
			t.Errorf("RESTORE FAILED: the clipboard reads back %d bytes, not the %d saved (read: %v)", len(back), len(saved), err)
		}
	})
}

// The round trip through the user's own pasteboard: what the board writes is
// what it reads back, and the watch sends the change.
func TestPasteboard_RoundTripKeepsTheUsersClipboard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	keepUsersClipboard(t, ctx)

	board := pasteboardBoard{}
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	changes := board.watch(watchCtx) // the saved text is the baseline

	marker := []byte(fmt.Sprintf("hop clipboard test \u00e9 \u2713\r\nline two %d", time.Now().UnixNano()))
	if err := board.write(marker); err != nil {
		t.Fatalf("write: %v", err)
	}
	select {
	case got := <-changes:
		if !bytes.Equal(got, marker) {
			t.Fatalf("watch sent %q; want the marker %q", got, marker)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watch did not send the change in 10 s")
	}
	back, err := readPasteboard(ctx)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !bytes.Equal(back, marker) {
		t.Fatalf("read back %q; want the marker %q", back, marker)
	}
}

// The sync over the real pasteboard and a fake control plane: a copy made
// here is announced, and a clip from another node is written to the pasteboard
// once, and is not announced back.
func TestPasteboard_SyncAnnouncesACopyAndWritesARemoteClip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	keepUsersClipboard(t, ctx)

	cp, srv := newFakeControlPlane(t)
	cs := newClipboardSync("net", srv.URL, "node-a", "tok", pasteboardBoard{})
	cs.pollEvery = 100 * time.Millisecond
	syncCtx, stopSync := context.WithCancel(ctx)
	defer stopSync()
	cs.start(syncCtx)

	stamp := time.Now().UnixNano()
	local := fmt.Sprintf("local copy %d", stamp)
	remote := fmt.Sprintf("remote clip %d", stamp)
	after := fmt.Sprintf("after the remote clip %d", stamp)

	if err := pbcopy(ctx, []byte(local)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the local copy announced", func() bool { return announcedText(cp, local) })

	cp.queuePoll(remoteClip("remote-1", remote))
	waitUntil(t, "the remote clip on the pasteboard", func() bool {
		got, err := readPasteboard(ctx)
		return err == nil && string(got) == remote
	})

	// The watch reads once a second. Two seconds let it read the remote clip's
	// change, which must be suppressed, before the later copy is announced.
	time.Sleep(2500 * time.Millisecond)
	if err := pbcopy(ctx, []byte(after)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the later copy announced", func() bool { return announcedText(cp, after) })
	if announcedText(cp, remote) {
		t.Fatal("the remote clip written to the pasteboard was announced back")
	}
}

// announcedText reports whether the control plane has an announcement of text.
func announcedText(cp *fakeControlPlane, text string) bool {
	for _, a := range cp.announcements() {
		if string(a.Content) == text {
			return true
		}
	}
	return false
}

// onlyTextOnPasteboard asks AppleScript for the clipboard's types. The
// clipboard is text when every type it lists is one of the text ones. An
// empty clipboard lists none and counts as text. An error counts as not.
func onlyTextOnPasteboard(ctx context.Context) bool {
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", "clipboard info").Output()
	if err != nil {
		return false
	}
	info := strings.TrimSpace(string(out))
	if info == "" {
		return true
	}
	// A list of type and size pairs: «class utf8», 190, string, 190, ...
	text := map[string]bool{
		"«class utf8»": true, "«class ut16»": true, "«class utxt»": true,
		"string": true, "text": true, "Unicode text": true,
	}
	parts := strings.Split(info, ", ")
	for i := 0; i < len(parts); i += 2 {
		if !text[parts[i]] {
			return false
		}
	}
	return true
}

// runPbpasteUncapped is the whole clipboard text, for saving it. The watcher's
// read is capped; a save is not.
func runPbpasteUncapped(ctx context.Context) ([]byte, error) {
	return exec.CommandContext(ctx, pbpasteBin).Output()
}


// fakePbcopy is fakePbpaste for pbcopy: a stand-in that runs body, with what
// it is given on its standard input.
func fakePbcopy(t *testing.T, body string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pbcopy")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := pbcopyBin
	pbcopyBin = p
	t.Cleanup(func() { pbcopyBin = saved })
}

// pbpaste returns rich text itself when the pasteboard holds no plain text
// (pbpaste(1)). That is not text for sync, so nothing is read.
func TestReadPasteboard_RichTextWithNoPlainTextIsNoText(t *testing.T) {
	for name, body := range map[string]string{
		"RTF": `printf '%s' '{\rtf1\ansi hello}'`,
		"EPS": `printf '%s' '%!PS-Adobe-3.0 EPSF-3.0'`,
	} {
		t.Run(name, func(t *testing.T) {
			fakePbpaste(t, body)
			got, err := readPasteboard(context.Background())
			if err != nil || len(got) != 0 {
				t.Fatalf("readPasteboard = %q, %v; want no text and no error", got, err)
			}
		})
	}
}

// A header only counts at the start: text that mentions RTF is text.
func TestReadPasteboard_TextThatMentionsRTFLaterIsText(t *testing.T) {
	fakePbpaste(t, `printf '%s' 'a {\rtf1 in the middle'`)
	got, err := readPasteboard(context.Background())
	if err != nil || string(got) != `a {\rtf1 in the middle` {
		t.Fatalf("readPasteboard = %q, %v; want the text", got, err)
	}
}

// pbcopy stores input that starts with an RTF or EPS header as rich text, so
// the board refuses it and does not call pbcopy at all.
func TestWritePasteboard_RefusesRichHeaders(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	fakePbcopy(t, "touch '"+marker+"'; cat > /dev/null")
	for _, text := range []string{`{\rtf1\ansi hello}`, "%!PS-Adobe-3.0 EPSF-3.0\n"} {
		if err := (pasteboardBoard{}).write([]byte(text)); err == nil {
			t.Fatalf("write(%q) = nil; want an error, since pbcopy would store it as rich text", text)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("pbcopy ran for a rich header; it must not")
	}
}

// Plain text, even text that mentions RTF, is written through pbcopy as it is.
func TestWritePasteboard_PlainTextGoesToPbcopy(t *testing.T) {
	out := filepath.Join(t.TempDir(), "got")
	fakePbcopy(t, "cat > '"+out+"'")
	want := `plain text, which mentions {\rtf later`
	if err := (pasteboardBoard{}).write([]byte(want)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != want {
		t.Fatalf("pbcopy was given %q (%v); want %q", got, err, want)
	}
}

// readPasteboard reads an empty pasteboard as no text and no error. That rests
// on pbpaste exiting 0 when the pasteboard has no text, which the fakes above
// assume. This runs the real pbpaste on the font pasteboard (read only; not the
// general clipboard) and expects exit 0 with no output. Font text would make the
// check meaningless, so then it does not run.
func TestPbpaste_ExitsZeroWhenThePasteboardHasNoText(t *testing.T) {
	out, err := exec.Command(pbpasteBin, "-pboard", "font").Output()
	if err != nil {
		t.Fatalf("pbpaste -pboard font exited with %v; an empty pasteboard must read as no text, not an error", err)
	}
	if len(out) != 0 {
		pasteboardSkip(t, "the font pasteboard holds %d bytes; the check needs an empty pasteboard", len(out))
	}
}
