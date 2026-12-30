package builder

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/cpio"
)

// describe returns one line per record: mode, links, name, and content.
func describe(t *testing.T, archive []byte) []string {
	t.Helper()
	recs, err := cpio.ReadAll(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("cpio.ReadAll: %v", err)
	}
	var lines []string
	for i, r := range recs {
		if r.MTime != 0 || r.UID != 0 || r.GID != 0 || int(r.Ino) != i {
			t.Errorf("%s: MTime %d, UID %d, GID %d, Ino %d; want 0, 0, 0, %d", r.Name, r.MTime, r.UID, r.GID, r.Ino, i)
		}
		content, err := io.ReadAll(r.Reader)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		lines = append(lines, fmt.Sprintf("%06o %d %s %q", r.Mode, r.NLink, r.Name, content))
	}
	return lines
}

func build(t *testing.T, layers ...[]Entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := BuildInitramfs(&buf, layers...); err != nil {
		t.Fatalf("BuildInitramfs: %v", err)
	}
	return buf.Bytes()
}

func TestBuildInitramfs(t *testing.T) {
	src := filepath.Join(t.TempDir(), "guest.test")
	if err := os.WriteFile(src, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	image := []Entry{
		{Name: "init", Mode: fs.ModeSymlink | 0o777, Link: "sbin/init"},
		{Name: "tmp", Mode: fs.ModeDir | fs.ModeSticky | 0o777},
		{Name: "etc-x", Mode: 0o600, Data: []byte{}},
		{Name: "usr/bin/su", Mode: fs.ModeSetuid | 0o755, Data: []byte("su")},
	}
	files := []Entry{
		{Name: "tests", Mode: 0o755, Src: src},
		{Name: "/init", Mode: 0o755, Data: []byte("INIT\x00\x01")},
		{Name: "etc/a", Mode: fs.ModeSymlink | 0o755, Link: "/usr/a"},
	}
	want := []string{
		`040755 2 etc ""`,
		`100600 1 etc-x ""`,
		`120777 1 etc/a "/usr/a"`,
		`100755 1 init "INIT\x00\x01"`,
		`100755 1 tests "binary"`,
		`041777 2 tmp ""`,
		`040755 2 usr ""`,
		`040755 2 usr/bin ""`,
		`104755 1 usr/bin/su "su"`,
	}
	archive := build(t, image, files)
	if got := describe(t, archive); !slices.Equal(got, want) {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	slices.Reverse(image)
	slices.Reverse(files)
	if !bytes.Equal(archive, build(t, image, files)) {
		t.Error("the output depends on the order of the entries")
	}
}

func TestBuildInitramfsErrors(t *testing.T) {
	file := func(name string) Entry { return Entry{Name: name, Mode: 0o644, Data: []byte{}} }
	for _, tc := range []struct {
		name   string
		layers [][]Entry
		want   string
	}{
		{"duplicate", [][]Entry{{file("init"), file("/init")}}, "duplicate"},
		{"under a file", [][]Entry{{file("a/b/c")}, {file("a")}}, "not a directory"},
		{"under a symlink of the same layer", [][]Entry{{{Name: "lib", Mode: fs.ModeSymlink, Link: "usr/lib"}, file("lib/x")}}, "not a directory"},
		{"symlink over a directory", [][]Entry{{file("lib/x")}, {{Name: "lib", Mode: fs.ModeSymlink, Link: "usr/lib"}}}, "not a directory"},
		{"same path through a symlink", [][]Entry{{{Name: "lib", Mode: fs.ModeSymlink, Link: "usr/lib"}}, {file("lib/x"), file("usr/lib/x")}}, "duplicate"},
		{"symlink loop", [][]Entry{{{Name: "a", Mode: fs.ModeSymlink, Link: "a"}}, {file("a/x")}}, "too many symlinks"},
		{"escape", [][]Entry{{file("../x")}}, "invalid"},
		{"root", [][]Entry{{file("/")}}, "invalid"},
		{"missing source", [][]Entry{{{Name: "a", Src: filepath.Join(t.TempDir(), "none")}}}, "no such file"},
		{"special file", [][]Entry{{{Name: "a", Mode: fs.ModeNamedPipe}}}, "unsupported file type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := BuildInitramfs(io.Discard, tc.layers...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want one with %q", err, tc.want)
			}
		})
	}
}

func TestMergeLayersFollowsLinks(t *testing.T) {
	link := func(name, target string) Entry { return Entry{Name: name, Mode: fs.ModeSymlink | 0o777, Link: target} }
	file := func(name string) Entry { return Entry{Name: name, Mode: 0o644, Data: []byte{}} }
	dir := func(name string) Entry { return Entry{Name: name, Mode: fs.ModeDir | 0o755} }
	base := []Entry{
		link("lib", "usr/lib"), link("lib64", "/lib"), link("var/run", "../../../run"), link("root", "/"),
		link("etc/resolv.conf", "../run/resolv.conf"),
	}
	for _, tc := range []struct {
		add  Entry
		want string
	}{
		{file("lib/x"), "usr/lib/x"},
		{file("lib64/a/x"), "usr/lib/a/x"},
		{file("var/run/x"), "run/x"},
		{file("root/x"), "x"},
		{file("etc/resolv.conf"), "etc/resolv.conf"}, // replaces the symlink
		{dir("lib"), "usr/lib"},                      // keeps the symlink
		{dir("root"), ""},
	} {
		got, err := MergeLayers(base, []Entry{tc.add})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(got, func(e Entry) bool { return e.Mode.Type() != fs.ModeSymlink })
		var name string
		if i >= 0 {
			name = got[i].Name
		}
		if name != tc.want {
			t.Errorf("%s was placed at %q, want %q", tc.add.Name, name, tc.want)
		}
	}
}

func TestWalkTree(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "usr/lib/empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(tree, "usr/lib/libc.so.1")
	if err := os.WriteFile(lib, []byte("libc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lib, fs.ModeSetuid|0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"tree/usr/lib/libc.so": "libc.so.1",
		"tree/lib":             "usr/lib",
		"tree/abs":             "/nonexistent",
		"link":                 "tree",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	want := []string{
		`120777 1 abs "/nonexistent"`,
		`120777 1 lib "usr/lib"`,
		`040755 2 usr ""`,
		`040755 2 usr/lib ""`,
		`040755 2 usr/lib/empty ""`,
		`120777 1 usr/lib/libc.so "libc.so.1"`,
		`104755 1 usr/lib/libc.so.1 "libc"`,
	}
	// The second is a symlink to the tree.
	for _, root := range []string{tree, filepath.Join(dir, "link")} {
		entries, err := WalkTree(root)
		if err != nil {
			t.Fatal(err)
		}
		if got := describe(t, build(t, entries)); !slices.Equal(got, want) {
			t.Errorf("records of %s:\n%s\nwant:\n%s", root, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	if _, err := WalkTree(lib); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("WalkTree of a file: error = %v, want not a directory", err)
	}
}
