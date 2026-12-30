package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// rootDir holds the mounts that make up the root image.
const rootDir = "/.root"

// extraDir holds the files to copy over the root image. It must match
// internal/runner/rootfs.go.
const extraDir = ".extra"

// diskWait bounds the wait for the root disk to appear.
const diskWait = 10 * time.Second

// switchRoot mounts the root image that test-root.txt names, as "9p<TAB>mount
// tag" or "disk<TAB>serial number", and makes it the root directory. The image is
// the read-only lower layer of an overlay whose upper layer is in memory. Without
// test-root.txt it does nothing.
func switchRoot() error {
	lines, err := readLines("test-root.txt")
	if err != nil || len(lines) == 0 {
		return err
	}
	kind, id, _ := strings.Cut(lines[0], "\t")

	lower, rw, merged := rootDir+"/lower", rootDir+"/rw", rootDir+"/merged"
	for _, dir := range []string{lower, rw, merged} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	switch kind {
	case "9p":
		// The host does not change the tree during a run, so the guest can cache it.
		// 9p2000.L has extended attributes, and qemu on macOS fails to list those of
		// a symlink, so the overlay could not rename or chown one.
		if err := unix.Mount(id, lower, "9p", unix.MS_RDONLY, "trans=virtio,version=9p2000.u,cache=loose,msize=512000"); err != nil {
			return fmt.Errorf("mount 9p (the kernel needs 9p and 9pnet_virtio): %w", err)
		}
	case "disk":
		if err := mountRootDisk(id, lower); err != nil {
			return err
		}
	default:
		return fmt.Errorf("malformed test-root.txt line %q", lines[0])
	}
	if err := unix.Mount("tmpfs", rw, "tmpfs", 0, "mode=0755"); err != nil {
		return fmt.Errorf("mount tmpfs: %w", err)
	}
	for _, dir := range []string{rw + "/upper", rw + "/work"} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	opts := "lowerdir=" + lower + ",upperdir=" + rw + "/upper,workdir=" + rw + "/work"
	if err := unix.Mount("overlay", merged, "overlay", 0, opts); err != nil {
		return fmt.Errorf("mount overlay (the kernel needs overlay): %w", err)
	}

	// Stays usable after the new root is mounted over the initramfs.
	initramfs, err := os.OpenRoot("/")
	if err != nil {
		return err
	}
	defer initramfs.Close() //nolint:errcheck // directory handle

	for _, dir := range []string{"/dev", "/proc", "/run", "/sys", "/tmp"} {
		target := merged + dir
		// A symlink here would resolve in the initramfs.
		if st, err := os.Lstat(target); err == nil && !st.IsDir() {
			if err := os.Remove(target); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
		if err := unix.Mount(dir, target, "", unix.MS_MOVE, ""); err != nil {
			return fmt.Errorf("move %s: %w", dir, err)
		}
	}
	// The initramfs root cannot be unmounted, so the new root is moved over it.
	if err := unix.Chdir(merged); err != nil {
		return fmt.Errorf("chdir: %w", err)
	}
	if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("move root: %w", err)
	}
	if err := unix.Chroot("."); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	if err := unix.Chdir("/"); err != nil {
		return fmt.Errorf("chdir: %w", err)
	}

	if err := os.MkdirAll("/root", 0o700); err != nil { // the default HOME
		return err
	}
	return copyFromInitramfs(initramfs)
}

// mountRootDisk mounts the disk with the given serial number read-only on dir: its
// filesystem or, if it has none, that of its largest partition that mounts.
func mountRootDisk(serial, dir string) error {
	devs, err := waitForDisk(serial)
	if err != nil {
		return err
	}
	types, err := diskFilesystems()
	if err != nil {
		return err
	}
	var errs []error
	for _, dev := range devs {
		for _, typ := range types {
			err := unix.Mount(dev, dir, typ, unix.MS_RDONLY, "")
			if !errors.Is(err, unix.EINVAL) && err != nil { // EINVAL: not this type
				errs = append(errs, fmt.Errorf("mount %s as %s: %w", dev, typ, err))
			}
			if err == nil {
				fmt.Printf("Mounted %s (%s) as the root image\n", dev, typ)
				return nil
			}
		}
	}
	return errors.Join(append([]error{fmt.Errorf("no filesystem to mount on %s (the kernel supports %s; -module adds others)",
		strings.Join(devs, ", "), strings.Join(types, ", "))}, errs...)...)
}

