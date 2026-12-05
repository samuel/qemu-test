package builder

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// DeviceNode is a character device to place in an ISO image.
type DeviceNode struct {
	Name         string      // slash-separated path in the image
	Major, Minor uint32      // device number
	Mode         fs.FileMode // permission bits
}

// ISOImage is the content of a Rock Ridge ISO 9660 image.
type ISOImage struct {
	Files   []ImageFile
	Dirs    []string // directories to create even when empty
	Devices []DeviceNode
	// ModTime is the volume's and every entry's timestamp.
	ModTime time.Time
}

// WriteISO writes img to out as an ISO 9660 image with Rock Ridge extensions
// (names, modes, and device numbers). The plain ISO 9660 names keep up to 30
// characters (level 2), upper-cased, so a reader without Rock Ridge, such as a
// boot loader, still finds a file like etc/boot.conf by its name. The 16-block
// system area is left zero for the caller. It returns the first block of each
// file's data by image path.
func WriteISO(out string, img ISOImage) (map[string]uint32, error) {
	root, err := isoTree(img)
	if err != nil {
		return nil, err
	}
	l := layoutISO(root)

	f, err := os.Create(out)
	if err != nil {
		return nil, err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	if err := l.write(w, img.ModTime); err != nil {
		_ = f.Close() //nolint:errcheck // the write error is the one to report
		return nil, fmt.Errorf("write %s: %w", out, err)
	}
	if err := w.Flush(); err != nil {
		_ = f.Close() //nolint:errcheck // the flush error is the one to report
		return nil, fmt.Errorf("write %s: %w", out, err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	extents := make(map[string]uint32, len(l.files))
	for _, n := range l.files {
		extents[n.path] = n.extent
	}
	return extents, nil
}

const (
	// isoSystemBlocks is the system area before the volume descriptors.
	isoSystemBlocks = 16
	// maxRRName bounds a Rock Ridge name so a directory record, with its PX,
	// PN, and NM entries, fits in 255 bytes without continuation areas.
	maxRRName = 120
	// maxPlainName is the level 2 limit on a plain name, excluding ";1".
	maxPlainName = 30
)

type isoKind int

const (
	isoDir isoKind = iota
	isoFile
	isoDevice
)

// isoNode is a directory, file, or device in the image tree.
type isoNode struct {
	kind     isoKind
	name     string // Rock Ridge name; "" for the root
	path     string // image path
	plain    string // plain ISO 9660 identifier
	mode     fs.FileMode
	file     ImageFile
	size     int64
	dev      DeviceNode
	parent   *isoNode
	children []*isoNode

	extent uint32 // first block of the data, or of a directory's records
	blocks uint32 // directory: blocks of records
	number int    // directory: path table number, from 1
}

// isoTree builds the image tree from img, creating parent directories.
func isoTree(img ISOImage) (*isoNode, error) {
	root := &isoNode{kind: isoDir, mode: 0o755}
	nodes := map[string]*isoNode{"": root}
	var add func(p string, kind isoKind) (*isoNode, error)
	add = func(p string, kind isoKind) (*isoNode, error) {
		p = strings.Trim(path.Clean("/"+p), "/")
		if n, ok := nodes[p]; ok {
			switch {
			case kind != isoDir:
				return nil, fmt.Errorf("ISO path %s added twice", p)
			case n.kind != isoDir:
				return nil, fmt.Errorf("ISO path %s is not a directory", p)
			}
			return n, nil
		}
		if depth := strings.Count(p, "/") + 1; depth > maxISODepth {
			return nil, fmt.Errorf("ISO path %s is %d levels deep (max %d)", p, depth, maxISODepth)
		}
		name := path.Base(p)
		if len(name) > maxRRName {
			return nil, fmt.Errorf("ISO name %s is longer than %d bytes", name, maxRRName)
		}
		parent, err := add(path.Dir(p), isoDir)
		if err != nil {
			return nil, err
		}
		n := &isoNode{kind: kind, name: name, path: p, mode: 0o755, parent: parent}
		parent.children = append(parent.children, n)
		nodes[p] = n
		return n, nil
	}
	for _, d := range img.Dirs {
		if _, err := add(d, isoDir); err != nil {
			return nil, err
		}
	}
	for _, f := range img.Files {
		n, err := add(f.Name, isoFile)
		if err != nil {
			return nil, err
		}
		if n.size, err = f.size(); err != nil {
			return nil, err
		}
		if n.size > math.MaxUint32 {
			return nil, fmt.Errorf("ISO file %s is larger than 4 GiB", f.Name)
		}
		n.file, n.mode = f, f.Mode.Perm()
	}
	for _, d := range img.Devices {
		n, err := add(d.Name, isoDevice)
		if err != nil {
			return nil, err
		}
		n.dev, n.mode = d, d.Mode.Perm()
	}
	assignPlainNames(root)
	return root, nil
}

// assignPlainNames gives every node a plain identifier unique in its directory
// and sorts each directory's children by it, as ISO 9660 requires.
func assignPlainNames(dir *isoNode) {
	used := map[string]bool{}
	slices.SortFunc(dir.children, func(a, b *isoNode) int { return strings.Compare(a.name, b.name) })
	for _, n := range dir.children {
		for i := 0; ; i++ {
			n.plain = plainName(n.name, n.kind != isoDir, i)
			if !used[n.plain] {
				used[n.plain] = true
				break
			}
		}
		if n.kind == isoDir {
			assignPlainNames(n)
		}
	}
	slices.SortFunc(dir.children, func(a, b *isoNode) int { return comparePlain(a.plain, b.plain) })
}

// plainName returns the plain ISO 9660 identifier for name: upper-cased
// d-characters, one dot and a ";1" version for a file, at most 30 characters
// before the version. A nonzero n adds a suffix to make it unique.
func plainName(name string, file bool, n int) string {
	base, ext := name, ""
	if file {
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			base, ext = name[:i], name[i+1:]
		}
	}
	base, ext = dChars(base), dChars(ext)
	suffix := ""
	if n > 0 {
		suffix = fmt.Sprintf("_%d", n)
	}
	limit := maxPlainName
	if !file {
		limit++ // a directory identifier has no dot
	}
	ext = ext[:min(len(ext), limit/2)]
	room := limit - len(ext) - len(suffix)
	base = base[:min(len(base), room)] + suffix
	if !file {
		return base
	}
	return base + "." + ext + ";1"
}

// dChars upper-cases s and replaces anything but A-Z, 0-9, and _ with _.
func dChars(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		}
		return '_'
	}, s)
}

