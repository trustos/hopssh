package api

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const refusalID = "3f2b8c1e-0000-4000-8000-000000000001"

func TestRefusalLog_OncePerNode(t *testing.T) {
	var l refusalLog
	now := time.Unix(1_700_000_000, 0)
	at := func(d time.Duration, id, reason string) string {
		return l.line(now.Add(d), "heartbeat", id, "secret", "203.0.113.5", reason)
	}
	want := "[heartbeat] refused: node 3f2b8c1e from 203.0.113.5: unknown node"
	if got := at(0, refusalID, refusedUnknownNode); got != want {
		t.Errorf("first refusal: %q, want %q", got, want)
	}
	for _, d := range []time.Duration{time.Second, refusalEvery - 1} {
		if got := at(d, refusalID, refusedWrongToken); got != "" {
			t.Errorf("again after %s: %q, want nothing", d, got)
		}
	}
	// Another node with the same first characters is another node.
	if got := at(time.Second, refusalID[:35]+"2", refusedUnknownNode); got != want {
		t.Errorf("another node: %q", got)
	}
	if got := at(refusalEvery, refusalID, refusedUnknownNode); got != want+" (2 more since its last line)" {
		t.Errorf("after %s: %q", refusalEvery, got)
	}
}

// A caller who invents a node ID for every request fills neither the memory
// nor the log, and does not hide a device at another address.
func TestRefusalLog_Flood(t *testing.T) {
	var l refusalLog
	now := time.Unix(1_700_000_000, 0)
	lines := 0
	send := func(id, addr string) string {
		s := l.line(now, "heartbeat", id, "x", addr, refusedUnknownNode)
		if s != "" {
			lines++
		}
		if len(l.nodes) > refusalNodes {
			t.Fatalf("%d nodes remembered, at most %d", len(l.nodes), refusalNodes)
		}
		return s
	}
	for i := 0; i < 5000; i++ {
		send(fmt.Sprint("one-", i), "198.51.100.1")
	}
	if lines != refusalNodesPerAddr {
		t.Errorf("%d lines for one address, want %d", lines, refusalNodesPerAddr)
	}
	if s := send(refusalID, "203.0.113.5"); !strings.Contains(s, "node 3f2b8c1e from 203.0.113.5") ||
		!strings.HasSuffix(s, fmt.Sprintf("(%d refusals of other nodes not logged, too many at once)", 5000-refusalNodesPerAddr)) {
		t.Errorf("a device during the flood: %q", s)
	}
	for i := 0; i < 5000; i++ {
		send(fmt.Sprint("many-", i), fmt.Sprintf("198.51.100.%d", i%250))
	}
	if lines != refusalNodes {
		t.Errorf("%d lines in one period, want %d", lines, refusalNodes)
	}
	// The next period has room again, without anything being kept beyond it.
	now = now.Add(refusalEvery)
	lines = 0
	for i := 0; i < 5000; i++ {
		send(fmt.Sprint("later-", i), fmt.Sprintf("198.51.100.%d", i%250))
	}
	if lines != refusalNodes {
		t.Errorf("%d lines in the next period, want %d", lines, refusalNodes)
	}
}

func TestRefusalLog_HostileInput(t *testing.T) {
	for _, c := range []struct{ name, id, token, addr, want string }{
		{"line breaks", "ab\r\ncd\x00\x1b[31m\x7f", "t", "203.0.113.5", "node abcd31m from 203.0.113.5: "},
		{"Unicode separators", "ab\u2028\u2029\u0085\u202ecd", "t", "203.0.113.5", "node abcd from 203.0.113.5: "},
		{"invalid UTF-8", "ab\xff\xc2\x85\xe2\x80cd", "t", "203.0.113.5", "node abcd from 203.0.113.5: "},
		{"other fields", "x from 192.0.2.1: ok", "t", "203.0.113.5", "node xfrom192 from 203.0.113.5: "},
		{"nothing left", "\n\u2028", "t", "\n", "node - from -: "},
		{"no ID", "", "", "203.0.113.5", "node - from 203.0.113.5: "},
		{"the token as ID", "0123456789abcdef", "0123456789abcdef", "203.0.113.5", "node (its token) from 203.0.113.5: "},
		{"address", "ab", "t", "192.0.2.1\n[renew] \u2028" + strings.Repeat("9", 1000), "node ab from 192.0.2.1renew" + strings.Repeat("9", 31) + ": "},
		{"IPv6", "ab", "t", "2001:db8::1", "node ab from 2001:db8::1: "},
	} {
		var l refusalLog
		if got, want := l.line(time.Now(), "renew", c.id, c.token, c.addr, "r"), "[renew] refused: "+c.want+"r"; got != want {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
	}
}

// Without a token the answer is 401 whatever the body, and the log names the
// node when the body does.
func TestRefusal_NoToken(t *testing.T) {
	var out bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(prev) })

	h := &RenewHandler{}
	for path, handle := range map[string]http.HandlerFunc{"renew": h.Renew, "heartbeat": h.Heartbeat} {
		for _, auth := range []string{"", "Bearer", "Basic c2VjcmV0"} {
			for _, body := range []string{"", `{"nodeId":`, `{}`, `{"nodeId":"` + path + `-id"}`, strings.Repeat(" ", 2<<20)} {
				r := httptest.NewRequest("POST", "/api/"+path, strings.NewReader(body))
				r.Header.Set("Authorization", auth)
				w := httptest.NewRecorder()
				handle(w, r)
				if w.Code != 401 || w.Body.String() != "unauthorized\n" {
					t.Errorf("%s, %q: HTTP %d %q", path, auth, w.Code, w.Body)
				}
			}
		}
	}
	got := out.String()
	for _, want := range []string{"[renew] refused: node renew-id from 192.0.2.1: no token", "[heartbeat] refused: node heartbea from 192.0.2.1: no token"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "c2Vj") {
		t.Errorf("the log holds credentials:\n%s", got)
	}
}
