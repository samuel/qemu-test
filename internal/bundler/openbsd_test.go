package bundler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/cache"
)

// sha256List renders a BSD-format SHA256 list for files.
func sha256List(files map[string][]byte) []byte {
	var b strings.Builder
	for name, body := range files {
		sum := sha256.Sum256(body)
		fmt.Fprintf(&b, "SHA256 (%s) = %s\n", name, hex.EncodeToString(sum[:]))
	}
	return []byte(b.String())
}

func TestBundleOpenBSDEndToEnd(t *testing.T) {
	kernel := []byte("KERNEL")
	loader := []byte("EFI")
	// Sets name their members with a "./" prefix.
	base := tarBytes(t, true, map[string]string{
		"./usr/libexec/ld.so":                        "ld.so",
		"./usr/lib/libc.so.104.0":                    "libc",
		"./usr/share/relink/usr/lib/libc.so.104.0.a": "relink",
		"./sbin/mount_mfs":                           "mfs",
	})
	srv := pkgServer(t, map[string][]byte{
		// 10.1 has no sets yet, and 10.0 must beat 9.9 numerically.
		"/pub/OpenBSD/":                       listing("7.9/", "9.9/", "10.0/", "10.1/", "snapshots/"),
		"/pub/OpenBSD/10.1/amd64/bsd.mp":      []byte("too new"),
		"/pub/OpenBSD/10.0/amd64/SHA256":      sha256List(map[string][]byte{"bsd.mp": kernel, "BOOTX64.EFI": loader, "base100.tgz": base}),
		"/pub/OpenBSD/10.0/amd64/bsd.mp":      kernel,
		"/pub/OpenBSD/10.0/amd64/BOOTX64.EFI": loader,
		"/pub/OpenBSD/10.0/amd64/base100.tgz": base,
		"/pub/OpenBSD/9.9/amd64/SHA256":       sha256List(map[string][]byte{"bsd.mp": []byte("old")}),
	})
	ref := func(file string) *OpenBSDSetRef {
		return &OpenBSDSetRef{Mirror: srv.URL + "/pub/OpenBSD/", Arch: "amd64", File: file}
	}
	cfg := &Config{Sources: []Source{
		{OpenBSD: ref("bsd.mp"), Dst: "bsd"},
		{OpenBSD: ref("BOOTX64.EFI"), Dst: "loader.efi"},
		{OpenBSD: ref("base{v}.tgz"), Archive: true, Files: map[string]string{
			"./usr/libexec/ld.so": "root/",
			"./usr/lib/libc.so.*": "root/",
			"./sbin/mount_mfs":    "root/",
		}},
	}}
	out := filepath.Join(t.TempDir(), "boot.tgz")
	if err := Bundle(context.Background(), cfg, out, t.TempDir(), false); err != nil {
		t.Fatalf("bundle: %v", err)
	}
	want := map[string]string{
		"bsd":                        "KERNEL",
		"loader.efi":                 "EFI",
		"root/usr/libexec/ld.so":     "ld.so",
		"root/usr/lib/libc.so.104.0": "libc",
		"root/sbin/mount_mfs":        "mfs",
	}
	if got := extractBundle(t, out); !reflect.DeepEqual(got, want) {
		t.Fatalf("bundle = %v, want %v", got, want)
	}
}

func TestBundleOpenBSDBadDigest(t *testing.T) {
	srv := pkgServer(t, map[string][]byte{
		"/":                 listing("8.0/"),
		"/8.0/amd64/SHA256": sha256List(map[string][]byte{"bsd.mp": []byte("KERNEL")}),
		"/8.0/amd64/bsd.mp": []byte("tampered"),
	})
	cacheDir := t.TempDir()
	cfg := &Config{Sources: []Source{{OpenBSD: &OpenBSDSetRef{Mirror: srv.URL, Arch: "amd64", File: "bsd.mp"}, Dst: "bsd"}}}
	err := Bundle(context.Background(), cfg, filepath.Join(t.TempDir(), "boot.tgz"), cacheDir, false)
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("error = %v, want a SHA-256 mismatch", err)
	}
	// The bad copy is not kept in the cache.
	if _, err := os.Stat(filepath.Join(cacheDir, cache.CacheKey(srv.URL+"/8.0/amd64/bsd.mp"))); !os.IsNotExist(err) {
		t.Errorf("bad download still cached (stat error %v)", err)
	}
}

