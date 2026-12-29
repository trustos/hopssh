//go:build darwin

package client

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The rule as written, given to the real newsyslog (-r: without root), with
// two descriptors on the log as launchd opens them for the agent: every line
// is in one of the files, and at most 3 old ones are kept.
func TestLogRotation_RealNewsyslog(t *testing.T) {
	const newsyslog = "/usr/sbin/newsyslog"
	if _, err := os.Stat(newsyslog); err != nil {
		t.Skip(err)
	}
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	l := tempRotation(t)
	l.owner = u.Uid + ":" + u.Gid
	rotate := func() {
		t.Helper()
		if out, err := exec.Command(newsyslog, "-r", "-f", l.path()).CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("newsyslog: %v\n%s", err, out)
		}
	}
	open := func(path string) *os.File {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	read := func(suffix string) string {
		b, _ := os.ReadFile(l.log + suffix)
		return string(b)
	}

	stdout, stderr := open(l.log), open(l.log)
	elsewhere := open(filepath.Join(t.TempDir(), "elsewhere"))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	keepLogRotated(ctx, l, 20*time.Millisecond, stdout, stderr, elsewhere) // writes the rule too
	if !l.ours() {
		t.Fatal("no rule was written")
	}

	fill := func(mb int) {
		t.Helper()
		block := []byte(strings.Repeat("x", 1<<20-1) + "\n")
		for i := 0; i < mb; i++ {
			if _, err := stderr.Write(block); err != nil {
				t.Fatal(err)
			}
		}
	}
	fill(49)
	rotate()
	if _, err := os.Stat(l.log + ".0"); err == nil {
		t.Fatal("rotated below 50 MB")
	}
	for i := 1; i <= 5; i++ {
		fill(51)
		fmt.Fprintf(stderr, "last line %d\n", i)
		rotate()
		fmt.Fprintf(stderr, "right after %d\n", i) // in the old file or the new one
		deadline := time.Now().Add(10 * time.Second)
		for {
			cur, err := os.Stat(l.log)
			a, errA := stdout.Stat()
			b, errB := stderr.Stat()
			if err == nil && errA == nil && errB == nil && os.SameFile(cur, a) && os.SameFile(cur, b) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("rotation %d: the outputs did not follow", i)
			}
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Fprintf(stdout, "out %d\n", i)
		fmt.Fprintf(stderr, "err %d\n", i)
		if s := read(""); !strings.Contains(s, fmt.Sprintf("out %d\n", i)) || !strings.Contains(s, fmt.Sprintf("err %d\n", i)) {
			t.Errorf("rotation %d: the new log holds %q", i, s)
		}
		old := read(".0")
		if !strings.Contains(old, fmt.Sprintf("last line %d\n", i)) {
			t.Errorf("rotation %d: the last line is not in the old file", i)
		}
		if !strings.Contains(old+read(""), fmt.Sprintf("right after %d\n", i)) {
			t.Errorf("rotation %d: the line written right after is lost", i)
		}
	}
	files, _ := filepath.Glob(l.log + "*")
	if len(files) != 4 {
		t.Errorf("%d files, want the log and 3 old ones: %v", len(files), files)
	}
	if fi, err := elsewhere.Stat(); err != nil || fi.Size() != 0 {
		t.Errorf("an output that is not the log was touched: %v, %v", fi, err)
	}
}

// An agent whose output is not the service's log sets nothing up.
func TestKeepLogRotated_AnotherOutput(t *testing.T) {
	l := tempRotation(t)
	writeFile(t, l.log, "")
	f, err := os.Create(l.log + ".other")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	keepLogRotated(context.Background(), l, time.Millisecond, f)
	if l.ours() {
		t.Error("the rule was written")
	}
}

// Lines written while the descriptor is swapped all arrive. Without the lock
// in dupOnto most of them fail with EBADF.
func TestDupOnto_WritesDuringTheSwap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	out := open()
	defer out.Close()
	const writers, lines = 4, 5000
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		go func() {
			for n := 0; n < lines; n++ {
				if _, err := out.WriteString("x\n"); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for left := writers; left > 0; {
		select {
		case err := <-errs:
			left--
			if err != nil {
				t.Errorf("a write failed: %v", err)
			}
		default:
			f := open()
			if err := dupOnto(f, out); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
	}
	if b, _ := os.ReadFile(path); len(b) != writers*lines*2 {
		t.Errorf("%d bytes in the log, want %d", len(b), writers*lines*2)
	}
}

// A log that somebody removed is created again.
func TestKeepLogRotated_RemovedLog(t *testing.T) {
	l := tempRotation(t)
	f, err := os.Create(l.log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	keepLogRotated(ctx, l, 20*time.Millisecond, f)
	os.Remove(l.log)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		fmt.Fprintln(f, "still here")
		if b, _ := os.ReadFile(l.log); strings.Contains(string(b), "still here\n") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the log was not created again")
		}
	}
}
