package main

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewLogLines(t *testing.T) {
	dir := t.TempDir()
	logf, pos := filepath.Join(dir, "log"), filepath.Join(dir, "pos")
	write := func(s string, flag int) {
		f, err := os.OpenFile(logf, flag|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}
	write("2026/11/25 10:00:00 [renew home] renewal failed: 401: old\n", os.O_APPEND)
	if got, _ := newLogLines(logf, pos); len(got) != 0 {
		t.Fatalf("the first call must only note the end of the log, got %q", got)
	}
	write("2026/11/25 10:01:00 [renew home] cert OK, renewal due in 3h (next poll in 1m0s)\n"+
		"2026/11/25 10:02:00 [renew home] certificate renewed successfully\n"+
		`time="x" level=info msg="Loaded send_recv_error config" sendRecvError=always`+"\n"+
		`time="x" level=error msg="Failed to send"`+"\n"+
		"2026/11/25 10:03:00 [agent home] WATCHDOG: invoking auto-restart\n", os.O_APPEND)
	got, more := newLogLines(logf, pos)
	if len(got) != 3 || more != 0 {
		t.Fatalf("want the renewal, the error and the watchdog, got %d: %q", len(got), got)
	}
	if got, _ := newLogLines(logf, pos); len(got) != 0 {
		t.Fatalf("nothing new, got %q", got)
	}
	// A rotated log is shorter than where we stood: read it from its start.
	write("2026/11/26 00:00:00 [renew work] certificate renewed successfully\n", os.O_TRUNC)
	if got, _ := newLogLines(logf, pos); len(got) != 1 || !strings.Contains(got[0], "work") {
		t.Fatalf("after a rotation want the one new line, got %q", got)
	}
}

// TestHoldWritesSilence puts a line between hold and echo that stops
// carrying for a while, as a path that is gone does, and then is cut. Each step
// waits for what it needs, not for a fixed time: on a slow machine the first
// answer after the stall came later than the line was cut, and no silence was
// written.
func TestHoldWritesSilence(t *testing.T) {
	const (
		stall    = 2 * time.Second // well over silenceAfter: an answer read late makes the silence shorter
		patience = 30 * time.Second
		clocks   = 50 * time.Millisecond // the wall clock against the one Sec is measured with
	)
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		c, err := echo.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		io.Copy(c, c)
	}()

	line, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer line.Close()
	var carrying sync.Mutex // held while the line stands still, and for each write
	conns := make(chan net.Conn, 1)
	answered := make(chan struct{}, 1)
	go func() {
		a, err := line.Accept()
		if err != nil {
			return
		}
		b, err := net.Dial("tcp", echo.Addr().String())
		if err != nil {
			a.Close()
			return
		}
		conns <- a
		carry := func(dst, src net.Conn, carried func()) {
			defer dst.Close()
			buf := make([]byte, 4096)
			for {
				n, err := src.Read(buf)
				if err != nil {
					return
				}
				carrying.Lock()
				dst.Write(buf[:n])
				carrying.Unlock()
				carried()
			}
		}
		go carry(b, a, func() {})
		go carry(a, b, func() {
			select {
			case answered <- struct{}{}:
			default:
			}
		})
	}()

	path := filepath.Join(t.TempDir(), "hold.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() // Windows does not remove the directory of an open file
	done := make(chan struct{})
	go func() {
		holdOnce(&eventLog{f: f}, "t", line.Addr().String())
		close(done)
	}()

	select {
	case <-answered:
	case <-done:
		t.Fatal("hold ended before the first answer")
	case <-time.After(patience):
		t.Fatal("no answer came back over the line")
	}
	carrying.Lock()
	time.Sleep(stall)
	resumed := time.Now()
	carrying.Unlock()

	// The silence that holds the moment the line went on is the stall's. A
	// machine that stands still itself may add others.
	ofTheStall := func(events []event) (n int) {
		for _, e := range events {
			if e.Kind != "silence" {
				continue
			}
			from, err := time.Parse(time.RFC3339Nano, e.From)
			if err != nil {
				t.Fatalf("a silence from %q: %v", e.From, err)
			}
			end := from.Add(time.Duration(e.Sec * float64(time.Second)))
			if end.After(time.Now().Add(clocks)) {
				t.Fatalf("the silence ends at %s, after now: %+v", end, e)
			}
			if from.Before(resumed) && !end.Before(resumed.Add(-clocks)) {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(patience); ofTheStall(holdEvents(t, path)) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the line stood still for %s and no silence says so: %+v", stall, holdEvents(t, path))
		}
	}
	time.Sleep(5 * probeEvery) // more answers, which must not write it again

	(<-conns).Close()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("hold did not notice that the connection was cut")
	}
	events := holdEvents(t, path)
	if first, last := events[0].Kind, events[len(events)-1].Kind; first != "connected" || last != "lost" {
		t.Fatalf("want connected first and lost last, got %+v", events)
	}
	if n := ofTheStall(events); n != 1 {
		t.Fatalf("want one silence for the stall, got %d: %+v", n, events)
	}
}

// holdEvents reads the events written so far; a line still being written is
// left for the next look.
func holdEvents(t *testing.T, path string) []event {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	var events []event
	for _, l := range lines[:len(lines)-1] {
		var e event
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		events = append(events, e)
	}
	return events
}
