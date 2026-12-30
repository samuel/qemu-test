package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseRawQemuArgs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil", nil, nil},
		{"blank entries skipped", []string{"", "   "}, nil},
		{"single token, no value", []string{"-enable-kvm"}, []string{"-enable-kvm"}},
		{
			"flag and value split on first space",
			[]string{"-drive if=none,id=d0,file=disk.img,format=raw"},
			[]string{"-drive", "if=none,id=d0,file=disk.img,format=raw"},
		},
		{
			"only the first space splits; value keeps the rest",
			[]string{"-append console=ttyS0 quiet"},
			[]string{"-append", "console=ttyS0 quiet"},
		},
		{"surrounding whitespace trimmed", []string{"  -m   512  "}, []string{"-m", "512"}},
		{
			"multiple entries combined in order",
			[]string{"-enable-kvm", "-cpu host"},
			[]string{"-enable-kvm", "-cpu", "host"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseRawQemuArgs(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseRawQemuArgs(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidateGuest(t *testing.T) {
	cases := []struct {
		name    string
		vm      vmFlags
		goos    string
		wantErr string
	}{
		{"linux allows all", vmFlags{modules: MultiStringFlag{"xhci_pci"}, files: MultiStringFlag{"a:/a"}, overlays: MultiStringFlag{"d"}, cmdline: "quiet", kernel: "k"}, "linux", ""},
		{"freebsd plain", vmFlags{bundle: "b"}, "freebsd", ""},
		{"freebsd -module", vmFlags{modules: MultiStringFlag{"if_em"}}, "freebsd", ""},
		{"freebsd -append", vmFlags{cmdline: "quiet"}, "freebsd", "-append"},
		{"freebsd -kernel", vmFlags{kernel: "k"}, "freebsd", "-kernel"},
		{"freebsd -file", vmFlags{files: MultiStringFlag{"a:/a"}}, "freebsd", "-file"},
		{"openbsd -overlay", vmFlags{overlays: MultiStringFlag{"d"}}, "openbsd", "-overlay"},
		{"freebsd -rootfs", vmFlags{rootfs: "r"}, "freebsd", "-rootfs"},
		{"openbsd plain", vmFlags{bundle: "b"}, "openbsd", ""},
		{"openbsd -module", vmFlags{modules: MultiStringFlag{"x"}}, "openbsd", "-module"},
		{"openbsd -append", vmFlags{cmdline: "quiet"}, "openbsd", "-append"},
		{"openbsd -kernel", vmFlags{kernel: "k"}, "openbsd", "-kernel"},
	}
	for _, c := range cases {
		err := c.vm.validateGuest(c.goos)
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("%s: validateGuest = %v, want nil", c.name, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: validateGuest = %v, want an error mentioning %s", c.name, err, c.wantErr)
		}
	}
}
