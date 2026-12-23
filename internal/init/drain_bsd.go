//go:build freebsd || openbsd

package main

import "golang.org/x/sys/unix"

// drainConsole waits until the console has transmitted everything written to
// fd. The kernel queues console output but prints its own messages directly, so
// a shutdown message would otherwise land inside the verdict line.
func drainConsole(fd int) error {
	return unix.IoctlSetInt(fd, unix.TIOCDRAIN, 0)
}
