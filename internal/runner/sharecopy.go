package runner

import (
	"archive/tar"
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// A guest without 9p (OpenBSD) gets its shares as copies. Each share's
// contents go into the root image as a tar (shareTarDir/<tag>.tar), which the
// init extracts at the share's guest path. After the binary exits, the init
// writes what changed in the writable shares to the copy-out disk, a sparse
// raw virtio disk the host creates and then reads after qemu exits:
//
//	[0, 512)              copyOutMagic, written by the host
//	[copyOutDoneOffset)   "<copyOutDone> <n>\n", written by the guest last
//	[copyOutDataOffset)   n bytes of tar, entries named <tag>/<path>
//
// The init finds the disk by its magic, and the host extracts only after the
// done record, so a run that dies while copying out changes nothing. These
// constants must match internal/init/shares_openbsd.go.
const (
	shareTarDir       = ".shares"
	copyOutMagic      = "qemu-test copy-out\n"
	copyOutDone       = "qemu-test copy-out done"
	copyOutDoneOffset = 32 << 10
	copyOutDataOffset = 64 << 10
	copyOutDiskSize   = 8 << 30
)

// packShare writes the tree at hostDir to out as a tar of its directories,
// regular files, and symlinks, named relative to hostDir, and returns its size.
// Other file types are skipped.
func packShare(hostDir, out string) (int64, error) {
	f, err := os.Create(out)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriter(f)
	tw := tar.NewWriter(bw)
	walkErr := filepath.WalkDir(hostDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(hostDir, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var link string
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		case !d.IsDir() && !d.Type().IsRegular():
			slog.Debug("not copying special file into the guest", "path", p)
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		hdr.Uname, hdr.Gname, hdr.Uid, hdr.Gid = "", "", 0, 0
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, src)
		_ = src.Close() //nolint:errcheck // read-only
		return copyErr
	})
	err = errors.Join(walkErr, tw.Close(), bw.Flush())
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, fmt.Errorf("pack share %s: %w", hostDir, err)
	}
	st, err := os.Stat(out)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// createCopyOutDisk creates the sparse copy-out disk at p.
func createCopyOutDisk(p string) error {
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	_, err = f.WriteAt([]byte(copyOutMagic), 0)
	err = errors.Join(err, f.Truncate(copyOutDiskSize))
	return errors.Join(err, f.Close())
}

// copyOutShares extracts the copy-out disk at diskPath into the writable
// shares' host directories. Entries are confined to their share's directory
// through os.Root, so neither ".." nor a symlink on the host can take a write
// outside it. It reports whether the guest finished copying out.
func copyOutShares(diskPath string, shares []Share) (bool, error) {
	f, err := os.Open(diskPath)
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck // read-only
	n, ok, err := readCopyOutDone(f)
	if err != nil || !ok {
		return false, err
	}

	dirs := map[string]string{}
	for i, sh := range shares {
		if !sh.ReadOnly {
			dirs[shareTag(i)] = sh.HostPath
		}
	}
	roots := map[string]*os.Root{}
	defer func() {
		for _, r := range roots {
			_ = r.Close() //nolint:errcheck // directory handle
		}
	}()
	tr := tar.NewReader(io.NewSectionReader(f, copyOutDataOffset, n))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return true, fmt.Errorf("copy-out disk: %w", err)
		}
		tag, rel, _ := strings.Cut(hdr.Name, "/")
		dir, ok := dirs[tag]
		if !ok {
			return true, fmt.Errorf("copy-out entry %q is not in a writable share", hdr.Name)
		}
		if rel == "" {
			continue
		}
		if !filepath.IsLocal(rel) {
			return true, fmt.Errorf("unsafe copy-out entry %q", hdr.Name)
		}
		root := roots[tag]
		if root == nil {
			if root, err = os.OpenRoot(dir); err != nil {
				return true, err
			}
			roots[tag] = root
		}
		if err := extractEntry(root, rel, hdr, tr); err != nil {
			return true, fmt.Errorf("copy out %s: %w", filepath.Join(dir, rel), err)
		}
	}
}

// readCopyOutDone returns the tar length from the guest's done record, and
// false when the guest never wrote one.
func readCopyOutDone(f *os.File) (int64, bool, error) {
	buf := make([]byte, 512)
	if _, err := f.ReadAt(buf, copyOutDoneOffset); err != nil {
		return 0, false, err
	}
	line, _, _ := strings.Cut(string(buf), "\n")
	num, ok := strings.CutPrefix(line, copyOutDone+" ")
	if !ok {
		return 0, false, nil
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n < 0 || n > copyOutDiskSize-copyOutDataOffset {
		return 0, false, fmt.Errorf("bad copy-out done record %q", line)
	}
	return n, true, nil
}

// extractEntry writes one copied-out directory or regular file under root.
func extractEntry(root *os.Root, rel string, hdr *tar.Header, r io.Reader) error {
	switch hdr.Typeflag {
	case tar.TypeDir:
		return root.MkdirAll(rel, 0o755)
	case tar.TypeReg:
		if dir := path.Dir(rel); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		out, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fs.FileMode(hdr.Mode).Perm()|0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, r)
		if err := errors.Join(copyErr, out.Close()); err != nil {
			return err
		}
		return root.Chtimes(rel, hdr.ModTime, hdr.ModTime)
	default:
		slog.Debug("skipping copy-out entry", "name", hdr.Name, "type", hdr.Typeflag)
		return nil
	}
}
