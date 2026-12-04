//go:build !linux && !freebsd

package main

import "log/slog"

func setupLoopback() { slog.Error("setupLoopback not implemented") }
