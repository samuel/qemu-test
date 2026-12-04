package main

import (
	"log"

	"golang.org/x/sys/unix"
)

// rbPoweroff is RB_POWEROFF from <sys/reboot.h>; x/sys has no FreeBSD reboot wrapper.
const rbPoweroff = 0x4000

func shutdown() {
	if _, _, errno := unix.Syscall(unix.SYS_REBOOT, rbPoweroff, 0, 0); errno != 0 {
		log.Fatalf("Failed to power off VM: %v", errno)
	}
}