func TestResolveOpenBSDSetErrors(t *testing.T) {
	srv := pkgServer(t, map[string][]byte{
		"/":                 listing("8.0/", "8.1/"),
		"/8.0/amd64/SHA256": sha256List(map[string][]byte{"bsd.mp": []byte("k")}),
		"/8.0/arm64/SHA256": []byte("SHA256 (bsd.mp) = nothex\n"),
		"/empty/":           listing("snapshots/"),
	})
	cases := map[string]struct {
		mirror, arch, file, want string
	}{
		"no releases":     {"/empty", "amd64", "bsd.mp", "no release directories"},
		"no sets":         {"", "riscv64", "bsd.mp", "no OpenBSD release"},
		"file not listed": {"", "amd64", "base{v}.tgz", "no digest for base80.tgz"},
		"bad digest":      {"", "arm64", "bsd.mp", "bad digest"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ref := &OpenBSDSetRef{Mirror: srv.URL + tc.mirror, Arch: tc.arch, File: tc.file}
			_, _, err := resolveOpenBSDSet(context.Background(), nil, ref, t.TempDir(), false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// TestResolveOpenBSDSetCaptured resolves against the release index captured
// from cdn.openbsd.org and the 8.0 amd64 SHA256 list.
func TestResolveOpenBSDSetCaptured(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", "openbsd", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	srv := pkgServer(t, map[string][]byte{
		"/pub/OpenBSD/":                 read("root.html"),
		"/pub/OpenBSD/8.0/amd64/SHA256": read("SHA256-8.0-amd64"),
	})
	ref := &OpenBSDSetRef{Mirror: srv.URL + "/pub/OpenBSD", Arch: "amd64", File: "base{v}.tgz"}
	url, sum, err := resolveOpenBSDSet(context.Background(), nil, ref, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/pub/OpenBSD/8.0/amd64/base80.tgz"; url != want {
		t.Errorf("url = %q, want %q", url, want)
	}
	if want := "ec4957f6fd81756412265a6d2f394268d61927c953ef0677a8a2b7dc1cd6afd2"; sum != want {
		t.Errorf("digest = %q, want %q", sum, want)
	}
}

func TestParseReleases(t *testing.T) {
	got := parseReleases([]string{"7.9", "10.0", "snapshots", "8.0", "9.10", "9.2", "8.0", "1.2.3"})
	want := []openbsdRelease{{10, 0}, {9, 10}, {9, 2}, {8, 0}, {7, 9}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseReleases = %v, want %v", got, want)
	}
}

func TestLoadConfigOpenBSDValidation(t *testing.T) {
	cases := map[string]string{
		"url and openbsd together": `{"sources": [{"url": "u", "openbsd": {"mirror":"m","arch":"amd64","file":"bsd.mp"}, "dst": "v"}]}`,
		"openbsd missing file":     `{"sources": [{"openbsd": {"mirror":"m","arch":"amd64"}, "dst": "v"}]}`,
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(writeConfig(t, cfg)); err == nil {
				t.Errorf("LoadConfig accepted invalid config %q", cfg)
			}
		})
	}
	valid := `{"sources": [{"openbsd": {"mirror":"https://cdn.openbsd.org/pub/OpenBSD","arch":"amd64","file":"bsd.mp"}, "dst": "bsd"}]}`
	if _, err := LoadConfig(writeConfig(t, valid)); err != nil {
		t.Fatalf("LoadConfig rejected a valid openbsd config: %v", err)
	}
}
