// Package runner builds the guest boot image (init + the binary to run + its
// configuration: a Linux initramfs, a FreeBSD boot disk, or an OpenBSD root
// image), launches the target's qemu binary, and parses the serial console for
// the binary's output and exit status.
package runner

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/boot"
	"samuelks.com/qemu-test/internal/builder"
	"samuelks.com/qemu-test/internal/cache"
	"samuelks.com/qemu-test/internal/modules"
	"samuelks.com/qemu-test/internal/qmp"
)

// Options carries the inputs for a single VM run, assembled from the flags.
type Options struct {
	Arch           arch.Arch
	KernelOverride string
	BundleOverride string        // -bundle path or URL (kernel + modules + dtb)
	Refresh        bool          // re-validate a URL kernel, bundle, or root image against the remote
	RootFS         string        // -rootfs path or URL; "" leaves the guest its bare initramfs
	RootFSMode     string        // how the root image reaches the guest (RootFSAuto, ...)
	Modules        []string      // kernel modules to load in the guest before the binary runs
	Mem            string        // guest RAM (-mem), used for the module-size guardrail
	Binary         string        // host path of the executable to run in the guest
	Args           []string      // argv passed to the binary
	Env            []string      // KEY=VALUE env for the binary
	WorkDir        string        // guest working directory for the binary; "" leaves it at /
	Shares         []Share       // host directories shared into the guest
	Overlays       []string      // host directories copied over the guest root, in order
	Files          []GuestFile   // host files copied into the guest root, over the overlays
	QEMUArgs       []string      // user/resource qemu args, before the arch boot args
	Accel          string        // qemu accelerator, from ResolveAccel
	Keep           bool          // keep the temp dir and log the qemu command line
	ExtraCmdline   []string      // extra kernel cmdline tokens, merged after console=
	Timeout        time.Duration // max wall-clock for the VM run; 0 = no limit
	EmbedFiles     embed.FS      // embedded init source + go.mod/go.sum
}

// firmwareDirs returns candidate directories for a qemu firmware blob. The first
// derives the install's data dir from the binary (<prefix>/bin/qemu-system-X ->
// <prefix>/share/qemu); the rest are common fixed locations.
func firmwareDirs(qemuBinaryPath string) []string {
	var dirs []string
	if qemuBinaryPath != "" {
		dirs = append(dirs, filepath.Join(filepath.Dir(qemuBinaryPath), "..", "share", "qemu"))
	}
	return append(dirs,
		"/usr/share/qemu",
		"/usr/share/edk2/loongarch64",
		"/usr/share/qemu-efi-loongarch64",
		"/opt/homebrew/share/qemu",
	)
}

// findFirmwareIn returns the first existing regular file <dir>/<name>.
func findFirmwareIn(dirs []string, name string) (string, bool) {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return "", false
}

// findFirmware locates the named qemu firmware blob (e.g. an edk2 image) for the
// given qemu binary, searching next to the binary and in common system dirs.
// hint is the qemu argument that would supply the blob instead.
func findFirmware(qemuBinary, name, hint string) (string, error) {
	bin, err := exec.LookPath(qemuBinary)
	if err == nil {
		if resolved, e := filepath.EvalSymlinks(bin); e == nil {
			bin = resolved
		}
	}
	dirs := firmwareDirs(bin)
	if p, ok := findFirmwareIn(dirs, name); ok {
		return p, nil
	}
	return "", fmt.Errorf("firmware %q not found in %v; install it or pass it with -qemu.arg %q", name, dirs, hint)
}

// userSetFirmware reports whether the user's qemu args already supply firmware:
// -bios, -pflash, or a -drive with if=pflash.
func userSetFirmware(args []string) bool {
	for i, arg := range args {
		switch arg {
		case "-bios", "-pflash":
			return true
		case "-drive":
			if i+1 < len(args) && slices.Contains(strings.Split(args[i+1], ","), "if=pflash") {
				return true
			}
		}
	}
	return false
}

