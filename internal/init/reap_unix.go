//go:build linux || freebsd || openbsd

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// outputWaitDelay is how long runReaped waits, after the test process exits, for
// the rest of its output. It leaves time for a full pipe to drain through a slow
// emulated console.
const outputWaitDelay = 5 * time.Second

// runReaped runs cmd to completion while performing PID 1's reaping duty: it
// blocks in wait4(-1), reaping the test process plus any orphaned grandchildren
// reparented to init, and returns the test process's exit code. A process that
// did not exit normally (e.g. killed by a signal) is an error.
//
// It owns the wait loop rather than letting cmd.Wait do the waiting because the
// two would race to reap /tests and the loser would see ECHILD. cmd.Wait is still
// called afterwards, solely to drain the output copier goroutines, which it does
// even when its own wait fails, so the test output is flushed before the verdict.
//
// A process the test left running can hold the output open. runReaped stops
// waiting for it after delay and warns.
func runReaped(cmd *exec.Cmd, delay time.Duration) (int, error) {
	cmd.WaitDelay = delay
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid

	var status unix.WaitStatus
	for {
		wpid, err := unix.Wait4(-1, &status, 0, nil)
		switch {
		case errors.Is(err, unix.EINTR):
			continue // interrupted (e.g. the Go runtime's preemption signal); retry
		case err != nil:
			// Includes ECHILD, which would mean /tests vanished unseen.
			return 0, fmt.Errorf("wait4: %w", err)
		case wpid == pid:
			start := time.Now()
			_ = cmd.Wait() //nolint:errcheck // already reaped above; this only drains the output goroutines
			if time.Since(start) >= delay {
				warnLeftProcesses(delay)
			}
			return exitCode(status)
		}
		// Otherwise an orphaned grandchild was reaped; keep waiting for /tests.
	}
}

// warnLeftProcesses reports that the test process exited but its output stayed
// open for delay, naming the processes still running where they can be listed.
func warnLeftProcesses(delay time.Duration) {
	msg := fmt.Sprintf("the binary exited, but a process it started kept its output open; stopped waiting after %s", delay)
	if procs := userProcesses(); len(procs) != 0 {
		msg += "; still running: " + strings.Join(procs, ", ")
	}
	warn("%s", msg)
}

// exitCode extracts the exit code from a wait status.
func exitCode(ws unix.WaitStatus) (int, error) {
	switch {
	case ws.Exited():
		return ws.ExitStatus(), nil
	case ws.Signaled():
		return 0, fmt.Errorf("signal: %v", ws.Signal())
	default:
		return 0, fmt.Errorf("unexpected wait status %#x", uint32(ws))
	}
}
