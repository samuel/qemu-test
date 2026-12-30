//go:build freebsd || openbsd

package main

// userProcesses lists nothing: the BSD guests have no /proc.
func userProcesses() []string { return nil }