// Run packs the binary into a guest boot image, boots qemu, and returns the
// binary's exit code. An error means the binary produced none: a host-side
// failure, a guest setup failure, or a noVerdictError for a boot/qemu failure,
// timeout, or interrupt.
func Run(ctx context.Context, o Options) (int, error) {
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}

	a := o.Arch
	// Fail fast (before the expensive build) if the arch's emulator is missing.
	if _, err := exec.LookPath(a.QEMUBinary); err != nil {
		return 0, fmt.Errorf("qemu binary %q not found for %s (install it via your package manager): %w", a.QEMUBinary, a, err)
	}

	// Locate the arch's firmware blob (also fail fast), unless the user supplied
	// their own via -qemu.arg.
	var firmwarePath string
	if a.Firmware != "" && !userSetFirmware(o.QEMUArgs) {
		hint := "-bios /path/to/" + a.Firmware
		if a.GOOS != "linux" {
			hint = "-drive if=pflash,format=raw,readonly=on,file=/path/to/" + a.Firmware
		}
		var err error
		if firmwarePath, err = findFirmware(a.QEMUBinary, a.Firmware, hint); err != nil {
			return 0, err
		}
	}

	tempPath, err := os.MkdirTemp("", "qemu-test-")
	if err != nil {
		return 0, err
	}
	defer func() {
		if o.Keep {
			slog.Info("keeping temp dir (-keep)", "path", tempPath)
			return
		}
		if err := os.RemoveAll(tempPath); err != nil {
			slog.Error("Failed to remove temp dir", "path", tempPath, "err", err)
		}
	}()

	// Resolve the kernel before the slower guest build so a bad -kernel/-bundle
	// path, URL, or layout fails fast.
	env, err := boot.Resolve(ctx, boot.Options{
		Arch:           a,
		KernelOverride: o.KernelOverride,
		BundleOverride: o.BundleOverride,
		Refresh:        o.Refresh,
		WorkDir:        tempPath,
	})
	if err != nil {
		return 0, err
	}

	var root guestRoot
	if o.RootFS != "" {
		fs, err := boot.ResolveRootFS(ctx, o.RootFS, o.Refresh, tempPath)
		if err != nil {
			return 0, err
		}
		if root, err = newGuestRoot(fs, o.RootFSMode); err != nil {
			return 0, err
		}
	}

	shares := normalizeShares(o.Shares)
	config := map[string]string{
		"test-args.txt": strings.Join(o.Args, "\n"),
		// KEY=VALUE lines the guest adds to the binary's environment.
		"test-env.txt":    strings.Join(o.Env, "\n"),
		"test-cwd.txt":    o.WorkDir,
		"test-shares.txt": shareList(shares),
	}

	initBin, err := buildInit(ctx, builder.Target{GOOS: a.GOOS, GOARCH: a.GOARCH}, o.EmbedFiles, tempPath)
	if err != nil {
		return 0, err
	}

	qmpSock := filepath.Join(tempPath, "qmp.sock")
	bc := arch.BootConfig{
		FirmwarePath: firmwarePath,
		QMPSock:      qmpSock,
		Accel:        o.Accel,
		UserSetCPU:   slices.Contains(o.QEMUArgs, "-cpu"),
		ExtraCmdline: o.ExtraCmdline,
	}
	var shareArgs []string
	if a.GOOS != "openbsd" { // OpenBSD has no 9p client; its shares are copies
		shareArgs = shareQEMUArgs(shares)
	}
	switch a.GOOS {
	case "freebsd":
		var modArgs []string
		if bc.DiskPath, modArgs, err = writeFreeBSDDisk(tempPath, a, env, initBin, o, shares, config); err != nil {
			return 0, err
		}
		shareArgs = append(shareArgs, modArgs...)
	case "openbsd":
		if bc.DiskPath, bc.CopyOutPath, err = writeOpenBSDImage(tempPath, a, env, initBin, o, shares, config); err != nil {
			return 0, err
		}
	default:
		if bc.InitrdPath, err = writeLinuxInitramfs(tempPath, o, env, root, shares, initBin, config); err != nil {
			return 0, err
		}
		bc.KernelPath, bc.DTBPath = env.KernelPath, env.DTBPath
		shareArgs = append(shareArgs, root.qemuArgs(a)...)
	}
	qemuArgs := slices.Concat(o.QEMUArgs, shareArgs, a.BootArgs(bc))
	slog.Debug("Running qemu", "binary", a.QEMUBinary, "args", qemuArgs)
	if o.Keep {
		slog.Info("qemu command (-keep)", "cmdline", quoteCommand(a.QEMUBinary, qemuArgs))
	}
	// qctx also ends when the watchdog kills a stalled guest.
	qctx, qcancel := context.WithCancel(ctx)
	defer qcancel()
	qcmd := exec.CommandContext(qctx, a.QEMUBinary, qemuArgs...)
	wd := &watchdog{markers: stallMarkers[a.GOOS], grace: stallGrace, kill: qcancel}
	defer wd.stop()
	// Set once the QMP handshake completes. The guest forwards QMP commands by
	// printing "[QMP]<json>", which tests only do well after boot.
	var qmpConn atomic.Pointer[qmp.Conn]
	// The last console lines, so a run that never reports a verdict (kernel panic,
	// init crash, bad qemu args, timeout) can show what the guest last printed.
	const tailMax = 25
	var tail []string
	recordTail := func(line []byte) {
		if s := string(bytes.TrimRight(line, "\r\n")); s != "" {
			tail = append(tail, s)
			if len(tail) > tailMax {
				tail = tail[len(tail)-tailMax:]
			}
		}
	}
	stdout := &streamWriter{w: os.Stdout, onQMP: func(cmd string) {
		q := qmpConn.Load()
		if q == nil {
			slog.Warn("dropping [QMP] command: qmp not connected", "cmd", cmd)
		} else if err := q.Send(cmd); err != nil {
			slog.Error("forward qmp command", "err", err)
		}
	}}
	stderr := &streamWriter{w: os.Stderr}
	var v verdict
	lp := &logParser{
		fn: func(key, line []byte) error {
			recordTail(line)
			if len(key) == 0 {
				wd.check(line)
				slog.Debug(string(line))
				return nil
			}
			// Never return an error from this callback: it would propagate out
			// of lp.Write, stop the os/exec copier draining qemu's stdout, and
			// hang qemu until the deadline.
			switch k := string(key); k {
			case "STDOUT", "STDOUT-":
				stdout.record(line, k == "STDOUT-")
			case "STDERR", "STDERR-":
				stderr.record(line, k == "STDERR-")
			case "WARN":
				slog.Warn("guest: " + string(bytes.TrimRight(line, "\r\n")))
			default:
				if !v.record(k, line) {
					slog.Warn("unknown log key", "key", k, "line", string(bytes.TrimRight(line, "\n")))
				}
			}
			return nil
		},
		partial: wd.check,
	}
	qcmd.Stdout = lp
	qcmd.Stderr = lp
	if err := qcmd.Start(); err != nil {
		return 0, fmt.Errorf("qemu start: %w", err)
	}
	// Connect the QMP control channel while the VM boots. Best-effort: a failure
	// only disables QMP-driven tests, which then skip or time out.
	if q, err := qmp.Dial(qmpSock, 5*time.Second); err != nil {
		slog.Error("connect qmp", "err", err)
	} else {
		qmpConn.Store(q)
		//nolint:errcheck // QMP is best-effort; a close error cannot affect the result.
		defer q.Close()
	}
	waitErr := qcmd.Wait()
	// Process any final line buffered without a trailing newline. Wait has already
	// joined the output copier goroutines, so nothing races here.
	if err := lp.flush(); err != nil {
		return 0, err
	}
	stdout.flush()
	if bc.CopyOutPath != "" {
		// Even after a timeout: the done record shows the guest finished.
		if done, err := copyOutShares(bc.CopyOutPath, shares); err != nil {
			return 0, fmt.Errorf("copy out shares: %w", err)
		} else if !done {
			slog.Warn("guest did not copy out the writable shares; their changes are lost")
		}
	}
	if waitErr != nil && !wd.killed.Load() {
		// A context kill surfaces as a generic Wait error (qemu was SIGKILLed);
		// report the cause instead.
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return 0, &noVerdictError{msg: fmt.Sprintf("timed out after %s", o.Timeout), tail: tail, err: ctx.Err()}
		case ctx.Err() != nil:
			return 0, &noVerdictError{msg: "interrupted", tail: tail, err: ctx.Err()}
		}
		return 0, &noVerdictError{msg: fmt.Sprintf("qemu failed: %v", waitErr), tail: tail, err: waitErr}
	}

	switch {
	case v.failure != "":
		return 0, errors.New("guest: " + v.failure)
	case v.exited:
		return v.code, nil
	case wd.line != "":
		return 0, &noVerdictError{msg: "guest kernel failed: " + wd.line, tail: tail}
	}
	// A clean qemu exit with no verdict means the guest powered off without
	// printing [TESTS:EXIT]/[TESTS:FAIL]: a boot or init failure.
	return 0, &noVerdictError{msg: "guest did not report an exit status (boot or init failure)", tail: tail}
}

