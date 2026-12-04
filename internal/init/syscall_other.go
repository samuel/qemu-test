//go:build !linux && !freebsd

package main

import "log/slog"

func shutdown() {
	slog.Error("shutdown not implemented")
}
