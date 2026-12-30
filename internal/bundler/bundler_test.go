package bundler

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/cache"
	"samuelks.com/qemu-test/internal/cpio"
)

// bundleServer serves the named blobs over HTTP for the end-to-end tests.
func bundleServer(t *testing.T, blobs map[string][]byte) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for name, body := range blobs {
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// writeConfig writes cfg to a temp config file and returns its path.
func writeConfig(t *testing.T, cfg string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return p
}

// extractBundle extracts the tgz at path and returns its files as relpath->content.
func extractBundle(t *testing.T, path string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if err := cache.ExtractArchive(path, dir); err != nil {
		t.Fatalf("extract bundle: %v", err)
	}
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("walk bundle: %v", err)
	}
	return got
}

func TestRunEndToEnd(t *testing.T) {
	initrd := cpioBytes(t, true,
		dirRec("usr/lib/modules/6.12-test/kernel"),
		regRec("usr/lib/modules/6.12-test/modules.dep", "deps"),
		regRec("usr/lib/modules/6.12-test/kernel/drivers/net/e1000.ko", "ko-e1000"),
		regRec("usr/lib/modules/6.12-test/kernel/usb/xhci.ko", "ko-xhci"),
		regRec("usr/bin/ignored", "nope"),
	)
	srv := bundleServer(t, map[string][]byte{
		"vmlinuz":   []byte("KERNEL-IMAGE"),
		"initrd.gz": initrd,
	})
	cfg := `{"sources": [
		{"url": "` + srv.URL + `/vmlinuz", "dst": "vmlinuz"},
		{"url": "` + srv.URL + `/initrd.gz", "archive": true,
		 "files": {"usr/lib/modules/**": "lib/modules/"}}
	]}`

	out := filepath.Join(t.TempDir(), "boot.tgz")
	if err := Run(context.Background(), writeConfig(t, cfg), out, t.TempDir(), false); err != nil {
		t.Fatalf("run: %v", err)
	}

	want := map[string]string{
		"vmlinuz":                           "KERNEL-IMAGE",
		"lib/modules/6.12-test/modules.dep": "deps",
		"lib/modules/6.12-test/kernel/drivers/net/e1000.ko": "ko-e1000",
		"lib/modules/6.12-test/kernel/usb/xhci.ko":          "ko-xhci",
	}
	got := extractBundle(t, out)
	if len(got) != len(want) {
		t.Fatalf("bundle has %d files, want %d: %v", len(got), len(want), keys(got))
	}
	for name, body := range want {
		if got[name] != body {
			t.Errorf("bundle[%q] = %q, want %q", name, got[name], body)
		}
	}
	if _, ok := got["usr/bin/ignored"]; ok {
		t.Error("unmatched file usr/bin/ignored leaked into the bundle")
	}
}

func TestRunAnchoredModules(t *testing.T) {
	// A "." keep-anchor drops the variable version dir, leaving a clean modules/.
	initrd := cpioBytes(t, true,
		regRec("usr/lib/modules/6.12.86+deb13-armmp/modules.dep", "deps"),
		regRec("usr/lib/modules/6.12.86+deb13-armmp/kernel/net/e1000.ko", "ko"),
	)
	srv := bundleServer(t, map[string][]byte{"initrd.gz": initrd})
	cfg := `{"sources": [{"url": "` + srv.URL + `/initrd.gz", "archive": true,
		"files": {"usr/lib/modules/*/./**": "modules/"}}]}`

	out := filepath.Join(t.TempDir(), "boot.tgz")
	if err := Run(context.Background(), writeConfig(t, cfg), out, t.TempDir(), false); err != nil {
		t.Fatalf("run: %v", err)
	}
	want := map[string]string{
		"modules/modules.dep":         "deps",
		"modules/kernel/net/e1000.ko": "ko",
	}
	got := extractBundle(t, out)
	if len(got) != len(want) {
		t.Fatalf("bundle = %v, want %v", keys(got), keys(want))
	}
	for name, body := range want {
		if got[name] != body {
			t.Errorf("bundle[%q] = %q, want %q", name, got[name], body)
		}
	}
}

