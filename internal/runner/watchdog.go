package runner

import (
	"bytes"
	"sync/atomic"
	"time"
)

// stallMarkers are console line prefixes showing a guest kernel that panicked or
// stopped at a prompt. Linux guests reboot on a panic (panic=-1), so qemu exits
// by itself. A FreeBSD guest reboots on a panic too, but waits at mountroot>
// when it cannot mount its root. An OpenBSD guest panicking with mfs mounted
// hangs while syncing disks, enters ddb if the panic comes before the init
// turns ddb.panic off, and asks for a root device when it cannot find one.
var stallMarkers = map[string][]string{
	"freebsd": {"panic:", "mountroot>", "db>"},
	"openbsd": {"panic:", "ddb{", "root device:"},
}

// stallGrace is how long a guest gets after a stall marker to print the rest of
// the panic and power off before qemu is killed.
const stallGrace = 5 * time.Second

// watchdog kills qemu a grace period after the console shows a stall marker, so
// a guest that will not power off fails fast instead of at the run timeout.
type watchdog struct {
	markers []string
	grace   time.Duration
	kill    func()

	// Set only by check, which the single console copier goroutine calls.
	line  string // the first line that matched, "" if none has
	timer *time.Timer

	killed atomic.Bool
}

// check matches a console line, complete or partial (a prompt has no
// newline), against the markers.
func (w *watchdog) check(line []byte) {
	line = bytes.TrimRight(bytes.TrimLeft(line, " \t\r"), " \r\n")
	if w.line != "" {
		// A partial match grows as the rest of its line arrives.
		if len(line) > len(w.line) && bytes.HasPrefix(line, []byte(w.line)) {
			w.line = string(line)
		}
		return
	}
	for _, m := range w.markers {
		if bytes.HasPrefix(line, []byte(m)) {
			w.line = string(line)
			w.timer = time.AfterFunc(w.grace, func() {
				w.killed.Store(true)
				w.kill()
			})
			return
		}
	}
}

// stop cancels a pending kill.
func (w *watchdog) stop() {
	if w.timer != nil {
		w.timer.Stop()
	}
}
