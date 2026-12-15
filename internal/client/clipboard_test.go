package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeBoard is a clipboard the test drives. What the test sends on changes
// is what the watcher sees; what the receiver writes is kept for the test.
type fakeBoard struct {
	changes chan []byte

	mu     sync.Mutex
	writes [][]byte
}

func newFakeBoard() *fakeBoard {
	return &fakeBoard{changes: make(chan []byte, 16)}
}

func (f *fakeBoard) watch(context.Context) <-chan []byte { return f.changes }

func (f *fakeBoard) write(content []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, append([]byte(nil), content...))
	return nil
}

func (f *fakeBoard) written() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.writes...)
}

// fakeControlPlane is the two clipboard endpoints of the control plane. It
// records announcements and answers polls from a queue (204 when empty).
type fakeControlPlane struct {
	mu        sync.Mutex
	announced []fakeAnnounce
	polls     []string
}

type fakeAnnounce struct {
	NodeID  string `json:"nodeId"`
	ClipID  string `json:"clipId"`
	Hash    string `json:"hash"`
	Type    string `json:"type"`
	Content []byte `json:"content"`
}

func newFakeControlPlane(t *testing.T) (*fakeControlPlane, *httptest.Server) {
	t.Helper()
	cp := &fakeControlPlane{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/clipboard/announce", func(w http.ResponseWriter, r *http.Request) {
		var a fakeAnnounce
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cp.mu.Lock()
		cp.announced = append(cp.announced, a)
		cp.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/clipboard/poll", func(w http.ResponseWriter, r *http.Request) {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		if len(cp.polls) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body := cp.polls[0]
		cp.polls = cp.polls[1:]
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return cp, srv
}

func (cp *fakeControlPlane) queuePoll(body string) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.polls = append(cp.polls, body)
}

func (cp *fakeControlPlane) announcements() []fakeAnnounce {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]fakeAnnounce(nil), cp.announced...)
}

// waitUntil fails the test unless cond holds within a few seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestClipboardSync_AnnouncesEachChangeOnce(t *testing.T) {
	cp, srv := newFakeControlPlane(t)
	board := newFakeBoard()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs := newClipboardSync("net", srv.URL, "node-a", "tok", board)
	cs.start(ctx)

	board.changes <- []byte("one")
	board.changes <- []byte("two")
	waitUntil(t, "two announcements", func() bool { return len(cp.announcements()) == 2 })

	got := cp.announcements()
	if string(got[0].Content) != "one" || string(got[1].Content) != "two" {
		t.Fatalf("announced %q, %q; want one, two", got[0].Content, got[1].Content)
	}
	if got[0].NodeID != "node-a" || got[0].Type != "text" {
		t.Fatalf("announcement carries node %q type %q; want node-a text", got[0].NodeID, got[0].Type)
	}
	if got[0].Hash != hashClipboard([]byte("one")) {
		t.Fatalf("announced hash %s, want the SHA-256 of the content", got[0].Hash)
	}
}

func TestClipboardSync_SkipsEmptyAndOversizeText(t *testing.T) {
	cp, srv := newFakeControlPlane(t)
	board := newFakeBoard()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs := newClipboardSync("net", srv.URL, "node-a", "tok", board)
	cs.start(ctx)

	board.changes <- nil
	board.changes <- bytes.Repeat([]byte("x"), clipboardSendMaxBytes+1)
	board.changes <- []byte("ok")
	// The watcher handles changes in order: once "ok" is announced, the
	// empty and the oversize change before it were handled and skipped.
	waitUntil(t, "the announcement of ok", func() bool { return len(cp.announcements()) == 1 })
	if got := cp.announcements(); string(got[0].Content) != "ok" {
		t.Fatalf("announced %d bytes first; want only ok", len(got[0].Content))
	}
}

// remoteClip is a poll answer for a clip another node announced.
func remoteClip(id, text string) string {
	return `{"clipId":"` + id + `","hash":"` + hashClipboard([]byte(text)) +
		`","type":"text","originator":"node-b","ts":1,"content":"` +
		base64.StdEncoding.EncodeToString([]byte(text)) + `"}`
}

