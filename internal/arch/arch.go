// Package arch holds the per-target (guest OS and architecture) registry that
// drives a guest boot.
package arch

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"samuelks.com/qemu-test/internal/bundler"
)

// qemu accelerators.
const (
	AccelKVM = "kvm" // Linux
	AccelHVF = "hvf" // macOS
	AccelTCG = "tcg" // emulation
)

// Arch is the per-target configuration needed to boot a guest.
// -kernel/-bundle override the defaults for any target.
type Arch struct {
	GOOS       string   // guest OS: "linux", "freebsd", or "openbsd"
	GOARCH     string   // GOARCH for cross-compiling init + the test binary
	QEMUBinary string   // qemu system emulator, e.g. "qemu-system-x86_64"
	Machine    string   // -machine value; "" omits it
	CPU        string   // -cpu value under TCG; "" omits it
	Console    string   // Linux: kernel console= device, e.g. "ttyS0"; BSD: loader console
	RNGDevice  string   // virtio-rng qemu device; "" defaults to "virtio-rng-pci"
	BlkDevice  string   // virtio-blk qemu device for a root disk; "" defaults to "virtio-blk-pci"
	KernelURL  string   // default bare-kernel URL, downloaded and cached
	Firmware   string   // firmware blob filename to locate; Linux passes it via -bios, the BSDs as pflash
	Cmdline    []string // extra kernel -append tokens, merged after console=
	ExtraArgs  []string // extra qemu argv, appended verbatim
	EFIBoot    string   // BSD: removable-media boot file name, e.g. "BOOTX64.EFI"

	// Boot bundle: an archive or directory carrying the kernel together with its
	// matching modules (and optional device tree). The in-bundle paths default to
	// the layout convention (see the boot package).
	BundleConfig      *bundler.Config // built locally into a bundle when set
	BundleURL         string          // default bundle URL (tgz/tar), fetched + cached + extracted
	BundleKernelPath  string          // kernel path within the bundle; "" = "vmlinuz"
	BundleModulesPath string          // modules-tree path; "" = "modules" else "lib/modules/<release>"
	BundleDTBPath     string          // device-tree path passed via -dtb; "" = none
}

// amd64BundleConfig is the default boot bundle for amd64, shared with 386, which
// runs its 32-bit userspace on this same 64-bit kernel.
var amd64BundleConfig = &bundler.Config{
	Sources: []bundler.Source{
		{
			Debian: &bundler.DebianRef{
				Mirror:    "https://deb.debian.org/debian",
				Suite:     "trixie",
				Component: "main",
				Arch:      "amd64",
				Via:       "linux-image-amd64",
				AbiDep:    "linux-image-{abi}-amd64",
				Package:   "linux-image-{abi}-amd64-unsigned",
			},
			Archive: true,
			Files: map[string]string{
				"boot/vmlinuz-*":         "vmlinuz",
				"usr/lib/modules/*/./**": "modules/",
			},
		},
	},
}

