//go:build !linux && !freebsd && !openbsd

package main

func rawConsoleOutput() {}

func attachConsole() {}