func TestClipboardSync_RemoteClipIsWrittenOnceNotTwice(t *testing.T) {
	cp, srv := newFakeControlPlane(t)
	board := newFakeBoard()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs := newClipboardSync("net", srv.URL, "node-a", "tok", board)
	cs.pollEvery = 5 * time.Millisecond
	cs.start(ctx)

	cp.queuePoll(remoteClip("c1", "from peer"))
	cp.queuePoll(remoteClip("c1", "from peer")) // the same clip again
	cp.queuePoll(remoteClip("c2", "later"))     // polls run in order: "later" comes after the copy
	waitUntil(t, "the second remote clip on the board", func() bool { return len(board.written()) == 2 })
	if got := board.written(); string(got[0]) != "from peer" || string(got[1]) != "later" {
		t.Fatalf("board written %q; want each remote clip once", got)
	}
}

func TestClipboardSync_RemoteClipIsNotEchoedBack(t *testing.T) {
	cp, srv := newFakeControlPlane(t)
	board := newFakeBoard()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs := newClipboardSync("net", srv.URL, "node-a", "tok", board)
	cs.pollEvery = 5 * time.Millisecond
	cs.start(ctx)

	cp.queuePoll(remoteClip("c1", "from peer"))
	waitUntil(t, "the remote clip on the board", func() bool { return len(board.written()) == 1 })

	// The board reports the write as a change. It must not be sent back.
	board.changes <- []byte("from peer")
	board.changes <- []byte("local marker")
	waitUntil(t, "the local marker announcement", func() bool {
		for _, a := range cp.announcements() {
			if string(a.Content) == "local marker" {
				return true
			}
		}
		return false
	})
	for _, a := range cp.announcements() {
		if string(a.Content) != "local marker" {
			t.Fatalf("announced %q; the remote clip was echoed back", a.Content)
		}
	}
}

// clipboardPoll sends each change of the text and nothing else. The text
// there when the watch starts is the baseline and is not sent.
func TestClipboardPoll_SendsEachChangeAndNothingElse(t *testing.T) {
	var mu sync.Mutex
	text := "old"
	read := func(context.Context) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		return []byte(text), nil
	}
	set := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		text = s
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := newClipboardPoll(time.Millisecond, read).watch(ctx)

	set("first")
	if got := recvWithin(t, changes); got != "first" {
		t.Fatalf("sent %q; want first", got)
	}
	set("first") // unchanged: not sent again
	set("second")
	if got := recvWithin(t, changes); got != "second" {
		t.Fatalf("sent %q; want second", got)
	}
	set("") // cleared: not sent, but it is the new reading
	set("third")
	if got := recvWithin(t, changes); got != "third" {
		t.Fatalf("sent %q after a clear; want third (an empty clipboard is never sent)", got)
	}
}

