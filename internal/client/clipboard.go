package client

// Phase L slice 2 — agent-side clipboard sync.
//
// Per-enrollment goroutine pair that:
//
//   1. Watches the local OS clipboard (text only in v1) through a
//      clipboardBoard: one per OS, in clipboard_*.go. An OS without a
//      board has no clipboard sync (clipboard_other.go).
//
//   2. POSTs each fresh local clip to the control plane's
//      /api/clipboard/announce endpoint. Loop-prevention: remembers the
//      hash of any clip we just wrote ourselves (see step 3) and
//      suppresses re-broadcast within 1.5 s.
//
//   3. Short-polls /api/clipboard/poll every 2 s for clips originating on
//      OTHER nodes in the same network. On a hit: hash-dedup vs the last
//      known clip; if new, write to the local clipboard. The hash + write
//      timestamp are stamped on `lastWriteHash`/`lastWriteAt` so the
//      watcher in step 1 doesn't re-announce our own remote-applied write.
//
// Privacy + safety:
//   - Only spawns when inst.enrollment.ClipboardSync == true
//     (off by default; opt-in per-(device, network)).
//   - 256 KB hard cap on outgoing announcements (server enforces the
//     same cap; agent skips locally).
//   - 1.5 s suppression window prevents the receive→write→watch→rebroadcast
//     loop classic to clipboard sync.
//   - Concealed items (password managers' org.nspasteboard.ConcealedType
//     marker) are NOT filtered: the macOS board does not read the marker, and
//     no other OS has a board. docs/features.md says so.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/google/uuid"
)

// clipboardBoard is one OS's clipboard as clipboard sync sees it: text only.
type clipboardBoard interface {
	// watch returns a channel that receives the clipboard's text each time
	// the clipboard changes. The text already there when watch is called is
	// not sent. The channel closes when ctx is done.
	watch(ctx context.Context) <-chan []byte
	// write puts content on the clipboard as its text.
	write(content []byte) error
}

// clipboardSendMaxBytes mirrors the server-side cap so we don't
// announce content the server will reject anyway. Agent-side check
// shortcuts the round trip + skips needless network use.
const clipboardSendMaxBytes = 256 * 1024

// clipboardWriteSuppress is how long after we just wrote-from-remote
// we ignore local change events. Enough to absorb the watcher's
// 1-tick latency on every supported OS.
const clipboardWriteSuppress = 1500 * time.Millisecond

// clipboardPollInterval governs the receive cadence. 2 s is the
// floor before users perceive sluggishness; combined with the
// 120 s server-side TTL we sit comfortably inside Apple Universal
// Clipboard's perceived UX window.
const clipboardPollInterval = 2 * time.Second

// clipboardSync is one agent-side coordinator per enrollment.
// Created on demand when enrollment.ClipboardSync flips on; closed
// when the enrollment is left or the toggle is flipped off.
type clipboardSync struct {
	name        string
	endpoint    string
	nodeID      string
	bearerToken string
	board       clipboardBoard
	// pollEvery is the receive cadence: clipboardPollInterval, unless a
	// test sets it before start.
	pollEvery time.Duration

	mu             sync.Mutex
	lastWriteHash  string
	lastWriteAt    time.Time
	lastSeenClipID string
	lastSeenSince  int64
	httpClient     *http.Client
}

// newClipboardSync builds the coordinator for the network called name. It
// starts nothing; start does.
func newClipboardSync(name, endpoint, nodeID, token string, board clipboardBoard) *clipboardSync {
	return &clipboardSync{
		name:        name,
		endpoint:    endpoint,
		nodeID:      nodeID,
		bearerToken: token,
		board:       board,
		pollEvery:   clipboardPollInterval,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			// HTTPS-only DisableKeepAlives matches the rest of the
			// agent's control-plane client (see CLAUDE.md "HTTP
			// keep-alives must be DISABLED" entry).
			Transport: &http.Transport{DisableKeepAlives: true},
		},
	}
}

// start runs the watcher and the receiver until ctx is done. The board's
// watch runs here, before the goroutines, so the text on the clipboard at
// this moment is the baseline.
func (c *clipboardSync) start(ctx context.Context) {
	go c.runWatcher(ctx, c.board.watch(ctx))
	go c.runReceiver(ctx)
}