// verdict is the outcome the guest init reports on the console: the binary's
// exit code ([TESTS:EXIT] n), or why it produced none ([TESTS:FAIL] reason).
type verdict struct {
	exited  bool
	code    int
	failure string
}

// record applies a verdict line, reporting false when key is not a verdict key.
func (v *verdict) record(key string, line []byte) bool {
	text := strings.TrimSpace(string(line))
	switch key {
	case "EXIT":
		code, err := strconv.Atoi(text)
		if err != nil {
			v.failure = fmt.Sprintf("malformed exit status %q", text)
			return true
		}
		v.exited, v.code = true, code
	case "FAIL":
		if text == "" {
			text = "failed"
		}
		v.failure = text
	default:
		return false
	}
	return true
}

// noVerdictError reports a run in which the guest reported no verdict. It carries the
// captured console tail and unwraps to the underlying cause, so a timeout still
// matches context.DeadlineExceeded.
type noVerdictError struct {
	msg  string
	tail []string
	err  error
}

func (e *noVerdictError) Error() string { return e.msg + tailSuffix(e.tail) }
func (e *noVerdictError) Unwrap() error { return e.err }

// tailSuffix formats captured console lines for an error message, or "" if none.
func tailSuffix(tail []string) string {
	if len(tail) == 0 {
		return ""
	}
	return "; last console output:\n" + strings.Join(tail, "\n")
}

