package main

import (
	"log"
	"os/exec"

	"golang.org/x/sys/unix"
)

const (
	ioctlGetTermios = unix.TIOCGETA
	ioctlSetTermios = unix.TIOCSETA
)

// attachConsole puts the console on fds 0/1/2, where the Go runtime has put
// /dev/null because the kernel starts init without them. It then makes a
// kernel panic reboot instead of waiting in ddb for console input.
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
	if out, err := exec.Command("/sbin/sysctl", "ddb.panic=0").CombinedOutput(); err != nil {
		log.Printf("sysctl ddb.panic=0: %v: %s", err, out)
	}
}
