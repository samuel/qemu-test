package builder

import (
	"bytes"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
)

func openISO(t *testing.T, path string) filesystem.FileSystem {
	t.Helper()
	d, err := diskfs.Open(path, diskfs.WithOpenMode(diskfs.ReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() }) //nolint:errcheck // read-only
	fsys, err := d.GetFilesystem(0)
	if err != nil {
		t.Fatal(err)
	}
	if fsys.Type() != filesystem.TypeISO9660 {
		t.Fatalf("filesystem type %v, want ISO 9660", fsys.Type())
	}
	return fsys
}

// rawRecord is a directory record decoded by hand, for what go-diskfs does not
// expose: plain identifiers and Rock Ridge device numbers.
type rawRecord struct {
	plain        string
	name         string // from NM
	hasPN        bool
	major, minor uint32
}

// rawRecords decodes the records of the directory at block lba.
func rawRecords(t *testing.T, img []byte, lba uint32) []rawRecord {
	t.Helper()
	first := img[lba*isoBlock:]
	size := binary.LittleEndian.Uint32(first[10:]) // the "." record's data length
	data := img[lba*isoBlock : lba*isoBlock+size]
	var recs []rawRecord
	for i := 0; i < len(data); {
		n := int(data[i])
		if n == 0 {
			i = (i/isoBlock + 1) * isoBlock
			continue
		}
		r := data[i : i+n]
		idLen := int(r[32])
		rec := rawRecord{plain: string(r[33 : 33+idLen])}
		su := r[33+idLen+(idLen+1)%2:]
		for len(su) >= 4 && su[2] >= 4 && int(su[2]) <= len(su) {
			e := su[:su[2]]
			switch string(e[:2]) {
			case "NM":
				rec.name = string(e[5:])
			case "PN":
				rec.hasPN = true
				rec.major = binary.LittleEndian.Uint32(e[4:])
				rec.minor = binary.LittleEndian.Uint32(e[12:])
			}
			su = su[len(e):]
		}
		recs = append(recs, rec)
		i += n
	}
	return recs
}

func TestWriteISO(t *testing.T) {
	dir := t.TempDir()
	big := bytes.Repeat([]byte("x"), isoBlock+1)
	src := filepath.Join(dir, "big")
	if err := os.WriteFile(src, big, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "root.iso")
	img := ISOImage{
		Files: []ImageFile{
			{Name: "sbin/init", Data: []byte("init"), Mode: 0o755},
			{Name: "etc/boot.conf", Data: []byte("boot\n"), Mode: 0o644},
			{Name: "bsd", Src: src, Mode: 0o644},
			{Name: "usr/lib/libc.so.104.0", Data: []byte("libc"), Mode: 0o444},
			{Name: "test-args.txt", Data: []byte("-test.v"), Mode: 0o644},
			{Name: "test_args.txt", Data: []byte("other"), Mode: 0o644},
			{Name: "empty", Data: []byte{}, Mode: 0o600},
		},
		Dirs:    []string{"tmp", "/Users"},
		Devices: []DeviceNode{{Name: "dev/null", Major: 2, Minor: 2, Mode: 0o666}},
		ModTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	extents, err := WriteISO(out, img)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw)%isoBlock != 0 {
		t.Errorf("image size %d is not a multiple of %d", len(raw), isoBlock)
	}
	if !bytes.Equal(raw[:isoSystemBlocks*isoBlock], make([]byte, isoSystemBlocks*isoBlock)) {
		t.Error("system area is not zero")
	}

	fsys := openISO(t, out)
	for _, f := range img.Files {
		if got := readImageFile(t, fsys, "/"+f.Name); got != string(f.Data) && f.Src == "" {
			t.Errorf("/%s = %q, want %q", f.Name, got, f.Data)
		}
	}
	if got := readImageFile(t, fsys, "/bsd"); got != string(big) {
		t.Errorf("/bsd is %d bytes, want %d", len(got), len(big))
	}

	modes := map[string]fs.FileMode{}
	locations := map[string]uint32{}
	var walk func(string)
	walk = func(p string) {
		entries, err := fsys.ReadDir(p)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", p, err)
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			name := e.Name()
			if p != "." {
				name = p + "/" + name
			}
			modes[name] = info.Mode()
			if st, ok := info.Sys().(*iso9660.StatT); ok {
				locations[name] = st.Location
			}
			if info.IsDir() {
				walk(name)
			}
		}
	}
	walk(".")
	for name, want := range map[string]fs.FileMode{
		"sbin/init":             0o755,
		"etc/boot.conf":         0o644,
		"usr/lib/libc.so.104.0": 0o444,
		"empty":                 0o600,
		"tmp":                   fs.ModeDir | 0o755,
		"Users":                 fs.ModeDir | 0o755,
		"dev/null":              fs.ModeDevice | fs.ModeCharDevice | 0o666,
	} {
		if got := modes[name]; got != want {
			t.Errorf("mode of %s = %v, want %v", name, got, want)
		}
	}
	for name, lba := range extents {
		if name == "empty" {
			continue
		}
		if locations[name] != lba {
			t.Errorf("extent of %s = %d, image says %d", name, lba, locations[name])
		}
	}

	// Plain names, for readers without Rock Ridge such as the OpenBSD loader.
	plain := map[string]string{}
	for _, r := range rawRecords(t, raw, locations["etc"]) {
		plain[r.name] = r.plain
	}
	for _, r := range rawRecords(t, raw, rootExtent(raw)) {
		plain[r.name] = r.plain
	}
	for name, want := range map[string]string{
		"boot.conf":     "BOOT.CONF;1",
		"bsd":           "BSD.;1",
		"test-args.txt": "TEST_ARGS.TXT;1",
		"test_args.txt": "TEST_ARGS_1.TXT;1",
		"Users":         "USERS",
	} {
		if plain[name] != want {
			t.Errorf("plain name of %s = %q, want %q", name, plain[name], want)
		}
	}

	var found bool
	for _, r := range rawRecords(t, raw, locations["dev"]) {
		if r.name == "null" {
			found = true
			if !r.hasPN || r.major != 2 || r.minor != 2 {
				t.Errorf("dev/null PN = %v %d,%d, want 2,2", r.hasPN, r.major, r.minor)
			}
		}
	}
	if !found {
		t.Error("dev/null not found")
	}

	again := filepath.Join(dir, "again.iso")
	if _, err := WriteISO(again, img); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(again); err != nil || !bytes.Equal(b, raw) {
		t.Errorf("a second build differs (err %v)", err)
	}
}

