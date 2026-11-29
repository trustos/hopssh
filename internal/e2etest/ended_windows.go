package e2etest

import (
	"errors"
	"syscall"
)

// ended says whether process pid has ended. OpenProcess answers
// ERROR_INVALID_PARAMETER (87) for a pid no process has; any other refusal,
// access denied above all, is a living process. An ended process can still
// be opened while someone holds a handle to it, so its exit code is asked:
// 259 (STILL_ACTIVE) is a living one.
func ended(pid int) bool {
	const queryLimited = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION
	h, err := syscall.OpenProcess(queryLimited, false, uint32(pid))
	if err != nil {
		return errors.Is(err, syscall.Errno(87))
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if syscall.GetExitCodeProcess(h, &code) != nil {
		return false
	}
	return code != 259
}
