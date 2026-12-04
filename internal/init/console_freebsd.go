package main

import "golang.org/x/sys/unix"

const (
	ioctlGetTermios = unix.TIOCGETA
	ioctlSetTermios = unix.TIOCSETA
)

// attachConsole puts the console on fds 0/1/2. The FreeBSD kernel starts init
// without them, so nothing printed before this reaches the host.
func attachConsole() {
	fd, err := unix.Open("/dev/console", unix.O_RDWR, 0)
	if err != nil {
		return // nowhere to report it
	}
	for std := range 3 {
		_ = unix.Dup2(fd, std) //nolint:errcheck // nowhere to report it
	}
	if fd > 2 {
		_ = unix.Close(fd) //nolint:errcheck // the dups keep the console open
	}
}
