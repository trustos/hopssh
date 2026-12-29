//go:build !darwin

package client

import "context"

// KeepLogRotated is for the macOS service: systemd's journal rotates itself.
func KeepLogRotated(context.Context) {}
