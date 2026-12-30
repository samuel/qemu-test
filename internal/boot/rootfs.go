package boot

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"samuelks.com/qemu-test/internal/cache"
)

// RootFS is a resolved -rootfs: a host directory or a disk image.
type RootFS struct {
	Dir    string // tree; "" for a disk image
	Image  string // disk image; "" for a tree
	Format string // the disk image's qemu format, raw or qcow2
}

// ResolveRootFS resolves src, a path or http(s) URL of a directory, a tarball, or
// a disk image. A downloaded tarball is extracted once into the cache, and a
// local one into workDir.
func ResolveRootFS(ctx context.Context, src string, refresh bool, workDir string) (RootFS, error) {
	if !cache.IsHTTPURL(src) {
		// qemu and the tree walk need the directory itself, not a symlink to it.
		p, err := filepath.Abs(src)
		if err == nil {
			p, err = filepath.EvalSymlinks(p)
		}
		if err != nil {
			return RootFS{}, fmt.Errorf("-rootfs: %w", err)
		}
		if st, err := os.Stat(p); err != nil {
			return RootFS{}, fmt.Errorf("-rootfs: %w", err)
		} else if st.IsDir() {
			return RootFS{Dir: p}, nil
		}
		head, err := readHead(p)
		if err != nil {
			return RootFS{}, fmt.Errorf("-rootfs: %w", err)
		}
		if format := diskFormat(head); format != "" {
			return RootFS{Image: p, Format: format}, nil
		}
		dir := filepath.Join(workDir, "rootfs")
		if err := os.Mkdir(dir, 0o755); err != nil {
			return RootFS{}, err
		}
		if err := cache.ExtractArchive(p, dir); err != nil {
			return RootFS{}, notRootFS(src, err)
		}
		return RootFS{Dir: dir}, nil
	}

	cacheDir, err := cache.CacheDir()
	if err != nil {
		return RootFS{}, err
	}
	p, err := cache.FetchToCache(ctx, nil, src, cacheDir, refresh, "root image")
	if err != nil {
		return RootFS{}, err
	}
	head, err := readHead(p)
	if err != nil {
		return RootFS{}, err
	}
	if format := diskFormat(head); format != "" {
		if format == "qcow2" && qcow2External(head) {
			return RootFS{}, fmt.Errorf("root image %q refers to another file on the host, which a downloaded image may not", src)
		}
		return RootFS{Image: p, Format: format}, nil
	}
	meta, err := cache.LoadMeta(p + ".json")
	if err != nil {
		return RootFS{}, err
	}
	dir, err := cache.ExtractRootFS(p, p+cache.RootFSExt, cacheDir, meta.SHA256)
	if err != nil {
		return RootFS{}, notRootFS(src, err)
	}
	return RootFS{Dir: dir}, nil
}

func notRootFS(src string, err error) error {
	return fmt.Errorf("root image %q is not a disk image (qcow2, squashfs, ext4, or partitioned) and could not be extracted as a tar: %w", src, err)
}

// readHead returns the start of the file at p, enough for diskFormat.
func readHead(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	head := make([]byte, 2048)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return head[:n], nil
}

// diskFormat returns the qemu format of a disk image starting with head, or ""
// when it is not a known one.
func diskFormat(head []byte) string {
	at := func(off int, magic string) bool {
		return len(head) >= off+len(magic) && string(head[off:off+len(magic)]) == magic
	}
	switch {
	case at(0, "QFI\xfb"):
		return "qcow2"
	case at(0, "hsqs"), // squashfs
		at(1024+56, "\x53\xef"), // ext2, ext3, and ext4
		at(510, "\x55\xaa"):     // a partition table
		return "raw"
	}
	return ""
}

// qcow2External reports whether the qcow2 image starting with head has a backing
// file or an external data file.
func qcow2External(head []byte) bool {
	if len(head) < 80 {
		return true // too short to tell
	}
	be := binary.BigEndian
	const dataFileFeature = 1 << 2
	return be.Uint64(head[8:]) != 0 || be.Uint32(head[4:]) >= 3 && be.Uint64(head[72:])&dataFileFeature != 0
}
