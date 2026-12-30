package bundler

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
	"samuelks.com/qemu-test/internal/cpio"
)

// modeTypeMask isolates the file-type bits (S_IFMT) of a cpio record's mode.
const modeTypeMask = 0o170000

// maxLinkLen bounds a cpio symlink's target, which is stored as its content.
const maxLinkLen = 4096

// arMagic is the global header of an ar archive, which a Debian .deb is.
const arMagic = "!<arch>\n"

// archiveEntry is one directory, regular file, or symlink read out of an input
// archive.
type archiveEntry struct {
	name string // normalized name (no leading "./" or "/")
	entry
}

// readArchive reads the directories, regular files, and symlinks from the
// archive at path, calling fn for each. The archive's root directory and other
// file types, including tar hard links, are skipped. The archive may be a newc cpio, a tar, or a Debian .deb, optionally
// gzip/xz/zstd-compressed; the format is detected by magic, not extension.
func readArchive(path string, fn func(archiveEntry) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only handle; close error is non-actionable

	return readArchiveStream(bufio.NewReader(f), fn)
}

// readArchiveStream reads an archive from r: a .deb is unwrapped to its data.tar
// member (recursively), any compression wrapper stripped, then cpio or tar read.
func readArchiveStream(r *bufio.Reader, fn func(archiveEntry) error) error {
	if m, _ := r.Peek(len(arMagic)); string(m) == arMagic {
		return readDeb(r, fn)
	}

	src, closer, err := decompress(r)
	if err != nil {
		return err
	}
	if closer != nil {
		defer closer.Close() //nolint:errcheck // read-only decompressor; close error is non-actionable
	}
	sb, ok := src.(*bufio.Reader)
	if !ok {
		sb = bufio.NewReader(src)
	}

	// newc cpio carries its magic at offset 0; anything else is read as tar, and
	// a non-archive surfaces as a read error from the tar reader.
	if m, _ := sb.Peek(6); string(m) == "070701" {
		return readCPIO(sb, fn)
	}
	return readTar(sb, fn)
}

// decompress wraps r in a gzip, xz, or zstd decompressor chosen by magic,
// returning it plus an optional Closer releasing its resources. An uncompressed
// stream is returned unchanged.
func decompress(r *bufio.Reader) (io.Reader, io.Closer, error) {
	switch m, _ := r.Peek(6); {
	case len(m) >= 2 && m[0] == 0x1f && m[1] == 0x8b:
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("gzip: %w", err)
		}
		return gz, gz, nil
	case len(m) >= 6 && m[0] == 0xfd && string(m[1:6]) == "7zXZ\x00":
		xr, err := xz.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("xz: %w", err)
		}
		return xr, nil, nil // ulikunitz/xz readers hold no resources to close
	case len(m) >= 4 && m[0] == 0x28 && m[1] == 0xb5 && m[2] == 0x2f && m[3] == 0xfd:
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("zstd: %w", err)
		}
		rc := zr.IOReadCloser() // Close releases the decoder's goroutines
		return rc, rc, nil
	default:
		return r, nil, nil
	}
}

// readDeb reads the data.tar member of a .deb (an ar archive), which holds the
// installed files; the metadata members are skipped.
func readDeb(r *bufio.Reader, fn func(archiveEntry) error) error {
	if _, err := r.Discard(len(arMagic)); err != nil {
		return fmt.Errorf("ar: %w", err)
	}
	for {
		name, size, err := readArHeader(r)
		if errors.Is(err, io.EOF) {
			return errors.New("deb: no data.tar member found")
		}
		if err != nil {
			return err
		}
		if strings.HasPrefix(name, "data.tar") {
			return readArchiveStream(bufio.NewReader(io.LimitReader(r, size)), fn)
		}
		// ar members are padded to an even byte boundary.
		skip := size + size%2
		if _, err := io.CopyN(io.Discard, r, skip); err != nil {
			return fmt.Errorf("ar: skip member %q: %w", name, err)
		}
	}
}

// readArHeader reads one 60-byte ar member header, returning the member's name
// and content size, or io.EOF when the archive has no more members.
func readArHeader(r io.Reader) (name string, size int64, err error) {
	var hdr [60]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return "", 0, err // io.EOF here means the last member was consumed
	}
	if hdr[58] != 0x60 || hdr[59] != 0x0a {
		return "", 0, errors.New("ar: bad member header")
	}
	name = strings.TrimSuffix(strings.TrimRight(string(hdr[0:16]), " "), "/")
	sizeStr := strings.TrimSpace(string(hdr[48:58]))
	size, err = strconv.ParseInt(sizeStr, 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("ar: bad member size %q: %w", sizeStr, err)
	}
	return name, size, nil
}

func readCPIO(r io.Reader, fn func(archiveEntry) error) error {
	cr := cpio.NewReader(r)
	for {
		rec, err := cr.ReadRecord()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cpio: %w", err)
		}
		e := archiveEntry{
			name:  cpio.Normalize(rec.Name),
			entry: entry{mode: rec.Mode & 0o7777, uid: int(rec.UID), gid: int(rec.GID)},
		}
		switch rec.Mode & modeTypeMask {
		case cpio.FileTypeDirectory:
			e.typ = tar.TypeDir
		case cpio.FileTypeRegular:
			e.typ = tar.TypeReg
			if e.content, err = io.ReadAll(rec.Reader); err != nil {
				return fmt.Errorf("cpio read %q: %w", rec.Name, err)
			}
		case cpio.FileTypeSymbolicLink:
			e.typ = tar.TypeSymlink
			if rec.FileSize > maxLinkLen {
				return fmt.Errorf("cpio: symlink %q has a %d-byte target", rec.Name, rec.FileSize)
			}
			target, err := io.ReadAll(rec.Reader)
			if err != nil {
				return fmt.Errorf("cpio read %q: %w", rec.Name, err)
			}
			e.link = string(target)
		default:
			continue
		}
		if e.name == "." {
			continue
		}
		if err := fn(e); err != nil {
			return err
		}
	}
}

func readTar(r io.Reader, fn func(archiveEntry) error) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("tar: %w", err)
		}
		e := archiveEntry{
			name:  cpio.Normalize(hdr.Name),
			entry: entry{typ: hdr.Typeflag, mode: uint32(hdr.Mode) & 0o7777, uid: hdr.Uid, gid: hdr.Gid},
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			if e.content, err = io.ReadAll(tr); err != nil {
				return fmt.Errorf("tar read %q: %w", hdr.Name, err)
			}
		case tar.TypeSymlink:
			e.link = hdr.Linkname
		default:
			continue
		}
		if e.name == "." {
			continue
		}
		if err := fn(e); err != nil {
			return err
		}
	}
}
