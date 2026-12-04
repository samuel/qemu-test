//go:build !linux && !freebsd

package main

func rawConsoleOutput() {}

func attachConsole() {}