// linuxArches is the registry of Linux guests keyed by GOARCH. s390x and ppc64
// are the big-endian entries.
var linuxArches = map[string]Arch{
	"amd64": {
		GOOS:         "linux",
		GOARCH:       "amd64",
		QEMUBinary:   "qemu-system-x86_64",
		Console:      "ttyS0",
		BundleConfig: amd64BundleConfig,
	},
	// Trixie ships no i386 kernel, so 386 reuses the amd64 bundle and 64-bit
	// kernel: the 32-bit init/tests run under the kernel's IA32 emulation.
	"386": {
		GOOS:         "linux",
		GOARCH:       "386",
		QEMUBinary:   "qemu-system-x86_64",
		Console:      "ttyS0",
		BundleConfig: amd64BundleConfig,
	},
	"arm64": {
		GOOS:       "linux",
		GOARCH:     "arm64",
		QEMUBinary: "qemu-system-aarch64",
		Machine:    "virt",
		CPU:        "max",
		Console:    "ttyAMA0",
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "trixie",
						Component: "main",
						Arch:      "arm64",
						Via:       "linux-image-arm64",
						AbiDep:    "linux-image-{abi}-arm64",
						Package:   "linux-image-{abi}-arm64-unsigned",
					},
					Archive: true,
					Files: map[string]string{
						"boot/vmlinuz-*":         "vmlinuz",
						"usr/lib/modules/*/./**": "modules/",
					},
				},
			},
		},
	},
	"arm": {
		GOOS:       "linux",
		GOARCH:     "arm",
		QEMUBinary: "qemu-system-arm",
		Machine:    "virt,highmem=off", // restrict PCI to the 32-bit address space
		CPU:        "max",
		Console:    "ttyAMA0",
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "trixie",
						Component: "main",
						Arch:      "armhf",
						Via:       "linux-image-armmp",
						AbiDep:    "linux-image-{abi}-armmp",
						Package:   "linux-image-{abi}-armmp",
					},
					Archive: true,
					Files: map[string]string{
						"boot/vmlinuz-*":         "vmlinuz",
						"usr/lib/modules/*/./**": "modules/",
					},
				},
			},
		},
	},
	"riscv64": {
		GOOS:       "linux",
		GOARCH:     "riscv64",
		QEMUBinary: "qemu-system-riscv64",
		Machine:    "virt",
		CPU:        "max",
		Console:    "ttyS0", // ns16550a UART on the virt machine
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "trixie",
						Component: "main",
						Arch:      "riscv64",
						Via:       "linux-image-riscv64",
						AbiDep:    "linux-image-{abi}-riscv64",
						Package:   "linux-image-{abi}-riscv64",
					},
					Archive: true,
					Files: map[string]string{
						"boot/vmlinux-*":         "vmlinuz",
						"usr/lib/modules/*/./**": "modules/",
					},
				},
			},
		},
	},
	// An official Debian arch since forky, but not in trixie, so the bundle comes
	// from unstable: the kernel from linux-binary plus the matching module tree
	// from linux-modules (one shared via/abiDep keeps them version-matched).
	"loong64": {
		GOOS:       "linux",
		GOARCH:     "loong64",
		QEMUBinary: "qemu-system-loongarch64",
		Machine:    "virt",
		CPU:        "max",
		Console:    "ttyS0",                    // 16550 UART on the virt machine
		Firmware:   "edk2-loongarch64-code.fd", // supplies ACPI tables; without them the i8042 driver faults at boot
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "unstable",
						Component: "main",
						Arch:      "loong64",
						Via:       "linux-image-loong64",
						AbiDep:    "linux-image-{abi}-loong64",
						Package:   "linux-binary-{abi}-loong64",
					},
					Archive: true,
					Files:   map[string]string{"usr/lib/modules/*/vmlinuz": "vmlinuz"},
				},
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "unstable",
						Component: "main",
						Arch:      "loong64",
						Via:       "linux-image-loong64",
						AbiDep:    "linux-image-{abi}-loong64",
						Package:   "linux-modules-{abi}-loong64",
					},
					Archive: true,
					Files:   map[string]string{"usr/lib/modules/*/./**": "modules/"},
				},
			},
		},
	},
	// s390x (IBM Z) is big-endian. Its default virtio devices sit on the CCW bus,
	// but the s390-ccw-virtio machine also supports PCI via zPCI: qemu auto-wraps a
	// PCI device added with -qemu.device in a zPCI function, so USB (qemu-xhci) and
	// shares (virtio-9p-pci) both work. Do not add an explicit zpci device; it
	// collides with the auto-created one.
	"s390x": {
		GOOS:       "linux",
		GOARCH:     "s390x",
		QEMUBinary: "qemu-system-s390x",
		Machine:    "s390-ccw-virtio",
		CPU:        "max",            // all TCG-emulable facilities
		Console:    "ttysclp0",       // SCLP line console; qemu maps it to -serial stdio
		RNGDevice:  "virtio-rng-ccw", // CCW bus; avoids the zPCI auto-wrap a -pci device triggers
		BlkDevice:  "virtio-blk-ccw",
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "trixie",
						Component: "main",
						Arch:      "s390x",
						Via:       "linux-image-s390x",
						AbiDep:    "linux-image-{abi}-s390x",
						Package:   "linux-image-{abi}-s390x",
					},
					Archive: true,
					Files: map[string]string{
						"boot/vmlinuz-*":         "vmlinuz",
						"usr/lib/modules/*/./**": "modules/",
					},
				},
			},
		},
	},
	// Big-endian PowerPC is not a Debian release arch, so the bundle is built from
	// debian-ports .debs: the kernel from linux-binary plus the matching module
	// tree from linux-modules (one shared via/abiDep keeps them version-matched).
	"ppc64": {
		GOOS:       "linux",
		GOARCH:     "ppc64",
		QEMUBinary: "qemu-system-ppc64",
		Machine:    "pseries",
		CPU:        "max",  // a recent POWER cpu
		Console:    "hvc0", // spapr-vty hypervisor console; qemu maps it to -serial stdio
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian-ports",
						Suite:     "unstable",
						Component: "main",
						Arch:      "ppc64",
						Via:       "linux-image-powerpc64",
						AbiDep:    "linux-image-{abi}-powerpc64",
						Package:   "linux-binary-{abi}-powerpc64",
					},
					Archive: true,
					Files:   map[string]string{"usr/lib/modules/*/vmlinuz": "vmlinuz"},
				},
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian-ports",
						Suite:     "unstable",
						Component: "main",
						Arch:      "ppc64",
						Via:       "linux-image-powerpc64",
						AbiDep:    "linux-image-{abi}-powerpc64",
						Package:   "linux-modules-{abi}-powerpc64",
					},
					Archive: true,
					Files:   map[string]string{"usr/lib/modules/*/./**": "modules/"},
				},
			},
		},
	},
	// Little-endian POWER8+ on the same pseries machine as ppc64 (endianness is
	// decided by the kernel). Unlike big-endian ppc64 it is a Debian release arch,
	// so one trixie linux-image .deb supplies both kernel and modules.
	"ppc64le": {
		GOOS:       "linux",
		GOARCH:     "ppc64le",
		QEMUBinary: "qemu-system-ppc64", // same binary as ppc64; the kernel selects endianness
		Machine:    "pseries",
		CPU:        "max",  // a recent POWER cpu, which is little-endian-capable
		Console:    "hvc0", // spapr-vty hypervisor console; qemu maps it to -serial stdio
		BundleConfig: &bundler.Config{
			Sources: []bundler.Source{
				{
					Debian: &bundler.DebianRef{
						Mirror:    "https://deb.debian.org/debian",
						Suite:     "trixie",
						Component: "main",
						Arch:      "ppc64el",
						Via:       "linux-image-powerpc64le",
						AbiDep:    "linux-image-{abi}-powerpc64le",
						Package:   "linux-image-{abi}-powerpc64le",
					},
					Archive: true,
					Files: map[string]string{
						"boot/vmlinux-*":         "vmlinuz",
						"usr/lib/modules/*/./**": "modules/",
					},
				},
			},
		},
	},
}