// quoteCommand renders a binary + args as a roughly copy-pasteable shell command.
func quoteCommand(bin string, args []string) string {
	var b strings.Builder
	b.WriteString(bin)
	for _, a := range args {
		b.WriteByte(' ')
		if strings.ContainsAny(a, " \t") {
			b.WriteByte('\'')
			b.WriteString(a)
			b.WriteByte('\'')
		} else {
			b.WriteString(a)
		}
	}
	return b.String()
}

func copyEmbedFS(out *os.Root, efs embed.FS) error {
	return fs.WalkDir(efs, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "." {
				return nil
			}
			return out.Mkdir(path, 0o755)
		}
		fi, err := efs.Open(path)
		if err != nil {
			return err
		}
		fo, err := out.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			_ = fi.Close()
			return err
		}
		_, err = io.Copy(fo, fi)
		_ = fi.Close()
		fiErr := fo.Close()
		if err == nil {
			err = fiErr
		}
		return err
	})
}

// resolveModules resolves the requested module names against the bundle's modules
// tree and returns each resulting .ko, in dependency order, as an entry at the
// initramfs root named by its basename, which modules.Resolve guarantees is
// unique.
func resolveModules(names, optional []string, modulesDir string) ([]builder.Entry, error) {
	load, skipped, err := modules.Resolve(modulesDir, names, optional)
	if err != nil {
		return nil, err
	}
	if len(skipped) != 0 {
		slog.Debug("modules not loaded", "modules", skipped)
	}
	var files []builder.Entry
	for _, m := range load {
		data, err := os.ReadFile(m.HostPath)
		if err != nil {
			return nil, fmt.Errorf("read module %q: %w", m.HostPath, err)
		}
		files = append(files, builder.Entry{Name: m.Base, Data: data, Mode: 0o644})
		slog.Debug("packing module", "name", m.Name, "file", m.Base, "bytes", len(data))
	}
	return files, nil
}

