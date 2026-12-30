package guesttests

import (
	"os"
	"testing"
)

// TestTestdata reads a file relative to the package directory, which works in
// the guest only because qemu-test shares the working directory at the same
// path and runs the test binary there.
func TestTestdata(t *testing.T) {
	const want = "hello from the host\n"
	for _, name := range []string{"testdata/hello.txt", "testdata/link.txt"} {
		got, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
}
