package cli

import (
	"debug/elf"
	"errors"
	"fmt"
	"slices"
)

// detectTarget returns the GOOS and GOARCH of the executable at path, read from
// its ELF header, so the guest OS and architecture follow the binary. It rejects
// files the guest could not run: anything that is not a Linux, FreeBSD, or
// OpenBSD ELF executable, and dynamically linked Linux and FreeBSD binaries,
// since those guests have no dynamic loader or libraries. OpenBSD binaries are
// always dynamic (system calls must go through libc), so they may link only the
// libraries a CGO_ENABLED=0 build uses, which the guest carries.
func detectTarget(path string) (goos, goarch string, err error) {
	f, err := elf.Open(path)
	if err != nil {
		if _, ok := errors.AsType[*elf.FormatError](err); ok {
			return "", "", fmt.Errorf("%s is not an ELF executable (build with GOOS=linux, freebsd, or openbsd)", path)
		}
		return "", "", err
	}
	//nolint:errcheck // read-only file; nothing to flush on close.
	defer f.Close()

	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return "", "", fmt.Errorf("%s is not an executable (ELF type %s)", path, f.Type)
	}
	goos, ok := elfGOOS(f.OSABI)
	if !ok {
		return "", "", fmt.Errorf("%s: unsupported ELF OS ABI %s (build with GOOS=linux, freebsd, or openbsd)", path, f.OSABI)
	}
	if goos == "openbsd" {
		libs, err := f.ImportedLibraries()
		if err != nil {
			return "", "", fmt.Errorf("%s: read needed libraries: %w", path, err)
		}
		if err := checkOpenBSDLibs(libs); err != nil {
			return "", "", fmt.Errorf("%s: %w", path, err)
		}
	} else {
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				return "", "", fmt.Errorf("%s is dynamically linked; %s guests have no dynamic loader (build with CGO_ENABLED=0)", path, goos)
			}
		}
	}
	goarch, ok = elfGOARCH(f.Machine, f.Class, f.Data)
	if !ok {
		return "", "", fmt.Errorf("%s: unsupported ELF machine %s (%s, %s)", path, f.Machine, f.Class, f.Data)
	}
	return goos, goarch, nil
}

// openbsdLibs are the libraries a CGO_ENABLED=0 OpenBSD build links.
var openbsdLibs = []string{"libc.so", "libpthread.so"}

// checkOpenBSDLibs rejects an OpenBSD binary's needed libraries when the guest
// does not carry one of them, which in practice means a cgo build.
func checkOpenBSDLibs(libs []string) error {
	for _, lib := range libs {
		if !slices.Contains(openbsdLibs, lib) {
			return fmt.Errorf("needs %s, which OpenBSD guests do not carry (cgo is not supported; build with CGO_ENABLED=0)", lib)
		}
	}
	return nil
}

// elfGOOS maps an ELF header's OS ABI to a GOOS. Go's linker marks FreeBSD and
// OpenBSD binaries with their OS ABI and leaves Linux binaries at ELFOSABI_NONE.
func elfGOOS(abi elf.OSABI) (string, bool) {
	switch abi {
	case elf.ELFOSABI_NONE, elf.ELFOSABI_LINUX:
		return "linux", true
	case elf.ELFOSABI_FREEBSD:
		return "freebsd", true
	case elf.ELFOSABI_OPENBSD:
		return "openbsd", true
	}
	return "", false
}

// elfGOARCH maps an ELF header's machine, word size, and byte order to a GOARCH.
func elfGOARCH(m elf.Machine, class elf.Class, data elf.Data) (string, bool) {
	is64 := class == elf.ELFCLASS64
	little := data == elf.ELFDATA2LSB
	switch {
	case m == elf.EM_X86_64 && is64:
		return "amd64", true
	case m == elf.EM_386:
		return "386", true
	case m == elf.EM_AARCH64:
		return "arm64", true
	case m == elf.EM_ARM && little:
		return "arm", true
	case m == elf.EM_RISCV && is64:
		return "riscv64", true
	case m == elf.EM_LOONGARCH && is64:
		return "loong64", true
	case m == elf.EM_PPC64 && little:
		return "ppc64le", true
	case m == elf.EM_PPC64:
		return "ppc64", true
	case m == elf.EM_S390 && is64:
		return "s390x", true
	}
	return "", false
}
