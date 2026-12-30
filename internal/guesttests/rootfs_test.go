package guesttests

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestRootFS runs a shell of the root image, reads its /etc/os-release, and
// writes to it. It needs GUESTTEST_ROOTFS, set to the ID in os-release:
//
//	qemu-test test -rootfs alpine-minirootfs.tar.gz -env GUESTTEST_ROOTFS=alpine ./internal/guesttests
func TestRootFS(t *testing.T) {
	id := os.Getenv("GUESTTEST_ROOTFS")
	if id == "" {
		t.Skip("GUESTTEST_ROOTFS is not set")
	}
	out, err := exec.Command("/bin/sh", "-c", ". /etc/os-release && echo $ID && echo x > /usr/written && read line < /usr/written && echo $line").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := id + "\nx\n"; string(out) != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	for _, name := range []string{"/proc/self/stat", "/sys/kernel", "/dev/null", "/dev/pts/ptmx", "/dev/shm", "/sys/fs/cgroup/cgroup.procs"} {
		if _, err := os.Stat(name); err != nil {
			t.Error(err)
		}
	}
	for name, want := range map[string]os.FileMode{"/": 0o755, "/tmp": 0o777} {
		if st, err := os.Stat(name); err != nil {
			t.Error(err)
		} else if st.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", name, st.Mode().Perm(), want)
		}
	}
	mounts, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("root mount:\n%s", strings.Join(strings.SplitAfter(string(mounts), "\n")[:2], ""))
}
