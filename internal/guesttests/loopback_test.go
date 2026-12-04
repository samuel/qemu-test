package guesttests

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestLoopback round-trips a message over TCP on 127.0.0.1 and ::1, which works
// only because the guest init brings up the loopback interface.
func TestLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(addr, func(t *testing.T) {
			l, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close() //nolint:errcheck // test listener
			go func() {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_, _ = c.Write([]byte("ping"))
				_ = c.Close()
			}()
			c, err := net.Dial("tcp", l.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close() //nolint:errcheck // test connection
			got, err := io.ReadAll(c)
			if err != nil || string(got) != "ping" {
				t.Fatalf("read %q, %v; want \"ping\"", got, err)
			}
		})
	}
}

// TestTempDir writes under TMPDIR, which the guest init points at a writable
// /tmp.
func TestTempDir(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
