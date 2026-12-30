package bundler

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"samuelks.com/qemu-test/internal/builder"
	"samuelks.com/qemu-test/internal/cache"
)

// entry is a directory, regular file, or symlink held in memory until the Bundle
// is written.
type entry struct {
	typ      byte   // tar.TypeDir, tar.TypeReg, or tar.TypeSymlink
	mode     uint32 // permission, setuid, setgid, and sticky bits
	uid, gid int
	link     string // a symlink's target
	content  []byte
}

// Run loads the config and writes the resulting bundle to outPath.
func Run(ctx context.Context, configPath, outPath, cacheDir string, refresh bool) error {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return err
	}
	return Bundle(ctx, cfg, outPath, cacheDir, refresh)
}

func Bundle(ctx context.Context, cfg *Config, outPath, cacheDir string, refresh bool) error {
	if cfg == nil {
		return errors.New("bundler: no config")
	}
	// Only a config that fetches over the network needs a cache dir.
	needCache := slices.ContainsFunc(cfg.Sources, func(s Source) bool {
		return cache.IsHTTPURL(s.URL) || s.Debian != nil || s.FreeBSD != nil || s.OpenBSD != nil
	})
	switch {
	case cacheDir != "":
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return fmt.Errorf("create cache dir: %w", err)
		}
	case needCache:
		var err error
		if cacheDir, err = cache.CacheDir(); err != nil {
			return err
		}
	}

	client := http.DefaultClient
	out := make(map[string]entry)
	indexes := make(debianIndexes)
	for _, src := range cfg.Sources {
		// A Debian, FreeBSD, or OpenBSD source has no fixed URL; resolve it
		// against the repo index first. Debian and OpenBSD also list each
		// file's digest.
		var resolved, wantSHA string
		var err error
		switch {
		case src.Debian != nil:
			resolved, wantSHA, err = resolveDebianURL(ctx, client, src.Debian, indexes, cacheDir, refresh)
		case src.FreeBSD != nil:
			resolved, err = resolveFreeBSDPkgURL(ctx, client, src.FreeBSD, cacheDir, refresh)
		case src.OpenBSD != nil:
			resolved, wantSHA, err = resolveOpenBSDSet(ctx, client, src.OpenBSD, cacheDir, refresh)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", src.label(), err)
		}
		if resolved != "" {
			src.URL = resolved
		}
		local, err := fetchSource(ctx, client, src.URL, cacheDir, refresh)
		if err != nil {
			if resolved != "" && !refresh && errors.Is(err, cache.ErrNotFound) {
				return fmt.Errorf("%w (a cached index may be out of date; retry with -refresh)", err)
			}
			return err
		}
		if wantSHA != "" {
			if err := checkSHA256(local, wantSHA); err != nil {
				if cache.IsHTTPURL(src.URL) {
					// Drop the bad cached copy so the next run downloads it again.
					_ = os.Remove(local) //nolint:errcheck // best-effort; the mismatch is the error to report
				}
				return fmt.Errorf("%s: %w", src.URL, err)
			}
		}
		added := make(map[string]entry)
		if src.Archive {
			err = addArchive(src, local, added)
		} else {
			err = addFile(src, local, added)
		}
		if err == nil {
			err = mergeSource(out, added, src.Replace)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", src.label(), err)
		}
	}
	if len(out) == 0 {
		return errors.New("no files selected for the bundle")
	}
	return writeBundle(outPath, out)
}

// fetchSource returns a local path for rawURL, downloading and caching an
// http(s) URL and using any other value as a local path.
func fetchSource(ctx context.Context, client *http.Client, rawURL, cacheDir string, refresh bool) (string, error) {
	if !cache.IsHTTPURL(rawURL) {
		if _, err := os.Stat(rawURL); err != nil {
			return "", fmt.Errorf("local source: %w", err)
		}
		return rawURL, nil
	}
	return cache.FetchToCache(ctx, client, rawURL, cacheDir, refresh, "source")
}