func TestRunDeterministic(t *testing.T) {
	srv := bundleServer(t, map[string][]byte{
		"vmlinuz": []byte("KERNEL"),
		"initrd":  cpioBytes(t, false, regRec("usr/lib/modules/6.12/x.ko", "ko")),
	})
	cfg := `{"sources": [
		{"url": "` + srv.URL + `/vmlinuz", "dst": "vmlinuz"},
		{"url": "` + srv.URL + `/initrd", "archive": true, "files": {"usr/lib/modules/**": "lib/modules/"}}
	]}`
	cfgPath := writeConfig(t, cfg)
	cacheDir := t.TempDir()

	read := func() []byte {
		out := filepath.Join(t.TempDir(), "boot.tgz")
		if err := Run(context.Background(), cfgPath, out, cacheDir, false); err != nil {
			t.Fatalf("run: %v", err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read bundle: %v", err)
		}
		return b
	}
	if a, b := read(), read(); !bytes.Equal(a, b) {
		t.Errorf("bundle is not byte-for-byte reproducible (%d vs %d bytes)", len(a), len(b))
	}
}

func TestRunCollision(t *testing.T) {
	srv := bundleServer(t, map[string][]byte{"a": []byte("1"), "b": []byte("2")})
	cfg := `{"sources": [
		{"url": "` + srv.URL + `/a", "dst": "vmlinuz"},
		{"url": "` + srv.URL + `/b", "dst": "vmlinuz"}
	]}`
	err := Run(context.Background(), writeConfig(t, cfg), filepath.Join(t.TempDir(), "o.tgz"), t.TempDir(), false)
	if err == nil || !strings.Contains(err.Error(), "duplicate output path") {
		t.Fatalf("err = %v, want a duplicate-output-path error", err)
	}
}

func TestAddArchiveMultiMatchNonDirDst(t *testing.T) {
	data := cpioBytes(t, false,
		regRec("mods/a.ko", "a"),
		regRec("mods/b.ko", "b"),
	)
	src := Source{URL: "x", Archive: true, Files: map[string]string{"mods/*.ko": "only.ko"}}
	err := addArchive(src, writeTemp(t, data), map[string]entry{})
	if err == nil || !strings.Contains(err.Error(), "multiple entries") {
		t.Fatalf("err = %v, want a multiple-entries error", err)
	}
}

// symRec builds a symlink cpio record.
func symRec(name, target string) cpio.Record {
	r := regRec(name, target)
	r.Mode = 0o777 | cpio.FileTypeSymbolicLink
	return r
}

func TestBundleTree(t *testing.T) {
	su := regRec("root/bin/su", "su")
	su.Mode, su.UID, su.GID = 0o4755|cpio.FileTypeRegular, 1, 2
	base := writeTemp(t, cpioBytes(t, false,
		dirRec("root"), dirRec("root/bin"), dirRec("root/empty"), su, symRec("root/lib", "usr/lib"),
		symRec("vmlinuz", "vmlinuz-6"), regRec("vmlinuz-6", "kernel")))
	extra := writeTemp(t, cpioBytes(t, false, dirRec("bin"), regRec("bin/sh", "sh")))
	cfg := &Config{Sources: []Source{
		// The symlink that matches vmlinuz* is not taken for the file vmlinuz.
		{URL: base, Archive: true, Files: map[string]string{"root/**": "root/", "vmlinuz*": "vmlinuz"}},
		{URL: extra, Archive: true, Files: map[string]string{"**": "root/"}},
	}}
	out := filepath.Join(t.TempDir(), "out.tgz")
	if err := Bundle(context.Background(), cfg, out, t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := readArchive(out, func(e archiveEntry) error {
		got = append(got, fmt.Sprintf("%c %04o %d:%d %s %s%s", e.typ, e.mode, e.uid, e.gid, e.name, e.link, e.content))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"5 0755 0:0 root/bin ",
		"0 0644 0:0 root/bin/sh sh",
		"0 4755 1:2 root/bin/su su",
		"5 0755 0:0 root/empty ",
		"2 0777 0:0 root/lib usr/lib",
		"0 0644 0:0 vmlinuz kernel",
	}
	if !slices.Equal(got, want) {
		t.Errorf("bundle:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestBundleMergesSources(t *testing.T) {
	base := writeTemp(t, cpioBytes(t, false,
		symRec("lib", "usr/lib"), dirRec("usr"), dirRec("usr/lib"), regRec("usr/lib/a", "base"), regRec("etc/hosts", "base")))
	extra := writeTemp(t, tarBytes(t, false, map[string]string{"lib/": "", "lib/a": "extra", "lib/b": "extra"}))
	build := func(replace bool) (map[string]string, error) {
		out := filepath.Join(t.TempDir(), "out.tgz")
		all := map[string]string{"**": "/"}
		err := Bundle(context.Background(), &Config{Sources: []Source{
			{URL: base, Archive: true, Files: all},
			{URL: extra, Archive: true, Files: all, Replace: replace},
		}}, out, t.TempDir(), false)
		if err != nil {
			return nil, err
		}
		got := map[string]string{}
		return got, readArchive(out, func(e archiveEntry) error {
			got[e.name] = string(e.content)
			return nil
		})
	}
	if _, err := build(false); err == nil || !strings.Contains(err.Error(), `duplicate output path "usr/lib/a"`) {
		t.Errorf("without replace: error = %v, want a duplicate output path", err)
	}
	got, err := build(true)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"usr/lib/a": "extra", "usr/lib/b": "extra", "etc/hosts": "base"} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
}

func TestAddArchiveHardLinks(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for _, h := range []tar.Header{
		{Typeflag: tar.TypeReg, Name: "./bin/perl5", Mode: 0o755, Size: 4},
		{Typeflag: tar.TypeLink, Name: "./bin/perl", Linkname: "./bin/perl5"},
	} {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte("perl")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	local := writeTemp(t, raw.Bytes())
	for _, files := range []map[string]string{{"bin/*": "out/"}, {"bin/perl": "out/perl"}} {
		out := map[string]entry{}
		if err := addArchive(Source{Archive: true, Files: files}, local, out); err != nil {
			t.Fatal(err)
		}
		if e := out["out/perl"]; e.typ != tar.TypeReg || string(e.content) != "perl" || e.mode != 0o755 {
			t.Errorf("%v: out/perl = %+v, want a copy of perl5", files, e)
		}
	}
}

func TestWriteBundleUnderSymlink(t *testing.T) {
	err := writeBundle(filepath.Join(t.TempDir(), "out.tgz"), map[string]entry{
		"lib":   {typ: tar.TypeSymlink, link: "usr/lib"},
		"lib/x": {typ: tar.TypeReg},
	})
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("error = %v, want not a directory", err)
	}
}

func TestAddArchiveOnlyDirectories(t *testing.T) {
	data := cpioBytes(t, false, dirRec("mods"), dirRec("mods/6.12"))
	src := Source{URL: "x", Archive: true, Files: map[string]string{"mods/**": "modules/"}}
	err := addArchive(src, writeTemp(t, data), map[string]entry{})
	if err == nil || !strings.Contains(err.Error(), "matched no files") {
		t.Errorf("error = %v, want matched no files", err)
	}
}

func TestAddArchiveUnmatchedGlob(t *testing.T) {
	data := cpioBytes(t, false, regRec("usr/lib/modules/7.0/vmlinuz", "k"))
	src := Source{URL: "x", Archive: true, Files: map[string]string{
		"usr/lib/modules/*/vmlinuz": "vmlinuz",
		"boot/vmlinux-*":            "vmlinux",
	}}
	err := addArchive(src, writeTemp(t, data), map[string]entry{})
	if err == nil || !strings.Contains(err.Error(), `"boot/vmlinux-*" matched no files`) {
		t.Fatalf("err = %v, want an unmatched-glob error", err)
	}
}

func TestLoadConfigValidation(t *testing.T) {
	cases := map[string]string{
		"missing url":      `{"sources": [{"dst": "vmlinuz"}]}`,
		"archive no files": `{"sources": [{"url": "u", "archive": true}]}`,
		"plain no dst":     `{"sources": [{"url": "u"}]}`,
		"plain with files": `{"sources": [{"url": "u", "dst": "v", "files": {"a": "b"}}]}`,
		"empty":            `{"sources": []}`,
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(writeConfig(t, cfg)); err == nil {
				t.Errorf("loadConfig accepted invalid config %q", cfg)
			}
		})
	}
}

func keys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}
