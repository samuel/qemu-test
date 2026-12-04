//go:build !linux && !freebsd

package main

func loadModules() error { return nil }

func settleDevices() {}
