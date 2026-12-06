package bundler

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"samuelks.com/qemu-test/internal/cache"
)

// versionPlaceholder is the token in an OpenBSDSetRef's File substituted with
// the release version without its dot (base{v}.tgz -> base80.tgz).
const versionPlaceholder = "{v}"

// OpenBSDSetRef resolves a source URL to a file of the newest OpenBSD release
// rather than pinning one. See resolveOpenBSDSet.
type OpenBSDSetRef struct {
	Mirror string `json:"mirror"` // the tree holding the release dirs, e.g. https://cdn.openbsd.org/pub/OpenBSD
	Arch   string `json:"arch"`   // OpenBSD platform, e.g. amd64 or arm64
	File   string `json:"file"`   // file in the release's platform dir, e.g. bsd.mp or base{v}.tgz
}

func (r *OpenBSDSetRef) validate() error {
	for _, f := range []struct{ name, val string }{
		{"mirror", r.Mirror}, {"arch", r.Arch}, {"file", r.File},
	} {
		if f.val == "" {
			return fmt.Errorf("%s is required", f.name)
		}
	}
	return nil
}

var releaseDirRe = regexp.MustCompile(`^(\d+)\.(\d+)$`)

type openbsdRelease struct{ major, minor int }

func (r openbsdRelease) String() string { return fmt.Sprintf("%d.%d", r.major, r.minor) }

// resolveOpenBSDSet resolves an OpenBSDSetRef to a file URL and its SHA-256
// from the release's SHA256 list. It takes the newest release whose platform
// dir has a SHA256 list, since a release dir appears on the mirrors before its
// sets do. The listing and the SHA256 list are cached like any other source.
func resolveOpenBSDSet(ctx context.Context, client *http.Client, ref *OpenBSDSetRef, cacheDir string, refresh bool) (string, string, error) {
	mirror := strings.TrimRight(ref.Mirror, "/")
	names, err := fetchListing(ctx, client, mirror+"/", cacheDir, refresh)
	if err != nil {
		return "", "", err
	}
	releases := parseReleases(names)
	if len(releases) == 0 {
		return "", "", fmt.Errorf("no release directories at %s", mirror)
	}
	var firstErr error
	for _, rel := range releases {
		dir := fmt.Sprintf("%s/%s/%s", mirror, rel, ref.Arch)
		sumsPath, err := cache.FetchToCache(ctx, client, dir+"/SHA256", cacheDir, refresh, "checksum list")
		if err != nil {
			// Missing sets, or offline with only an older release cached.
			slog.Debug("skipping OpenBSD release", "release", rel.String(), "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		file := strings.ReplaceAll(ref.File, versionPlaceholder, fmt.Sprintf("%d%d", rel.major, rel.minor))
		sum, err := findSHA256(sumsPath, file)
		if err != nil {
			return "", "", fmt.Errorf("%s/SHA256: %w", dir, err)
		}
		slog.Debug("resolved OpenBSD file", "file", file, "release", rel.String())
		return dir + "/" + file, sum, nil
	}
	return "", "", fmt.Errorf("no OpenBSD release at %s has %s sets: %w", mirror, ref.Arch, firstErr)
}

// parseReleases returns the release versions among a listing's names, newest
// first.
func parseReleases(names []string) []openbsdRelease {
	var rels []openbsdRelease
	for _, name := range names {
		m := releaseDirRe.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		rel := openbsdRelease{major, minor}
		if !slices.Contains(rels, rel) {
			rels = append(rels, rel)
		}
	}
	slices.SortFunc(rels, func(a, b openbsdRelease) int {
		if a.major != b.major {
			return b.major - a.major
		}
		return b.minor - a.minor
	})
	return rels
}

// findSHA256 returns the digest of file from a BSD-format SHA256 list, whose
// lines read "SHA256 (name) = hex".
func findSHA256(sumsPath, file string) (string, error) {
	f, err := os.Open(sumsPath)
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // read-only
	prefix := "SHA256 (" + file + ") = "
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if sum, ok := strings.CutPrefix(sc.Text(), prefix); ok {
			if b, err := hex.DecodeString(sum); err != nil || len(b) != sha256.Size {
				return "", fmt.Errorf("bad digest for %s: %q", file, sum)
			}
			return strings.ToLower(sum), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", errors.New("no digest for " + file)
}

// checkSHA256 verifies the file at path against a hex SHA-256 digest.
func checkSHA256(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("SHA-256 %s, want %s", got, want)
	}
	return nil
}