// addFile adds a plain downloaded file to out. A Dst ending in "/" is a
// directory, under which the file keeps its source basename.
func addFile(src Source, local string, out map[string]entry) error {
	content, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	dst := src.Dst
	if strings.HasSuffix(dst, "/") {
		dst += urlBase(src.URL)
	}
	return addEntry(out, dst, entry{typ: tar.TypeReg, mode: 0o644, content: content})
}

// addArchive selects entries from the archive at local per src.Files. Globs are
// tried in sorted order, so an entry matching several is deterministically
// claimed by the first. A dst that is not a directory takes only a regular file.
// Directories do not count as a match, so a glob that finds only empty
// directories is an error.
func addArchive(src Source, local string, out map[string]entry) error {
	type rule struct {
		pp  parsedPattern
		dst string
	}
	rules := make([]rule, 0, len(src.Files))
	for g, d := range src.Files {
		pp, err := parsePattern(normPattern(g))
		if err != nil {
			return err
		}
		rules = append(rules, rule{pp: pp, dst: d})
	}
	slices.SortFunc(rules, func(a, b rule) int { return strings.Compare(a.pp.glob, b.pp.glob) })

	// Keyed by rule index: two patterns can normalize to the same glob.
	matches := make([]int, len(rules))
	// The output paths of the selected hard links, by the name of their target.
	hardLinks := make(map[string][]string)
	err := readArchive(local, func(e archiveEntry) error {
		for i := range rules {
			r := rules[i]
			ok, err := matchGlob(r.pp.glob, e.name)
			if err != nil {
				return fmt.Errorf("bad glob %q: %w", r.pp.glob, err)
			}
			if !ok {
				continue
			}
			if !strings.HasSuffix(r.dst, "/") {
				if e.typ != tar.TypeReg && e.typ != tar.TypeLink {
					continue
				}
				// A second match is a config error rather than a silent overwrite.
				if matches[i] > 0 {
					return fmt.Errorf("glob %q maps to file %q but matches multiple entries (e.g. %q)", r.pp.glob, r.dst, e.name)
				}
			}
			if e.typ == tar.TypeDir && isMatchRoot(r.pp, e.name) {
				break // dst stands for this directory
			}
			dst := mapDest(r.pp, r.dst, e.name)
			if e.typ == tar.TypeLink {
				hardLinks[e.link] = append(hardLinks[e.link], dst)
			} else if err := addEntry(out, dst, e.entry); err != nil {
				return err
			}
			if e.typ != tar.TypeDir {
				matches[i]++
			}
			break
		}
		return nil
	})
	if err != nil {
		return err
	}
	// An unmatched glob usually means the upstream layout changed; failing here
	// beats building a bundle that is missing its kernel or modules.
	for i := range rules {
		if matches[i] == 0 {
			return fmt.Errorf("glob %q matched no files in archive %s", rules[i].pp.glob, src.URL)
		}
	}
	return addHardLinks(local, hardLinks, out)
}

// addHardLinks adds a copy of each hard link's target at the link's output paths.
// It reads the archive again, since a link's target may not be selected itself.
func addHardLinks(local string, links map[string][]string, out map[string]entry) error {
	if len(links) == 0 {
		return nil
	}
	err := readArchive(local, func(e archiveEntry) error {
		if e.typ != tar.TypeReg {
			return nil
		}
		for _, dst := range links[e.name] {
			if err := addEntry(out, dst, e.entry); err != nil {
				return err
			}
		}
		delete(links, e.name)
		return nil
	})
	if err != nil {
		return err
	}
	for target, dsts := range links {
		return fmt.Errorf("hard link %q: the archive has no file %q", dsts[0], target)
	}
	return nil
}

