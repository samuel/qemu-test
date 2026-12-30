package arch

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLookupArch(t *testing.T) {
	a, err := Lookup("linux", "amd64")
	if err != nil {
		t.Fatalf("Lookup(amd64) error: %v", err)
	}
	if a.GOARCH != "amd64" || a.QEMUBinary != "qemu-system-x86_64" {
		t.Fatalf("Lookup(amd64) = %+v, unexpected GOARCH/QEMUBinary", a)
	}

	for _, tt := range []struct{ goos, goarch, want string }{
		{"linux", "bogus", "amd64"},
		{"freebsd", "riscv64", "amd64, arm64"},
		{"freebsd", "386", "amd64, arm64"},
		{"openbsd", "riscv64", "amd64, arm64"},
		{"openbsd", "386", "amd64, arm64"},
		{"plan9", "amd64", "freebsd, linux, openbsd"},
	} {
		_, err := Lookup(tt.goos, tt.goarch)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Lookup(%s, %s) error = %v, want one listing %q", tt.goos, tt.goarch, err, tt.want)
		}
	}
}

// Every FreeBSD target needs a firmware image, an EFI boot file name, and a
// default bundle to boot with no flags.
func TestFreeBSDDefaults(t *testing.T) {
	for _, goarch := range Names("freebsd") {
		a, err := Lookup("freebsd", goarch)
		if err != nil {
			t.Fatal(err)
		}
		if a.Firmware == "" || a.EFIBoot == "" || a.BundleConfig == nil || a.Console == "" {
			t.Errorf("freebsd/%s is missing a default: %+v", goarch, a)
		}
	}
}

func TestBootArgsFreeBSD(t *testing.T) {
	tests := []struct {
		goarch string
		want   []string
	}{
		{"amd64", []string{
			"-drive", "if=pflash,format=raw,readonly=on,file=/fw/code.fd",
			"-drive", "if=virtio,format=raw,file=/tmp/esp.img",
			"-machine", "q35",
			"-serial", "stdio",
			"-display", "none",
			"-no-reboot",
			"-device", "virtio-rng-pci",
			"-qmp", "unix:/tmp/q,server=on,wait=off",
		}},
		{"arm64", []string{
			"-drive", "if=pflash,format=raw,readonly=on,file=/fw/code.fd",
			"-drive", "if=virtio,format=raw,file=/tmp/esp.img",
			"-machine", "virt",
			"-cpu", "max",
			"-serial", "stdio",
			"-display", "none",
			"-no-reboot",
			"-device", "virtio-rng-pci",
			"-qmp", "unix:/tmp/q,server=on,wait=off",
			"-boot", "menu=on,splash-time=0",
		}},
	}
	for _, tt := range tests {
		a, err := Lookup("freebsd", tt.goarch)
		if err != nil {
			t.Fatal(err)
		}
		got := a.BootArgs(BootConfig{FirmwarePath: "/fw/code.fd", DiskPath: "/tmp/esp.img", QMPSock: "/tmp/q"})
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("freebsd/%s BootArgs =\n%q\nwant\n%q", tt.goarch, got, tt.want)
		}
	}
}

// Every OpenBSD target needs a firmware image, an EFI boot file name, and a
// default bundle to boot with no flags.
func TestOpenBSDDefaults(t *testing.T) {
	for _, goarch := range Names("openbsd") {
		a, err := Lookup("openbsd", goarch)
		if err != nil {
			t.Fatal(err)
		}
		if a.Firmware == "" || a.EFIBoot == "" || a.BundleConfig == nil {
			t.Errorf("openbsd/%s is missing a default: %+v", goarch, a)
		}
	}
}

