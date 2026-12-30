//go:build !linux

package main

// switchRoot does nothing: only Linux guests support a root image.
func switchRoot() error { return nil }
