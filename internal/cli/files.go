package cli

import (
	"fmt"
	"os"
	"path"
	"strings"

	"samuelks.com/qemu-test/internal/runner"
)

// parseFiles parses -file values, hostfile:/guest/path. The host path may
// contain colons, but the guest path may not.
func parseFiles(specs []string) ([]runner.GuestFile, error) {
	var files []runner.GuestFile
	for _, spec := range specs {
		i := strings.LastIndex(spec, ":")
		if i <= 0 {
			return nil, fmt.Errorf("invalid -file %q (want hostfile:/guest/path)", spec)
		}
		host, guest := spec[:i], spec[i+1:]
		if !path.IsAbs(guest) || strings.HasSuffix(guest, "/") {
			return nil, fmt.Errorf("invalid -file %q: the guest path must be absolute and name a file", spec)
		}
		if st, err := os.Stat(host); err != nil {
			return nil, fmt.Errorf("-file: %w", err)
		} else if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("-file %q: not a regular file", host)
		}
		files = append(files, runner.GuestFile{HostPath: host, GuestPath: path.Clean(guest)})
	}
	return files, nil
}
