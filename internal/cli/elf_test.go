package cli

import (
	"debug/elf"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/arch"
)

func TestCheckOpenBSDLibs(t *testing.T) {
	cases := []struct {
		libs    []string
		wantErr string
	}{
		{nil, ""},
		{[]string{"libc.so", "libpthread.so"}, ""},
		{[]string{"libc.so", "libpthread.so", "libm.so"}, "libm.so"},
	}
	for _, c := range cases {
		err := checkOpenBSDLibs(c.libs)
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("checkOpenBSDLibs(%q) = %v, want nil", c.libs, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "cgo") {
			t.Errorf("checkOpenBSDLibs(%q) = %v, want an error naming %s and cgo", c.libs, err, c.wantErr)
		}
	}
}

func TestElfGOARCH(t *testing.T) {
	cases := []struct {
		machine elf.Machine
		class   elf.Class
		data    elf.Data
		want    string
	}{
		{elf.EM_X86_64, elf.ELFCLASS64, elf.ELFDATA2LSB, "amd64"},
		{elf.EM_386, elf.ELFCLASS32, elf.ELFDATA2LSB, "386"},
		{elf.EM_AARCH64, elf.ELFCLASS64, elf.ELFDATA2LSB, "arm64"},
		{elf.EM_ARM, elf.ELFCLASS32, elf.ELFDATA2LSB, "arm"},
		{elf.EM_RISCV, elf.ELFCLASS64, elf.ELFDATA2LSB, "riscv64"},
		{elf.EM_LOONGARCH, elf.ELFCLASS64, elf.ELFDATA2LSB, "loong64"},
		{elf.EM_PPC64, elf.ELFCLASS64, elf.ELFDATA2MSB, "ppc64"},
		{elf.EM_PPC64, elf.ELFCLASS64, elf.ELFDATA2LSB, "ppc64le"},
		{elf.EM_S390, elf.ELFCLASS64, elf.ELFDATA2MSB, "s390x"},
		{elf.EM_RISCV, elf.ELFCLASS32, elf.ELFDATA2LSB, ""},
		{elf.EM_MIPS, elf.ELFCLASS64, elf.ELFDATA2MSB, ""},
	}
	var mapped []string
	for _, c := range cases {
		got, ok := elfGOARCH(c.machine, c.class, c.data)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("elfGOARCH(%s, %s, %s) = %q, %v, want %q", c.machine, c.class, c.data, got, ok, c.want)
		}
		if ok {
			mapped = append(mapped, got)
		}
	}
	// Every registered target must be reachable from an ELF header.
	for _, goos := range arch.OSes() {
		for _, goarch := range arch.Names(goos) {
			if !slices.Contains(mapped, goarch) {
				t.Errorf("%s/%s has no ELF machine mapping", goos, goarch)
			}
		}
	}
}

func TestElfGOOS(t *testing.T) {
	cases := []struct {
		abi  elf.OSABI
		want string
	}{
		{elf.ELFOSABI_NONE, "linux"},
		{elf.ELFOSABI_LINUX, "linux"},
		{elf.ELFOSABI_FREEBSD, "freebsd"},
		{elf.ELFOSABI_OPENBSD, "openbsd"},
		{elf.ELFOSABI_NETBSD, ""},
		{elf.ELFOSABI_SOLARIS, ""},
	}
	for _, c := range cases {
		got, ok := elfGOOS(c.abi)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("elfGOOS(%s) = %q, %v, want %q", c.abi, got, ok, c.want)
		}
	}
	for _, goos := range append(arch.OSes(), "openbsd") {
		found := false
		for _, c := range cases {
			found = found || c.want == goos
		}
		if !found {
			t.Errorf("guest OS %s has no ELF OS ABI mapping", goos)
		}
	}
}

// buildHello compiles a trivial program for the given target and returns its path.
func buildHello(t *testing.T, env ...string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "hello")
	cmd := exec.Command("go", "build", "-o", out, src)
	cmd.Env = append(os.Environ(), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("go build unavailable: %v\n%s", err, b)
	}
	return out
}

func TestDetectTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	for _, target := range []string{"linux/amd64", "linux/arm64", "linux/s390x", "linux/ppc64le", "freebsd/amd64", "freebsd/arm64", "openbsd/amd64", "openbsd/arm64"} {
		goos, goarch, _ := strings.Cut(target, "/")
		bin := buildHello(t, "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
		gotOS, gotArch, err := detectTarget(bin)
		if err != nil || gotOS != goos || gotArch != goarch {
			t.Errorf("detectTarget(%s) = %q, %q, %v", target, gotOS, gotArch, err)
		}
	}

	t.Run("unsupported OS", func(t *testing.T) {
		bin := buildHello(t, "GOOS=netbsd", "GOARCH=amd64", "CGO_ENABLED=0")
		if _, _, err := detectTarget(bin); err == nil || !strings.Contains(err.Error(), "OS ABI") {
			t.Errorf("detectTarget(netbsd) error = %v, want an unsupported OS ABI error", err)
		}
	})

	t.Run("dynamic OpenBSD", func(t *testing.T) {
		bin := buildHello(t, "GOOS=openbsd", "GOARCH=amd64", "CGO_ENABLED=0")
		f, err := elf.Open(bin)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close() //nolint:errcheck // read-only
		if !slices.ContainsFunc(f.Progs, func(p *elf.Prog) bool { return p.Type == elf.PT_INTERP }) {
			t.Error("OpenBSD binary has no PT_INTERP; the detectTarget case above no longer covers it")
		}
	})

	t.Run("not ELF", func(t *testing.T) {
		bin := buildHello(t, "GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=0")
		if _, _, err := detectTarget(bin); err == nil || !strings.Contains(err.Error(), "GOOS=linux") {
			t.Errorf("detectTarget(Mach-O) error = %v, want a GOOS=linux hint", err)
		}
	})

	t.Run("missing", func(t *testing.T) {
		if _, _, err := detectTarget(filepath.Join(t.TempDir(), "nope")); err == nil {
			t.Error("detectTarget(missing file) = nil error")
		}
	})
}
