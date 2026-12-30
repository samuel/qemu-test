package builder

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	diskfs "github.com/diskfs/go-diskfs"
)

func TestBuildOpenBSDImage(t *testing.T) {
	dir := t.TempDir()
	loader := filepath.Join(dir, "BOOTX64.EFI")
	if err := os.WriteFile(loader, []byte("efiboot"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.img")
	err := BuildOpenBSDImage(out, OpenBSDImage{
		Files: []ImageFile{
			{Name: "bsd", Data: []byte("kernel"), Mode: 0o644},
			{Name: "etc/boot.conf", Data: []byte(BootConf("com0")), Mode: 0o644},
			{Name: "sbin/init", Data: []byte("init"), Mode: 0o755},
		},
		Dirs:    []string{"tmp"},
		Loader:  loader,
		EFIBoot: "BOOTX64.EFI",
		ModTime: time.Now(),
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, espName)); !os.IsNotExist(err) {
		t.Errorf("scratch ESP image left behind (stat: %v)", err)
	}
	img, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	sectors := uint32(len(img) / sectorSize)
	isoSectors := sectors - swapSectors
	le := binary.LittleEndian

	// MBR: the OpenBSD partition holding the label, and the EFI partition.
	mbr := img[:sectorSize]
	if mbr[510] != 0x55 || mbr[511] != 0xaa {
		t.Fatal("no MBR signature")
	}
	part := func(i int) (byte, uint32, uint32) {
		e := mbr[446+16*i:]
		return e[4], le.Uint32(e[8:]), le.Uint32(e[12:])
	}
	if typ, start, n := part(0); typ != 0xa6 || start != 2 || n != 62 {
		t.Errorf("MBR entry 0 = %#x %d+%d, want 0xa6 2+62", typ, start, n)
	}
	typ, espStart, espSectors := part(1)
	if typ != 0xef || espStart < isoSystemBlocks*isoBlock/sectorSize || espStart+espSectors > isoSectors {
		t.Errorf("MBR entry 1 = %#x %d+%d, want 0xef inside the image", typ, espStart, espSectors)
	}

	// Disklabel at the OpenBSD partition's second sector.
	l := img[labelSector*sectorSize:][:labelSize]
	if le.Uint32(l[0:]) != disklabelMagic || le.Uint32(l[132:]) != disklabelMagic {
		t.Fatal("bad disklabel magic")
	}
	var sum uint16
	for i := 0; i < len(l); i += 2 {
		sum ^= le.Uint16(l[i:])
	}
	if sum != 0 {
		t.Errorf("disklabel words XOR to %#x, want 0 (bad checksum)", sum)
	}
	if [8]byte(l[64:72]) == [8]byte{} {
		t.Error("disklabel DUID is zero")
	}
	if got := le.Uint32(l[60:]); got != sectors {
		t.Errorf("d_secperunit = %d, want %d", got, sectors)
	}
	if size, off, fstype := le.Uint32(l[148:]), le.Uint32(l[152:]), l[160]; size != isoSectors || off != 0 || fstype != fsISO9660 {
		t.Errorf("partition a = %d+%d type %d, want 0+%d ISO 9660", off, size, fstype, isoSectors)
	}
	if size, off, fstype := le.Uint32(l[164:]), le.Uint32(l[168:]), l[176]; size != swapSectors || off != isoSectors || fstype != fsSwap {
		t.Errorf("partition b = %d+%d type %d, want %d+%d swap", off, size, fstype, isoSectors, swapSectors)
	}

	// The ISO filesystem over the whole image, and the ESP inside it.
	fsys := openISO(t, out)
	if got := readImageFile(t, fsys, "/etc/boot.conf"); got != BootConf("com0") {
		t.Errorf("/etc/boot.conf = %q", got)
	}
	devs, err := fsys.ReadDir("dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != len(openbsdDevices) {
		t.Errorf("/dev has %d entries, want %d", len(devs), len(openbsdDevices))
	}
	d, err := diskfs.Open(out, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck // read-only
	// Partition 2 is the second MBR entry, the EFI system partition.
	esp, err := d.GetFilesystem(2)
	if err != nil {
		t.Fatal(err)
	}
	if got := readImageFile(t, esp, "/EFI/BOOT/BOOTX64.EFI"); got != "efiboot" {
		t.Errorf("ESP loader = %q", got)
	}
}

func TestBootConf(t *testing.T) {
	if got, want := BootConf("com0"), "stty com0 115200\nset tty com0\nboot\n"; got != want {
		t.Errorf("BootConf(com0) = %q, want %q", got, want)
	}
	if got := BootConf(""); got != "boot\n" {
		t.Errorf(`BootConf("") = %q, want "boot\n"`, got)
	}
}
