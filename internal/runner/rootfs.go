package runner

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/boot"
	"samuelks.com/qemu-test/internal/builder"
)

// How a root image reaches the guest.
const (
	RootFSAuto      = "auto"      // disk for a disk image, 9p for a tree
	RootFSInitramfs = "initramfs" // the tree is packed into the initramfs
	RootFS9P        = "9p"        // the tree is a read-only share under an overlay
	RootFSDisk      = "disk"      // the image is a read-only disk under an overlay
)

// ValidateRootFSMode checks a -rootfs.mode value.
func ValidateRootFSMode(mode string) error {
	switch mode {
	case RootFSAuto, RootFSInitramfs, RootFS9P, RootFSDisk:
		return nil
	}
	return fmt.Errorf("invalid -rootfs.mode %q (want %s, %s, %s, or %s)", mode, RootFSAuto, RootFSInitramfs, RootFS9P, RootFSDisk)
}

const (
	// rootConfig tells the init to switch to a root image, as
	// "9p<TAB>mount tag" or "disk<TAB>serial number".
	rootConfig = "test-root.txt"
	// rootID is the image's 9p mount tag or disk serial number.
	rootID = "qemu-test-rootfs"
	// extraDir holds the -overlay and -file files in the initramfs when the init
	// must copy them to a root image. It must match internal/init/root_linux.go.
	extraDir = ".extra"
)

// guestRoot is a resolved root image and how it reaches the guest. The zero value
// means there is none.
type guestRoot struct {
	boot.RootFS
	mode string
}

// newGuestRoot picks the mode for a root image, and rejects one that the kind of
// image does not support.
func newGuestRoot(fs boot.RootFS, mode string) (guestRoot, error) {
	switch {
	case mode == RootFSAuto && fs.Image != "":
		mode = RootFSDisk
	case mode == RootFSAuto:
		mode = RootFS9P
	case mode == RootFSDisk && fs.Image == "":
		return guestRoot{}, errors.New("-rootfs.mode disk needs a disk image, not a directory or tarball")
	case mode != RootFSDisk && fs.Image != "":
		return guestRoot{}, fmt.Errorf("-rootfs.mode %s needs a directory or tarball, not a disk image", mode)
	}
	return guestRoot{RootFS: fs, mode: mode}, nil
}

// switches reports whether the init must switch to the image's root.
func (r guestRoot) switches() bool { return r.mode == RootFS9P || r.mode == RootFSDisk }

// modules returns the kernel modules the init needs to mount the image. All are
// optional, since a kernel may have them built in.
func (r guestRoot) modules() []string {
	switch r.mode {
	case RootFS9P:
		return []string{"9p", "9pnet_virtio", "overlay"}
	case RootFSDisk:
		// ext4 asks for crc32c by name when it mounts, so nothing else loads it.
		return []string{"virtio_blk", "crc32c_generic", "ext4", "squashfs", "overlay"}
	}
	return nil
}

// config returns the contents of rootConfig.
func (r guestRoot) config() string { return r.mode + "\t" + rootID }

// qemuArgs returns the device that carries the image. A disk is attached as a
// temporary snapshot, so the kernel can replay a filesystem's journal and
// several guests can use one image.
func (r guestRoot) qemuArgs(a arch.Arch) []string {
	switch r.mode {
	case RootFS9P:
		return fsdevArgs(rootID, r.Dir, true)
	case RootFSDisk:
		dev := a.BlkDevice
		if dev == "" {
			dev = "virtio-blk-pci"
		}
		return []string{
			"-drive", "if=none,id=" + rootID + ",snapshot=on,format=" + r.Format + ",file=" + escapeOpt(r.Image),
			"-device", dev + ",drive=" + rootID + ",serial=" + rootID,
		}
	}
	return nil
}

// imageEntries returns the initramfs entries of a tree, without those the guest
// would not use: the tool's own files replace the ones at their paths, and the
// init mounts filesystems over others.
func imageEntries(dir string, toolFiles []builder.Entry) ([]builder.Entry, error) {
	entries, err := builder.WalkTree(dir)
	if err != nil {
		return nil, fmt.Errorf("-rootfs: %w", err)
	}
	return slices.DeleteFunc(entries, func(e builder.Entry) bool {
		top, _, nested := strings.Cut(e.Name, "/")
		if slices.ContainsFunc(toolFiles, func(t builder.Entry) bool { return t.Name == top }) {
			return true
		}
		return slices.Contains(initMounts, "/"+top) && (nested || !e.Mode.IsDir())
	}), nil
}
