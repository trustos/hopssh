//go:build darwin

package client

import (
	"context"
	"log"
	"os"
	"syscall"
	"time"
)

// logFollowEvery is how often the agent looks whether its log was rotated.
// What it writes in between is in the rotated file.
const logFollowEvery = 30 * time.Second

// KeepLogRotated sets up the rotation of the system service's log and follows
// it, until ctx ends. It does nothing unless this process is root and writes
// to that log. Writing the rule here, and not only at install, also gives it
// to an agent that was updated: `hop-agent update` runs the old binary, and
// restarts the service with the new one.
func KeepLogRotated(ctx context.Context) {
	if os.Geteuid() != 0 {
		return
	}
	keepLogRotated(ctx, systemLogRotation, logFollowEvery, os.Stdout, os.Stderr)
}

func keepLogRotated(ctx context.Context, l logRotation, every time.Duration, outputs ...*os.File) {
	var ours []*os.File
	if want, err := os.Stat(l.log); err == nil {
		for _, f := range outputs {
			if got, err := f.Stat(); err == nil && os.SameFile(got, want) {
				ours = append(ours, f)
			}
		}
	}
	if len(ours) == 0 {
		return
	}
	if path, err := l.install(); err != nil {
		log.Printf("[agent] log rotation not set up: %v", err)
	} else if path != "" {
		log.Printf("[agent] log rotation set up: %s", path)
	}
	go followLog(ctx, l.log, every, ours)
}

// followLog moves the outputs to the file now at path whenever that is another
// one: newsyslog renames the log and creates a new one, and the descriptors
// launchd opened stay with the renamed file. dup2 swaps the file under the
// descriptor, so everything that writes to it follows: the log package,
// Nebula's logger and a panic.
func followLog(ctx context.Context, path string, every time.Duration, outputs []*os.File) {
	t := time.NewTicker(every)
	defer t.Stop()
	missing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now, err := os.Stat(path)
		if err != nil {
			// newsyslog creates the new file a moment after the rename, so
			// only a file still missing the next time is ours to create.
			if !os.IsNotExist(err) || !missing {
				missing = os.IsNotExist(err)
				continue
			}
		}
		missing = false
		if err == nil {
			if cur, err := outputs[0].Stat(); err == nil && os.SameFile(cur, now) {
				continue
			}
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
		if err != nil {
			continue // the old file still takes the lines
		}
		for _, o := range outputs {
			if err := dupOnto(f, o); err != nil {
				log.Printf("[agent] following the rotated log: %v", err)
			}
		}
		f.Close()
		log.Printf("[agent] the log was rotated, writing to the new file")
	}
}

// dupOnto makes o's descriptor refer to the file f is open on. On macOS a
// write during dup2 fails with EBADF and its line is lost, so dup2 runs under
// the lock o's writes take, which is what RawConn.Write gives. Only a panic,
// which writes to the descriptor itself, is outside it.
func dupOnto(f, o *os.File) error {
	from, err := f.SyscallConn()
	if err != nil {
		return err
	}
	to, err := o.SyscallConn()
	if err != nil {
		return err
	}
	var dup error
	if err := from.Control(func(a uintptr) {
		err := to.Write(func(b uintptr) bool {
			dup = syscall.Dup2(int(a), int(b))
			return true
		})
		if err != nil {
			dup = err
		}
	}); err != nil {
		return err
	}
	return dup
}
