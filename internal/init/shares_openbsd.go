package main

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// OpenBSD has no 9p client, so the host copies the shares in and out. These
// constants must match internal/runner/sharecopy.go.
const (
	shareTarDir       = "/.shares"
	copyOutMagic      = "qemu-test copy-out\n"
	copyOutDone       = "qemu-test copy-out done"
	copyOutDoneOffset = 32 << 10
	copyOutDataOffset = 64 << 10
	sectorSize        = 512
)

// share is a test-shares.txt entry.
type share struct {
	tag, path string
	rw        bool
}

// shares are the shares set up by mountShares.
var shares []share

// stamp identifies a copied-in file's contents, to skip it on copy-out when
// unchanged.
type stamp struct {
	size    int64
	modTime time.Time
}

// copiedIn holds the stamp of every regular file copied in, by guest path.
var copiedIn = map[string]stamp{}

// mountShares creates each share's directory and extracts the host's copy of
// it, the image's /.shares/<tag>.tar, into it.
func mountShares() error {
	lines, err := readLines("test-shares.txt")
	if err != nil {
		return err
	}
	for _, line := range lines {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			return fmt.Errorf("malformed test-shares.txt line %q", line)
		}
		sh := share{tag: f[0], path: f[1], rw: f[2] == "rw"}
		if err := makeDir(sh.path); err != nil {
			warn("share %s: mkdir: %v", sh.path, err)
			continue
		}
		shares = append(shares, sh)
		if err := copyIn(filepath.Join(shareTarDir, sh.tag+".tar"), sh.path); err != nil {
			warn("share %s: copy in: %v", sh.path, err)
		}
	}
	return nil
}

// copyIn extracts the tar at src into dir.
func copyIn(src, dir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(hdr.Name) {
			return fmt.Errorf("unsafe entry %q", hdr.Name)
		}
		p := filepath.Join(dir, hdr.Name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, fs.FileMode(hdr.Mode).Perm()|0o700)
		case tar.TypeSymlink:
			err = os.Symlink(hdr.Linkname, p)
		case tar.TypeReg:
			err = writeFile(p, fs.FileMode(hdr.Mode).Perm(), tr)
			if err == nil {
				err = os.Chtimes(p, hdr.ModTime, hdr.ModTime)
			}
			if err == nil {
				copiedIn[p] = stamp{hdr.Size, hdr.ModTime}
			}
		}
		if err != nil {
			return err
		}
	}
}

func writeFile(p string, mode fs.FileMode, r io.Reader) error {
	out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	return errors.Join(err, out.Close())
}

// copyOutShares writes the directories and the new or changed regular files of
// the writable shares to the copy-out disk, as one tar with entries named
// <tag>/<path>, then the done record the host waits for. Deletions are not
// copied out.
func copyOutShares() {
	var rw []share
	for _, sh := range shares {
		if sh.rw {
			rw = append(rw, sh)
		}
	}
	if len(rw) == 0 {
		return
	}
	disk, err := findCopyOutDisk()
	if err != nil {
		warn("copy out shares: %v", err)
		return
	}
	defer disk.Close() //nolint:errcheck // raw device writes are synchronous
	bw := &blockWriter{f: disk, off: copyOutDataOffset}
	tw := tar.NewWriter(bw)
	for _, sh := range rw {
		if err := tarShare(tw, sh); err != nil {
			warn("copy out share %s: %v", sh.path, err)
			return
		}
	}
	if err := errors.Join(tw.Close(), bw.flush()); err != nil {
		warn("copy out shares: %v", err)
		return
	}
	done := make([]byte, sectorSize)
	copy(done, fmt.Sprintf("%s %d\n", copyOutDone, bw.n))
	if _, err := disk.WriteAt(done, copyOutDoneOffset); err != nil {
		warn("copy out shares: %v", err)
	}
}

// tarShare adds sh's tree to tw, skipping unchanged copied-in files and the
// trees of other shares nested in it, which are copied out on their own.
func tarShare(tw *tar.Writer, sh share) error {
	return filepath.WalkDir(sh.path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == sh.path {
			return err
		}
		if isSharePath(p) {
			return filepath.SkipDir
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if st, ok := copiedIn[p]; ok && st.size == info.Size() && st.modTime.Equal(info.ModTime()) {
			return nil
		}
		rel, err := filepath.Rel(sh.path, p)
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = sh.tag + "/" + filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck // read-only
		_, err = io.Copy(tw, f)
		return err
	})
}

func isSharePath(p string) bool {
	for _, sh := range shares {
		if sh.path == p {
			return true
		}
	}
	return false
}

// findCopyOutDisk opens the raw disk whose first sector starts with
// copyOutMagic. It is normally sd1, after the root image.
func findCopyOutDisk() (*os.File, error) {
	buf := make([]byte, sectorSize)
	for n := 1; n <= 4; n++ {
		f, err := os.OpenFile("/dev/rsd"+strconv.Itoa(n)+"c", os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if _, err := f.ReadAt(buf, 0); err == nil && strings.HasPrefix(string(buf), copyOutMagic) {
			return f, nil
		}
		_ = f.Close() //nolint:errcheck // not the copy-out disk
	}
	return nil, errors.New("no copy-out disk")
}

// blockWriter writes to a raw disk from off in whole sectors, as raw devices
// require, buffering a chunk at a time. n counts the bytes written to it.
type blockWriter struct {
	f   *os.File
	off int64
	buf []byte
	n   int64
}

const blockChunk = 64 << 10

func (w *blockWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	w.buf = append(w.buf, p...)
	for len(w.buf) >= blockChunk {
		if _, err := w.f.WriteAt(w.buf[:blockChunk], w.off); err != nil {
			return 0, err
		}
		w.off += blockChunk
		w.buf = w.buf[blockChunk:]
	}
	return len(p), nil
}

// flush writes the rest, zero-padded to a whole sector.
func (w *blockWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	pad := (sectorSize - len(w.buf)%sectorSize) % sectorSize
	w.buf = append(w.buf, make([]byte, pad)...)
	_, err := w.f.WriteAt(w.buf, w.off)
	w.buf = nil
	return err
}
