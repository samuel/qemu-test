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

// TestInjectedFile reads the file named by GUESTTEST_FILE, which -file or
// -overlay put in the guest's root filesystem:
//
//	qemu-test test -file internal/guesttests/testdata/hello.txt:/etc/hello.txt -env GUESTTEST_FILE=/etc/hello.txt ./internal/guesttests
func TestInjectedFile(t *testing.T) {
	name := os.Getenv("GUESTTEST_FILE")
	if name == "" {
		t.Skip("GUESTTEST_FILE is not set")
	}
	got, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if want := "hello from the host\n"; string(got) != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}
