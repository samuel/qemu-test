package main

import (
	"log"
	"syscall"
	_ "unsafe" // for go:linkname

	"golang.org/x/sys/unix"
)

// Flags from <sys/reboot.h>.
const (
	rbHalt      = 0x8
	rbPowerdown = 0x1000
)

// OpenBSD only accepts system calls from libc, and x/sys has no reboot
// wrapper, so reboot is called through a libc trampoline the way x/sys does.

//go:cgo_import_dynamic libc_reboot reboot "libc.so"

// libc_reboot_trampoline_addr is set in syscall_openbsd_$GOARCH.s.
var libc_reboot_trampoline_addr uintptr //nolint:revive // matches the assembly symbol

//go:linkname syscall_syscall syscall.syscall
func syscall_syscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)

func shutdown() {
	if err := drainConsole(unix.Stdout); err != nil {
		log.Printf("Failed to drain the console: %v", err)
	}
	if _, _, errno := syscall_syscall(libc_reboot_trampoline_addr, rbHalt|rbPowerdown, 0, 0); errno != 0 {
		log.Fatalf("Failed to power off VM: %v", errno)
	}
}
