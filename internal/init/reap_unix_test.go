//go:build linux || freebsd || openbsd

package main

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestExitCode(t *testing.T) {
	// WaitStatus layout: low 7 bits are the signal (0 => exited), bits 8..15 the
	// exit code.
	tests := []struct {
		name    string
		ws      unix.WaitStatus
		want    int
		wantErr string
	}{
		{name: "exit 0", ws: unix.WaitStatus(0)},
		{name: "exit 1", ws: unix.WaitStatus(1 << 8), want: 1},
		{name: "exit 2", ws: unix.WaitStatus(2 << 8), want: 2},
		{name: "killed", ws: unix.WaitStatus(unix.SIGKILL), wantErr: "signal: killed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, err := exitCode(tt.ws)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("exitCode(%#x) error = %v, want %q", uint32(tt.ws), err, tt.wantErr)
				}
				return
			}
			if err != nil || code != tt.want {
				t.Fatalf("exitCode(%#x) = %d, %v, want %d, nil", uint32(tt.ws), code, err, tt.want)
			}
		})
	}
}

// leaveEnv makes the test binary act as a program that starts a sleeping child
// with its own stdout and exits with the variable's value ("sleep" is the child).
const leaveEnv = "INIT_TEST_LEAVE"

func TestMain(m *testing.M) {
	switch v := os.Getenv(leaveEnv); v {
	case "":
		os.Exit(m.Run())
	case "sleep":
		time.Sleep(20 * time.Second)
	default:
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), leaveEnv+"=sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			panic(err)
		}
		_, _ = os.Stdout.WriteString("output\n")
		code, err := strconv.Atoi(v)
		if err != nil {
			panic(err)
		}
		os.Exit(code)
	}
}

func TestRunReapedLeftProcess(t *testing.T) {
	for _, want := range []int{0, 1} {
		t.Run(strconv.Itoa(want), func(t *testing.T) {
			var out bytes.Buffer
			var start time.Time
			var code int
			var err error
			for range 3 {
				out.Reset()
				cmd := exec.Command(os.Args[0])
				cmd.Env = append(os.Environ(), leaveEnv+"="+strconv.Itoa(want))
				cmd.Stdout = &out
				start = time.Now()
				code, err = runReaped(cmd, 500*time.Millisecond)
				// An OpenBSD guest sometimes kills a process as it starts, soon after boot.
				if runtime.GOOS != "openbsd" || err == nil || err.Error() != "signal: killed" {
					break
				}
				t.Log("killed at start; trying again")
			}
			if err != nil || code != want {
				t.Errorf("runReaped = %d, %v, want %d, nil", code, err, want)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("runReaped took %s, waiting for the left process", d)
			}
			if out.String() != "output\n" {
				t.Errorf("output = %q", out.String())
			}
		})
	}
}
