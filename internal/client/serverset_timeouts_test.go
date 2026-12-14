package client

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// setAgentHeaderTimeout shortens the header timeout of servers built from now
// on, for the length of the test.
func setAgentHeaderTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := agentReadHeaderTimeout
	agentReadHeaderTimeout = d
	t.Cleanup(func() { agentReadHeaderTimeout = prev })
}

// startAgentServer serves newHTTPServer(handler) on a loopback listener.
func startAgentServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer(handler)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

// The agent's API server times the headers only. A ReadTimeout would also cut
// a request body that is still streaming, as an upload through /proxy was cut
// at 30 s.
func TestNewHTTPServer_TimesHeadersNotBodies(t *testing.T) {
	srv := newHTTPServer(http.NotFoundHandler())
	if srv.ReadTimeout != 0 {
		t.Errorf("ReadTimeout = %v, want 0: it would cap request bodies", srv.ReadTimeout)
	}
	if srv.ReadHeaderTimeout != agentReadHeaderTimeout {
		t.Errorf("ReadHeaderTimeout = %v, want %v", srv.ReadHeaderTimeout, agentReadHeaderTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 for /exec and /shell", srv.WriteTimeout)
	}
}

// An upload that takes longer than the header timeout to send its body still
// reaches the handler whole. The timeout is shortened so the test is fast; the
// body takes about 1.25 s against 200 ms.
func TestAgentServer_UploadOutlastsTheHeaderTimeout(t *testing.T) {
	setAgentHeaderTimeout(t, 200*time.Millisecond)
	addr := startAgentServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, n)
	}))

	const chunks, chunkSize = 6, 1024
	pr, pw := io.Pipe()
	go func() {
		chunk := make([]byte, chunkSize)
		for i := 0; i < chunks; i++ {
			if i > 0 {
				time.Sleep(250 * time.Millisecond)
			}
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		pw.Close()
	}()

	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/upload", pr)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload cut while its body was still streaming: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if want := fmt.Sprint(chunks * chunkSize); string(body) != want || resp.StatusCode != http.StatusOK {
		t.Fatalf("handler read %q (status %d), want %s bytes", body, resp.StatusCode, want)
	}
}

// A client that opens a connection and never finishes its headers is still cut:
// the header timeout stays, so a stalled client cannot hold a connection open.
func TestAgentServer_HeaderStallIsCut(t *testing.T) {
	setAgentHeaderTimeout(t, 200*time.Millisecond)
	addr := startAgentServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Request line and two headers, no blank line: the headers never end.
	if _, err := conn.Write([]byte("POST /upload HTTP/1.1\r\nHost: agent\r\nContent-Length: 10\r\n")); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	// The server closes the connection; ReadAll then returns with no error.
	// A deadline error means the connection stayed open for the whole 5 s.
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatalf("the server kept a connection with unfinished headers open: %v", err)
	}
}
