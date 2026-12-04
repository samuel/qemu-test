package runner

import (
	"reflect"
	"testing"
)

func TestRootDirs(t *testing.T) {
	got := rootDirs([]string{"/Users/me/src/pkg", "/Users/me/out", "/tmp/x", "/home/ci/w", "/"})
	want := []string{"dev", "root", "tmp", "Users", "home"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rootDirs = %q, want %q", got, want)
	}
}
