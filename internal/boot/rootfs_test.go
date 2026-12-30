package boot

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// diskHead returns the first 2 KiB of an image with magic at off.
func diskHead(off int, magic string) []byte {
	b := make([]byte, 2048)
	copy(b[off:], magic)
	return b
}

func qcow2Head(version uint32, backing, features uint64) []byte {
	b := diskHead(0, "QFI\xfb")
	binary.BigEndian.PutUint32(b[4:], version)
	binary.BigEndian.PutUint64(b[8:], backing)
	binary.BigEndian.PutUint64(b[72:], features)
	return b
}

func TestResolveRootFSLocal(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tree, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"qcow2":    qcow2Head(3, 512, 0), // a local image may have a backing file
		"squashfs": diskHead(0, "hsqs"),
		"ext4":     diskHead(1024+56, "\x53\xef"),
		"disk":     diskHead(510, "\x55\xaa"),
		"tar":      makeTarGz(t, map[string]string{"etc/os-release": "ID=x"}),
		"other":    []byte("something else"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	realTree, err := filepath.EvalSymlinks(tree)
	if err != nil {
		t.Fatal(err)
	}

	for name, wantFormat := range map[string]string{"qcow2": "qcow2", "squashfs": "raw", "ext4": "raw", "disk": "raw"} {
		got, err := ResolveRootFS(t.Context(), filepath.Join(dir, name), false, t.TempDir())
		if err != nil || got.Format != wantFormat || filepath.Base(got.Image) != name || got.Dir != "" {
			t.Errorf("%s: %+v, %v; want an image of format %s", name, got, err, wantFormat)
		}
	}
	for _, name := range []string{"tree", "link"} {
		got, err := ResolveRootFS(t.Context(), filepath.Join(dir, name), false, t.TempDir())
		if err != nil || got != (RootFS{Dir: realTree}) {
			t.Errorf("%s: %+v, %v; want the directory %s", name, got, err, realTree)
		}
	}
	got, err := ResolveRootFS(t.Context(), filepath.Join(dir, "tar"), false, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(got.Dir, "etc/os-release")); err != nil || string(b) != "ID=x" {
		t.Errorf("os-release = %q, %v", b, err)
	}
	for name, want := range map[string]string{"other": "not a disk image", "missing": "no such file"} {
		if _, err := ResolveRootFS(t.Context(), filepath.Join(dir, name), false, t.TempDir()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want one with %q", name, err, want)
		}
	}
}

func TestResolveRootFSURL(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("QEMU_TEST_CACHE", cacheDir)
	blobs := map[string][]byte{
		"/tar":     makeTarGz(t, map[string]string{"etc/os-release": "ID=1"}),
		"/plain":   qcow2Head(3, 0, 0),
		"/backing": qcow2Head(2, 512, 0),
		"/data":    qcow2Head(3, 0, 4),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(blobs[r.URL.Path])
	}))
	defer srv.Close()

	if got, err := ResolveRootFS(t.Context(), srv.URL+"/plain", false, ""); err != nil || got.Format != "qcow2" {
		t.Errorf("plain: %+v, %v; want a qcow2 image", got, err)
	}
	for _, name := range []string{"/backing", "/data"} {
		if _, err := ResolveRootFS(t.Context(), srv.URL+name, false, ""); err == nil || !strings.Contains(err.Error(), "another file on the host") {
			t.Errorf("%s: error = %v, want a refusal", name, err)
		}
	}

	resolve := func(refresh bool) (string, string) {
		t.Helper()
		got, err := ResolveRootFS(context.Background(), srv.URL+"/tar", refresh, "")
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(got.Dir, "etc/os-release"))
		if err != nil {
			t.Fatal(err)
		}
		return got.Dir, string(b)
	}
	dir, _ := resolve(false)
	// A guest may be using the tree, so an unchanged one stays in place.
	inUse := filepath.Join(dir, "in-use")
	if err := os.WriteFile(inUse, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, id := resolve(true); id != "ID=1" {
		t.Errorf("os-release = %q", id)
	}
	if _, err := os.Stat(inUse); err != nil {
		t.Errorf("an unchanged tree was extracted again: %v", err)
	}
	blobs["/tar"] = makeTarGz(t, map[string]string{"etc/os-release": "ID=2"})
	if _, id := resolve(true); id != "ID=2" {
		t.Errorf("os-release after a change = %q, want ID=2", id)
	}
	if des, err := filepath.Glob(filepath.Join(cacheDir, "extract-*")); err != nil || len(des) != 0 {
		t.Errorf("left temp dirs %v, %v", des, err)
	}
}
