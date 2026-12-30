package builder

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// openbsdDevices are the device nodes the root image carries, since OpenBSD has
// no devfs. The Go runtime opens /dev/null before main when the kernel starts
// init without fds 0-2. Numbers are from MAKEDEV, the same on amd64 and arm64.
var openbsdDevices = slices.Concat([]DeviceNode{
	{Name: "dev/console", Major: 0, Minor: 0, Mode: 0o600},
	{Name: "dev/tty", Major: 1, Minor: 0, Mode: 0o666},
	{Name: "dev/null", Major: 2, Minor: 2, Mode: 0o666},
	{Name: "dev/zero", Major: 2, Minor: 12, Mode: 0o666},
	{Name: "dev/random", Major: 45, Minor: 0, Mode: 0o644},
	{Name: "dev/urandom", Major: 45, Minor: 0, Mode: 0o644},
	// Raw partition c of sd1-sd4, where the init looks for the copy-out disk.
	{Name: "dev/rsd1c", Major: 13, Minor: 1*16 + 2, Mode: 0o640},
	{Name: "dev/rsd2c", Major: 13, Minor: 2*16 + 2, Mode: 0o640},
	{Name: "dev/rsd3c", Major: 13, Minor: 3*16 + 2, Mode: 0o640},
	{Name: "dev/rsd4c", Major: 13, Minor: 4*16 + 2, Mode: 0o640},
	// The pty multiplexer. PTMGET opens the pty pair it hands out by name, so
	// the ttyp/ptyp nodes below are the ptys a test can get.
	{Name: "dev/ptm", Major: 81, Minor: 0, Mode: 0o666},
}, ttyNodes())

// ttyNodes returns 16 ptys (ttyp0-ttypf and their ptyp masters), the com
// ports tty00-tty07 with their cua00-cua07 dial-out nodes, and the USB serial
// ports ttyU0-ttyU3 with cuaU0-cuaU3. A dial-out node's minor is the port's
// plus 128. On amd64, units 0-3 are the standard COM ports, so the ports of
// an ACPI-described UART or a PCI card (puc) start at com4.
func ttyNodes() []DeviceNode {
	var nodes []DeviceNode
	for n := range uint32(16) {
		nodes = append(nodes,
			DeviceNode{Name: fmt.Sprintf("dev/ttyp%x", n), Major: 5, Minor: n, Mode: 0o666},
			DeviceNode{Name: fmt.Sprintf("dev/ptyp%x", n), Major: 6, Minor: n, Mode: 0o666})
	}
	for n := range uint32(8) {
		nodes = append(nodes,
			DeviceNode{Name: fmt.Sprintf("dev/tty%02x", n), Major: 8, Minor: n, Mode: 0o660},
			DeviceNode{Name: fmt.Sprintf("dev/cua%02x", n), Major: 8, Minor: n + 128, Mode: 0o660})
	}
	for n := range uint32(4) {
		nodes = append(nodes,
			DeviceNode{Name: fmt.Sprintf("dev/ttyU%d", n), Major: 66, Minor: n, Mode: 0o660},
			DeviceNode{Name: fmt.Sprintf("dev/cuaU%d", n), Major: 66, Minor: n + 128, Mode: 0o660})
	}
	return nodes
}

// OpenBSDImage is the content of an OpenBSD root image.
type OpenBSDImage struct {
	Files   []ImageFile // the root tree, including /bsd and /etc/boot.conf
	Dirs    []string    // directories to create even when empty
	Loader  string      // host path of the EFI boot loader
	EFIBoot string      // the loader's name under EFI/BOOT (BOOTX64.EFI)
	ModTime time.Time   // timestamp of the ISO volume and its entries
}

// espName is the EFI system partition image's path in the root image.
const espName = "efiboot.img"

// BuildOpenBSDImage writes an OpenBSD root image to out: a Rock Ridge ISO 9660
// filesystem holding img's files, the device nodes, and an EFI system partition
// image carrying the loader, with an MBR and an OpenBSD disklabel in its
// system area. The firmware boots the loader from the MBR's EFI partition; the
// loader and kernel find the root through the disklabel, whose partition a is
// the ISO 9660 filesystem and whose random DUID lets the kernel identify its
// root disk. After the filesystem comes a sparse swap partition, b, which the
// kernel turns on at boot, so the disk must be attached writable. workDir is scratch space.
func BuildOpenBSDImage(out string, img OpenBSDImage, workDir string) error {
	esp := filepath.Join(workDir, espName)
	if err := BuildESP(esp, []ImageFile{{Name: "EFI/BOOT/" + img.EFIBoot, Src: img.Loader}}); err != nil {
		return fmt.Errorf("build EFI system partition: %w", err)
	}
	st, err := os.Stat(esp)
	if err != nil {
		return err
	}
	files := slices.Concat(img.Files, []ImageFile{{Name: espName, Src: esp, Mode: 0o444}})
	extents, err := WriteISO(out, ISOImage{
		Files:   files,
		Dirs:    slices.Concat(img.Dirs, []string{"dev"}),
		Devices: openbsdDevices,
		ModTime: img.ModTime,
	})
	if err != nil {
		return err
	}
	if err := os.Remove(esp); err != nil {
		return err
	}

	f, err := os.OpenFile(out, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		_ = f.Close() //nolint:errcheck // the seek error is the one to report
		return err
	}
	var duid [8]byte
	for duid == [8]byte{} {
		_, _ = rand.Read(duid[:]) //nolint:errcheck // never fails
	}
	isoSectors := uint32(size / sectorSize)
	if err := f.Truncate(size + swapSectors*sectorSize); err != nil {
		_ = f.Close() //nolint:errcheck // the truncate error is the one to report
		return err
	}
	espStart := extents[espName] * (isoBlock / sectorSize)
	sysArea := make([]byte, labelSector*sectorSize+labelSize)
	copy(sysArea, openbsdMBR(espStart, uint32(st.Size()/sectorSize)))
	copy(sysArea[labelSector*sectorSize:], openbsdLabel(isoSectors, duid))
	if _, err := f.WriteAt(sysArea, 0); err != nil {
		_ = f.Close() //nolint:errcheck // the write error is the one to report
		return err
	}
	return f.Close()
}

