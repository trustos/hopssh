//go:build windows

package e2etest

import (
	"errors"
	"net"
	"syscall"
)

// noPort says whether err is a dial that could not take a local port, the one
// failure here a short wait fixes. Windows has no EADDRNOTAVAIL for a connect:
// an exhausted port table answers WSAEADDRNOTAVAIL (10049) and a server that is
// still starting answers WSAECONNREFUSED (10061), both of which arrive as
// syscall.Errno rather than as a wrapped errno.
func noPort(err error) bool {
	var ne *net.OpError
	if !errors.As(err, &ne) || ne.Op != "dial" {
		return false
	}
	return errors.Is(ne.Err, syscall.Errno(10049)) || errors.Is(ne.Err, syscall.Errno(10061))
}