//go:build !windows

package e2etest

import (
	"errors"
	"net"
	"syscall"
)

// noPort says whether err is a dial that could not take a local port, the one
// failure here a short wait fixes. macOS gives a client 16384 ephemeral ports
// and holds each one for about 30 s after the connection closes, so a suite that
// opens a connection per request can fill them: the dial fails with
// EADDRNOTAVAIL rather than anything the server said. ECONNREFUSED is included
// because a server that is still starting answers the same way.
func noPort(err error) bool {
	var ne *net.OpError
	if !errors.As(err, &ne) || ne.Op != "dial" {
		return false
	}
	return errors.Is(ne.Err, syscall.EADDRNOTAVAIL) || errors.Is(ne.Err, syscall.ECONNREFUSED)
}

// addrInUse says whether err is a listen on a port another socket holds. Unix
// reports EADDRINUSE.
func addrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}
