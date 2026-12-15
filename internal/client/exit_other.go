//go:build !linux && !darwin

package client

import (
	"context"
	"errors"
	"net/netip"
	"syscall"
)

// Exits work on Linux and macOS (decision 8): planExit neither serves nor
// uses one here, and nothing below runs but the teardowns, which have
// nothing to take down.

var errExitUnsupported = errors.New("exit nodes work on Linux and macOS")

func exitNATTool() bool { return false }

func exitBypassControl(network, address string, c syscall.RawConn) error { return nil }

func exitPhysicalInterface(host string) (string, error) { return "", errExitUnsupported }

func exitInterfaceChanged() {}

func exitUseUp(inst *meshInstance, dev string, via netip.Addr) error { return errExitUnsupported }

func exitUseDown(inst *meshInstance, dev string) error { return nil }

func exitDNSUp(inst *meshInstance, dev string, via netip.Addr) error { return errExitUnsupported }

func exitDNSDown(inst *meshInstance, dev string) error { return nil }

func exitServeUp(inst *meshInstance, dev string, nat serveNAT) error {
	return errExitUnsupported
}

func exitServeDown(inst *meshInstance, dev string) error { return nil }

func exitLeftoversPresent() bool { return false }

func exitUninstall() {}

func exitForeignDNS() error { return nil }

func exitCheckDNS(ctx context.Context) error { return nil }
