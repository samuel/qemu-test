package runner

import (
	"archive/tar"
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPackShare(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "testdata/hello.txt"), "hello", 0o640)
	if err := os.Symlink("testdata/hello.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "share.tar")
	n, err := packShare(dir, out)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil || int64(len(raw)) != n {
		t.Fatalf("tar is %d bytes (err %v), packShare said %d", len(raw), err, n)
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	got := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(tr)
		if hdr.Typeflag == tar.TypeSymlink {
			got[hdr.Name] = "link to " + hdr.Linkname // a symlink's mode varies by OS
			continue
		}
		got[hdr.Name] = fmt.Sprintf("%c %o %s", hdr.Typeflag, hdr.Mode&0o777, b.String())
	}
	want := map[string]string{
		"testdata":           "5 755 ",
		"testdata/hello.txt": "0 640 hello",
		"link":               "link to testdata/hello.txt",
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %q, want %q", name, got[name], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("entries %v, want %v", got, want)
	}
}

// copyOutDisk writes a copy-out disk holding entries, with a done record unless
// done is false.
func copyOutDisk(t *testing.T, entries map[string]string, done bool) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "copyout.img")
	if err := createCopyOutDisk(p); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		body := entries[name]
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg, ModTime: time.Unix(1700000000, 0)}
		if strings.HasSuffix(name, "/") {
			hdr = &tar.Header{Name: name, Mode: 0o755, Typeflag: tar.TypeDir}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // test file
	if _, err := f.WriteAt(buf.Bytes(), copyOutDataOffset); err != nil {
		t.Fatal(err)
	}
	if done {
		if _, err := f.WriteAt(fmt.Appendf(nil, "%s %d\n", copyOutDone, buf.Len()), copyOutDoneOffset); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func TestCopyOutShares(t *testing.T) {
	ro, rw := t.TempDir(), t.TempDir()
	shares := []Share{{HostPath: ro, GuestPath: "/pkg", ReadOnly: true}, {HostPath: rw, GuestPath: "/cover"}}

	disk := copyOutDisk(t, map[string]string{
		"share1/":           "",
		"share1/cover.out":  "mode: set\n",
		"share1/sub/prof":   "profile",
		"share1/empty-dir/": "",
	}, true)
	done, err := copyOutShares(disk, shares)
	if err != nil || !done {
		t.Fatalf("copyOutShares = %v, %v", done, err)
	}
	for name, want := range map[string]string{"cover.out": "mode: set\n", "sub/prof": "profile"} {
		b, err := os.ReadFile(filepath.Join(rw, name))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	if st, err := os.Stat(filepath.Join(rw, "cover.out")); err != nil || !st.ModTime().Equal(time.Unix(1700000000, 0)) {
		t.Errorf("cover.out mtime not kept (%v)", err)
	}
	if st, err := os.Stat(filepath.Join(rw, "empty-dir")); err != nil || !st.IsDir() {
		t.Errorf("empty-dir: %v", err)
	}

	t.Run("not done", func(t *testing.T) {
		disk := copyOutDisk(t, map[string]string{"share1/late": "x"}, false)
		if done, err := copyOutShares(disk, shares); err != nil || done {
			t.Fatalf("copyOutShares = %v, %v; want false, nil", done, err)
		}
		if _, err := os.Stat(filepath.Join(rw, "late")); err == nil {
			t.Error("extracted without a done record")
		}
	})

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rw, "escape")); err != nil {
		t.Fatal(err)
	}
	for name, entry := range map[string]string{
		"read-only share": "share0/file",
		"unknown tag":     "share9/file",
		"dot-dot":         "share1/../x",
		"host symlink":    "share1/escape/x",
	} {
		t.Run(name, func(t *testing.T) {
			disk := copyOutDisk(t, map[string]string{entry: "x"}, true)
			if _, err := copyOutShares(disk, shares); err == nil {
				t.Errorf("copyOutShares accepted %q", entry)
			}
		})
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote outside the share: %v", entries)
	}
	if entries, _ := os.ReadDir(ro); len(entries) != 0 {
		t.Errorf("wrote into a read-only share: %v", entries)
	}
}