// startClipboardSync spawns a clipboard-sync goroutine for inst. Returns nil
// if this OS has no clipboard for sync — the caller continues without it.
func startClipboardSync(ctx context.Context, inst *meshInstance, endpoint, nodeID, token string) *clipboardSync {
	return runClipboardSync(ctx, inst.name(), endpoint, nodeID, token, newClipboardBoard())
}

// runClipboardSync is startClipboardSync over the given board. A nil board
// means this OS has none: the sync is logged as off and nil comes back.
func runClipboardSync(ctx context.Context, name, endpoint, nodeID, token string, board clipboardBoard) *clipboardSync {
	if board == nil {
		log.Printf("[clipboard %s] off on %s: %s", name, runtime.GOOS, clipboardOffReason())
		return nil
	}
	cs := newClipboardSync(name, endpoint, nodeID, token, board)
	cs.start(ctx)
	log.Printf("[clipboard %s] started (announce + 2s poll)%s", name, clipboardRootNote())
	return cs
}

// clipboardRootNote says what a root agent on a Mac should expect from the
// pasteboard. The agent runs as root in system mode, a LaunchDaemon, which
// may not reach the logged-in user's pasteboard. Not verified on a device.
func clipboardRootNote() string {
	if runtime.GOOS == "darwin" && os.Geteuid() == 0 {
		return " (running as root, system mode: a LaunchDaemon may not reach the logged-in user's pasteboard; not verified)"
	}
	return ""
}

// clipboardOffReason says why this OS has no clipboard board, for the log.
func clipboardOffReason() string {
	if runtime.GOOS == "windows" {
		return "no board yet (password-manager copies are not filtered, and the board has not run on Windows)"
	}
	return "unsupported without a display tool (X11 and Wayland are not wired in)"
}

// runWatcher announces each fresh local clip, from changes, the board's
// watch. A clip this agent wrote from a remote announce is not sent back.
func (c *clipboardSync) runWatcher(ctx context.Context, changes <-chan []byte) {
	for {
		select {
		case <-ctx.Done():
			return
		case content, ok := <-changes:
			if !ok {
				return
			}
			if len(content) == 0 || len(content) > clipboardSendMaxBytes {
				continue
			}
			h := hashClipboard(content)
			c.mu.Lock()
			isOurOwnRemoteWrite := c.lastWriteHash == h &&
				time.Since(c.lastWriteAt) < clipboardWriteSuppress
			c.mu.Unlock()
			if isOurOwnRemoteWrite {
				continue
			}
			if err := c.announce(content, h); err != nil {
				log.Printf("[clipboard %s] announce failed: %v", c.name, err)
			}
		}
	}
}

// runReceiver polls /api/clipboard/poll for the latest clip on this
// agent's network from another node. On a hit, writes the content
// to the local clipboard and stamps lastWriteHash/lastWriteAt so the
// watcher doesn't re-announce.
func (c *clipboardSync) runReceiver(ctx context.Context) {
	t := time.NewTicker(c.pollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.poll()
		}
	}
}

func (c *clipboardSync) announce(content []byte, hash string) error {
	body, _ := json.Marshal(map[string]any{
		"nodeId":  c.nodeID,
		"clipId":  uuid.NewString(),
		"hash":    hash,
		"type":    "text",
		"size":    len(content),
		"content": content,
	})
	req, err := http.NewRequest(http.MethodPost, c.endpoint+"/api/clipboard/announce", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("announce: %s", resp.Status)
	}
	return nil
}

