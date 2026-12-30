package builder

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
)

// ImageFile is a regular file to place in a disk image.
type ImageFile struct {
	Name string      // slash-separated path in the image
	Src  string      // host file holding the contents; read when Data is nil
	Data []byte      // the contents, when not read from Src
	Mode fs.FileMode // permission bits; ISO only, FAT has none
}

// size returns the file's length in bytes.
func (f ImageFile) size() (int64, error) {
	if f.Data != nil {
		return int64(len(f.Data)), nil
	}
	st, err := os.Stat(f.Src)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// copyTo writes the file's contents to w.
func (f ImageFile) copyTo(w io.Writer) error {
	if f.Data != nil {
		_, err := w.Write(f.Data)
		return err
	}
	src, err := os.Open(f.Src)
	if err != nil {
		return err
	}
	//nolint:errcheck // read-only file; nothing to flush on close.
	defer src.Close()
	_, err = io.Copy(w, src)
	return err
}

// imagePaths yields the image path of each file.
func imagePaths(files []ImageFile) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, f := range files {
			if !yield(f.Name) {
				return
			}
		}
	}
}

// totalSize sums the file sizes, each rounded up to a multiple of block.
func totalSize(files []ImageFile, block int64) (int64, error) {
	var total int64
	for _, f := range files {
		n, err := f.size()
		if err != nil {
			return 0, err
		}
		total += roundUp(n, block)
	}
	return total, nil
}

func roundUp(n, m int64) int64 {
	return (n + m - 1) / m * m
}

// isoBlock is the ISO 9660 logical block size. FreeBSD's md(4) truncates an
// image to whole sectors, so the image size stays a multiple of it.
const isoBlock = 2048

// maxISODepth is the deepest directory level ISO 9660 allows without Rock Ridge
// relocation records, which go-diskfs's own reader and libarchive reject.
const maxISODepth = 8

// BuildRootISO writes a Rock Ridge ISO 9660 image to out holding files, with
// their modes, and the empty directories dirs. workDir is scratch space for
// staging the tree.
func BuildRootISO(out string, files []ImageFile, dirs []string, workDir string) error {
	for _, p := range append(slices.Collect(imagePaths(files)), dirs...) {
		if depth := strings.Count(strings.Trim(path.Clean("/"+p), "/"), "/") + 1; depth > maxISODepth {
			return fmt.Errorf("ISO path %s is %d levels deep (max %d)", p, depth, maxISODepth)
		}
	}
	total, err := totalSize(files, isoBlock)
	if err != nil {
		return err
	}
	// Room for the system area, descriptors, path tables, and directory records.
	size := total + int64(len(files)+len(dirs)+64)*2*isoBlock + 1<<20

	stage, err := os.MkdirTemp(workDir, "iso-")
	if err != nil {
		return err
	}
	//nolint:errcheck // scratch dir; the image is what matters.
	defer os.RemoveAll(stage)
	if err := os.Remove(out); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	d, err := diskfs.Create(out, roundUp(size, isoBlock), isoBlock)
	if err != nil {
		return fmt.Errorf("create %s: %w", out, err)
	}
	d.LogicalBlocksize = isoBlock
	//nolint:errcheck // Finalize has written the image; this only releases the fd.
	defer d.Close()
	fsys, err := d.CreateFilesystem(disk.FilesystemSpec{FSType: filesystem.TypeISO9660, VolumeLabel: "ROOT", WorkDir: stage})
	if err != nil {
		return fmt.Errorf("create ISO filesystem: %w", err)
	}
	iso, ok := fsys.(*iso9660.FileSystem)
	if !ok {
		return fmt.Errorf("unexpected filesystem type %T", fsys)
	}

	// The workspace is a host directory tree that Finalize records, modes
	// included, so the files are written there directly.
	ws := iso.Workspace()
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(ws, filepath.FromSlash(dir)), 0o755); err != nil {
			return err
		}
	}
	for _, f := range files {
		p := filepath.Join(ws, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := writeHostFile(p, f); err != nil {
			return fmt.Errorf("stage %s: %w", f.Name, err)
		}
	}
	if err := iso.Finalize(iso9660.FinalizeOptions{RockRidge: true, VolumeIdentifier: "ROOT"}); err != nil {
		return fmt.Errorf("finalize ISO: %w", err)
	}
	return nil
}

