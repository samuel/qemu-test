package bundler

import (
	"archive/tar"
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"samuelks.com/qemu-test/internal/cpio"
	"samuelks.com/qemu-test/internal/decompress"
)

// modeTypeMask isolates the file-type bits (S_IFMT) of a cpio record's mode.
const modeTypeMask = 0o170000

// maxLinkLen bounds a cpio symlink's target, which is stored as its content.
const maxLinkLen = 4096

// arMagic is the global header of an ar archive, which a Debian .deb is.
const arMagic = "!<arch>\n"

// archiveEntry is one directory, regular file, symlink, or tar hard link read out
// of an input archive. A hard link has the type tar.TypeLink, which entry does not
// otherwise have, and the normalized name of its target in link.
type archiveEntry struct {
	name string // normalized name (no leading "./" or "/")
	entry
}

// readArchive reads the directories, regular files, and links from the archive at
// path, calling fn for each. The archive's root directory and other file types are
// skipped. The archive may be a newc cpio, a tar, or a Debian .deb, optionally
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

	src, closer, err := decompress.Reader(r)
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
		case tar.TypeLink:
			e.link = cpio.Normalize(hdr.Linkname)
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
