//go:build freebsd || openbsd

package main

import (
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDrainConsole(t *testing.T) {
	fd, err := unix.Open("/dev/console", unix.O_RDWR, 0)
	if err != nil {
		t.Skipf("no console: %v", err)
	}
	defer unix.Close(fd) //nolint:errcheck // nothing depends on the close
	if _, err := unix.Write(fd, []byte(strings.Repeat(".", 1000)+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := drainConsole(fd); err != nil {
		t.Fatal(err)
	}
	queued, err := unix.IoctlGetInt(fd, unix.TIOCOUTQ)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Errorf("%d bytes still queued", queued)
	}
}
