package boot

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/cache"
)

// makeTarGz builds a gzip-compressed tar from name->content, in sorted name order.
func makeTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		content := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchBundleDownloadsExtractsAndReuses(t *testing.T) {
	tgz := makeTarGz(t, map[string]string{
		"vmlinuz":               "kernelbytes",
		"modules/modules.dep":   "kernel/foo.ko:\n",
		"modules/kernel/foo.ko": "ko",
	})
	fake := &fakeKernelServer{body: tgz, etag: `"v1"`}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cacheDir := t.TempDir()

	dir, err := cache.FetchBundle(context.Background(), srv.Client(), srv.URL, cacheDir, false)
	if err != nil {
		t.Fatalf("fetchBundle: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "vmlinuz")); string(got) != "kernelbytes" {
		t.Fatalf("extracted vmlinuz = %q, want %q", got, "kernelbytes")
	}

	// Second call: cached + already extracted, so no extra network request.
	dir2, err := cache.FetchBundle(context.Background(), srv.Client(), srv.URL, cacheDir, false)
	if err != nil {
		t.Fatalf("fetchBundle (reuse): %v", err)
	}
	if dir2 != dir {
		t.Fatalf("reuse dir = %q, want %q", dir2, dir)
	}
	if fake.hitCount() != 1 {
		t.Fatalf("offline-first: hits = %d after reuse, want 1", fake.hitCount())
	}
}

func TestExtractArchiveRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "../escape", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("bad")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	arc := filepath.Join(t.TempDir(), "evil.tar")
	if err := os.WriteFile(arc, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cache.ExtractArchive(arc, t.TempDir()); err == nil {
		t.Fatal("expected extractArchive to reject a path-traversal entry")
	}
}

func TestResolveBundleLocalDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vmlinuz"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(dir, "modules")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "modules.dep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	env, err := resolveBundle(context.Background(), arch.Arch{GOOS: "linux", GOARCH: "amd64"}, dir, false, t.TempDir())
	if err != nil {
		t.Fatalf("resolveBundle: %v", err)
	}
	if env.KernelPath != filepath.Join(dir, "vmlinuz") {
		t.Fatalf("KernelPath = %q", env.KernelPath)
	}
	if env.ModulesPath != mod {
		t.Fatalf("ModulesDir = %q, want %q", env.ModulesPath, mod)
	}
}

func TestBundleEnvModulesWithoutModulesDep(t *testing.T) {
	// A tree shipping only .ko files (no modules.dep) is still recognized.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vmlinuz"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(dir, "lib", "modules", "6.12.0", "kernel", "drivers", "usb")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rel, "usbcore.ko"), []byte("ko"), 0o644); err != nil {
		t.Fatal(err)
	}
	env, err := bundleEnv(arch.Arch{GOOS: "linux", GOARCH: "amd64"}, dir)
	if err != nil {
		t.Fatalf("bundleEnv: %v", err)
	}
	want := filepath.Join(dir, "lib", "modules", "6.12.0")
	if env.ModulesPath != want {
		t.Fatalf("ModulesDir = %q, want %q (a .ko-only tree should be recognized)", env.ModulesPath, want)
	}
}

func TestBundleEnvLibModulesAndDTBOverrides(t *testing.T) {
	dir := t.TempDir()
	// A non-default kernel name, a lib/modules/<release> tree, and a dtb, all
	// selected via arch overrides.
	if err := os.WriteFile(filepath.Join(dir, "Image"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(dir, "lib", "modules", "6.12.0")
	if err := os.MkdirAll(rel, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rel, "modules.dep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "dtb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dtb", "board.dtb"), []byte("dtb"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := arch.Arch{GOOS: "linux", GOARCH: "amd64", BundleKernelPath: "Image", BundleDTBPath: "dtb/board.dtb"}
	env, err := bundleEnv(a, dir)
	if err != nil {
		t.Fatalf("bundleEnv: %v", err)
	}
	if env.KernelPath != filepath.Join(dir, "Image") {
		t.Fatalf("KernelPath = %q", env.KernelPath)
	}
	if env.ModulesPath != rel {
		t.Fatalf("ModulesDir = %q, want %q", env.ModulesPath, rel)
	}
	if env.DTBPath != filepath.Join(dir, "dtb", "board.dtb") {
		t.Fatalf("DTBPath = %q", env.DTBPath)
	}
}

func TestBundleEnvFreeBSD(t *testing.T) {
	dir := t.TempDir()
	a := arch.Arch{GOOS: "freebsd", GOARCH: "amd64"}
	if _, err := bundleEnv(a, dir); err == nil {
		t.Fatal("bundleEnv(empty FreeBSD bundle) = nil error")
	}
	for name, data := range map[string]string{
		"loader.efi":               "loader",
		"kernel":                   "kernel",
		"modules/virtio_random.ko": "ko",
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env, err := bundleEnv(a, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Env{
		LoaderPath:  filepath.Join(dir, "loader.efi"),
		KernelPath:  filepath.Join(dir, "kernel"),
		ModulesPath: filepath.Join(dir, "modules"),
	}
	if env != want {
		t.Fatalf("bundleEnv = %+v, want %+v", env, want)
	}
}

func TestBundleEnvOpenBSD(t *testing.T) {
	dir := t.TempDir()
	a := arch.Arch{GOOS: "openbsd", GOARCH: "amd64"}
	write := func(name string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("bsd")
	write("loader.efi")
	if _, err := bundleEnv(a, dir); err == nil || !strings.Contains(err.Error(), "ld.so") {
		t.Fatalf("bundleEnv(bundle without ld.so) error = %v, want one naming ld.so", err)
	}
	write("root/usr/libexec/ld.so")
	env, err := bundleEnv(a, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Env{
		KernelPath: filepath.Join(dir, "bsd"),
		LoaderPath: filepath.Join(dir, "loader.efi"),
		RootPath:   filepath.Join(dir, "root"),
	}
	if env != want {
		t.Fatalf("bundleEnv = %+v, want %+v", env, want)
	}
}
