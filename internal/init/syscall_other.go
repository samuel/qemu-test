//go:build !linux && !freebsd && !openbsd

package main

import "log/slog"

func shutdown() {
	slog.Error("shutdown not implemented")
}