// comparePlain orders plain identifiers as ISO 9660 does: by name, then
// extension, each padded with spaces.
func comparePlain(a, b string) int {
	split := func(s string) (string, string) {
		s, _, _ = strings.Cut(s, ";")
		name, ext, _ := strings.Cut(s, ".")
		return name, ext
	}
	an, ae := split(a)
	bn, be := split(b)
	pad := func(x, y string) (string, string) {
		n := max(len(x), len(y))
		return x + strings.Repeat(" ", n-len(x)), y + strings.Repeat(" ", n-len(y))
	}
	an, bn = pad(an, bn)
	ae, be = pad(ae, be)
	return cmp.Or(strings.Compare(an, bn), strings.Compare(ae, be))
}

// isoLayout is the block layout of an image.
type isoLayout struct {
	dirs       []*isoNode // in path table order
	files      []*isoNode // in data order
	pathBlocks uint32     // blocks of each path table
	pathSize   uint32     // bytes of each path table
	lPath      uint32     // first block of the little-endian path table
	mPath      uint32     // first block of the big-endian path table
	total      uint32     // blocks in the image
}

func layoutISO(root *isoNode) *isoLayout {
	l := &isoLayout{}
	// Path table order: breadth first, each directory's children sorted.
	queue := []*isoNode{root}
	for len(queue) != 0 {
		d := queue[0]
		queue = queue[1:]
		d.number = len(l.dirs) + 1
		l.dirs = append(l.dirs, d)
		for _, c := range d.children {
			if c.kind == isoDir {
				queue = append(queue, c)
			}
		}
	}
	for _, d := range l.dirs {
		l.pathSize += uint32(pathRecordLen(d))
	}
	l.pathBlocks = blocksFor(int64(l.pathSize))

	next := uint32(isoSystemBlocks + 2) // the PVD and the terminator
	l.lPath, next = next, next+l.pathBlocks
	l.mPath, next = next, next+l.pathBlocks
	for _, d := range l.dirs {
		d.extent = next
		d.blocks = blocksFor(int64(dirRecordsSize(d)))
		next += d.blocks
	}
	var walk func(*isoNode)
	walk = func(d *isoNode) {
		for _, c := range slices.SortedFunc(slices.Values(d.children), func(a, b *isoNode) int { return strings.Compare(a.name, b.name) }) {
			switch c.kind {
			case isoFile:
				l.files = append(l.files, c)
			case isoDir:
				walk(c)
			}
		}
	}
	walk(root)
	for _, f := range l.files {
		if f.size == 0 {
			continue
		}
		f.extent = next
		next += blocksFor(f.size)
	}
	l.total = next
	return l
}

