// Package decompress strips a compression wrapper detected by its magic.
package decompress

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// Reader wraps r in a gzip, xz, or zstd decompressor chosen by magic,
// returning it plus an optional Closer releasing its resources. An uncompressed
// stream is returned unchanged.
func Reader(r *bufio.Reader) (io.Reader, io.Closer, error) {
	switch m, _ := r.Peek(6); {
	case len(m) >= 2 && m[0] == 0x1f && m[1] == 0x8b:
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("gzip: %w", err)
		}
		return gz, gz, nil
	case len(m) >= 6 && m[0] == 0xfd && string(m[1:6]) == "7zXZ\x00":
		xr, err := xz.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("xz: %w", err)
		}
		return xr, nil, nil // ulikunitz/xz readers hold no resources to close
	case len(m) >= 4 && m[0] == 0x28 && m[1] == 0xb5 && m[2] == 0x2f && m[3] == 0xfd:
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, nil, fmt.Errorf("zstd: %w", err)
		}
		rc := zr.IOReadCloser() // Close releases the decoder's goroutines
		return rc, rc, nil
	default:
		return r, nil, nil
	}
}
