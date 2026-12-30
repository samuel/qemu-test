//go:build !linux && !freebsd && !openbsd

package main

import (
	"errors"
	"os/exec"
	"time"
)

const outputWaitDelay = 5 * time.Second

// runReaped has no reaping to do off Linux; the stub only keeps init building on
// the dev host.
func runReaped(cmd *exec.Cmd, delay time.Duration) (int, error) {
	cmd.WaitDelay = delay
	err := cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.Exited() {
		return ee.ExitCode(), nil
	}
	return 0, err
}
