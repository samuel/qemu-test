package builder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"samuelks.com/qemu-test/internal/cpio"
)

// Target is the cross-compilation target for the guest init, matching the
// binary it runs.
type Target struct {
	GOOS   string
	GOARCH string
}

// env returns the process environment for cross-compiling with cgo disabled.
func (t Target) env() []string {
	return append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.GOOS, "GOARCH="+t.GOARCH)
}

func GoBuild(ctx context.Context, out io.Writer, target Target, srcPath string, args ...string) error {
	var pwd string
	if strings.HasPrefix(srcPath, ".") || strings.HasPrefix(srcPath, "/") {
		var err error
		pwd, err = filepath.Abs(srcPath)
		if err != nil {
			return err
		}
	}
	args = append([]string{"build", "-o", "/dev/stdout"}, args...)
	if pwd == "" {
		args = append(args, srcPath)
	}
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Env = target.env()
	cmd.Dir = pwd
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build failed: %w", err)
	}
	return nil
}

// Entry is a directory, regular file, or symlink to place in an initramfs. A
// regular file's contents are Data, or the host file Src when Data is nil.
type Entry struct {
	Name string      // slash-separated path in the guest
	Mode fs.FileMode // type and permission bits, including setuid, setgid, and sticky
	Link string      // a symlink's target
	Src  string
	Data []byte
}

// WalkTree returns the directories, regular files, and symlinks under the host
// directory dir, named relative to it. Other file types are skipped.
func WalkTree(dir string) ([]Entry, error) {
	// WalkDir does not follow a symlink given as its root.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(root); err != nil {
		return nil, err
	} else if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	var entries []Entry
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := Entry{Name: filepath.ToSlash(rel), Mode: info.Mode()}
		switch e.Mode.Type() {
		case fs.ModeDir:
		case fs.ModeSymlink:
			if e.Link, err = os.Readlink(p); err != nil {
				return err
			}
		case 0:
			e.Src = p
		default:
			slog.Debug("skipping special file", "path", p)
			return nil
		}
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	return entries, nil
}

// BuildInitramfs writes a newc cpio archive of the layers' entries, owned by
// root. An entry replaces one of the same path in an earlier layer; a path
// given twice in one layer is an error. Missing parent directories are added,
// since the kernel does not create them. Records are sorted by name, which puts
// a directory before its contents, and carry no times, so the same input gives
// the same output.
func BuildInitramfs(out io.Writer, layers ...[]Entry) error {
	entries, err := mergeLayers(layers)
	if err != nil {
		return err
	}
	w := cpio.NewWriter(out)
	for i, name := range slices.Sorted(maps.Keys(entries)) {
		if err := writeEntry(w, uint32(i), name, entries[name]); err != nil {
			return fmt.Errorf("initramfs entry %q: %w", name, err)
		}
	}
	return w.Close()
}

// mergeLayers returns the entries of all layers and their parent directories by
// normalized name.
func mergeLayers(layers [][]Entry) (map[string]Entry, error) {
	merged := map[string]Entry{}
	for _, layer := range layers {
		seen := make(map[string]bool, len(layer))
		for _, e := range layer {
			name := cpio.Normalize(e.Name)
			if !fs.ValidPath(name) || name == "." {
				return nil, fmt.Errorf("invalid initramfs path %q", e.Name)
			}
			if seen[name] {
				return nil, fmt.Errorf("duplicate initramfs path %q", name)
			}
			seen[name] = true
			merged[name] = e
		}
	}
	for _, name := range slices.Collect(maps.Keys(merged)) {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			parent, ok := merged[dir]
			if !ok {
				merged[dir] = Entry{Mode: fs.ModeDir | 0o755}
			} else if !parent.Mode.IsDir() {
				return nil, fmt.Errorf("initramfs path %q is under %q, which is not a directory", name, dir)
			}
		}
	}
	return merged, nil
}

// writeEntry writes e to w as the record for name.
func writeEntry(w *cpio.Writer, ino uint32, name string, e Entry) error {
	rec := cpio.Record{Info: cpio.Info{Ino: ino, NLink: 1, Name: name, Mode: unixPerm(e.Mode)}}
	switch e.Mode.Type() {
	case fs.ModeDir:
		rec.Mode |= cpio.FileTypeDirectory
		rec.NLink = 2
	case fs.ModeSymlink:
		rec.Mode = cpio.FileTypeSymbolicLink | 0o777 // hosts differ in a link's own mode
		rec.FileSize = uint32(len(e.Link))
		rec.Reader = strings.NewReader(e.Link)
	case 0:
		rec.Mode |= cpio.FileTypeRegular
		if e.Data != nil {
			rec.FileSize = uint32(len(e.Data))
			rec.Reader = bytes.NewReader(e.Data)
			break
		}
		f, err := os.Open(e.Src)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck // read-only
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if st.Size() > math.MaxUint32 {
			return errors.New("file is too large for an initramfs (4 GiB or more)")
		}
		rec.FileSize = uint32(st.Size())
		rec.Reader = f
	default:
		return fmt.Errorf("unsupported file type %v", e.Mode.Type())
	}
	return w.WriteRecord(rec)
}

// unixPerm returns m's permission, setuid, setgid, and sticky bits as Unix
// encodes them.
func unixPerm(m fs.FileMode) uint32 {
	perm := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		perm |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		perm |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		perm |= 0o1000
	}
	return perm
}
