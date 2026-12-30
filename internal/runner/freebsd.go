package runner

import (
	"crypto/rand"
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

// loaderModules are preloaded by the loader when the bundle carries them.
// virtio_random feeds the virtio-rng device BootArgs attaches to the kernel's
// entropy pool; p9fs and virtio_p9fs mount the shares and the modules directory.
var loaderModules = []string{"virtio_random", "p9fs", "virtio_p9fs"}

const (
	// modulesTag is the 9p tag of the bundle's modules directory, which the guest
	// mounts at modulesGuestDir to kldload the -module requests.
	modulesTag      = "modules"
	modulesGuestDir = "/boot/modules"
)

// writeFreeBSDDisk builds the FreeBSD boot disk in dir and returns its path,
// plus the qemu args sharing the bundle's modules directory when -module asked
// for modules. The root ISO holds init, the binary as /tests, the config files,
// and the top-level directories of the share paths and the cwd (the init mounts
// a tmpfs on each to create the rest, since the root is read-only). The disk is
// an EFI system partition image carrying the loader as the removable-media boot
// file, its loader.rc, the kernel, the preloaded modules, and the root ISO.
func writeFreeBSDDisk(dir string, a arch.Arch, env boot.Env, initBin []byte, o Options, shares []Share, config map[string]string) (string, []string, error) {
	if err := checkLoaderArch(env.LoaderPath, a.GOARCH); err != nil {
		return "", nil, err
	}
	guestDirs := make([]string, 0, len(shares)+2)
	for _, sh := range shares {
		guestDirs = append(guestDirs, sh.GuestPath)
	}
	if o.WorkDir != "" {
		guestDirs = append(guestDirs, o.WorkDir)
	}

	// -module requests are kldloaded in the guest from the bundle's modules
	// directory, shared read-only; the kernel resolves their dependencies.
	var modArgs []string
	config["test-modules.txt"] = ""
	if len(o.Modules) != 0 {
		if env.ModulesPath == "" {
			slog.Warn("cannot tell whether the kernel has the requested modules: the bundle has no modules directory", "modules", o.Modules)
		} else {
			config["test-modules.txt"] = strings.Join(o.Modules, "\n")
			modArgs = fsdevArgs(modulesTag, env.ModulesPath, true)
			guestDirs = append(guestDirs, modulesGuestDir)
		}
	}

	files := []builder.ImageFile{
		{Name: "init", Data: initBin, Mode: 0o755},
		{Name: "tests", Src: o.Binary, Mode: 0o755},
	}
	for _, name := range slices.Sorted(maps.Keys(config)) {
		files = append(files, builder.ImageFile{Name: name, Data: []byte(config[name]), Mode: 0o644})
	}
	rootISO := filepath.Join(dir, "root.iso")
	slog.Debug("Building root ISO")
	if err := builder.BuildRootISO(rootISO, files, rootDirs(guestDirs), dir); err != nil {
		return "", nil, fmt.Errorf("build root image: %w", err)
	}
	if st, err := os.Stat(rootISO); err == nil {
		warnGuestMemory("the root image (the loader preloads it into guest memory)", st.Size(), o.Mem)
	}

	const kernel = "/boot/kernel/kernel"
	esp := []builder.ImageFile{
		{Name: "EFI/BOOT/" + a.EFIBoot, Src: env.LoaderPath},
		{Name: kernel, Src: env.KernelPath},
		{Name: "boot/root.iso", Src: rootISO},
	}
	var mods []string
	for _, m := range loaderModules {
		src := filepath.Join(env.ModulesPath, m+".ko")
		if _, err := os.Stat(src); env.ModulesPath == "" || err != nil {
			slog.Debug("module not in bundle (not loaded)", "module", m)
			continue
		}
		esp = append(esp, builder.ImageFile{Name: "boot/kernel/" + m + ".ko", Src: src})
		mods = append(mods, "/boot/kernel/"+m+".ko")
	}
	entropy := make([]byte, 4096)
	_, _ = rand.Read(entropy) //nolint:errcheck // never fails
	rc := builder.LoaderRC(a.Console, kernel, mods, "/boot/entropy", "/boot/root.iso")
	esp = append(esp,
		builder.ImageFile{Name: "boot/entropy", Data: entropy},
		builder.ImageFile{Name: "boot/loader.rc", Data: []byte(rc)})

	espPath := filepath.Join(dir, "esp.img")
	slog.Debug("Building boot disk")
	if err := builder.BuildESP(espPath, esp); err != nil {
		return "", nil, fmt.Errorf("build boot disk: %w", err)
	}
	return espPath, modArgs, nil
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
