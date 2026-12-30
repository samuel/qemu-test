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

// Size returns the length of a regular file's contents, and 0 for other types.
func (e Entry) Size() (int64, error) {
	if !e.Mode.IsRegular() {
		return 0, nil
	}
	return ImageFile{Src: e.Src, Data: e.Data}.size()
}

// BuildInitramfs writes a newc cpio archive of the layers' entries, merged as
// MergeLayers does and owned by root. Missing parent directories are added,
// since the kernel does not create them. Records are sorted by name, which puts
// a directory before its contents, and carry no times, so the same input gives
// the same output.
func BuildInitramfs(out io.Writer, layers ...[]Entry) error {
	entries, err := mergeLayers(layers)
	if err != nil {
		return err
	}
	if err := addParents(entries); err != nil {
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

// MergeLayers merges layers of entries into one, sorted by name. An entry
// replaces one of the same path in an earlier layer, except that a directory keeps
// the mode of the first; a path given twice in one
// layer is an error. A path that leads through a directory symlink of an earlier
// layer is placed at the symlink's target: with lib -> usr/lib, lib/x becomes
// usr/lib/x. The names of the result are these final paths.
func MergeLayers(layers ...[]Entry) ([]Entry, error) {
	merged, err := mergeLayers(layers)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(merged))
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		entries = append(entries, merged[name])
	}
	return entries, nil
}

// mergeLayers is MergeLayers with the result keyed by name.
func mergeLayers(layers [][]Entry) (map[string]Entry, error) {
	merged := map[string]Entry{}
	for _, layer := range layers {
		placed := make(map[string]Entry, len(layer))
		for _, e := range layer {
			name := cpio.Normalize(e.Name)
			if !fs.ValidPath(name) || name == "." {
				return nil, fmt.Errorf("invalid initramfs path %q", e.Name)
			}
			name, err := FollowLinks(name, e.Mode.IsDir(), func(p string) (string, bool) {
				e, ok := merged[p]
				return e.Link, ok && e.Mode.Type() == fs.ModeSymlink
			})
			if err != nil {
				return nil, err
			}
			if name == "." {
				continue // a directory placed at a symlink to the root
			}
			if _, ok := placed[name]; ok {
				return nil, fmt.Errorf("duplicate initramfs path %q", name)
			}
			e.Name = name
			if prev, ok := merged[name]; ok && prev.Mode.IsDir() && e.Mode.IsDir() {
				e = prev
			}
			placed[name] = e
		}
		maps.Copy(merged, placed)
	}
	return merged, nil
}

// maxLinks is how many symlinks a path may lead through, as in Linux.
const maxLinks = 40

// FollowLinks resolves the symlinks that name, a slash-separated path relative to
// a tree's root, leads through, and returns the final path, "." for the root.
// readlink returns the target of a path that is a symlink in the tree. The last
// element is followed only when followLast is set.
func FollowLinks(name string, followLast bool, readlink func(string) (string, bool)) (string, error) {
	cur := "."
	rest := strings.Split(name, "/")
	for links := 0; len(rest) > 0; {
		elem := rest[0]
		rest = rest[1:]
		if elem == ".." {
			cur = path.Dir(cur) // the parent of "." is "."
			continue
		}
		next := path.Join(cur, elem)
		link, ok := readlink(next)
		if !ok || (len(rest) == 0 && !followLast) {
			cur = next
			continue
		}
		if links++; links > maxLinks {
			return "", fmt.Errorf("path %q leads through too many symlinks", name)
		}
		if path.IsAbs(link) {
			cur = "."
		}
		rest = append(strings.Split(link, "/"), rest...)
	}
	return cur, nil
}

// addParents adds the missing parent directories of entries.
func addParents(entries map[string]Entry) error {
	for _, name := range slices.Collect(maps.Keys(entries)) {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			parent, ok := entries[dir]
			if !ok {
				entries[dir] = Entry{Name: dir, Mode: fs.ModeDir | 0o755}
			} else if !parent.Mode.IsDir() {
				return fmt.Errorf("initramfs path %q is under %q, which is not a directory", name, dir)
			}
		}
	}
	return nil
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
