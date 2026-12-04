package runner

import (
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRootDirs(t *testing.T) {
	got := rootDirs([]string{"/Users/me/src/pkg", "/Users/me/out", "/tmp/x", "/home/ci/w", "/"})
	want := []string{"dev", "root", "tmp", "Users", "home"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rootDirs = %q, want %q", got, want)
	}
}

// writePE writes a minimal zero-padded PE image (DOS header + COFF header, no sections) for
// the given machine type.
func writePE(t *testing.T, machine uint16) string {
	t.Helper()
	b := make([]byte, 512)
	copy(b, "MZ")
	binary.LittleEndian.PutUint32(b[0x3c:], 0x40)
	copy(b[0x40:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[0x44:], machine)
	p := filepath.Join(t.TempDir(), "loader.efi")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckLoaderArch(t *testing.T) {
	x64 := writePE(t, pe.IMAGE_FILE_MACHINE_AMD64)
	if err := checkLoaderArch(x64, "amd64"); err != nil {
		t.Errorf("amd64 loader for amd64: %v", err)
	}
	if err := checkLoaderArch(x64, "arm64"); err == nil || !strings.Contains(err.Error(), "another architecture") {
		t.Errorf("amd64 loader for arm64: error = %v, want an architecture mismatch", err)
	}
	notPE := filepath.Join(t.TempDir(), "loader.efi")
	if err := os.WriteFile(notPE, []byte("not a PE file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkLoaderArch(notPE, "amd64"); err == nil {
		t.Error("non-PE loader: nil error")
	}
}
