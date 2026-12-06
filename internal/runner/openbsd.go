package runner

import (
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/boot"
	"samuelks.com/qemu-test/internal/builder"
)

// writeOpenBSDImage builds the OpenBSD root image in dir and returns its path,
// plus the copy-out disk's path when a share is writable (see sharecopy.go).
// The image holds the kernel as /bsd, /etc/boot.conf, init as /sbin/init (the
// kernel runs no other path), the binary as /tests, the config files, the
// bundle's root tree (ld.so, libc, libpthread, and the static tools the init
// runs), a tar of each share, and the top-level directories of the share paths
// and the cwd, on which the init mounts mfs, since the root is read-only. The
// image is read through virtio-blk on demand, not loaded into guest memory.
func writeOpenBSDImage(dir string, a arch.Arch, env boot.Env, initBin []byte, o Options, shares []Share, config map[string]string) (string, string, error) {
	if err := checkLoaderArch(env.LoaderPath, a.GOARCH); err != nil {
		return "", "", err
	}
	guestDirs := make([]string, 0, len(shares)+1)
	for _, sh := range shares {
		guestDirs = append(guestDirs, sh.GuestPath)
	}
	if o.WorkDir != "" {
		guestDirs = append(guestDirs, o.WorkDir)
	}

	files := []builder.ImageFile{
		{Name: "bsd", Src: env.KernelPath, Mode: 0o644},
		{Name: "etc/boot.conf", Data: []byte(builder.BootConf(a.Console)), Mode: 0o644},
		{Name: "sbin/init", Data: initBin, Mode: 0o755},
		{Name: "tests", Src: o.Binary, Mode: 0o755},
	}
	for _, name := range slices.Sorted(maps.Keys(config)) {
		files = append(files, builder.ImageFile{Name: name, Data: []byte(config[name]), Mode: 0o644})
	}
	if env.RootPath != "" {
		root, err := rootTreeFiles(env.RootPath)
		if err != nil {
			return "", "", err
		}
		files = append(files, root...)
	}

	// The shares are copied into mfs, which lives in guest memory.
	var shareBytes int64
	var outDisk string
	for i, sh := range shares {
		tar := filepath.Join(dir, shareTag(i)+".tar")
		n, err := packShare(sh.HostPath, tar)
		if err != nil {
			return "", "", err
		}
		shareBytes += n
		files = append(files, builder.ImageFile{Name: shareTarDir + "/" + shareTag(i) + ".tar", Src: tar, Mode: 0o444})
		if !sh.ReadOnly && outDisk == "" {
			outDisk = filepath.Join(dir, "copyout.img")
			if err := createCopyOutDisk(outDisk); err != nil {
				return "", "", err
			}
		}
	}
	warnGuestMemory("the shares (copied into guest memory)", shareBytes, o.Mem)

	img := filepath.Join(dir, "root.img")
	slog.Debug("Building root image")
	if err := builder.BuildOpenBSDImage(img, builder.OpenBSDImage{
		Files:   files,
		Dirs:    rootDirs(guestDirs),
		Loader:  env.LoaderPath,
		EFIBoot: a.EFIBoot,
		ModTime: time.Now(),
	}, dir); err != nil {
		return "", "", fmt.Errorf("build root image: %w", err)
	}
	return img, outDisk, nil
}

// rootTreeFiles returns the regular files under dir as image files at the same
// relative paths, with their modes.
func rootTreeFiles(dir string) ([]builder.ImageFile, error) {
	var files []builder.ImageFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("bundle root file %s is not a regular file", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, builder.ImageFile{Name: filepath.ToSlash(rel), Src: p, Mode: info.Mode().Perm()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("bundle root tree: %w", err)
	}
	return files, nil
}
