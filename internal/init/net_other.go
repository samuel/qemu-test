//go:build !linux && !freebsd && !openbsd

package main

import "log/slog"

func setupLoopback() { slog.Error("setupLoopback not implemented") }
