package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/boot"
	"samuelks.com/qemu-test/internal/builder"
)

func TestNewGuestRoot(t *testing.T) {
	tree, disk := boot.RootFS{Dir: "/d"}, boot.RootFS{Image: "/i", Format: "raw"}
	for _, tc := range []struct {
		fs         boot.RootFS
		mode, want string
	}{
		{tree, RootFSAuto, RootFS9P},
		{disk, RootFSAuto, RootFSDisk},
		{tree, RootFSInitramfs, RootFSInitramfs},
		{tree, RootFSDisk, ""},
		{disk, RootFS9P, ""},
		{disk, RootFSInitramfs, ""},
	} {
		got, err := newGuestRoot(tc.fs, tc.mode)
		if got.mode != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("newGuestRoot(%+v, %s) = %q, %v; want %q", tc.fs, tc.mode, got.mode, err, tc.want)
		}
	}
}

func TestGuestRootQEMUArgs(t *testing.T) {
	root := guestRoot{RootFS: boot.RootFS{Image: "/a,b.img", Format: "raw"}, mode: RootFSDisk}
	got := root.qemuArgs(arch.Arch{BlkDevice: "virtio-blk-ccw"})
	want := []string{
		"-drive", "if=none,id=qemu-test-rootfs,snapshot=on,format=raw,file=/a,,b.img",
		"-device", "virtio-blk-ccw,drive=qemu-test-rootfs,serial=qemu-test-rootfs",
	}
	if !slices.Equal(got, want) {
		t.Errorf("qemuArgs = %q, want %q", got, want)
	}
	if len(rootID) > 20 {
		t.Errorf("serial number %q is longer than virtio-blk's 20 bytes", rootID)
	}
	if args := (guestRoot{}).qemuArgs(arch.Arch{}); args != nil {
		t.Errorf("qemuArgs without a root image = %q", args)
	}
}

func TestImageEntries(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"etc/passwd", "tests/x", "dev/null", "run/x/y", "tmpfile"} {
		writeFile(t, filepath.Join(dir, name), "", 0o644)
	}
	for link, target := range map[string]string{"init": "sbin/init", "tmp": "var/tmp"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := imageEntries(dir, []builder.Entry{{Name: "init"}, {Name: "tests"}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name)
	}
	if got, want := strings.Join(names, " "), "dev etc etc/passwd run tmpfile"; got != want {
		t.Errorf("entries = %q, want %q", got, want)
	}
}
