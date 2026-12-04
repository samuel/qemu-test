package main

import "golang.org/x/sys/unix"

const (
	ioctlGetTermios = unix.TCGETS
	ioctlSetTermios = unix.TCSETS
)

// attachConsole is a no-op: the kernel starts init with the console on 0/1/2.
func attachConsole() {}