// freebsdBundleConfig is the default FreeBSD boot bundle for a pkgbase
// architecture: loader_simp.efi from FreeBSD-bootloader, and the GENERIC kernel
// and its modules (with linker.hints, which kldload uses to find them and their
// dependencies) from FreeBSD-kernel-generic, both from the newest release.
func freebsdBundleConfig(pkgArch string) *bundler.Config {
	ref := func(pkg string) *bundler.FreeBSDPkgRef {
		return &bundler.FreeBSDPkgRef{Mirror: "https://pkg.freebsd.org", Arch: pkgArch, Package: pkg}
	}
	return &bundler.Config{
		Sources: []bundler.Source{
			{
				FreeBSD: ref("FreeBSD-bootloader"),
				Archive: true,
				Files:   map[string]string{"boot/loader_simp.efi": "loader.efi"},
			},
			{
				FreeBSD: ref("FreeBSD-kernel-generic"),
				Archive: true,
				Files: map[string]string{
					"boot/kernel/kernel":       "kernel",
					"boot/kernel/*.ko":         "modules/",
					"boot/kernel/linker.hints": "modules/linker.hints",
				},
			},
		},
	}
}

// noBootWait makes the arm64 edk2 firmware start the loader at once. It otherwise
// waits 5 s for a key press; the amd64 firmware does not.
var noBootWait = []string{"-boot", "menu=on,splash-time=0"}