func TestBootArgsOpenBSD(t *testing.T) {
	tests := []struct {
		goarch string
		want   []string
	}{
		{"amd64", []string{
			"-drive", "if=pflash,format=raw,readonly=on,file=/fw/code.fd",
			"-drive", "if=virtio,format=raw,readonly=on,file=/tmp/root.img",
			"-machine", "q35",
			"-serial", "stdio",
			"-display", "none",
			"-no-reboot",
			"-device", "virtio-rng-pci",
			"-qmp", "unix:/tmp/q,server=on,wait=off",
		}},
		{"arm64", []string{
			"-drive", "if=pflash,format=raw,readonly=on,file=/fw/code.fd",
			"-drive", "if=virtio,format=raw,readonly=on,file=/tmp/root.img",
			"-machine", "virt",
			"-cpu", "max,sve=off,sme=off",
			"-serial", "stdio",
			"-display", "none",
			"-no-reboot",
			"-device", "virtio-rng-pci",
			"-qmp", "unix:/tmp/q,server=on,wait=off",
			"-boot", "menu=on,splash-time=0",
		}},
	}
	for _, tt := range tests {
		a, err := Lookup("openbsd", tt.goarch)
		if err != nil {
			t.Fatal(err)
		}
		got := a.BootArgs(BootConfig{FirmwarePath: "/fw/code.fd", DiskPath: "/tmp/root.img", QMPSock: "/tmp/q"})
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("openbsd/%s BootArgs =\n%q\nwant\n%q", tt.goarch, got, tt.want)
		}
	}
}

