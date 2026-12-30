package runner

import "golang.org/x/sys/unix"

// hypervisorSupported reports whether macOS offers its hypervisor here, which it
// usually does not inside a VM.
func hypervisorSupported() bool {
	v, err := unix.SysctlUint32("kern.hv_support")
	return err == nil && v == 1
}