// freebsdArches is the registry of FreeBSD guests keyed by GOARCH. edk2 runs the
// FreeBSD loader, which boots the kernel; Console is the loader's console.
var freebsdArches = map[string]Arch{
	"amd64": {
		GOOS:         "freebsd",
		GOARCH:       "amd64",
		QEMUBinary:   "qemu-system-x86_64",
		Machine:      "q35",
		Console:      "comconsole",
		Firmware:     "edk2-x86_64-code.fd",
		EFIBoot:      "BOOTX64.EFI",
		BundleConfig: freebsdBundleConfig("amd64"),
	},
	"arm64": {
		GOOS:         "freebsd",
		GOARCH:       "arm64",
		QEMUBinary:   "qemu-system-aarch64",
		Machine:      "virt",
		CPU:          "max",
		Console:      "efi",
		Firmware:     "edk2-aarch64-code.fd",
		EFIBoot:      "BOOTAA64.EFI",
		ExtraArgs:    noBootWait,
		BundleConfig: freebsdBundleConfig("aarch64"),
	},
}

// openbsdBundleConfig is the default OpenBSD boot bundle for a platform, from
// the newest release: the multiprocessor kernel, the EFI boot loader, and from
// the base set the dynamic loader, the libraries a CGO_ENABLED=0 binary links,
// and the static tools the init runs, under root/ at their image paths.
func openbsdBundleConfig(platform, efiBoot string) *bundler.Config {
	ref := func(file string) *bundler.OpenBSDSetRef {
		return &bundler.OpenBSDSetRef{Mirror: "https://cdn.openbsd.org/pub/OpenBSD", Arch: platform, File: file}
	}
	return &bundler.Config{
		Sources: []bundler.Source{
			{OpenBSD: ref("bsd.mp"), Dst: "bsd"},
			{OpenBSD: ref(efiBoot), Dst: "loader.efi"},
			{
				OpenBSD: ref("base{v}.tgz"),
				Archive: true,
				Files: map[string]string{
					"./usr/libexec/ld.so":       "root/",
					"./usr/lib/libc.so.*":       "root/",
					"./usr/lib/libpthread.so.*": "root/",
					"./sbin/mount_mfs":          "root/",
					"./sbin/ifconfig":           "root/",
					"./sbin/sysctl":             "root/",
				},
			},
		},
	}
}

// openbsdArches is the registry of OpenBSD guests keyed by GOARCH. edk2 runs
// OpenBSD's efiboot from the root image, which boots the kernel; Console is the
// loader's serial console, empty on arm64, where the loader takes it from ACPI
// SPCR.
var openbsdArches = map[string]Arch{
	"amd64": {
		GOOS:         "openbsd",
		GOARCH:       "amd64",
		QEMUBinary:   "qemu-system-x86_64",
		Machine:      "q35",
		Console:      "com0",
		Firmware:     "edk2-x86_64-code.fd",
		EFIBoot:      "BOOTX64.EFI",
		BundleConfig: openbsdBundleConfig("amd64", "BOOTX64.EFI"),
	},
	"arm64": {
		GOOS:         "openbsd",
		GOARCH:       "arm64",
		QEMUBinary:   "qemu-system-aarch64",
		Machine:      "virt",
		CPU:          "max,sve=off,sme=off", // the OpenBSD kernel faults on SVE and SME
		Firmware:     "edk2-aarch64-code.fd",
		EFIBoot:      "BOOTAA64.EFI",
		ExtraArgs:    noBootWait,
		BundleConfig: openbsdBundleConfig("arm64", "BOOTAA64.EFI"),
	},
}

// registry maps a guest OS to its architectures.
var registry = map[string]map[string]Arch{
	"linux":   linuxArches,
	"freebsd": freebsdArches,
	"openbsd": openbsdArches,
}

// Lookup returns the configuration for the guest goos/goarch, or an error
// listing the supported values.
func Lookup(goos, goarch string) (Arch, error) {
	arches, ok := registry[goos]
	if !ok {
		return Arch{}, fmt.Errorf("unsupported guest OS %q (supported: %s)",
			goos, strings.Join(OSes(), ", "))
	}
	a, ok := arches[goarch]
	if !ok {
		return Arch{}, fmt.Errorf("unsupported architecture %q for %s (supported: %s)",
			goarch, goos, strings.Join(Names(goos), ", "))
	}
	return a, nil
}