// warnGuestMemory warns when what, totalBytes held in guest RAM, is >=25% of
// the guest's -mem.
func warnGuestMemory(what string, totalBytes int64, mem string) {
	memBytes, ok := parseMemBytes(mem)
	if !ok || memBytes <= 0 {
		return
	}
	if totalBytes*4 >= memBytes {
		slog.Warn(what+" is large relative to guest RAM. Consider raising -mem",
			"bytes", totalBytes, "memBytes", memBytes)
	}
}

// unitMult returns the byte multiplier for a qemu -m unit letter.
func unitMult(b byte) (int64, bool) {
	switch b {
	case 'b', 'B':
		return 1, true
	case 'k', 'K':
		return 1 << 10, true
	case 'm', 'M':
		return 1 << 20, true
	case 'g', 'G':
		return 1 << 30, true
	case 't', 'T':
		return 1 << 40, true
	}
	return 0, false
}

// parseMemBytes parses a qemu -m value (bare MiB, or a B/K/M/G/T suffix with an
// optional binary "i" marker such as MiB or Gi) into bytes, reporting false when
// it cannot be parsed.
func parseMemBytes(mem string) (int64, bool) {
	s := strings.TrimSpace(mem)
	if s == "" {
		return 0, false
	}
	mult := int64(1 << 20) // qemu's default unit is MiB
	if m, ok := unitMult(s[len(s)-1]); ok {
		mult, s = m, s[:len(s)-1]
	}
	// An optional binary "i" marker (Mi, GiB, Ki) follows the unit letter and
	// consumes it next.
	if n := len(s); n > 1 && (s[n-1] == 'i' || s[n-1] == 'I') {
		s = s[:n-1]
		m, ok := unitMult(s[len(s)-1])
		if !ok {
			return 0, false
		}
		mult, s = m, s[:len(s)-1]
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 || n > math.MaxInt64/mult {
		return 0, false
	}
	return n * mult, true
}

// buildInit returns the guest init compiled for target. The embedded source is
// copied into workDir and built there, so the build works from any directory;
// the result is cached by target and source hash, since each `go test -exec`
// package run is a separate invocation.
func buildInit(ctx context.Context, target builder.Target, efs embed.FS, workDir string) ([]byte, error) {
	var cachePath string
	if dir, err := cache.CacheDir(); err != nil {
		slog.Debug("init cache unavailable", "err", err)
	} else if key, err := initKey(target, efs); err != nil {
		return nil, err
	} else {
		cachePath = filepath.Join(dir, key+cache.InitExt)
		if b, err := os.ReadFile(cachePath); err == nil {
			return b, nil
		}
	}

	root, err := os.OpenRoot(workDir)
	if err != nil {
		return nil, err
	}
	//nolint:errcheck // os.Root dir handle; nothing is buffered to flush on close.
	defer root.Close()
	if err := copyEmbedFS(root, efs); err != nil {
		return nil, fmt.Errorf("failed to copy embed files: %w", err)
	}
	slog.Debug("Building init", "goos", target.GOOS, "goarch", target.GOARCH)
	var buf bytes.Buffer
	if err := builder.GoBuild(ctx, &buf, target, filepath.Join(workDir, "internal", "init")); err != nil {
		return nil, fmt.Errorf("failed to build init: %w", err)
	}
	if cachePath != "" {
		if err := cache.WriteFileAtomic(cachePath, buf.Bytes()); err != nil {
			slog.Warn("cache init", "err", err)
		}
	}
	return buf.Bytes(), nil
}

// initKey hashes the target and the embedded init source into a cache key.
func initKey(target builder.Target, efs embed.FS) (string, error) {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s/%s\n", target.GOOS, target.GOARCH)
	err := fs.WalkDir(efs, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := efs.ReadFile(path)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(h, "%s %d\n", path, len(b))
		_, _ = h.Write(b)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeLinuxInitramfs builds the Linux initramfs in dir and returns its path: init,
// the binary as /tests, the config files, the requested kernel modules with
// test-modules.txt listing them in load order, the -overlay and -file files, and a
// root image's tree in the initramfs mode.
func writeLinuxInitramfs(dir string, o Options, env boot.Env, root guestRoot, shares []Share, initBin []byte, config map[string]string) (string, error) {
	// BootArgs always attaches a virtio-rng device; its driver feeds the guest
	// entropy pool.
	optional := []string{"virtio_rng"}
	if len(shares) != 0 {
		// The default bundles build 9p as modules, so a share cannot mount until
		// the filesystem and its virtio transport are loaded. The resolver pulls in
		// their dependencies and skips them where 9p is built in or missing.
		optional = append(optional, "9p", "9pnet_virtio")
	}
	for _, m := range root.modules() {
		if !slices.Contains(optional, m) {
			optional = append(optional, m)
		}
	}
	files := []builder.Entry{
		{Name: "init", Data: initBin, Mode: 0o755},
		{Name: "tests", Src: o.Binary, Mode: 0o755},
	}
	for name, data := range config {
		files = append(files, builder.Entry{Name: name, Data: []byte(data), Mode: 0o644})
	}
	mods, err := resolveModules(o.Modules, optional, env.ModulesPath)
	if err != nil {
		return "", err
	}
	modNames := make([]string, len(mods))
	for i, m := range mods {
		modNames[i] = m.Name
	}
	files = append(files, mods...)
	files = append(files, builder.Entry{Name: "test-modules.txt", Data: []byte(strings.Join(modNames, "\n")), Mode: 0o644})

	if root.switches() {
		files = append(files, builder.Entry{Name: rootConfig, Data: []byte(root.config()), Mode: 0o644})
	}

	var image []builder.Entry
	if root.mode == RootFSInitramfs {
		if image, err = imageEntries(root.Dir, files); err != nil {
			return "", err
		}
	}
	extra, err := guestFiles(image, o.Overlays, o.Files)
	if err != nil {
		return "", err
	}
	if err := checkGuestFiles(extra, files, shares); err != nil {
		return "", err
	}
	if root.switches() {
		for i := range extra {
			extra[i].Name = path.Join(extraDir, extra[i].Name)
		}
	}
	var total int64
	for _, e := range slices.Concat(mods, extra) {
		n, err := e.Size()
		if err != nil {
			return "", err
		}
		total += n
	}
	if total > 0 {
		warnGuestMemory("the modules and files in the initramfs (unpacked into guest memory)", total, o.Mem)
	}

	ifs, err := os.Create(filepath.Join(dir, "initramfs.gz"))
	if err != nil {
		return "", err
	}
	//nolint:errcheck // writeInitramfs' checked gzip close flushes the data. This close only releases the fd on error paths.
	defer ifs.Close()
	slog.Debug("Building initramfs")
	if err := writeInitramfs(ifs, extra, files); err != nil {
		return "", err
	}
	return ifs.Name(), nil
}

// writeInitramfs writes the gzipped initramfs holding the layers' entries.
func writeInitramfs(out io.Writer, layers ...[]builder.Entry) error {
	w := gzip.NewWriter(out)
	//nolint:errcheck // After a successful build the writer is closed and the error checked. This covers the failure paths.
	defer w.Close()

	if err := builder.BuildInitramfs(w, layers...); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("failed to close gzip file: %w", err)
	}
	return nil
}
