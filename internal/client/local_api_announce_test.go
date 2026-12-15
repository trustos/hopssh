package client

import (
	"bufio"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Until v0.11.30 the token went to stdout wherever that led. For the system
// service it leads into the agent's log, which every local user can read; with
// the token they could enroll the root agent into a network of their own.
func TestAnnounceLocalAPI_NoTokenInAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hop-agent.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	announceLocalAPI(f, "127.0.0.1:1", "secret-token")
	f.Close()
	got, _ := os.ReadFile(path)
	if strings.Contains(string(got), "secret-token") {
		t.Errorf("the token was written into a file: %q", got)
	}
}

// The desktop app starts the agent with a pipe as stdout and reads the line.
func TestAnnounceLocalAPI_ToAParent(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	announceLocalAPI(w, "127.0.0.1:1", "secret-token")
	w.Close()
	line, _ := bufio.NewReader(r).ReadString('\n')
	if line != "HOPSSH_LOCAL_API:127.0.0.1:1:secret-token\n" {
		t.Errorf("the parent read %q", line)
	}
}

// The agent's log is readable by every local user on the system service, so
// no part of the token may be written to it: not the token, and not any run
// of six characters of it (the line once printed the first eight). A run of
// six hex characters of a random token turns up in the fixed log text by
// chance about once in 16 million positions, so the check does not flake.
func TestStartLocalAPI_LogNeverHoldsTheToken(t *testing.T) {
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(prev) })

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

	raw, err := os.ReadFile(filepath.Join(dir, localAPITokenFile))
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	if len(token) != 64 {
		t.Fatalf("token is %d characters, want 64", len(token))
	}

	out := logs.String()
	if !strings.Contains(out, "[local-api] listening on") {
		t.Fatalf("the test read no listening line, so it proves nothing: %d bytes of log", len(out))
	}
	// Report where a leak is, not what it is: a failure message is test output.
	const window = 6
	for i := 0; i+window <= len(token); i++ {
		if strings.Contains(out, token[i:i+window]) {
			t.Fatalf("the log holds token characters %d to %d", i, i+window)
		}
	}
}