const (
	sectorSize = 512
	// openbsdPartStart and openbsdPartEnd bound the MBR's OpenBSD partition,
	// which holds only the disklabel at its second sector; the ISO volume
	// descriptors start at sector 64.
	openbsdPartStart = 2
	openbsdPartEnd   = 64
	labelSector      = openbsdPartStart + 1
	labelPartitions  = 16
	labelSize        = 148 + 16*labelPartitions
	disklabelMagic   = 0x82564557
	fsSwap           = 1  // FS_SWAP
	fsISO9660        = 12 // FS_ISO9660
)

// swapSectors is the size of the swap partition, 64 MiB. It is there because
// OpenBSD treats having no swap as swap being full: a page fault that fails for
// a moment then kills the process (SIGKILL) instead of being tried again, which
// happened to about one in five programs' first child process on arm64.
const swapSectors = 64 << 20 / sectorSize

// openbsdMBR returns a master boot record with an OpenBSD partition (type 0xa6)
// holding the disklabel and an EFI system partition (type 0xef) over the ESP
// image's sectors.
func openbsdMBR(espStart, espSectors uint32) []byte {
	mbr := make([]byte, sectorSize)
	entry := func(i int, typ byte, start, n uint32) {
		e := mbr[446+16*i:]
		e[4] = typ
		binary.LittleEndian.PutUint32(e[8:], start)
		binary.LittleEndian.PutUint32(e[12:], n)
	}
	entry(0, 0xa6, openbsdPartStart, openbsdPartEnd-openbsdPartStart)
	entry(1, 0xef, espStart, espSectors)
	mbr[510], mbr[511] = 0x55, 0xaa
	return mbr
}

// openbsdLabel returns an OpenBSD disklabel (struct disklabel, little-endian)
// for a disk with an ISO 9660 filesystem of isoSectors (partition a) followed by
// swap (b). Partition c is the raw disk.
func openbsdLabel(isoSectors uint32, duid [8]byte) []byte {
	sectors := isoSectors + swapSectors
	l := make([]byte, labelSize)
	le := binary.LittleEndian
	le.PutUint32(l[0:], disklabelMagic)
	le.PutUint16(l[4:], 4) // d_type: DTYPE_SCSI
	copy(l[8:24], "SCSI disk")
	copy(l[24:40], "qemu-test")
	le.PutUint32(l[40:], sectorSize)
	le.PutUint32(l[44:], 63)  // d_nsectors
	le.PutUint32(l[48:], 255) // d_ntracks
	le.PutUint32(l[52:], sectors/(63*255)+1)
	le.PutUint32(l[56:], 63*255) // d_secpercyl
	le.PutUint32(l[60:], sectors)
	copy(l[64:72], duid[:])
	le.PutUint32(l[84:], sectors) // d_bend: the usable area ends at the disk's end
	le.PutUint16(l[114:], 1)      // d_version
	le.PutUint32(l[132:], disklabelMagic)
	le.PutUint16(l[138:], labelPartitions)
	part := func(i int, start, size uint32, fstype byte) {
		p := l[148+16*i:]
		le.PutUint32(p[0:], size)
		le.PutUint32(p[4:], start)
		p[12] = fstype
	}
	part(0, 0, isoSectors, fsISO9660)
	part(1, isoSectors, swapSectors, fsSwap)
	part(2, 0, sectors, 0)
	le.PutUint16(l[136:], labelChecksum(l))
	return l
}

// labelChecksum returns the XOR of the label's 16-bit words, computed with
// d_checksum zero, as dkcksum does.
func labelChecksum(l []byte) uint16 {
	var sum uint16
	for i := 0; i+1 < len(l); i += 2 {
		if i == 136 {
			continue
		}
		sum ^= binary.LittleEndian.Uint16(l[i:])
	}
	return sum
}

// BootConf returns /etc/boot.conf for OpenBSD's boot loader. A serial console
// such as com0 is selected at 115200 baud; an empty console leaves the
// loader's own choice (arm64 takes it from ACPI SPCR). The final boot command
// skips the loader's 5 s prompt.
func BootConf(console string) string {
	if console == "" {
		return "boot\n"
	}
	return fmt.Sprintf("stty %s 115200\nset tty %s\nboot\n", console, console)
}
