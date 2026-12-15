package client

import (
	"bufio"
	"errors"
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

// setAgentBodyIdle shortens the idle bound of request bodies for the length of
// the test.
func setAgentBodyIdle(t *testing.T, d time.Duration) {
	t.Helper()
	prev := agentBodyIdle
	agentBodyIdle = d
	t.Cleanup(func() { agentBodyIdle = prev })
}

// A body that stops for longer than the idle bound is cut: the handler's read
// fails with a timeout, so a stalled upload cannot hold its goroutine for ever.
func TestAgentServer_StalledBodyIsCut(t *testing.T) {
	setAgentBodyIdle(t, 200*time.Millisecond)
	readErr := make(chan error, 1)
	addr := startAgentServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		readErr <- err
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The headers promise 1000 bytes; ten arrive, then nothing.
	if _, err := conn.Write([]byte("POST /upload HTTP/1.1\r\nHost: agent\r\nContent-Length: 1000\r\n\r\n0123456789")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-readErr:
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("the stalled body's read failed with %v, want a timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a body that stopped was not cut within 5 s")
	}
}

// A body that keeps moving is not cut, however long it takes: each gap between
// two reads is under the bound, the whole upload is four times it.
func TestAgentServer_BodyThatKeepsMovingIsNotCut(t *testing.T) {
	setAgentBodyIdle(t, 150*time.Millisecond)
	addr := startAgentServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, n)
	}))

	const chunks, chunkSize = 8, 512
	pr, pw := io.Pipe()
	go func() {
		chunk := make([]byte, chunkSize)
		for i := 0; i < chunks; i++ {
			if i > 0 {
				time.Sleep(60 * time.Millisecond)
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
		t.Fatalf("a body that kept moving was cut: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if want := fmt.Sprint(chunks * chunkSize); string(body) != want || resp.StatusCode != http.StatusOK {
		t.Fatalf("handler read %q (status %d), want %s bytes", body, resp.StatusCode, want)
	}
}

// A keep-alive connection that is idle for longer than the body bound after a
// request whose body was read still serves its next request: the bound of that
// body does not outlive the request.
func TestAgentServer_IdleAfterBodyKeepsTheConnection(t *testing.T) {
	setAgentBodyIdle(t, 100*time.Millisecond)
	addr := startAgentServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)
	post := "POST /upload HTTP/1.1\r\nHost: agent\r\nContent-Length: 4\r\n\r\nabcd"
	for i := 0; i < 2; i++ {
		if i == 1 {
			time.Sleep(300 * time.Millisecond) // three times the bound, between the requests
		}
		if _, err := conn.Write([]byte(post)); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: no response on the kept connection: %v", i+1, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: status %d", i+1, resp.StatusCode)
		}
	}
}
