package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// mountfs mounts a tmpfs on /tmp. The kernel already mounted devfs on /dev, and
// the root image is read-only, so /tmp must exist in it.
func mountfs() error {
	if err := nmount("tmpfs", "/tmp", "tmpfs"); err != nil && !errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("tmpfs on /tmp: %w", err)
	}
	return nil
}

// nmount mounts from on path as fstype with nmount(2), which x/sys does not wrap.
func nmount(from, path, fstype string) error {
	opts := []string{"fstype", fstype, "fspath", path, "from", from}
	iov := make([]unix.Iovec, len(opts))
	for i, o := range opts {
		b, err := unix.ByteSliceFromString(o)
		if err != nil {
			return err
		}
		iov[i].Base = &b[0]
		iov[i].SetLen(len(b))
	}
	_, _, errno := unix.Syscall(unix.SYS_NMOUNT, uintptr(unsafe.Pointer(&iov[0])), uintptr(len(iov)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// mountShares warns for each share in test-shares.txt, one
// "tag<TAB>guest path<TAB>ro|rw" per line: FreeBSD guests do not mount shares.
// Each guest path is left as an empty directory, so the binary still runs with
// paths that resolve.
func mountShares() error {
	lines, err := readLines("test-shares.txt")
	if err != nil {
		return err
	}
	for _, line := range lines {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			return fmt.Errorf("malformed test-shares.txt line %q", line)
		}
		path := f[1]
		if err := os.MkdirAll(path, 0o755); err != nil {
			warn("share %s: mkdir: %v", path, err)
			continue
		}
		warn("share %s not mounted (unsupported on FreeBSD); using an empty directory", path)
	}
	return nil
}
