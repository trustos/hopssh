package e2etest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// withDeadline is a test with go test's -timeout deadline at end.
type withDeadline struct {
	testing.TB
	end time.Time
}

func (d withDeadline) Deadline() (time.Time, bool) { return d.end, !d.end.IsZero() }

// A test can wait for its turn until go test's -timeout is almost over: a
// package started beside others may wait for their whole run. Until
// 2026-11-28 it waited 25 minutes whatever the timeout, so a run with a
// longer one failed while it could still have had its turn.
func TestTurnDeadline(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		end  time.Time
		want time.Time
	}{
		{"-timeout 60m", now.Add(60 * time.Minute), now.Add(59 * time.Minute)},
		{"-timeout 10m", now.Add(10 * time.Minute), now.Add(9 * time.Minute)},
		{"-timeout 0", time.Time{}, now.Add(time.Hour)},
	} {
		if got := turnDeadline(withDeadline{end: c.end}, now); !got.Equal(c.want) {
			t.Errorf("%s: waits until %v, want %v", c.name, got.Sub(now), c.want.Sub(now))
		}
	}
	// What the tests pass in: a real *testing.T.
	if end, ok := t.Deadline(); ok {
		if got := turnDeadline(t, now); !got.Equal(end.Add(-time.Minute)) {
			t.Errorf("with this test's own -timeout: waits until %v, want %v", got, end.Add(-time.Minute))
		}
	}
}

// A dial that cannot take a local port is the runner's port table, not the
// product: TestE2E_ManyAgents runs 24 goroutines with no pause and exhausts the
// ephemeral ports macOS gives us while connections closed in the last 30 s still
// hold theirs. Do failed the test on the first one, so a whole package failed on
// a machine that was simply out of ports (2026-12-08, again 2026-12-10).
//
// The retry covers a dial that never connected. A socket accepted and then
// closed before the request is written reports EOF from the read, not a dial
// error, and the request may already have reached the server — so that case is
// left alone, and outOfPorts below is what proves the retry on the real error.
//
// It takes its turn like a test with a server: while it holds the ports, none
// of those could listen (TestE2E_Prune and TestE2E_NetworkFull, 2026-12-29).
func TestDoWithRetry_WaitsForAPort(t *testing.T) {
	takeTurn(t)
	err := outOfPorts()
	if err == nil {
		t.Skip("this machine will not give up its whole ephemeral port range")
	}
	if !noPort(err) {
		t.Errorf("noPort(%v) = false; want true when the port table is full", err)
	}
}

// A status the server answered with is the server's answer, not a port problem:
// retrying it would hide a 401 or a 500 behind a later success.
func TestDoWithRetry_DoesNotRetryAnAnswer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dials int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			atomic.AddInt64(&dials, 1)
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 4096)
				c.Read(buf)
				c.Write([]byte("HTTP/1.1 401 Unauthorized\r\nContent-Length: 2\r\n\r\nno"))
			}(c)
		}
	}()

	c := &Client{T: t, URL: "http://" + ln.Addr().String()}
	req, err := http.NewRequest("GET", c.URL+"/api/renew", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := doWithRetry(req)
	if err != nil {
		t.Fatalf("doWithRetry: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("status %d, want 401", resp.StatusCode)
	}
	if got := atomic.LoadInt64(&dials); got != 1 {
		t.Errorf("%d dials, want 1: a refused dial is not retried", got)
	}
}

// noPort must not swallow a real refusal from a server that is down, or a test
// against a dead server would wait five times before failing.
func TestNoPort(t *testing.T) {
	_, err := net.DialTimeout("tcp", "127.0.0.1:1", 200*time.Millisecond)
	if err == nil {
		t.Skip("a listener is on 127.0.0.1:1")
	}
	if !noPort(err) {
		t.Errorf("noPort(%v) = false; want true for a dial error", err)
	}
	if noPort(errors.New("read: connection reset")) {
		t.Error("noPort returned true for a non-dial error")
	}
	if noPort(context.DeadlineExceeded) {
		t.Error("noPort returned true for a deadline")
	}
}

// A second listen on a port that is held is the error addrInUse names, on every
// system: outOfPorts skips the port then, and on Windows the check never matched.
func TestAddrInUse_SecondListenOnAHeldPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, err = net.Listen("tcp", l.Addr().String())
	if err == nil {
		t.Fatal("a second listen on a held port succeeded")
	}
	if !addrInUse(err) {
		t.Errorf("addrInUse(%v) = false, want true for a port another socket holds", err)
	}
	if addrInUse(errors.New("listen: something else")) {
		t.Error("addrInUse returned true for another error")
	}
}

// outOfPorts fills the local port table (the OS's ephemeral range, see
// ephemeralPorts) and returns the error of one dial that could not take a port.
// With every port of the range held, by a listener or by another socket, the
// next connect has nowhere to take a port from, which is the EADDRNOTAVAIL the
// e2e suite hit. A machine that cannot hold its range (out of descriptors)
// reports nil and the caller skips.
//
// A port another socket held during the scan may be freed before the dial
// (another package's tests close their connections all the time), and the dial
// then takes it: that is the machine, not noPort. The scan runs again for the
// ports freed since, three times at most; a machine that keeps freeing ports
// reports nil and the caller skips. Until 2026-12-15 one such dial failed the
// test, seen in a full local `go test ./...` beside the other packages.
func outOfPorts() error {
	first, last := ephemeralPorts()
	var held []net.Listener
	defer func() {
		for _, l := range held {
			l.Close()
		}
	}()
	for round := 0; round < 3; round++ {
		for port := first; port <= last; port++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if addrInUse(err) {
				// Another socket holds this port already (a connection of another
				// program, or ours from an earlier round): it is out of the table.
				continue
			}
			if err != nil {
				return nil // could not hold the range (out of descriptors): the caller skips
			}
			held = append(held, l)
		}
		c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", first))
		if c == nil {
			return err
		}
		// A port was freed after the scan passed it. Closing this connection
		// leaves its port in TIME_WAIT, out of the table for the next round.
		c.Close()
	}
	return nil
}

// A socket the server accepted and then closed before the request was written
// reports EOF from the read, not a dial error. The request may already have
// reached the server, so the retry must not touch it — that is the line between
// "no port" and "the server said something".
func TestDoWithRetry_LeavesAnAcceptedSocketAlone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dials int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			atomic.AddInt64(&dials, 1)
			c.Close() // accepted, then closed before anything is written
		}
	}()

	c := &Client{T: t, URL: "http://" + ln.Addr().String()}
	req, err := http.NewRequest("GET", c.URL+"/api/heartbeat", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := doWithRetry(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("doWithRetry returned no error; want the EOF the closed socket gives")
	}
	if got := atomic.LoadInt64(&dials); got != 1 {
		t.Errorf("%d dials, want 1: an accepted socket is not a port problem", got)
	}
}
