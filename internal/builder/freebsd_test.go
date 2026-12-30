package builder

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/filesystem"
)

func readImageFile(t *testing.T, fsys filesystem.FileSystem, name string) string {
	t.Helper()
	f, err := fsys.OpenFile(name, os.O_RDONLY)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer f.Close() //nolint:errcheck // read-only
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func TestBuildRootISO(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "tests")
	if err := os.WriteFile(src, []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.iso")
	files := []ImageFile{
		{Name: "init", Data: []byte("init"), Mode: 0o755},
		{Name: "tests", Src: src, Mode: 0o755},
		{Name: "test-args.txt", Data: []byte("-test.v"), Mode: 0o644},
	}
	dirs := []string{"dev", "tmp", "/Users"}
	if err := BuildRootISO(out, files, dirs, dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size()%isoBlock != 0 {
		t.Errorf("ISO size %d is not a multiple of %d", st.Size(), isoBlock)
	}

	d, err := diskfs.Open(out, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck // read-only
	fsys, err := d.GetFilesystem(0)
	if err != nil {
		t.Fatal(err)
	}
	if got := readImageFile(t, fsys, "/tests"); got != "binary" {
		t.Errorf("/tests = %q", got)
	}
	if got := readImageFile(t, fsys, "/test-args.txt"); got != "-test.v" {
		t.Errorf("/test-args.txt = %q", got)
	}
	entries, err := fsys.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	modes := map[string]fs.FileMode{}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		modes["/"+e.Name()] = info.Mode()
	}
	for name, want := range map[string]fs.FileMode{
		"/init":          0o755,
		"/tests":         0o755,
		"/test-args.txt": 0o644,
		"/dev":           fs.ModeDir | 0o755,
		"/Users":         fs.ModeDir | 0o755,
	} {
		if got, ok := modes[name]; !ok || got != want {
			t.Errorf("%s mode = %v (present %v), want %v", name, got, ok, want)
		}
	}
}

func TestBuildRootISODepth(t *testing.T) {
	dir := t.TempDir()
	err := BuildRootISO(filepath.Join(dir, "root.iso"), nil, []string{"/a/b/c/d/e/f/g/h/i"}, dir)
	if err == nil || !strings.Contains(err.Error(), "9 levels") {
		t.Errorf("BuildRootISO(deep dir) error = %v, want a depth error", err)
	}
}

func TestBuildESP(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "kernel")
	if err := os.WriteFile(src, []byte("kernel"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "esp.img")
	files := []ImageFile{
		{Name: "EFI/BOOT/BOOTX64.EFI", Data: []byte("loader")},
		{Name: "boot/kernel/kernel", Src: src},
		{Name: "boot/loader.rc", Data: []byte("boot\n")},
	}
	if err := BuildESP(out, files); err != nil {
		t.Fatal(err)
	}
	d, err := diskfs.Open(out, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck // read-only
	fsys, err := d.GetFilesystem(0)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"/EFI/BOOT/BOOTX64.EFI": "loader",
		"/boot/kernel/kernel":   "kernel",
		"/boot/loader.rc":       "boot\n",
	} {
		if got := readImageFile(t, fsys, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestLoaderRC(t *testing.T) {
	got := LoaderRC("comconsole", "/boot/kernel/kernel", []string{"/boot/kernel/virtio_random.ko"}, "/boot/entropy", "/boot/root.iso")
	want := `set console=comconsole
set boot_serial=YES
set kern.panic_reboot_wait_time=0
set debug.debugger_on_panic=0
set init_path=/init
set vfs.root.mountfrom=cd9660:/dev/md0
load /boot/kernel/kernel
load /boot/kernel/virtio_random.ko
load -t boot_entropy_cache /boot/entropy
load -t md_image /boot/root.iso
boot
`
	if got != want {
		t.Errorf("LoaderRC =\n%s\nwant\n%s", got, want)
	}
	got = LoaderRC("efi", "/boot/kernel/kernel", nil, "/boot/entropy", "/boot/root.iso")
	want = `set console=efi
set kern.panic_reboot_wait_time=0
set debug.debugger_on_panic=0
set init_path=/init
set vfs.root.mountfrom=cd9660:/dev/md0
load /boot/kernel/kernel
load -t boot_entropy_cache /boot/entropy
load -t md_image /boot/root.iso
boot
`
	if got != want {
		t.Errorf("LoaderRC(efi) =\n%s\nwant\n%s", got, want)
	}
}
