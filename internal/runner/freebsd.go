package runner

import (
	"debug/pe"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/boot"
	"samuelks.com/qemu-test/internal/builder"
)

// freebsdModules are loaded by the loader when the bundle carries them.
// virtio_random feeds the virtio-rng device BootArgs attaches to the kernel's
// entropy pool.
var freebsdModules = []string{"virtio_random.ko"}

// writeFreeBSDDisk builds the FreeBSD boot disk in dir and returns its path. The
// root ISO holds init, the binary as /tests, the config files, and the
// top-level directories of guestDirs (the init mounts a tmpfs on each to create
// the rest, since the root is read-only). The disk is an EFI system partition
// image carrying the loader as the removable-media boot file, its loader.rc,
// the kernel, the modules, and the root ISO.
func writeFreeBSDDisk(dir string, a arch.Arch, env boot.Env, initBin []byte, binary, mem string, config map[string]string, guestDirs []string) (string, error) {
	if err := checkLoaderArch(env.LoaderPath, a.GOARCH); err != nil {
		return "", err
	}
	files := []builder.ImageFile{
		{Name: "init", Data: initBin, Mode: 0o755},
		{Name: "tests", Src: binary, Mode: 0o755},
	}
	for _, name := range slices.Sorted(maps.Keys(config)) {
		files = append(files, builder.ImageFile{Name: name, Data: []byte(config[name]), Mode: 0o644})
	}
	rootISO := filepath.Join(dir, "root.iso")
	slog.Debug("Building root ISO")
	if err := builder.BuildRootISO(rootISO, files, rootDirs(guestDirs), dir); err != nil {
		return "", fmt.Errorf("build root image: %w", err)
	}
	if st, err := os.Stat(rootISO); err == nil {
		warnGuestMemory("the root image (the loader preloads it into guest memory)", st.Size(), mem)
	}

	const kernel = "/boot/kernel/kernel"
	esp := []builder.ImageFile{
		{Name: "EFI/BOOT/" + a.EFIBoot, Src: env.LoaderPath},
		{Name: kernel, Src: env.KernelPath},
		{Name: "boot/root.iso", Src: rootISO},
	}
	var mods []string
	for _, m := range freebsdModules {
		src := filepath.Join(env.ModulesPath, m)
		if _, err := os.Stat(src); env.ModulesPath == "" || err != nil {
			slog.Debug("module not in bundle (not loaded)", "module", m)
			continue
		}
		esp = append(esp, builder.ImageFile{Name: "boot/kernel/" + m, Src: src})
		mods = append(mods, "/boot/kernel/"+m)
	}
	rc := builder.LoaderRC(a.Console, kernel, mods, "/boot/root.iso")
	esp = append(esp, builder.ImageFile{Name: "boot/loader.rc", Data: []byte(rc)})

	espPath := filepath.Join(dir, "esp.img")
	slog.Debug("Building boot disk")
	if err := builder.BuildESP(espPath, esp); err != nil {
		return "", fmt.Errorf("build boot disk: %w", err)
	}
	return espPath, nil
}

// rootDirs returns the directories the root ISO carries: /dev for devfs, /tmp,
// HOME, and the top-level directory of each guest path.
func rootDirs(guestDirs []string) []string {
	dirs := []string{"dev", "root", "tmp"}
	for _, p := range guestDirs {
		top, _, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+p), "/"), "/")
		if top != "" && !slices.Contains(dirs, top) {
			dirs = append(dirs, top)
		}
	}
	return dirs
}

// efiMachines maps a GOARCH to the PE machine type of its EFI applications.
var efiMachines = map[string]uint16{
	"amd64": pe.IMAGE_FILE_MACHINE_AMD64,
	"arm64": pe.IMAGE_FILE_MACHINE_ARM64,
}

// checkLoaderArch rejects a loader built for another architecture, which the
// firmware would fail to start before falling through to network boot and
// leaving the run to time out.
func checkLoaderArch(loader, goarch string) error {
	f, err := pe.Open(loader)
	if err != nil {
		return fmt.Errorf("loader %s: %w", loader, err)
	}
	//nolint:errcheck // read-only file; nothing to flush on close.
	defer f.Close()
	if want, ok := efiMachines[goarch]; ok && f.Machine != want {
		return fmt.Errorf("loader %s is for PE machine %#x, not %s (%#x); is the bundle for another architecture?", loader, f.Machine, goarch, want)
	}
	return nil
}
