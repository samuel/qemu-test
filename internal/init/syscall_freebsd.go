package main

import (
	"log"
	"unsafe"

	"golang.org/x/sys/unix"
)

// rbPoweroff is RB_POWEROFF from <sys/reboot.h>; x/sys has no FreeBSD reboot wrapper.
const rbPoweroff = 0x4000

func shutdown() {
	if err := drainConsole(unix.Stdout); err != nil {
		log.Printf("Failed to drain the console: %v", err)
	}
	// The kernel otherwise waits 5 s for physical disks to write their caches.
	if err := setSysctlInt("kern.shutdown.poweroff_delay", 0); err != nil {
		log.Printf("Failed to turn off the power-off delay: %v", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_REBOOT, rbPoweroff, 0, 0); errno != 0 {
		log.Fatalf("Failed to power off VM: %v", errno)
	}
}

// setSysctlInt sets an int sysctl; x/sys only reads them.
func setSysctlInt(name string, value int32) error {
	p, err := unix.BytePtrFromString(name)
	if err != nil {
		return err
	}
	if _, _, errno := unix.Syscall6(unix.SYS___SYSCTLBYNAME, uintptr(unsafe.Pointer(p)), uintptr(len(name)),
		0, 0, uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value)); errno != 0 {
		return errno
	}
	return nil
}
