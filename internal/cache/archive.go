package cache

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
	"strings"
	"syscall"

	"samuelks.com/qemu-test/internal/decompress"
)

// ExtractArchiveAtomic extracts the boot bundle archivePath into a fresh temp
// dir under workDir, writes a .extracted completion marker, then replaces dest
// with it atomically. The host opens a bundle's files by path, so symlinks that
// lead out of the bundle are removed.
// Extraction is serialized per dest so two processes resolving the same bundle
// cannot clobber each other between the remove and rename steps.
func ExtractArchiveAtomic(archivePath, dest, workDir string) error {
	unlock, err := lockExtract(dest)
	if err != nil {
		return err
	}
	defer unlock()

	tmp, err := os.MkdirTemp(workDir, "extract-*")
	if err != nil {
		return err
	}
	if err := ExtractArchive(archivePath, tmp); err != nil {
		_ = os.RemoveAll(tmp) //nolint:errcheck // best-effort cleanup of the partial extraction
		return err
	}
	if err := finishBundle(tmp); err != nil {
		_ = os.RemoveAll(tmp) //nolint:errcheck // best-effort cleanup
		return err
	}
	return replaceDir(tmp, dest)
}

// ExtractRootFS extracts the root image archivePath, whose contents id
// identifies, to dest/root and returns that path. An extraction of the same id is
// kept, since a running guest may be using it. Symlinks are kept as they are, so
// the host must not follow them.
func ExtractRootFS(archivePath, dest, workDir, id string) (string, error) {
	unlock, err := lockExtract(dest)
	if err != nil {
		return "", err
	}
	defer unlock()

	root := filepath.Join(dest, "root")
	if b, err := os.ReadFile(filepath.Join(dest, ".extracted")); err == nil && string(b) == id {
		return root, nil
	}
	tmp, err := os.MkdirTemp(workDir, "extract-*")
	if err != nil {
		return "", err
	}
	err = os.Mkdir(filepath.Join(tmp, "root"), 0o755)
	if err == nil {
		err = ExtractArchive(archivePath, filepath.Join(tmp, "root"))
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(tmp, ".extracted"), []byte(id), 0o644)
	}
	if err != nil {
		_ = os.RemoveAll(tmp) //nolint:errcheck // best-effort cleanup of the partial extraction
		return "", err
	}
	return root, replaceDir(tmp, dest)
}

// replaceDir moves the directory tmp to dest, replacing it.
func replaceDir(tmp, dest string) error {
	// Rename onto an existing dir fails, so clear any prior extraction first.
	if err := os.RemoveAll(dest); err != nil {
		_ = os.RemoveAll(tmp) //nolint:errcheck // best-effort cleanup
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.RemoveAll(tmp) //nolint:errcheck // best-effort cleanup
		return err
	}
	return nil
}

// finishBundle removes the symlinks under dir that lead out of it and writes the
// completion marker.
func finishBundle(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type() != fs.ModeSymlink {
			return err
		}
		// Stat fails for a link that leaves the root. One whose target is missing
		// inside the root is harmless.
		if _, err := root.Stat(p); err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		slog.Debug("removing symlink that leads out of the bundle", "name", p)
		return root.Remove(p)
	})
	if err != nil {
		return err
	}
	return root.WriteFile(".extracted", nil, 0o644)
}

// lockExtract takes an advisory exclusive lock on dest+".lock", serializing the
// remove+rename swap for processes using the same dest. flock is released on
// process exit even on a crash. The lock file is left in place (like the body
// and sidecar) so a waiting peer never blocks on a recreated inode.
func lockExtract(dest string) (func(), error) {
	f, err := os.OpenFile(dest+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close() //nolint:errcheck // failed to lock; the fd is all we have to release
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:errcheck // the close below also releases the lock
		_ = f.Close()                                   //nolint:errcheck // release the advisory lock
	}, nil
}

// ExtractArchive extracts the directories, regular files, and links of a tar,
// plain or compressed with gzip, xz, or zstd, into destDir, keeping modes but not
// owners. Writes go through an os.Root, so no entry name or symlink takes one
// out of destDir. The symlinks themselves are kept as they are, since a root
// image has absolute ones: the caller must not follow them on the host.
func ExtractArchive(archivePath, destDir string) error {
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only handle; close error is non-actionable

	src, closer, err := decompress.Reader(bufio.NewReader(f))
	if err != nil {
		return err
	}
	if closer != nil {
		defer closer.Close() //nolint:errcheck // read-only decompressor; close error is non-actionable
	}

	tr := tar.NewReader(src)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := extractEntry(root, hdr, tr); err != nil {
			return fmt.Errorf("extract %q: %w", hdr.Name, err)
		}
	}
}

// localPath returns an archive path relative to the archive's root.
func localPath(name string) (string, error) {
	p := path.Clean(strings.TrimLeft(name, "/"))
	if !filepath.IsLocal(p) {
		return "", errors.New("unsafe path: it escapes the extraction directory")
	}
	return p, nil
}

// extractEntry writes one archive entry under root. The owner always keeps
// access, so that the tree can be read and removed.
func extractEntry(root *os.Root, hdr *tar.Header, r io.Reader) error {
	name, err := localPath(hdr.Name)
	if err != nil {
		return err
	}
	if name == "." {
		return nil
	}
	mode := hdr.FileInfo().Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if hdr.Typeflag == tar.TypeDir {
		if err := root.MkdirAll(name, 0o755); err != nil {
			return err
		}
		return root.Chmod(name, mode|0o700)
	}

	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeSymlink, tar.TypeLink:
	default:
		slog.Debug("skipping special archive entry", "name", hdr.Name, "type", hdr.Typeflag)
		return nil
	}
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	// Replace an earlier entry of the same name instead of writing through it.
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		return root.Symlink(hdr.Linkname, name)
	case tar.TypeLink:
		target, err := localPath(hdr.Linkname)
		if err != nil {
			return err
		}
		return root.Link(target, name)
	}
	out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	if err == nil {
		// After the write, which clears setuid and setgid.
		err = out.Chmod(mode | 0o600)
	}
	return firstErr(err, out.Close())
}