// mergeSource adds one source's entries to out. A path that leads through a
// directory symlink of an earlier source is placed at the symlink's target.
// Sources may share a directory, whose mode and owner are the first one's.
// Another path given twice is an error, unless replace is set.
func mergeSource(out, added map[string]entry, replace bool) error {
	placed := make(map[string]entry, len(added))
	for _, name := range slices.Sorted(maps.Keys(added)) {
		e := added[name]
		dst, err := builder.FollowLinks(name, e.typ == tar.TypeDir, func(p string) (string, bool) {
			return out[p].link, out[p].typ == tar.TypeSymlink
		})
		if err != nil {
			return err
		}
		if dst == "." {
			continue // a directory placed at a symlink to the root
		}
		if prev, ok := out[dst]; ok {
			if prev.typ == tar.TypeDir && e.typ == tar.TypeDir {
				continue
			}
			if !replace {
				return fmt.Errorf("duplicate output path %q (set \"replace\" on the later source to replace it)", dst)
			}
		}
		if err := addEntry(placed, dst, e); err != nil {
			return err
		}
	}
	maps.Copy(out, placed)
	return nil
}

// addEntry records e under a normalized output path, rejecting one that escapes
// the bundle root or collides with a path already added. Only a directory may be
// given twice; the first one's mode and owner win.
func addEntry(out map[string]entry, name string, e entry) error {
	name = strings.TrimLeft(path.Clean("/"+name), "/")
	if name == "" || name == "." {
		return errors.New("empty destination path")
	}
	if prev, ok := out[name]; ok {
		if prev.typ == tar.TypeDir && e.typ == tar.TypeDir {
			return nil
		}
		return fmt.Errorf("duplicate output path %q", name)
	}
	out[name] = e
	return nil
}

// checkParents reports an entry whose parent is a file or a symlink. The parent
// sorts first in the bundle, so the entry could not be extracted, or a symlink
// would take it to another path.
func checkParents(out map[string]entry) error {
	for name := range out {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if parent, ok := out[dir]; ok && parent.typ != tar.TypeDir {
				return fmt.Errorf("output path %q is under %q, which is not a directory", name, dir)
			}
		}
	}
	return nil
}

// writeBundle writes out as a deterministic gzip-compressed tar, sorted by name,
// with a zeroed mtime.
func writeBundle(outPath string, out map[string]entry) error {
	if err := checkParents(out); err != nil {
		return err
	}
	names := make([]string, 0, len(out))
	for n := range out {
		names = append(names, n)
	}
	slices.Sort(names)

	tmp, err := os.CreateTemp(filepath.Dir(outPath), filepath.Base(outPath)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()

	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	werr := writeEntries(tw, names, out)
	// Close innermost first; a flush or trailer write can fail on any of them.
	if err := firstErr(werr, tw.Close(), gz.Close(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName) //nolint:errcheck // best-effort cleanup of the partial bundle
		return err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		_ = os.Remove(tmpName) //nolint:errcheck // best-effort cleanup
		return err
	}
	slog.Info("wrote bundle", "path", outPath, "entries", len(names))
	return nil
}

func writeEntries(tw *tar.Writer, names []string, out map[string]entry) error {
	for _, name := range names {
		e := out[name]
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Linkname: e.link,
			Mode:     int64(e.mode),
			Uid:      e.uid,
			Gid:      e.gid,
			Size:     int64(len(e.content)),
			Typeflag: e.typ,
			ModTime:  time.Unix(0, 0).UTC(),
		}); err != nil {
			return err
		}
		if _, err := tw.Write(e.content); err != nil {
			return err
		}
	}
	return nil
}

// normPattern trims a leading "/" from a glob so it matches the root-relative
// entry names readArchive yields. A leading "." is left intact as a keep-anchor.
func normPattern(p string) string {
	return strings.TrimLeft(p, "/")
}

// urlBase returns the final path element of a URL, ignoring any query string.
func urlBase(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Path != "" {
		return path.Base(u.Path)
	}
	return path.Base(rawURL)
}

// firstErr returns the first non-nil error, surfacing a write error in
// preference to the close errors that follow it.
func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