func blocksFor(n int64) uint32 {
	return uint32((n + isoBlock - 1) / isoBlock)
}

func pathRecordLen(d *isoNode) int {
	n := len(identifier(d))
	return 8 + n + n%2
}

// identifier is the node's identifier in its directory record and path table
// record: 0x00 for the root.
func identifier(n *isoNode) string {
	if n.parent == nil {
		return "\x00"
	}
	return n.plain
}

// dirRecordsSize returns the bytes of d's directory records, with each record
// kept within one block.
func dirRecordsSize(d *isoNode) int {
	var size int
	for _, r := range dirRecords(d, time.Time{}) {
		if size%isoBlock+len(r) > isoBlock {
			size = (size/isoBlock + 1) * isoBlock
		}
		size += len(r)
	}
	return size
}

// dirRecords returns the directory records of d: ".", "..", and its children.
func dirRecords(d *isoNode, t time.Time) [][]byte {
	parent := d.parent
	if parent == nil {
		parent = d
	}
	dot := dirRecord(d, "\x00", t, d.parent == nil)
	dotdot := dirRecord(parent, "\x01", t, false)
	recs := [][]byte{dot, dotdot}
	for _, c := range d.children {
		recs = append(recs, dirRecord(c, c.plain, t, false))
	}
	return recs
}

// Rock Ridge extension reference for the root's ER entry.
const (
	rripID   = "RRIP_1991A"
	rripDesc = "THE ROCK RIDGE INTERCHANGE PROTOCOL PROVIDES SUPPORT FOR POSIX FILE SYSTEM SEMANTICS"
)

// POSIX file types for PX.
const (
	sIFDIR = 0o040000
	sIFREG = 0o100000
	sIFCHR = 0o020000
)

// dirRecord returns n's directory record under the identifier id. The root's
// "." record also carries SUSP's SP and Rock Ridge's ER entries.
func dirRecord(n *isoNode, id string, t time.Time, root bool) []byte {
	var su []byte
	if root {
		su = append(su, 'S', 'P', 7, 1, 0xbe, 0xef, 0)
	}
	var ftype uint32
	nlink := uint32(1)
	switch n.kind {
	case isoDir:
		ftype = sIFDIR
		nlink = 2
		for _, c := range n.children {
			if c.kind == isoDir {
				nlink++
			}
		}
	case isoFile:
		ftype = sIFREG
	case isoDevice:
		ftype = sIFCHR
	}
	su = append(su, 'P', 'X', 36, 1)
	su = bothEndian32(su, ftype|uint32(n.mode.Perm()))
	su = bothEndian32(su, nlink)
	su = bothEndian32(su, 0) // uid
	su = bothEndian32(su, 0) // gid
	if n.kind == isoDevice {
		su = append(su, 'P', 'N', 20, 1)
		su = bothEndian32(su, n.dev.Major)
		su = bothEndian32(su, n.dev.Minor)
	}
	if id != "\x00" && id != "\x01" {
		su = append(su, 'N', 'M', byte(5+len(n.name)), 1, 0)
		su = append(su, n.name...)
	}
	if root {
		su = append(su, 'E', 'R', byte(8+len(rripID)+len(rripDesc)), 1, byte(len(rripID)), byte(len(rripDesc)), 0, 1)
		su = append(su, rripID...)
		su = append(su, rripDesc...)
	}

	var extent, size uint32
	var flags byte
	switch n.kind {
	case isoDir:
		extent, size, flags = n.extent, n.blocks*isoBlock, 0x02
	case isoFile:
		extent, size = n.extent, uint32(n.size)
	}
	r := make([]byte, 0, 34+len(id)+len(su))
	r = append(r, 0, 0) // length, extended attribute length
	r = bothEndian32(r, extent)
	r = bothEndian32(r, size)
	r = append(r, recordTime(t)...)
	r = append(r, flags, 0, 0)
	r = bothEndian16(r, 1) // volume sequence number
	r = append(r, byte(len(id)))
	r = append(r, id...)
	if len(id)%2 == 0 {
		r = append(r, 0)
	}
	r = append(r, su...)
	if len(r)%2 != 0 {
		r = append(r, 0)
	}
	r[0] = byte(len(r))
	return r
}