func (c *clipboardSync) poll() {
	c.mu.Lock()
	since := c.lastSeenSince
	c.mu.Unlock()

	url := fmt.Sprintf("%s/api/clipboard/poll?nodeId=%s&since=%d",
		c.endpoint, c.nodeID, since)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNoContent {
		return
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return
	}

	var payload struct {
		ClipID     string `json:"clipId"`
		Hash       string `json:"hash"`
		Type       string `json:"type"`
		Originator string `json:"originator"`
		Ts         int64  `json:"ts"`
		Content    []byte `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return
	}
	if payload.Type != "text" || len(payload.Content) == 0 {
		return
	}

	c.mu.Lock()
	if payload.ClipID == c.lastSeenClipID {
		c.mu.Unlock()
		return
	}
	c.lastSeenClipID = payload.ClipID
	if payload.Ts > c.lastSeenSince {
		c.lastSeenSince = payload.Ts
	}
	c.lastWriteHash = payload.Hash
	c.lastWriteAt = time.Now()
	c.mu.Unlock()

	if err := c.board.write(payload.Content); err != nil {
		log.Printf("[clipboard %s] write failed: %v", c.name, err)
	}
}

// clipReading is one reading of a clipboard's text, or the error of the read.
type clipReading struct {
	content []byte
	err     error
}

// clipboardPoll is the change detection of a clipboard with no change counter
// to watch. It reads the text once an interval and hands each reading to every
// watch of it, so one read runs per tick for the whole process, however many
// networks watch. Reads run only while a watch is open.
type clipboardPoll struct {
	interval time.Duration
	read     func(context.Context) ([]byte, error)

	mu      sync.Mutex
	watches map[chan clipReading]struct{}
	running bool
}

func newClipboardPoll(interval time.Duration, read func(context.Context) ([]byte, error)) *clipboardPoll {
	return &clipboardPoll{interval: interval, read: read, watches: map[chan clipReading]struct{}{}}
}

// watch returns the changes of the text from now on. The text there when
// watch is called is the baseline and is not sent, so text already on the
// clipboard when the watch starts is not announced. Each later change is sent
// once. An empty clipboard is a reading like any other, but nothing is sent
// for it. A failed reading is skipped. The channel closes when ctx is done.
func (p *clipboardPoll) watch(ctx context.Context) <-chan []byte {
	baseline := p.baseline(ctx)
	readings := make(chan clipReading, 1)
	p.add(readings)
	out := make(chan []byte, 1)
	go func() {
		defer close(out)
		defer p.remove(readings)
		sendChanges(ctx, baseline, readings, out)
	}()
	return out
}

// The baseline read at the start of a watch. A failed read is retried:
// clipboardBaselineTries reads, clipboardBaselineRetry apart, within
// clipboardBaselineWait, so a slow pasteboard does not hold the start back
// longer than that. If none reads, the first good reading is the baseline.
const (
	clipboardBaselineTries = 3
	clipboardBaselineRetry = 200 * time.Millisecond
	clipboardBaselineWait  = 3 * time.Second
)

func (p *clipboardPoll) baseline(ctx context.Context) clipReading {
	ctx, cancel := context.WithTimeout(ctx, clipboardBaselineWait)
	defer cancel()
	var r clipReading
	for i := 0; i < clipboardBaselineTries; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return r
			case <-time.After(clipboardBaselineRetry):
			}
		}
		content, err := p.read(ctx)
		r = clipReading{content, err}
		if err == nil {
			break
		}
	}
	return r
}

// sendChanges sends the text of each reading that differs from the last one.
// known is false while no reading has succeeded: then the first success is
// the baseline.
func sendChanges(ctx context.Context, baseline clipReading, readings <-chan clipReading, out chan<- []byte) {
	var last string
	known := baseline.err == nil
	if known {
		last = hashClipboard(baseline.content)
	}
	for {
		var r clipReading
		select {
		case <-ctx.Done():
			return
		case r = <-readings:
		}
		if r.err != nil {
			continue
		}
		h := hashClipboard(r.content)
		if !known {
			last, known = h, true
			continue
		}
		if h == last {
			continue
		}
		last = h
		if len(r.content) == 0 {
			continue
		}
		select {
		case out <- r.content:
		case <-ctx.Done():
			return
		}
	}
}

func (p *clipboardPoll) add(ch chan clipReading) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.watches[ch] = struct{}{}
	if !p.running {
		p.running = true
		go p.run()
	}
}

func (p *clipboardPoll) remove(ch chan clipReading) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.watches, ch)
}

// run reads once an interval while watches are open. It stops at the first
// tick after the last watch closes.
func (p *clipboardPoll) run() {
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for range t.C {
		p.mu.Lock()
		if len(p.watches) == 0 {
			p.running = false
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		content, err := p.read(context.Background())
		r := clipReading{content, err}
		p.mu.Lock()
		for ch := range p.watches {
			// A watch that has not taken its last reading gets this one
			// instead. Only this goroutine sends, so the send does not block.
			select {
			case <-ch:
			default:
			}
			ch <- r
		}
		p.mu.Unlock()
	}
}

// hashClipboard returns the SHA-256 hex of the clipboard payload.
// Used both server-side (announce body) and agent-side (loop break).
func hashClipboard(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
