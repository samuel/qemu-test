package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"samuelks.com/qemu-test/internal/arch"
)

func TestResolveAccel(t *testing.T) {
	native := arch.Arch{GOARCH: runtime.GOARCH, QEMUBinary: "qemu-not-installed"}
	foreign := arch.Arch{GOARCH: "s390x", QEMUBinary: "qemu-not-installed"}
	if runtime.GOARCH == "s390x" {
		foreign.GOARCH = "amd64"
	}
	tests := []struct {
		name     string
		mode     string
		arch     arch.Arch
		qemuArgs []string
		want     string
		wantErr  bool
	}{
		{name: "tcg", mode: "tcg", arch: native, want: "tcg"},
		{name: "kvm", mode: "kvm", arch: native, want: "kvm"},
		{name: "hvf", mode: "hvf", arch: native, want: "hvf"},
		{name: "invalid", mode: "on", arch: native, wantErr: true},
		{name: "tcg, other arch", mode: "tcg", arch: foreign, want: "tcg"},
		{name: "kvm, other arch", mode: "kvm", arch: foreign, wantErr: true},
		{name: "hvf, other arch", mode: "hvf", arch: foreign, wantErr: true},
		{name: "auto, other arch", mode: "auto", arch: foreign, want: "tcg"},
		{name: "auto, user -accel", mode: "auto", arch: native, qemuArgs: []string{"-accel", "tcg"}, want: "tcg"},
		{name: "auto, user -enable-kvm", mode: "auto", arch: native, qemuArgs: []string{"-enable-kvm"}, want: "tcg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveAccel(tt.mode, tt.arch, tt.qemuArgs)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("ResolveAccel = %q, %v, want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestAutoAccelHVF(t *testing.T) {
	if runtime.GOOS != "darwin" || !hypervisorSupported() {
		t.Skip("needs the macOS hypervisor")
	}
	fakeQEMU := func(accels string) string {
		p := filepath.Join(t.TempDir(), "qemu")
		script := "#!/bin/sh\nprintf 'Accelerators supported in QEMU binary:\\n" + accels + "'\n"
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	with, without := fakeQEMU(`hvf\ntcg\n`), fakeQEMU(`tcg\n`)
	if got := autoAccel(with, nil); got != arch.AccelHVF {
		t.Errorf("qemu with hvf: %q", got)
	}
	if got := autoAccel(without, nil); got != arch.AccelTCG {
		t.Errorf("qemu without hvf: %q", got)
	}
	if got := autoAccel(with, []string{"-cpu", "cortex-a72"}); got != arch.AccelTCG {
		t.Errorf("user -cpu: %q", got)
	}
}