func TestBootArgsAmd64ByteIdentity(t *testing.T) {
	// amd64 emits no -machine/-cpu, plus the tool's standard -no-reboot,
	// virtio-rng device, and panic=-1.
	a, err := Lookup("linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	got := a.BootArgs(BootConfig{KernelPath: "/tmp/k", InitrdPath: "/tmp/initramfs.gz", QMPSock: "/tmp/qmp.sock"})
	want := []string{
		"-kernel", "/tmp/k",
		"-serial", "stdio",
		"-display", "none",
		"-no-reboot",
		"-device", "virtio-rng-pci",
		"-qmp", "unix:/tmp/qmp.sock,server=on,wait=off",
		"-append", "console=ttyS0 panic=-1",
		"-initrd", "/tmp/initramfs.gz",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("amd64 BootArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestBootArgsAccel(t *testing.T) {
	a, err := Lookup("linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	// KVM: -accel kvm appears and (no user -cpu) the tool selects -cpu host.
	got := a.BootArgs(BootConfig{KernelPath: "/tmp/k", InitrdPath: "/tmp/i", QMPSock: "/tmp/q", Accel: AccelKVM})
	want := []string{
		"-kernel", "/tmp/k",
		"-accel", "kvm",
		"-cpu", "host",
		"-serial", "stdio",
		"-display", "none",
		"-no-reboot",
		"-device", "virtio-rng-pci",
		"-qmp", "unix:/tmp/q,server=on,wait=off",
		"-append", "console=ttyS0 panic=-1",
		"-initrd", "/tmp/i",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kvm BootArgs =\n%q\nwant\n%q", got, want)
	}

	// A user-supplied -cpu suppresses the tool's -cpu host but keeps -accel.
	got = a.BootArgs(BootConfig{KernelPath: "/tmp/k", InitrdPath: "/tmp/i", QMPSock: "/tmp/q", Accel: AccelKVM, UserSetCPU: true})
	if slices.Contains(got, "-cpu") {
		t.Fatalf("kvm+UserSetCPU should not emit the tool's -cpu, got %q", got)
	}
	if !slices.Contains(got, "-accel") {
		t.Fatalf("kvm should still emit -accel, got %q", got)
	}
}

func TestBootArgsExtraCmdline(t *testing.T) {
	a, err := Lookup("linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	got := a.BootArgs(BootConfig{KernelPath: "/tmp/k", InitrdPath: "/tmp/i", QMPSock: "/tmp/q", ExtraCmdline: []string{"loglevel=7", "quiet"}})
	want := "console=ttyS0 panic=-1 loglevel=7 quiet"
	for i, v := range got {
		if v == "-append" && i+1 < len(got) {
			if got[i+1] != want {
				t.Fatalf("-append = %q, want %q", got[i+1], want)
			}
			return
		}
	}
	t.Fatalf("no -append in %q", got)
}

func TestBootArgsDataDriven(t *testing.T) {
	// A non-amd64 entry is pure data: machine/cpu/console and extra cmdline tokens
	// must surface in the right places.
	a := Arch{
		GOOS:       "linux",
		GOARCH:     "arm64",
		QEMUBinary: "qemu-system-aarch64",
		Machine:    "virt",
		CPU:        "max",
		Console:    "ttyAMA0",
		Cmdline:    []string{"earlycon"},
	}
	got := a.BootArgs(BootConfig{KernelPath: "/tmp/Image", InitrdPath: "/tmp/initramfs.gz", QMPSock: "/tmp/qmp.sock"})
	want := []string{
		"-kernel", "/tmp/Image",
		"-machine", "virt",
		"-cpu", "max",
		"-serial", "stdio",
		"-display", "none",
		"-no-reboot",
		"-device", "virtio-rng-pci",
		"-qmp", "unix:/tmp/qmp.sock,server=on,wait=off",
		"-append", "console=ttyAMA0 panic=-1 earlycon",
		"-initrd", "/tmp/initramfs.gz",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("arm64 BootArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestBootArgsDTB(t *testing.T) {
	a, err := Lookup("linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	// With a DTBPath set, -dtb is emitted right after -kernel.
	got := a.BootArgs(BootConfig{KernelPath: "/tmp/k", DTBPath: "/tmp/board.dtb", InitrdPath: "/tmp/i", QMPSock: "/tmp/q"})
	want := []string{
		"-kernel", "/tmp/k",
		"-dtb", "/tmp/board.dtb",
		"-serial", "stdio",
		"-display", "none",
		"-no-reboot",
		"-device", "virtio-rng-pci",
		"-qmp", "unix:/tmp/q,server=on,wait=off",
		"-append", "console=ttyS0 panic=-1",
		"-initrd", "/tmp/i",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dtb BootArgs =\n%q\nwant\n%q", got, want)
	}
	// With no DTBPath, no -dtb appears.
	if slices.Contains(a.BootArgs(BootConfig{KernelPath: "/tmp/k", InitrdPath: "/tmp/i", QMPSock: "/tmp/q"}), "-dtb") {
		t.Fatal("no DTBPath should emit no -dtb")
	}
}

func TestBootArgsBigEndian(t *testing.T) {
	// The big-endian entries are registered and emit their machine/cpu/console.
	tests := []struct {
		name        string
		wantMachine string
		wantConsole string
		wantRng     string // s390x uses the CCW rng variant; the PCI arches the default
	}{
		{"s390x", "s390-ccw-virtio", "ttysclp0", "virtio-rng-ccw"},
		{"ppc64", "pseries", "hvc0", "virtio-rng-pci"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := Lookup("linux", tt.name)
			if err != nil {
				t.Fatalf("Lookup(%s): %v", tt.name, err)
			}
			got := a.BootArgs(BootConfig{KernelPath: "/tmp/k", InitrdPath: "/tmp/i", QMPSock: "/tmp/q"})
			want := []string{
				"-kernel", "/tmp/k",
				"-machine", tt.wantMachine,
				"-cpu", "max",
				"-serial", "stdio",
				"-display", "none",
				"-no-reboot",
				"-device", tt.wantRng,
				"-qmp", "unix:/tmp/q,server=on,wait=off",
				"-append", "console=" + tt.wantConsole + " panic=-1",
				"-initrd", "/tmp/i",
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s BootArgs =\n%q\nwant\n%q", tt.name, got, want)
			}
		})
	}
}

// The copy-out disk follows the root image, so the guest sees it as sd1.
func TestBootArgsOpenBSDCopyOut(t *testing.T) {
	a, err := Lookup("openbsd", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	got := a.BootArgs(BootConfig{DiskPath: "/tmp/root.img", CopyOutPath: "/tmp/copyout.img"})
	want := []string{
		"-drive", "if=virtio,format=raw,readonly=on,file=/tmp/root.img",
		"-drive", "if=virtio,format=raw,file=/tmp/copyout.img",
	}
	if !reflect.DeepEqual(got[:4], want) {
		t.Fatalf("BootArgs starts %q, want %q", got[:4], want)
	}
}
