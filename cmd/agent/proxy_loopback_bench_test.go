package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Loopback throughput of the agent's /proxy path, without Nebula:
// client -> agent API (plain http.Server, handleProxy) -> sink on loopback.
// Run: HOPSSH_PROXY_BENCH=1 go test -mod=vendor -run TestProxyLoopbackThroughput -v ./cmd/agent/
func TestProxyLoopbackThroughput(t *testing.T) {
	if os.Getenv("HOPSSH_PROXY_BENCH") == "" {
		t.Skip("set HOPSSH_PROXY_BENCH=1")
	}
	secs := 3
	if v, err := strconv.Atoi(os.Getenv("HOPSSH_PROXY_BENCH_SECS")); err == nil && v > 0 {
		secs = v
	}
	reps := 5
	if v, err := strconv.Atoi(os.Getenv("HOPSSH_PROXY_BENCH_REPS")); err == nil && v > 0 {
		reps = v
	}

	sink := newSink()
	defer sink.Close()
	sinkPort := sink.Listener.Addr().(*net.TCPAddr).Port

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	agent := &http.Server{Handler: http.HandlerFunc(handleProxy), ReadHeaderTimeout: 10 * time.Second}
	go agent.Serve(ln)
	defer agent.Close()
	base := fmt.Sprintf("http://%s/proxy/%d", ln.Addr(), sinkPort)

	var down, up []float64
	for i := 0; i < reps; i++ {
		down = append(down, download(t, base, secs))
		up = append(up, upload(t, base, secs))
	}
	t.Logf("download Mbit/s per rep: %v (median %.1f)", round1(down), median(down))
	t.Logf("upload   Mbit/s per rep: %v (median %.1f)", round1(up), median(up))
}

// newSink serves /bulk, which streams 256 KiB writes for ?secs= seconds, and
// /sink, which reads the request body and answers its size.
func newSink() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bulk":
			deadline := time.Now().Add(time.Duration(atoiOr(r.URL.Query().Get("secs"), 3)) * time.Second)
			buf := make([]byte, 256<<10)
			for time.Now().Before(deadline) {
				if _, err := w.Write(buf); err != nil {
					return
				}
			}
		case "/sink":
			n, _ := io.Copy(io.Discard, r.Body)
			fmt.Fprintf(w, "%d", n)
		}
	}))
}

func download(t *testing.T, base string, secs int) float64 {
	t.Helper()
	start := time.Now()
	resp, err := http.Get(fmt.Sprintf("%s/bulk?secs=%d", base, secs))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatalf("download: %v after %d bytes", err, n)
	}
	return float64(n) * 8 / time.Since(start).Seconds() / 1e6
}

func upload(t *testing.T, base string, secs int) float64 {
	t.Helper()
	pr, pw := io.Pipe()
	stop := time.Now().Add(time.Duration(secs) * time.Second)
	var sent int64
	go func() {
		buf := make([]byte, 256<<10)
		for time.Now().Before(stop) {
			n, err := pw.Write(buf)
			sent += int64(n)
			if err != nil {
				return
			}
		}
		pw.Close()
	}()
	start := time.Now()
	resp, err := http.Post(base+"/sink", "application/octet-stream", pr)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	el := time.Since(start).Seconds()
	if strings.TrimSpace(string(body)) != strconv.FormatInt(sent, 10) {
		t.Fatalf("upload: sink got %s bytes, sent %d", body, sent)
	}
	return float64(sent) * 8 / el / 1e6
}

func atoiOr(s string, def int) int {
	if v, err := strconv.Atoi(s); err == nil {
		return v
	}
	return def
}

func round1(xs []float64) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = fmt.Sprintf("%.0f", x)
	}
	return out
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	return s[len(s)/2]
}

// relayLoopback is the relay of internal/mesh/forward.go on loopback: the same
// two io.Copy directions and half-close, with TCP on both sides.
func relayLoopback(t *testing.T, target string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			local, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer local.Close()
				remote, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer remote.Close()
				done := make(chan struct{})
				go func() {
					io.Copy(remote, local)
					remote.(*net.TCPConn).CloseWrite()
					close(done)
				}()
				io.Copy(local, remote)
				local.(*net.TCPConn).CloseWrite()
				<-done
			}()
		}
	}()
	return ln.Addr().String()
}

// TestProxyThroughRelayLoopback: the same two directions with the relay of the
// hop-server's port forward in front of the agent's proxy path.
func TestProxyThroughRelayLoopback(t *testing.T) {
	if os.Getenv("HOPSSH_PROXY_BENCH") == "" {
		t.Skip("set HOPSSH_PROXY_BENCH=1")
	}
	sink := newSink()
	defer sink.Close()
	sinkPort := sink.Listener.Addr().(*net.TCPAddr).Port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	agent := &http.Server{Handler: http.HandlerFunc(handleProxy), ReadHeaderTimeout: 10 * time.Second}
	go agent.Serve(ln)
	defer agent.Close()
	fwd := relayLoopback(t, ln.Addr().String())
	base := fmt.Sprintf("http://%s/proxy/%d", fwd, sinkPort)
	secs, reps := 3, 5
	var down, up []float64
	for i := 0; i < reps; i++ {
		down = append(down, download(t, base, secs))
		up = append(up, upload(t, base, secs))
	}
	t.Logf("via relay download Mbit/s per rep: %v (median %.1f)", round1(down), median(down))
	t.Logf("via relay upload   Mbit/s per rep: %v (median %.1f)", round1(up), median(up))
}
