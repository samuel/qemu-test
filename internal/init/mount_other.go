//go:build !linux && !freebsd

package main

import "log/slog"

func mountfs() error {
	slog.Error("mountfs not implemented")
	return nil
}

func mountShares() error {
	warn("mountShares not implemented")
	return nil
}
