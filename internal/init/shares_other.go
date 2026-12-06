//go:build !openbsd

package main

// copyOutShares does nothing: the shares are 9p mounts, so writes reach the
// host as they happen.
func copyOutShares() {}