// writeHostFile writes f to the host path p with f's mode.
func writeHostFile(p string, f ImageFile) error {
	w, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, f.Mode.Perm())
	if err != nil {
		return err
	}
	if err := f.copyTo(w); err != nil {
		_ = w.Close() //nolint:errcheck // the copy error is the one to report
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The umask may have cleared bits from the requested mode.
	return os.Chmod(p, f.Mode.Perm())
}

// minESPSize keeps the image above the FAT32 minimum cluster count.
const minESPSize = 64 << 20

// BuildESP writes an EFI system partition image to out: a FAT32 filesystem
// covering the whole image (no partition table) holding files.
func BuildESP(out string, files []ImageFile) error {
	total, err := totalSize(files, 4096)
	if err != nil {
		return err
	}
	// Headroom for the FATs and directories.
	size := max(roundUp(total+total/16+4<<20, 1<<20), minESPSize)

	if err := os.Remove(out); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	d, err := diskfs.Create(out, size, diskfs.SectorSizeDefault)
	if err != nil {
		return fmt.Errorf("create %s: %w", out, err)
	}
	//nolint:errcheck // every file is closed and checked below; this only releases the fd.
	defer d.Close()
	fsys, err := d.CreateFilesystem(disk.FilesystemSpec{FSType: filesystem.TypeFat32, VolumeLabel: "EFI"})
	if err != nil {
		return fmt.Errorf("create FAT32 filesystem: %w", err)
	}
	for _, f := range files {
		name := "/" + strings.TrimPrefix(f.Name, "/")
		if err := fsys.Mkdir(path.Dir(name)); err != nil {
			return fmt.Errorf("mkdir %s: %w", path.Dir(name), err)
		}
		w, err := fsys.OpenFile(name, os.O_CREATE|os.O_RDWR)
		if err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		if err := f.copyTo(w); err != nil {
			_ = w.Close() //nolint:errcheck // the copy error is the one to report
			return fmt.Errorf("write %s: %w", name, err)
		}
		if err := w.Close(); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

// LoaderRC returns a /boot/loader.rc command script for the FreeBSD loader. It
// selects the console, makes a panic reboot at once,
// points the kernel at the root image and /init, loads the kernel, modules,
// entropy file, and root image (paths on the boot disk), and boots.
func LoaderRC(console, kernel string, modules []string, entropy, rootImage string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "set console=%s\n", console)
	if console == "comconsole" {
		b.WriteString("set boot_serial=YES\n")
	}
	// Reboot at once on a panic, rather than waiting 15 s or entering the
	// debugger, so qemu (-no-reboot) exits with the console tail.
	b.WriteString("set kern.panic_reboot_wait_time=0\n")
	b.WriteString("set debug.debugger_on_panic=0\n")
	b.WriteString("set init_path=/init\n")
	b.WriteString("set vfs.root.mountfrom=cd9660:/dev/md0\n")
	fmt.Fprintf(&b, "load %s\n", kernel)
	for _, m := range modules {
		fmt.Fprintf(&b, "load %s\n", m)
	}
	// Seeds the random device at boot. On a CPU without a random number
	// instruction, the kernel would otherwise take about 5 s to gather entropy.
	fmt.Fprintf(&b, "load -t boot_entropy_cache %s\n", entropy)
	fmt.Fprintf(&b, "load -t md_image %s\n", rootImage)
	b.WriteString("boot\n")
	return b.String()
}
