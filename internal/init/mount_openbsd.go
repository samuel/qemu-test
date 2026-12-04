package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// mountfs mounts an mfs on /tmp. OpenBSD has no devfs, so the root image
// carries the device nodes, and it is read-only, so /tmp must exist in it.
func mountfs() error {
	if err := mountMFS("/tmp"); err != nil {
		return err
	}
	writableTops["/tmp"] = true
	return nil
}

// writableTops records the top-level directories with an mfs mounted on them.
var writableTops = map[string]bool{}

// makeDir creates the directory p and any missing parents. The root image is
// read-only, so the first time a path under one of its top-level directories
// is needed, an mfs is mounted on that directory, which the image carries
// empty.
func makeDir(p string) error {
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return nil
	}
	top, _, _ := strings.Cut(strings.TrimPrefix(filepath.Clean(p), "/"), "/")
	top = "/" + top
	if top != "/" && !writableTops[top] {
		if err := mountMFS(top); err != nil {
			return err
		}
		writableTops[top] = true
	}
	return os.MkdirAll(p, 0o755)
}

// mountMFS mounts a memory filesystem on path with the static mount_mfs, which
// stays running as the filesystem's server. Its pages are allocated as they are
// used, so it is sized at half of physical memory.
func mountMFS(path string) error {
	size := "64m"
	if mem, err := unix.SysctlUint64("hw.physmem"); err == nil {
		size = fmt.Sprintf("%dm", mem/2>>20)
	}
	out, err := exec.Command("/sbin/mount_mfs", "-s", size, "swap", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mfs on %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// mountShares creates each share's directory empty: OpenBSD has no 9p client.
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
		if err := makeDir(path); err != nil {
			warn("share %s: mkdir: %v", path, err)
			continue
		}
		warn("share %s not mounted (OpenBSD guests have no 9p); using an empty directory", path)
	}
	return nil
}
