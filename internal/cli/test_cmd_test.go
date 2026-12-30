package cli

import (
	"flag"
	"io"
	"reflect"
	"slices"
	"testing"
)

func TestDropFlag(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{nil, nil},
		{[]string{"-arch", "arm64"}, nil},
		{[]string{"-smp", "4", "-arch=arm64", "-v"}, []string{"-smp", "4", "-v"}},
		{[]string{"-v", "--arch", "s390x", "-env", "A=-arch"}, []string{"-v", "-env", "A=-arch"}},
		// A value that looks like the flag is not mistaken for it.
		{[]string{"-append", "-arch", "-keep"}, []string{"-append", "-arch", "-keep"}},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var vm vmFlags
		vm.register(fs)
		fs.String("arch", "", "")
		if err := fs.Parse(c.in); err != nil {
			t.Fatalf("Parse(%q): %v", c.in, err)
		}
		if got := dropFlag(fs, c.in, "arch"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("dropFlag(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestAbsPathFlags(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var vm vmFlags
	vm.register(fs)
	args := []string{
		"-keep", "-bundle", "./boot", "--kernel=vmlinuz", "-kernel", "https://example.com/vmlinuz",
		"-rootfs", "root.tgz", "-overlay", "../rootfs", "-overlay=/abs",
		"-share", "out", "-share", "./out:/out:ro", "-share=/abs:/out",
		"-file", "a:b:/etc/x", "-env", "bundle=./boot", "-cwd", "ro", "-v",
	}
	want := []string{
		"-keep", "-bundle", "/work/dir/boot", "--kernel=/work/dir/vmlinuz", "-kernel", "https://example.com/vmlinuz",
		"-rootfs", "/work/dir/root.tgz", "-overlay", "/work/rootfs", "-overlay=/abs",
		"-share", "/work/dir/out", "-share", "/work/dir/out:/out:ro", "-share=/abs:/out",
		"-file", "/work/dir/a:b:/etc/x", "-env", "bundle=./boot", "-cwd", "ro", "-v",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if got := absPathFlags(fs, args, "/work/dir"); !slices.Equal(got, want) {
		t.Errorf("absPathFlags = %q, want %q", got, want)
	}
}