// waitForDisk returns the device of the disk with the given serial number, then
// those of its partitions, largest first.
func waitForDisk(serial string) ([]string, error) {
	for deadline := time.Now().Add(diskWait); ; time.Sleep(50 * time.Millisecond) {
		files, err := filepath.Glob("/sys/block/*/serial")
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if b, err := os.ReadFile(f); err == nil && strings.TrimSpace(string(b)) == serial {
				return diskDevices(filepath.Dir(f))
			}
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the disk did not appear (the kernel needs virtio_blk)")
		}
	}
}

// diskDevices returns the devices of the disk at sysDir and its partitions.
func diskDevices(sysDir string) ([]string, error) {
	parts, err := filepath.Glob(sysDir + "/*/partition")
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	var devs []string
	for _, p := range parts {
		dir := filepath.Dir(p)
		b, err := os.ReadFile(dir + "/size")
		if err != nil {
			return nil, err
		}
		dev := "/dev/" + filepath.Base(dir)
		if sizes[dev], err = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err != nil {
			return nil, err
		}
		devs = append(devs, dev)
	}
	slices.SortStableFunc(devs, func(a, b string) int { return int(min(max(sizes[b]-sizes[a], -1), 1)) })
	return append([]string{"/dev/" + filepath.Base(sysDir)}, devs...), nil
}

// diskFilesystems returns the filesystem types the kernel can mount from a disk.
func diskFilesystems() ([]string, error) {
	b, err := os.ReadFile("/proc/filesystems")
	if err != nil {
		return nil, err
	}
	var types []string
	for line := range strings.Lines(string(b)) {
		// Types without a disk are marked "nodev" in the first column.
		if flag, typ, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); flag == "" {
			types = append(types, typ)
		}
	}
	return types, nil
}

// copyFromInitramfs copies the binary, the config files, and the extra files into
// the new root, then frees the memory of the large ones.
func copyFromInitramfs(initramfs *os.Root) error {
	names, err := fs.Glob(initramfs.FS(), "test-*.txt")
	if err != nil {
		return err
	}
	for _, name := range append(names, "tests") {
		if err := os.RemoveAll("/" + name); err != nil {
			return err
		}
		if err := copyFile(initramfs, name, "/"+name); err != nil {
			return err
		}
	}
	err = fs.WalkDir(initramfs.FS(), extraDir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == extraDir {
			return fs.SkipAll
		}
		if err != nil || p == extraDir {
			return err
		}
		dst := strings.TrimPrefix(p, extraDir)
		if d.IsDir() {
			return copyDir(d, dst)
		}
		if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if d.Type() == fs.ModeSymlink {
			target, err := initramfs.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(target, dst)
		}
		return copyFile(initramfs, p, dst)
	})
	if err != nil {
		return err
	}
	return errors.Join(initramfs.RemoveAll(extraDir), initramfs.Remove("tests"))
}

// copyDir creates the directory dst like d. An existing one, or a symlink to one,
// is left as it is.
func copyDir(d fs.DirEntry, dst string) error {
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		return nil
	}
	info, err := d.Info()
	if err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0o755); err != nil {
		return err
	}
	return os.Chmod(dst, info.Mode())
}

// copyFile copies the regular file src of root to the new file dst.
func copyFile(root *os.Root, src, dst string) error {
	in, err := root.Open(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(st.Mode())
	}
	return errors.Join(err, out.Close())
}
