package runner

import (
	"testing"
	"time"
)

func TestWatchdog(t *testing.T) {
	cases := []struct {
		lines []string
		want  string
	}{
		{[]string{"booting\n", "panic: init died (signal 0, exit 1)\n", "syncing disks...\n"}, "panic: init died (signal 0, exit 1)"},
		{[]string{"\rddb{0}> "}, "ddb{0}>"},
		{[]string{"root device: "}, "root device:"},
		{[]string{"ddb{0", "ddb{0}> "}, "ddb{0}>"},
		{[]string{"panic: a\n", "panic: b\n"}, "panic: a"},
		{[]string{"[TESTS:STDOUT] panic: in a test\n", "no panic: here\n"}, ""},
	}
	for _, c := range cases {
		killed := make(chan struct{})
		w := &watchdog{markers: stallMarkers["openbsd"], grace: time.Millisecond, kill: func() { close(killed) }}
		for _, l := range c.lines {
			w.check([]byte(l))
		}
		if w.line != c.want {
			t.Errorf("%q: matched %q, want %q", c.lines, w.line, c.want)
		}
		if c.want == "" {
			continue
		}
		select {
		case <-killed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%q: not killed", c.lines)
		}
		if !w.killed.Load() {
			t.Errorf("%q: killed not set", c.lines)
		}
	}
}

func TestWatchdogStop(t *testing.T) {
	w := &watchdog{markers: stallMarkers["openbsd"], grace: 50 * time.Millisecond, kill: func() { t.Error("killed after stop") }}
	w.check([]byte("panic: x\n"))
	w.stop()
	time.Sleep(100 * time.Millisecond)
	if w.killed.Load() {
		t.Error("killed after stop")
	}
}
