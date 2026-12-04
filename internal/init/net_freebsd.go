package main

import (
	"fmt"
	"log"
	"unsafe"

	"golang.org/x/sys/unix"
)

// siocAIFADDR is SIOCAIFADDR, _IOW('i', 43, struct in_aliasreq). x/sys's
// unix.SIOCAIFADDR is the FreeBSD 9 request with the older struct.
const siocAIFADDR = 0x8044692b

// ifreqFlags is struct ifreq with the ifr_flags/ifr_flagshigh union member.
type ifreqFlags struct {
	name      [unix.IFNAMSIZ]byte
	flags     uint16
	flagshigh uint16
	_         [12]byte
}

// inAliasreq is struct in_aliasreq.
type inAliasreq struct {
	name      [unix.IFNAMSIZ]byte
	addr      unix.RawSockaddrInet4
	broadaddr unix.RawSockaddrInet4
	mask      unix.RawSockaddrInet4
	vhid      int32
}

// setupLoopback brings up lo0 and gives it 127.0.0.1/8, which FreeBSD's rc
// would otherwise configure, so tests can use 127.0.0.1 / ::1. Best-effort:
// fail only by logging.
func setupLoopback() {
	if err := bringUpLoopback(); err != nil {
		log.Printf("bring up loopback: %v", err)
	}
}

func bringUpLoopback() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("socket: %w", err)
	}
	defer unix.Close(fd) //nolint:errcheck // config-only socket; nothing is written, so a close error is moot

	var ifr ifreqFlags
	copy(ifr.name[:], "lo0")
	if err := ioctl(fd, unix.SIOCGIFFLAGS, unsafe.Pointer(&ifr)); err != nil {
		return fmt.Errorf("get lo0 flags: %w", err)
	}
	ifr.flags |= unix.IFF_UP
	if err := ioctl(fd, unix.SIOCSIFFLAGS, unsafe.Pointer(&ifr)); err != nil {
		return fmt.Errorf("set lo0 up: %w", err)
	}

	var req inAliasreq
	copy(req.name[:], "lo0")
	req.addr = sockaddrInet4([4]byte{127, 0, 0, 1})
	req.mask = sockaddrInet4([4]byte{255, 0, 0, 0})
	if err := ioctl(fd, siocAIFADDR, unsafe.Pointer(&req)); err != nil && err != unix.EEXIST {
		return fmt.Errorf("add 127.0.0.1 to lo0: %w", err)
	}
	return nil
}

func sockaddrInet4(addr [4]byte) unix.RawSockaddrInet4 {
	return unix.RawSockaddrInet4{
		Len:    unix.SizeofSockaddrInet4,
		Family: unix.AF_INET,
		Addr:   addr,
	}
}

func ioctl(fd int, req uint, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}
