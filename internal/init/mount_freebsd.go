package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// mountfs mounts a tmpfs on /tmp. The kernel already mounted devfs on /dev, and
// the root image is read-only, so /tmp must exist in it.
func mountfs() error {
	if err := nmount("tmpfs", "/tmp", "tmpfs", 0); err != nil && !errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("tmpfs on /tmp: %w", err)
	}
	writableTops["/tmp"] = true
	return nil
}

// writableTops records the top-level directories with a tmpfs mounted on them.
var writableTops = map[string]bool{}

// makeDir creates the directory p and any missing parents. The root image is
// read-only, so the first time a path under one of its top-level directories
// is needed, a tmpfs is mounted on that directory, which the image carries
// empty.
func makeDir(p string) error {
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return nil
	}
	top, _, _ := strings.Cut(strings.TrimPrefix(filepath.Clean(p), "/"), "/")
	top = "/" + top
	if top != "/" && !writableTops[top] {
		if err := nmount("tmpfs", top, "tmpfs", 0); err != nil {
			return fmt.Errorf("tmpfs on %s: %w", top, err)
		}
		writableTops[top] = true
	}
	return os.MkdirAll(p, 0o755)
}

// nmount mounts from on path as fstype with nmount(2), which x/sys does not wrap.
// flags are MNT_* flags.
func nmount(from, path, fstype string, flags int) error {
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
	_, _, errno := unix.Syscall(unix.SYS_NMOUNT, uintptr(unsafe.Pointer(&iov[0])), uintptr(len(iov)), uintptr(flags))
	if errno != 0 {
		return errno
	}
	return nil
}

// mountShares mounts the virtio-9p shares listed in test-shares.txt, one
// "tag<TAB>guest path<TAB>ro|rw" per line, with p9fs, which the loader
// preloads. A share that cannot mount leaves an empty directory at its path, so
// the binary still runs with paths that resolve; the host is warned that the
// contents are missing.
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
		tag, path, mode := f[0], f[1], f[2]
		if err := makeDir(path); err != nil {
			warn("share %s: mkdir: %v", path, err)
			continue
		}
		var flags int
		if mode == "ro" {
			flags = unix.MNT_RDONLY
		}
		if err := nmount(tag, path, "p9fs", flags); err != nil {
			warn("share %s not mounted (%v); using an empty directory", path, err)
		}
	}
	return nil
}
