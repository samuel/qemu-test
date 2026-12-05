package runner

import (
	"debug/pe"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	diskfs "github.com/diskfs/go-diskfs"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/boot"
)

func writeFile(t *testing.T, p, data string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWriteOpenBSDImage(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "bundle", "root")
	writeFile(t, filepath.Join(root, "usr/lib/libc.so.104.0"), "libc", 0o444)
	writeFile(t, filepath.Join(root, "sbin/mount_mfs"), "mfs", 0o555)
	env := boot.Env{
		KernelPath: writeFile(t, filepath.Join(dir, "bundle", "bsd"), "kernel", 0o644),
		LoaderPath: writePE(t, pe.IMAGE_FILE_MACHINE_AMD64),
		RootPath:   root,
	}
	a := arch.Arch{GOOS: "openbsd", GOARCH: "amd64", Console: "com0", EFIBoot: "BOOTX64.EFI"}
	o := Options{Binary: writeFile(t, filepath.Join(dir, "tests"), "binary", 0o755), WorkDir: "/Users/me/pkg"}
	config := map[string]string{"test-args.txt": "-test.v"}
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}

	img, err := writeOpenBSDImage(work, a, env, []byte("init"), o, nil, config)
	if err != nil {
		t.Fatal(err)
	}
	d, err := diskfs.Open(img, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck // read-only
	fsys, err := d.GetFilesystem(0)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"/bsd":                   "kernel",
		"/sbin/init":             "init",
		"/tests":                 "binary",
		"/test-args.txt":         "-test.v",
		"/usr/lib/libc.so.104.0": "libc",
		"/sbin/mount_mfs":        "mfs",
		"/etc/boot.conf":         "stty com0 115200\nset tty com0\nboot\n",
	} {
		f, err := fsys.OpenFile(name, os.O_RDONLY)
		if err != nil {
			t.Errorf("open %s: %v", name, err)
			continue
		}
		b, err := io.ReadAll(f)
		_ = f.Close() //nolint:errcheck // read-only
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	for _, p := range []string{"Users", "tmp", "root"} {
		if st, err := fsys.Stat(p); err != nil || !st.IsDir() {
			t.Errorf("/%s: %v, want a directory", p, err)
		}
	}

	t.Run("wrong loader", func(t *testing.T) {
		env := env
		env.LoaderPath = writePE(t, pe.IMAGE_FILE_MACHINE_ARM64)
		if _, err := writeOpenBSDImage(work, a, env, []byte("init"), o, nil, config); err == nil || !strings.Contains(err.Error(), "another architecture") {
			t.Errorf("error = %v, want an architecture mismatch", err)
		}
	})
}

func TestRootTreeFilesRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "usr/lib/libc.so.104.0"), "libc", 0o444)
	if err := os.Symlink("libc.so.104.0", filepath.Join(root, "usr/lib/libc.so")); err != nil {
		t.Fatal(err)
	}
	if _, err := rootTreeFiles(root); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("error = %v, want a not-regular-file error", err)
	}
}
