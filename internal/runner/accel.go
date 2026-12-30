package runner

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"samuelks.com/qemu-test/internal/arch"
)

// AccelAuto is the -accel mode that picks the host's hypervisor when it can run
// the guest, else TCG emulation.
const AccelAuto = "auto"

// ValidateAccel checks an -accel value.
func ValidateAccel(mode string) error {
	switch mode {
	case AccelAuto, arch.AccelKVM, arch.AccelHVF, arch.AccelTCG:
		return nil
	}
	return fmt.Errorf("invalid -accel %q (want auto, kvm, hvf, or tcg)", mode)
}

// ResolveAccel turns an -accel mode into the accelerator for a run of a with the
// user's qemuArgs. A hypervisor runs only guests of the host's architecture, so
// asking for one with another guest is an error.
func ResolveAccel(mode string, a arch.Arch, qemuArgs []string) (string, error) {
	if err := ValidateAccel(mode); err != nil {
		return "", err
	}
	native := a.GOARCH == runtime.GOARCH
	switch {
	case mode == AccelAuto:
		if native {
			return autoAccel(a.QEMUBinary, qemuArgs), nil
		}
		return arch.AccelTCG, nil
	case mode != arch.AccelTCG && !native:
		return "", fmt.Errorf("-accel %s cannot run %s guests on a %s host", mode, a.GOARCH, runtime.GOARCH)
	}
	return mode, nil
}

// autoAccel picks the accelerator for a guest of the host's architecture.
func autoAccel(qemuBinary string, qemuArgs []string) string {
	if slices.Contains(qemuArgs, "-accel") || slices.Contains(qemuArgs, "-enable-kvm") {
		return arch.AccelTCG // the user's qemu args choose; add nothing to them
	}
	switch runtime.GOOS {
	case "linux":
		f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			return arch.AccelTCG
		}
		_ = f.Close() //nolint:errcheck // probe only; the open succeeding is the signal
		return arch.AccelKVM
	case "darwin":
		// On Apple silicon hvf runs no CPU model but the host's.
		if slices.Contains(qemuArgs, "-cpu") || !hypervisorSupported() {
			return arch.AccelTCG
		}
		out, err := exec.Command(qemuBinary, "-accel", "help").Output()
		if err != nil {
			slog.Debug("list qemu accelerators", "err", err)
			return arch.AccelTCG
		}
		if slices.Contains(strings.Fields(string(out)), arch.AccelHVF) {
			return arch.AccelHVF
		}
	}
	return arch.AccelTCG
}