func (l *isoLayout) write(w *bufio.Writer, t time.Time) error {
	if _, err := w.Write(make([]byte, isoSystemBlocks*isoBlock)); err != nil {
		return err
	}
	if _, err := w.Write(l.pvd(t)); err != nil {
		return err
	}
	term := make([]byte, isoBlock)
	term[0] = 255
	copy(term[1:], "CD001\x01")
	if _, err := w.Write(term); err != nil {
		return err
	}
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		pt := make([]byte, 0, l.pathBlocks*isoBlock)
		for _, d := range l.dirs {
			id := identifier(d)
			pt = append(pt, byte(len(id)), 0)
			pt = order.AppendUint32(pt, d.extent)
			parent := 1
			if d.parent != nil {
				parent = d.parent.number
			}
			pt = order.AppendUint16(pt, uint16(parent))
			pt = append(pt, id...)
			if len(id)%2 != 0 {
				pt = append(pt, 0)
			}
		}
		if _, err := w.Write(pt[:l.pathBlocks*isoBlock]); err != nil {
			return err
		}
	}
	for _, d := range l.dirs {
		buf := make([]byte, 0, d.blocks*isoBlock)
		for _, r := range dirRecords(d, t) {
			if len(buf)%isoBlock+len(r) > isoBlock {
				buf = buf[:(len(buf)/isoBlock+1)*isoBlock]
			}
			buf = append(buf, r...)
		}
		if _, err := w.Write(buf[:d.blocks*isoBlock]); err != nil {
			return err
		}
	}
	for _, f := range l.files {
		if f.size == 0 {
			continue
		}
		cw := &countWriter{w: w}
		if err := f.file.copyTo(cw); err != nil {
			return fmt.Errorf("%s: %w", f.path, err)
		}
		if cw.n != f.size {
			return fmt.Errorf("%s: wrote %d bytes, want %d (changed while building?)", f.path, cw.n, f.size)
		}
		if _, err := w.Write(make([]byte, int64(blocksFor(f.size))*isoBlock-f.size)); err != nil {
			return err
		}
	}
	return nil
}

// pvd returns the primary volume descriptor.
func (l *isoLayout) pvd(t time.Time) []byte {
	var b []byte
	b = append(b, 1)
	b = append(b, "CD001\x01\x00"...)
	b = append(b, padSpaces("", 32)...)     // system identifier
	b = append(b, padSpaces("ROOT", 32)...) // volume identifier
	b = append(b, make([]byte, 8)...)
	b = bothEndian32(b, l.total)
	b = append(b, make([]byte, 32)...)
	b = bothEndian16(b, 1) // volume set size
	b = bothEndian16(b, 1) // volume sequence number
	b = bothEndian16(b, isoBlock)
	b = bothEndian32(b, l.pathSize)
	b = binary.LittleEndian.AppendUint32(b, l.lPath)
	b = binary.LittleEndian.AppendUint32(b, 0)
	b = binary.BigEndian.AppendUint32(b, l.mPath)
	b = binary.BigEndian.AppendUint32(b, 0)
	// The root's record here carries no system use entries.
	root := slices.Clone(dirRecord(l.dirs[0], "\x00", t, false)[:34])
	root[0] = 34
	b = append(b, root...)
	for _, n := range []int{128, 128, 128, 128, 37, 37, 37} {
		b = append(b, padSpaces("", n)...) // volume set .. bibliographic identifiers
	}
	created := volumeTime(t)
	b = append(b, created...) // creation
	b = append(b, created...) // modification
	unset := volumeTime(time.Time{})
	b = append(b, unset...) // expiration
	b = append(b, unset...) // effective
	b = append(b, 1)        // file structure version
	out := make([]byte, isoBlock)
	copy(out, b)
	return out
}

// recordTime encodes t as a directory record date in UTC.
func recordTime(t time.Time) []byte {
	if t.IsZero() {
		return make([]byte, 7)
	}
	t = t.UTC()
	return []byte{byte(t.Year() - 1900), byte(t.Month()), byte(t.Day()), byte(t.Hour()), byte(t.Minute()), byte(t.Second()), 0}
}

// volumeTime encodes t as a volume descriptor date in UTC; the zero time is
// "not specified".
func volumeTime(t time.Time) []byte {
	if t.IsZero() {
		return append([]byte("0000000000000000"), 0)
	}
	return append([]byte(t.UTC().Format("20060102150405")+"00"), 0)
}

func padSpaces(s string, n int) []byte {
	return []byte(s + strings.Repeat(" ", n-len(s)))
}

func bothEndian16(b []byte, v uint16) []byte {
	return binary.BigEndian.AppendUint16(binary.LittleEndian.AppendUint16(b, v), v)
}

func bothEndian32(b []byte, v uint32) []byte {
	return binary.BigEndian.AppendUint32(binary.LittleEndian.AppendUint32(b, v), v)
}

// countWriter counts the bytes written through it.
type countWriter struct {
	w *bufio.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
