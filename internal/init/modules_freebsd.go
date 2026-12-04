package main

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// modulesTag is the 9p tag of the bundle's modules directory.
	modulesTag = "modules"
	// modulesDir is on the kernel's default module path (kern.module_path), so
	// kldload finds modules and their dependencies there through linker.hints.
	modulesDir = "/boot/modules"
)

// loadModules loads the modules listed in test-modules.txt, one name per line,
// with kldload(2), which also loads their dependencies. The bundle's modules
// directory is mounted read-only at /boot/modules first. The file is optional.
func loadModules() error {
	names, err := readLines("test-modules.txt")
	if err != nil || len(names) == 0 {
		return err
	}
	if err := makeDir(modulesDir); err != nil {
		return err
	}
	if err := nmount(modulesTag, modulesDir, "p9fs", unix.MNT_RDONLY); err != nil {
		return fmt.Errorf("mount modules directory: %w", err)
	}
	for _, name := range names {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		fmt.Println("Loading module", name)
		if err := kldload(name); err != nil && !errors.Is(err, unix.EEXIST) {
			// EEXIST: already loaded, as a dependency or built in.
			return fmt.Errorf("load module %q: %w", name, err)
		}
	}
	return nil
}

// kldload loads a kernel module by name or path; x/sys does not wrap it.
func kldload(name string) error {
	p, err := unix.BytePtrFromString(name)
	if err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_KLDLOAD, uintptr(unsafe.Pointer(p)), 0, 0); errno != 0 {
		return errno
	}
	return nil
}

func settleDevices() {}
