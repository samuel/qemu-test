package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"samuelks.com/qemu-test/internal/runner"
)

func TestParseFiles(t *testing.T) {
	dir := t.TempDir()
	host := filepath.Join(dir, "a:b")
	if err := os.WriteFile(host, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := parseFiles([]string{host + ":/etc/passwd", host + ":/etc/../x"})
	want := []runner.GuestFile{{HostPath: host, GuestPath: "/etc/passwd"}, {HostPath: host, GuestPath: "/x"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("parseFiles = %v, %v; want %v", got, err, want)
	}

	for spec, want := range map[string]string{
		"passwd":                     "want hostfile:/guest/path",
		":/etc/passwd":               "want hostfile:/guest/path",
		host + ":etc/passwd":         "must be absolute",
		host + ":/etc/":              "must be absolute and name a file",
		dir + ":/etc/passwd":         "not a regular file",
		dir + "/missing:/etc/passwd": "no such file",
	} {
		if _, err := parseFiles([]string{spec}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("parseFiles(%q) error = %v, want one with %q", spec, err, want)
		}
	}
}
