//go:build !linux

package main

// loadModules is a no-op: on FreeBSD the loader preloads kernel modules.
func loadModules() error { return nil }

func settleDevices() {}
