//go:build !linux && !freebsd && !openbsd

package main

import (
	"log/slog"
	"os"
)

func mountfs() error {
	slog.Error("mountfs not implemented")
	return nil
}

func mountShares() error {
	warn("mountShares not implemented")
	return nil
}

func makeDir(p string) error {
	return os.MkdirAll(p, 0o755)
}