// rootExtent returns the root directory's block from the primary volume
// descriptor.
func rootExtent(img []byte) uint32 {
	return binary.LittleEndian.Uint32(img[isoSystemBlocks*isoBlock+156+2:])
}

func TestWriteISOErrors(t *testing.T) {
	cases := []struct {
		name    string
		img     ISOImage
		wantErr string
	}{
		{"too deep", ISOImage{Dirs: []string{"a/b/c/d/e/f/g/h/i"}}, "levels deep"},
		{"duplicate", ISOImage{Files: []ImageFile{{Name: "a", Data: []byte{}}, {Name: "/a", Data: []byte{}}}}, "twice"},
		{"under a file", ISOImage{Files: []ImageFile{{Name: "a", Data: []byte{}}, {Name: "a/b", Data: []byte{}}}}, "not a directory"},
		{"long name", ISOImage{Dirs: []string{strings.Repeat("n", maxRRName+1)}}, "longer"},
	}
	for _, c := range cases {
		_, err := WriteISO(filepath.Join(t.TempDir(), "x.iso"), c.img)
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: error = %v, want one mentioning %q", c.name, err, c.wantErr)
		}
	}
}

func TestPlainName(t *testing.T) {
	cases := []struct {
		name string
		file bool
		n    int
		want string
	}{
		{"boot.conf", true, 0, "BOOT.CONF;1"},
		{"bsd", true, 0, "BSD.;1"},
		{"libc.so.104.0", true, 0, "LIBC_SO_104.0;1"},
		{"test-args.txt", true, 1, "TEST_ARGS_1.TXT;1"},
		{"some.dir", false, 0, "SOME_DIR"},
		{strings.Repeat("a", 40) + ".txt", true, 0, strings.Repeat("A", 27) + ".TXT;1"},
		{strings.Repeat("a", 40), false, 2, strings.Repeat("A", 29) + "_2"},
	}
	for _, c := range cases {
		if got := plainName(c.name, c.file, c.n); got != c.want {
			t.Errorf("plainName(%q, %v, %d) = %q, want %q", c.name, c.file, c.n, got, c.want)
		}
	}
}

func TestComparePlain(t *testing.T) {
	// ISO 9660 compares the names, padded with spaces, before the extensions.
	if comparePlain("A.Z;1", "AB.A;1") >= 0 {
		t.Error(`"A.Z" should sort before "AB.A"`)
	}
	if comparePlain("A.B;1", "A.A;1") <= 0 {
		t.Error(`"A.B" should sort after "A.A"`)
	}
	if comparePlain("ETC", "ETC") != 0 {
		t.Error(`"ETC" should equal itself`)
	}
}