// OSes returns the supported guest OS names, sorted.
func OSes() []string {
	return slices.Sorted(maps.Keys(registry))
}

// Names returns the supported architecture names for the guest OS, sorted.
func Names(goos string) []string {
	return slices.Sorted(maps.Keys(registry[goos]))
}

// String returns the target as goos/goarch.
func (a Arch) String() string {
	return a.GOOS + "/" + a.GOARCH
}

// BootConfig carries the per-run inputs BootArgs needs beyond the static arch
// data: resolved paths plus the accel and kernel-cmdline choices.
type BootConfig struct {
	KernelPath   string // Linux kernel
	DTBPath      string // device tree to pass via -dtb; "" omits it
	FirmwarePath string // firmware blob (-bios on Linux, pflash on the BSDs); "" omits it
	InitrdPath   string // Linux initramfs
	DiskPath     string // FreeBSD boot disk (EFI system partition image) or OpenBSD root image
	CopyOutPath  string // OpenBSD disk the guest writes the writable shares to; "" omits it
	QMPSock      string
	Accel        string   // accelerator; KVM and HVF use -cpu host. "" means TCG, qemu's default
	UserSetCPU   bool     // user passed -cpu via -qemu.arg; suppress the tool's -cpu
	ExtraCmdline []string // extra kernel -append tokens, merged after console=
}

// BootArgs returns the target-derived qemu arguments for a run, excluding the
// binary itself. They are appended after the user's qemu args so the tool's
// -append wins, matching qemu's last-wins rule for the kernel command line.
//
// A Linux guest boots its kernel and initramfs directly. A BSD guest boots
// edk2 from pflash, which runs the loader from the boot disk. OpenBSD's disk is
// its root image, writable for the swap partition.
func (a Arch) BootArgs(c BootConfig) []string {
	var args []string
	if a.GOOS == "linux" {
		args = append(args, "-kernel", c.KernelPath)
		if c.DTBPath != "" {
			args = append(args, "-dtb", c.DTBPath)
		}
		if c.FirmwarePath != "" {
			args = append(args, "-bios", c.FirmwarePath)
		}
	} else {
		if c.FirmwarePath != "" {
			args = append(args, "-drive", "if=pflash,format=raw,readonly=on,file="+c.FirmwarePath)
		}
		args = append(args, "-drive", "if=virtio,format=raw,file="+c.DiskPath)
		if c.CopyOutPath != "" {
			args = append(args, "-drive", "if=virtio,format=raw,file="+c.CopyOutPath)
		}
	}
	if a.Machine != "" {
		args = append(args, "-machine", a.Machine)
	}
	hypervisor := c.Accel == AccelKVM || c.Accel == AccelHVF
	if hypervisor {
		args = append(args, "-accel", c.Accel)
	}
	switch {
	case c.UserSetCPU:
		// A user-supplied -cpu precedes these args and takes precedence.
	case hypervisor:
		args = append(args, "-cpu", "host")
	case a.CPU != "":
		args = append(args, "-cpu", a.CPU)
	}
	rngDevice := a.RNGDevice
	if rngDevice == "" {
		rngDevice = "virtio-rng-pci"
	}
	args = append(args,
		"-serial", "stdio",
		"-display", "none",
		// Exit rather than reset on a guest-initiated reboot, so a kernel panic
		// (panic=-1 on Linux) exits qemu at once with the console tail.
		"-no-reboot",
		// Seed the guest CRNG: crypto/rand's blocking getrandom would otherwise
		// stall early in boot.
		"-device", rngDevice)
	if c.QMPSock != "" {
		args = append(args, "-qmp", "unix:"+c.QMPSock+",server=on,wait=off")
	}
	args = append(args, a.ExtraArgs...)
	if a.GOOS != "linux" {
		return args
	}
	// panic=-1 goes before the user's -append tokens so -append can override it.
	cmdline := append([]string{"console=" + a.Console, "panic=-1"}, a.Cmdline...)
	cmdline = append(cmdline, c.ExtraCmdline...)
	args = append(args, "-append", strings.Join(cmdline, " "), "-initrd", c.InitrdPath)
	return args
}
