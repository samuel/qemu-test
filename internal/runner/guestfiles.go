package runner

import (
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"samuelks.com/qemu-test/internal/builder"
)

// GuestFile is a host file copied to a path in the guest's root filesystem.
type GuestFile struct {
	HostPath  string
	GuestPath string // absolute
}

// initMounts are the directories on which the Linux init mounts a filesystem.
// They must match mountfs in internal/init/mount_linux.go.
var initMounts = []string{"/dev", "/proc", "/run", "/sys", "/tmp"}

// guestFiles returns the initramfs entries of a root image's tree with the overlay
// directories and files over it. A later overlay replaces an earlier one's files, and a file replaces both the
// overlays' and an earlier file.
func guestFiles(image []builder.Entry, overlays []string, files []GuestFile) ([]builder.Entry, error) {
	layers := [][]builder.Entry{image}
	for _, dir := range overlays {
		tree, err := builder.WalkTree(dir)
		if err != nil {
			return nil, fmt.Errorf("-overlay: %w", err)
		}
		layers = append(layers, tree)
	}
	for _, f := range files {
		st, err := os.Stat(f.HostPath)
		if err != nil {
			return nil, fmt.Errorf("-file: %w", err)
		}
		layers = append(layers, []builder.Entry{{Name: f.GuestPath, Src: f.HostPath, Mode: st.Mode()}})
	}
	return builder.MergeLayers(layers...)
}

// checkGuestFiles rejects entries the binary would not see: one at the path of
// one of the tool's own files, and one under a directory where the init mounts a
// filesystem or a share.
func checkGuestFiles(entries, toolFiles []builder.Entry, shares []Share) error {
	reserved := make(map[string]bool, len(toolFiles))
	for _, e := range toolFiles {
		reserved[e.Name] = true
	}
	mounts := slices.Clone(initMounts)
	for _, sh := range shares {
		mounts = append(mounts, path.Clean(sh.GuestPath))
	}
	for _, e := range entries {
		if reserved[e.Name] {
			return fmt.Errorf("guest path /%s is used by qemu-test itself", e.Name)
		}
		if e.Mode.IsDir() {
			continue
		}
		for _, m := range mounts {
			if p := "/" + e.Name; p == m || m == "/" || strings.HasPrefix(p, m+"/") {
				return fmt.Errorf("guest path %s would be hidden by the filesystem mounted on %s", p, m)
			}
		}
	}
	return nil
}
