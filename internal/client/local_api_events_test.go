package client

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A client that stops reading the agent's event stream is cut: its write waits
// at most sseWriteLimit, the stream ends, and the subscription goes with it. The
// agent is the real local API (StartLocalAPI) with a short limit, and the client
// is a socket that sends the request and never reads.
func TestLocalEvents_StuckClientIsCut(t *testing.T) {
	prev := sseWriteLimit
	sseWriteLimit = 300 * time.Millisecond
	t.Cleanup(func() { sseWriteLimit = prev })

	dir := t.TempDir()
	c := &Client{
		cfg:       Config{ConfigDir: dir},
		enrolls:   &enrollmentRegistry{path: filepath.Join(dir, "enrollments.json")},
		instances: newInstanceRegistry(),
		servers:   newServerSet(),
		subChans:  map[uint64]chan Event{},
		subCBs:    map[uint64]EventCallback{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := StartLocalAPI(ctx, c); err != nil {
		t.Fatalf("StartLocalAPI: %v", err)
	}
	rawToken, err := os.ReadFile(filepath.Join(dir, localAPITokenFile))
	if err != nil {
		t.Fatal(err)
	}
	rawAddr, err := os.ReadFile(filepath.Join(dir, localAPIAddrFile))
	if err != nil {
		t.Fatal(err)
	}
	token, addr := strings.TrimSpace(string(rawToken)), strings.TrimSpace(string(rawAddr))
	hub := globalEventBus.Load()
	if hub == nil {
		t.Fatal("the local API published no event hub")
	}
	subscribers := func() int {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.subscribers)
	}

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET /local/events HTTP/1.1\r\nHost: agent\r\nAuthorization: Bearer %s\r\n\r\n", token); err != nil {
		t.Fatal(err)
	}
	// The stream is subscribed once its snapshot is out.
	deadline := time.Now().Add(10 * time.Second)
	for subscribers() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the event stream did not subscribe")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Events of 128 KB each, more than the socket buffers hold, so a write
	// waits for a reader that does not come. The stream must end on its own.
	pad := strings.Repeat("x", 128<<10)
	deadline = time.Now().Add(20 * time.Second)
	for subscribers() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("a stream whose client stopped reading is still subscribed after 20 s: its write has no limit")
		}
		hub.publish(localEvent{Time: time.Now(), Type: "test", Data: map[string]any{"pad": pad}})
		time.Sleep(5 * time.Millisecond)
	}
}
