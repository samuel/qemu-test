//go:build !darwin

package runner

func hypervisorSupported() bool { return false }
