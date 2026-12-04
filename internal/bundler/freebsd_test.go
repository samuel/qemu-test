package bundler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// listing renders a directory index page linking to names.
func listing(names ...string) []byte {
	var b strings.Builder
	b.WriteString(`<html><body><a href="../">../</a>`)
	for _, n := range names {
		fmt.Fprintf(&b, `<a href="%s">%s</a>`, n, n)
	}
	b.WriteString("</body></html>")
	return []byte(b.String())
}

// pkgServer serves a fake pkgbase mirror from path → body, counting requests.
func pkgServer(t *testing.T, files map[string][]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBundleFreeBSDEndToEnd(t *testing.T) {
	const kernelPath = "Hashed/FreeBSD-kernel-generic-15.1p8~abc.pkg"
	site := strings.Join([]string{
		`{"name":"FreeBSD-bootloader","version":"15.1p8","repopath":"./Hashed/FreeBSD-bootloader-15.1p8~def.pkg"}`,
		`{"name":"FreeBSD-kernel-generic","version":"15.1p8","repopath":"./` + kernelPath + `"}`,
	}, "\n")
	// pkg archives are zstd tars with absolute member names and manifests.
	kernelPkg := zstdBytes(t, tarBytes(t, false, map[string]string{
		"+COMPACT_MANIFEST":               "{}",
		"+MANIFEST":                       "{}",
		"/boot/kernel/kernel":             "KERNEL",
		"/boot/kernel/virtio_random.ko":   "ko",
		"/boot/kernel/linker.hints":       "hints",
		"/usr/share/doc/unrelated/readme": "doc",
	}))
	srv := pkgServer(t, map[string][]byte{
		// URL-escaped, as the real index page links them. 16 has no release yet,
		// and release 10 must beat release 9 numerically.
		"/":                  listing("FreeBSD%3A14%3Aamd64", "FreeBSD%3A15%3Aamd64", "FreeBSD%3A16%3Aamd64", "FreeBSD%3A99%3Ariscv64"),
		"/FreeBSD:16:amd64/": listing("base_latest/", "base_weekly/", "latest/"),
		"/FreeBSD:15:amd64/": listing("base_latest/", "base_release_9/", "base_release_10/", "release_2/"),
		"/FreeBSD:15:amd64/base_release_10/packagesite.pkg": zstdBytes(t, tarBytes(t, false, map[string]string{
			"packagesite.yaml":     site,
			"packagesite.yaml.sig": "sig",
		})),
		"/FreeBSD:15:amd64/base_release_10/" + kernelPath: kernelPkg,
	})

	cfg := &Config{Sources: []Source{{
		FreeBSD: &FreeBSDPkgRef{Mirror: srv.URL, Arch: "amd64", Package: "FreeBSD-kernel-generic"},
		Archive: true,
		Files: map[string]string{
			"boot/kernel/kernel": "kernel",
			"boot/kernel/*.ko":   "modules/",
		},
	}}}
	out := filepath.Join(t.TempDir(), "boot.tgz")
	if err := Bundle(context.Background(), cfg, out, t.TempDir(), false); err != nil {
		t.Fatalf("bundle: %v", err)
	}
	got := extractBundle(t, out)
	want := map[string]string{"kernel": "KERNEL", "modules/virtio_random.ko": "ko"}
	if len(got) != len(want) {
		t.Fatalf("bundle = %v, want %v", keys(got), keys(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("bundle[%q] = %q, want %q", k, got[k], v)
		}
	}
}

func TestResolveFreeBSDPkgErrors(t *testing.T) {
	site := zstdBytes(t, tarBytes(t, false, map[string]string{
		"packagesite.yaml": `{"name":"FreeBSD-bootloader","repopath":"./Hashed/b.pkg"}`,
	}))
	srv := pkgServer(t, map[string][]byte{
		"/":                  listing("FreeBSD%3A15%3Aamd64", "FreeBSD%3A15%3Aaarch64"),
		"/FreeBSD:15:amd64/": listing("base_release_0/"),
		"/FreeBSD:15:amd64/base_release_0/packagesite.pkg": site,
		"/FreeBSD:15:aarch64/":                             listing("base_latest/"),
	})
	cases := map[string]struct {
		ref  FreeBSDPkgRef
		want string
	}{
		"unknown arch":       {FreeBSDPkgRef{Arch: "riscv64", Package: "FreeBSD-bootloader"}, "no FreeBSD:<major>:riscv64"},
		"no release set":     {FreeBSDPkgRef{Arch: "aarch64", Package: "FreeBSD-bootloader"}, "no base_release"},
		"package not listed": {FreeBSDPkgRef{Arch: "amd64", Package: "FreeBSD-kernel-generic"}, "not found"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.ref.Mirror = srv.URL
			_, err := resolveFreeBSDPkgURL(context.Background(), nil, &tc.ref, t.TempDir(), false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestLoadConfigFreeBSDValidation(t *testing.T) {
	cases := map[string]string{
		"url and freebsd together": `{"sources": [{"url": "u", "freebsd": {"mirror":"m","arch":"amd64","package":"p"}, "dst": "v"}]}`,
		"freebsd missing package":  `{"sources": [{"freebsd": {"mirror":"m","arch":"amd64"}, "dst": "v"}]}`,
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(writeConfig(t, cfg)); err == nil {
				t.Errorf("LoadConfig accepted invalid config %q", cfg)
			}
		})
	}
	valid := `{"sources": [{"freebsd": {"mirror":"https://pkg.freebsd.org","arch":"amd64","package":"FreeBSD-bootloader"}, "archive": true, "files": {"boot/loader_simp.efi":"loader.efi"}}]}`
	if _, err := LoadConfig(writeConfig(t, valid)); err != nil {
		t.Fatalf("LoadConfig rejected a valid freebsd config: %v", err)
	}
}

// TestLatestBaseReleaseCaptured selects the package set from index pages
// captured from pkg.freebsd.org: FreeBSD:16 has only base_latest/base_weekly,
// so the newest release set is 15's base_release_1.
func TestLatestBaseReleaseCaptured(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", "pkgbase", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	srv := pkgServer(t, map[string][]byte{
		"/":                  read("root.html"),
		"/FreeBSD:15:amd64/": read("FreeBSD-15-amd64.html"),
		"/FreeBSD:16:amd64/": read("FreeBSD-16-amd64.html"),
	})
	got, err := latestBaseRelease(context.Background(), nil, srv.URL, "amd64", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if want := srv.URL + "/FreeBSD:15:amd64/base_release_1"; got != want {
		t.Fatalf("latestBaseRelease = %q, want %q", got, want)
	}
}
