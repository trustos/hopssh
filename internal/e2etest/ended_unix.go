//go:build !windows

package e2etest

import (
	"errors"
	"os"
	"syscall"
)

// ended says whether process pid has ended. Signal 0 tests for it;
// FindProcess never fails here, and a process this user may not signal
// answers EPERM and is living.
func ended(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	err = p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}
