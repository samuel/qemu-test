package cache

import (
	"archive/tar"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// writeTar writes a tar of the given entries, each file holding its own name.
func writeTar(t *testing.T, hdrs ...tar.Header) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.tar")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for _, h := range hdrs {
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(h.Name))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(h.Name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := firstErr(tw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	return p
}

func file(name string, mode int64) tar.Header {
	return tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode}
}

func symlink(name, target string) tar.Header {
	return tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777}
}

func TestExtractArchive(t *testing.T) {
	dest := t.TempDir()
	err := ExtractArchive(writeTar(t,
		tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755},
		tar.Header{Typeflag: tar.TypeDir, Name: "./tmp/", Mode: 0o1777},
		file("/bin/su", 0o4755),
		file("etc/shadow", 0),
		tar.Header{Typeflag: tar.TypeLink, Name: "bin/su2", Linkname: "bin/su"},
		symlink("usr/lib/libc.so", "libc.so.1"),
		symlink("etc/mtab", "/proc/mounts"),
		tar.Header{Typeflag: tar.TypeFifo, Name: "fifo"},
	), dest)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{
		"tmp":        fs.ModeDir | fs.ModeSticky | 0o777,
		"bin/su":     fs.ModeSetuid | 0o755,
		"bin/su2":    fs.ModeSetuid | 0o755,
		"etc/shadow": 0o600,
	} {
		st, err := os.Lstat(filepath.Join(dest, name))
		if err != nil {
			t.Error(err)
		} else if st.Mode() != want {
			t.Errorf("%s: mode %v, want %v", name, st.Mode(), want)
		}
	}
	for name, want := range map[string]string{"usr/lib/libc.so": "libc.so.1", "etc/mtab": "/proc/mounts"} {
		if got, err := os.Readlink(filepath.Join(dest, name)); err != nil || got != want {
			t.Errorf("readlink %s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(dest, "fifo")); err == nil {
		t.Error("the fifo was extracted")
	}
}

func TestExtractArchiveContained(t *testing.T) {
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("safe"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		entries []tar.Header
		wantErr bool
	}{
		{"dot dot", []tar.Header{file("../victim", 0o644)}, true},
		{"under an absolute symlink", []tar.Header{symlink("d", outside), file("d/victim", 0o644)}, true},
		{"under a relative symlink", []tar.Header{symlink("d", "../../../../../.."+outside), file("d/victim", 0o644)}, true},
		{"directory over a symlink", []tar.Header{
			symlink("d", outside), {Typeflag: tar.TypeDir, Name: "d/sub/", Mode: 0o755},
		}, true},
		{"hard link to a file outside", []tar.Header{
			{Typeflag: tar.TypeLink, Name: "x", Linkname: "../victim"},
		}, true},
		{"file over a symlink", []tar.Header{symlink("x", victim), file("x", 0o644)}, false},
		{"hard link to a symlink", []tar.Header{
			symlink("l", victim), {Typeflag: tar.TypeLink, Name: "x", Linkname: "l"}, file("x", 0o644),
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ExtractArchive(writeTar(t, tc.entries...), t.TempDir())
			if (err != nil) != tc.wantErr {
				t.Errorf("error = %v, want error: %v", err, tc.wantErr)
			}
			if got, err := os.ReadFile(victim); err != nil || string(got) != "safe" {
				t.Errorf("the file outside is now %q, %v", got, err)
			}
			if files, err := os.ReadDir(outside); err != nil || len(files) != 1 {
				t.Errorf("the directory outside has %d files, %v; want 1", len(files), err)
			}
		})
	}
}

func TestExtractArchiveAtomicRemovesEscapingLinks(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	dest := filepath.Join(work, "bundle")
	err := ExtractArchiveAtomic(writeTar(t,
		file("vmlinuz-6", 0o644),
		symlink("good", "vmlinuz-6"),
		symlink("missing", "none"),
		symlink("vmlinuz", outside),
		symlink("sub/up", "../../x"),
		symlink("dangling", "/nonexistent"),
		symlink(".extracted", outside),
	), dest, work)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"good": true, "missing": true, "vmlinuz": false, "sub/up": false, "dangling": false, ".extracted": true,
	} {
		if _, err := os.Lstat(filepath.Join(dest, name)); (err == nil) != want {
			t.Errorf("%s: lstat error = %v, want present: %v", name, err, want)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "secret" {
		t.Errorf("the file outside is now %q, %v", got, err)
	}
}
