package main

import (
	"log"
	"os/exec"
)

// setupLoopback brings up lo0 with 127.0.0.1/8, which OpenBSD's rc would
// otherwise configure; ::1 comes up with it. Best-effort: fail only by logging.
func setupLoopback() {
	if out, err := exec.Command("/sbin/ifconfig", "lo0", "inet", "127.0.0.1/8", "up").CombinedOutput(); err != nil {
		log.Printf("bring up loopback: %v: %s", err, out)
	}
}