func TestClipboardPoll_TextThereAtStartIsNotSent(t *testing.T) {
	read := func(context.Context) ([]byte, error) { return []byte("old"), nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := newClipboardPoll(time.Millisecond, read).watch(ctx)
	select {
	case got := <-changes:
		t.Fatalf("sent %q at start; the text already there is not a change", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestClipboardPoll_FailedReadsAreSkipped(t *testing.T) {
	var mu sync.Mutex
	text, failing := "base", false
	read := func(context.Context) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if failing {
			return nil, errTestPasteboard
		}
		return []byte(text), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := newClipboardPoll(time.Millisecond, read).watch(ctx)

	mu.Lock()
	failing, text = true, "while failing"
	mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	select {
	case got := <-changes:
		t.Fatalf("sent %q from a failed read", got)
	default:
	}
	mu.Lock()
	failing = false
	mu.Unlock()
	if got := recvWithin(t, changes); got != "while failing" {
		t.Fatalf("sent %q once reads work again; want the change that was read after the failures", got)
	}
}

// Each watch of a clipboard is one read a tick for the process, not one read
// a tick per watch: three networks with sync on cost what one does.
func TestClipboardPoll_OneReadATickForAllWatches(t *testing.T) {
	var reads atomic.Int64
	read := func(context.Context) ([]byte, error) {
		reads.Add(1)
		return []byte("text"), nil
	}
	const interval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newClipboardPoll(interval, read)
	for i := 0; i < 3; i++ {
		p.watch(ctx)
	}
	start := time.Now()
	time.Sleep(500 * time.Millisecond)
	ticks := int64(time.Since(start) / interval)
	// Three baselines, then at most one read a tick. A read per watch per
	// tick would be about three times the ticks.
	if got := reads.Load(); got > 3+ticks+2 {
		t.Fatalf("%d reads in about %d ticks with 3 watches; want one read a tick", got, ticks)
	}
}

// A read at start that fails is retried before the watch starts, so a copy
// made after the start is sent. A failed first read used to make the next
// good one the baseline, which swallowed that copy.
func TestClipboardPoll_AFailedBaselineIsRetried(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	text := "before start"
	read := func(context.Context) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return nil, errTestPasteboard
		}
		return []byte(text), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := newClipboardPoll(20*time.Millisecond, read).watch(ctx)
	mu.Lock()
	text = "copied after start"
	mu.Unlock()
	if got := recvWithin(t, changes); got != "copied after start" {
		t.Fatalf("sent %q; want the copy made after start", got)
	}
}

// A baseline that never reads (every try fails) is taken from the first good
// reading after the start. That text is not sent; a copy after it is.
func TestClipboardPoll_ABaselineThatNeverReadsIsTheFirstGoodReading(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	text := "on the clipboard"
	read := func(context.Context) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= clipboardBaselineTries {
			return nil, errTestPasteboard
		}
		return []byte(text), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes := newClipboardPoll(5*time.Millisecond, read).watch(ctx)
	waitUntil(t, "the first good reading after the failed tries", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls > clipboardBaselineTries
	})
	time.Sleep(200 * time.Millisecond) // the reading is taken as the baseline (a late consumer must not see the copy first)
	mu.Lock()
	text = "later"
	mu.Unlock()
	if got := recvWithin(t, changes); got != "later" {
		t.Fatalf("sent %q first; want the copy after the baseline (the baseline itself is not sent)", got)
	}
}

// With no watch open there is no read: the reads end once the last watch
// closes, so an agent with no network syncing reads nothing.
func TestClipboardPoll_StopsReadingWhenTheLastWatchCloses(t *testing.T) {
	var reads atomic.Int64
	read := func(context.Context) ([]byte, error) {
		reads.Add(1)
		return []byte("text"), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	newClipboardPoll(5*time.Millisecond, read).watch(ctx)
	time.Sleep(50 * time.Millisecond)
	cancel()
	time.Sleep(200 * time.Millisecond) // the tick that finds no watch ends the reads
	before := reads.Load()
	time.Sleep(100 * time.Millisecond)
	if after := reads.Load(); after > before {
		t.Fatalf("%d reads after the last watch closed; want none", after-before)
	}
}

// recvWithin returns the next text sent, failing the test after 5 s.
func recvWithin(t *testing.T, changes <-chan []byte) string {
	t.Helper()
	select {
	case got := <-changes:
		return string(got)
	case <-time.After(5 * time.Second):
		t.Fatal("no change sent in 5 s")
		return ""
	}
}

var errTestPasteboard = errors.New("pasteboard unreadable")

func TestClipboardSync_OffWithoutABoard(t *testing.T) {
	if cs := runClipboardSync(context.Background(), "net", "http://127.0.0.1:1", "node", "tok", nil); cs != nil {
		t.Fatal("a sync started with no clipboard board on this OS")
	}
}

func TestClipboardSync_AnnounceFailureIsLoggedNotFatal(t *testing.T) {
	// A control plane that refuses every announce: the watcher goes on to
	// the next change instead of stopping.
	var refused sync.WaitGroup
	refused.Add(2)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/clipboard/announce", func(w http.ResponseWriter, r *http.Request) {
		refused.Done()
		http.Error(w, "no", http.StatusTooManyRequests)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	board := newFakeBoard()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	newClipboardSync("net", srv.URL, "node-a", "tok", board).start(ctx)
	board.changes <- []byte("first")
	board.changes <- []byte("second")
	done := make(chan struct{})
	go func() { refused.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher stopped after a refused announce")
	}
}
