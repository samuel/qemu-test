package bundler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"samuelks.com/qemu-test/internal/cache"
)

// FreeBSDPkgRef resolves a source URL from a FreeBSD pkgbase repository's
// package index rather than pinning a release, so a bundle tracks the newest
// release's latest patch level. See resolveFreeBSDPkgURL.
type FreeBSDPkgRef struct {
	Mirror  string `json:"mirror"`  // repository root, e.g. https://pkg.freebsd.org
	Arch    string `json:"arch"`    // pkg ABI architecture, e.g. amd64 or aarch64
	Package string `json:"package"` // package name, e.g. FreeBSD-kernel-generic
}

func (r *FreeBSDPkgRef) validate() error {
	for _, f := range []struct{ name, val string }{
		{"mirror", r.Mirror}, {"arch", r.Arch}, {"package", r.Package},
	} {
		if f.val == "" {
			return fmt.Errorf("%s is required", f.name)
		}
	}
	return nil
}

var (
	hrefRe        = regexp.MustCompile(`href="([^"]+)"`)
	abiDirRe      = regexp.MustCompile(`^FreeBSD:(\d+):([a-z0-9_]+)$`)
	baseReleaseRe = regexp.MustCompile(`^base_release_(\d+)$`)
)

// resolveFreeBSDPkgURL resolves a FreeBSDPkgRef to a concrete .pkg URL. It
// picks the highest major version with a base_release_<N> package set for the
// arch, the highest N within it, and looks the package up in that set's
// packagesite index. The listings and the index are cached like any other
// source.
func resolveFreeBSDPkgURL(ctx context.Context, client *http.Client, ref *FreeBSDPkgRef, cacheDir string, refresh bool) (string, error) {
	mirror := strings.TrimRight(ref.Mirror, "/")
	set, err := latestBaseRelease(ctx, client, mirror, ref.Arch, cacheDir, refresh)
	if err != nil {
		return "", err
	}
	indexURL := set + "/packagesite.pkg"
	indexPath, err := cache.FetchToCache(ctx, client, indexURL, cacheDir, refresh, "package index")
	if err != nil {
		return "", err
	}
	var site []byte
	err = readArchive(indexPath, func(e archiveEntry) error {
		if e.name == "packagesite.yaml" {
			site = e.content
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("read %s: %w", indexURL, err)
	}
	if site == nil {
		return "", fmt.Errorf("%s has no packagesite.yaml", indexURL)
	}
	repoPath, err := findRepoPath(site, ref.Package)
	if err != nil {
		return "", fmt.Errorf("%s: %w", indexURL, err)
	}
	resolved := set + "/" + strings.TrimLeft(path.Clean("/"+repoPath), "/")
	slog.Debug("resolved FreeBSD package", "package", ref.Package, "url", resolved)
	return resolved, nil
}

// latestBaseRelease returns the URL of the newest base_release_<N> package set
// for arch: the highest major version that has one, and the highest N in it.
func latestBaseRelease(ctx context.Context, client *http.Client, mirror, arch, cacheDir string, refresh bool) (string, error) {
	root, err := fetchListing(ctx, client, mirror+"/", cacheDir, refresh)
	if err != nil {
		return "", err
	}
	var majors []int
	for _, name := range root {
		if m := abiDirRe.FindStringSubmatch(name); m != nil && m[2] == arch {
			n, _ := strconv.Atoi(m[1])
			majors = append(majors, n)
		}
	}
	if len(majors) == 0 {
		return "", fmt.Errorf("no FreeBSD:<major>:%s repository at %s", arch, mirror)
	}
	slices.Sort(majors)
	for _, major := range slices.Backward(majors) {
		abiURL := fmt.Sprintf("%s/FreeBSD:%d:%s", mirror, major, arch)
		names, err := fetchListing(ctx, client, abiURL+"/", cacheDir, refresh)
		if err != nil {
			return "", err
		}
		best := -1
		for _, name := range names {
			if m := baseReleaseRe.FindStringSubmatch(name); m != nil {
				n, _ := strconv.Atoi(m[1])
				best = max(best, n)
			}
		}
		if best >= 0 {
			return fmt.Sprintf("%s/base_release_%d", abiURL, best), nil
		}
	}
	return "", fmt.Errorf("no base_release package set for %s at %s", arch, mirror)
}

// fetchListing fetches a directory index page and returns the names it links
// to, unescaped and without a trailing "/".
func fetchListing(ctx context.Context, client *http.Client, rawURL, cacheDir string, refresh bool) ([]string, error) {
	p, err := cache.FetchToCache(ctx, client, rawURL, cacheDir, refresh, "directory listing")
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, m := range hrefRe.FindAllSubmatch(raw, -1) {
		name, err := url.PathUnescape(string(m[1]))
		if err != nil {
			continue
		}
		names = append(names, strings.TrimSuffix(name, "/"))
	}
	return names, nil
}

// findRepoPath returns the repository-relative path of the named package in a
// packagesite.yaml index, which holds one JSON object per line.
func findRepoPath(site []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(site))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024) // a package's line carries its full description
	for sc.Scan() {
		var pkg struct {
			Name     string `json:"name"`
			RepoPath string `json:"repopath"`
		}
		if err := json.Unmarshal(sc.Bytes(), &pkg); err != nil {
			return "", fmt.Errorf("parse packagesite.yaml: %w", err)
		}
		if pkg.Name != name {
			continue
		}
		if pkg.RepoPath == "" {
			return "", fmt.Errorf("package %q has no repopath", name)
		}
		return pkg.RepoPath, nil
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("scan packagesite.yaml: %w", err)
	}
	return "", errors.New("package " + strconv.Quote(name) + " not found")
}
