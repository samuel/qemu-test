package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/builder"
)

func TestGuestFiles(t *testing.T) {
	dir := t.TempDir()
	for name, mode := range map[string]os.FileMode{
		"one/etc/a": 0o644, "one/etc/b": 0o644, "one/usr/lib/c": 0o644,
		"two/etc/b": 0o600, "two/lib/d": 0o644,
		"file": 0o755,
	} {
		writeFile(t, filepath.Join(dir, name), name, mode)
	}
	if err := os.Symlink("usr/lib", filepath.Join(dir, "one/lib")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := guestFiles(nil,
		[]string{filepath.Join(dir, "one"), filepath.Join(dir, "two")},
		[]GuestFile{
			{HostPath: filepath.Join(dir, "one/etc/a"), GuestPath: "/bin/x"},
			{HostPath: filepath.Join(dir, "link"), GuestPath: "/bin/x"},
			{HostPath: filepath.Join(dir, "file"), GuestPath: "/lib/c"},
		})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"etc/a": "one/etc/a 0644", "etc/b": "two/etc/b 0600", "usr/lib/d": "two/lib/d 0644",
		"usr/lib/c": "file 0755", "bin/x": "file 0755",
	}
	for _, e := range got {
		if !e.Mode.IsRegular() {
			continue
		}
		data, err := os.ReadFile(e.Src)
		if err != nil {
			t.Fatal(err)
		}
		if desc := fmt.Sprintf("%s %#o", data, e.Mode.Perm()); desc != want[e.Name] {
			t.Errorf("%s = %s, want %s", e.Name, desc, want[e.Name])
		}
		delete(want, e.Name)
	}
	if len(want) != 0 {
		t.Errorf("missing entries: %v", want)
	}

	if _, err := guestFiles(nil, []string{filepath.Join(dir, "none")}, nil); err == nil || !strings.Contains(err.Error(), "-overlay") {
		t.Errorf("missing overlay: error = %v, want one naming -overlay", err)
	}
}

func TestCheckGuestFiles(t *testing.T) {
	tool := []builder.Entry{{Name: "init"}, {Name: "tests"}}
	shares := []Share{{GuestPath: "/src/pkg"}}
	for name, want := range map[string]string{
		"etc/passwd":  "",
		"runner/x":    "",
		"src/other":   "",
		"init":        "used by qemu-test",
		"tmp/x":       "mounted on /tmp",
		"run":         "mounted on /run",
		"src/pkg/a/b": "mounted on /src/pkg",
	} {
		err := checkGuestFiles([]builder.Entry{{Name: name}}, tool, shares)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: error = %v, want %q", name, err, want)
		}
	}
	if err := checkGuestFiles([]builder.Entry{{Name: "tmp", Mode: os.ModeDir | 0o777}}, tool, shares); err != nil {
		t.Errorf("directory tmp: %v", err)
	}
}
