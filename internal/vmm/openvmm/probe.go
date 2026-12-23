package openvmm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Limits of the probe. Variables, so that tests can change them.
var (
	// probeBootTimeout limits the test boot. The guest kernel has no init
	// in the test boot share, so it stops and restarts after a few
	// seconds, which ends openvmm.exe.
	probeBootTimeout = 30 * time.Second
	// probeVersionTimeout limits "openvmm.exe --version".
	probeVersionTimeout = 10 * time.Second
	// probeStopWait is how long the probe waits for openvmm.exe to end
	// after it closed the standard input, and again after it ended the
	// process.
	probeStopWait = 5 * time.Second
)

const (
	// probeMemoryMiB is the memory of the test VM of the probe.
	probeMemoryMiB = 256
	// maxProbeConsole is the most guest console output that the probe
	// keeps.
	maxProbeConsole = 1 << 20
	// maxProbeOutput is the most output of openvmm.exe that the probe
	// keeps (the end of the output).
	maxProbeOutput = 4 << 10
	// maxProbeText is the longest text of openvmm.exe in a probe result.
	maxProbeText = 200
	// kernelStarted is the first line of the guest kernel. The console
	// gets it when the virtio console comes up, because the kernel then
	// writes its whole log buffer to the console.
	kernelStarted = "Linux version"
	// rootFailed is the message of a guest kernel that cannot mount the
	// root file system.
	rootFailed = "VFS: Unable to mount root fs"
)

// prober runs the checks of "sandpit-vmm openvmm --probe".
type prober struct {
	// whp checks the Windows Hypervisor Platform.
	whp func() error
	// jail checks the jail of the probe process.
	jail func() error
	// version runs "openvmm.exe --version" and returns the version line.
	version func(exe string) (string, error)
	// starter starts openvmm.exe for the test boot.
	starter starter
	// arch is the CPU architecture of the host.
	arch string
}

func newProber() prober {
	return prober{whp: checkWHP, jail: checkJail, version: openvmmVersion, starter: execStarter{}, arch: runtime.GOARCH}
}

// run runs all checks. dir is an empty folder for the test files. The
// test boot runs only when the checks of WHP and of openvmm.exe passed.
func (p prober) run(dir, kernel, exe string) vmmconf.OpenVMMProbeResult {
	var r vmmconf.OpenVMMProbeResult
	if err := p.whp(); err != nil {
		r.WHP = err.Error()
	}
	if v, err := p.version(exe); err != nil {
		r.OpenVMM = err.Error()
	} else {
		r.Version = v
	}
	if r.WHP == "" && r.OpenVMM == "" {
		if err := p.boot(dir, kernel, exe); err != nil {
			r.Boot = err.Error()
		}
	} else {
		r.Boot = "not tried, because an earlier check failed"
	}
	if err := p.jail(); err != nil {
		r.Jail = err.Error()
	}
	return r
}

// probeCommandLine is the kernel command line of the test boot: the
// command line of a sandbox, without "quiet", so that the kernel writes
// its first line to the console.
func probeCommandLine() string {
	return strings.Replace(commandLine(), " quiet", "", 1)
}

// boot starts a small test VM with the kernel: one CPU, an empty
// read-only boot share as the root file system, the virtio console and
// the hybrid vsock device in dir. The check passes when the guest console
// shows the first line of the kernel, and no error about the root file
// system.
func (p prober) boot(dir, kernel, exe string) error {
	if !filepath.IsAbs(dir) || !filepath.IsAbs(kernel) || !filepath.IsAbs(exe) {
		return errors.New("the probe needs absolute paths")
	}
	dir, kernel, exe = filepath.Clean(dir), filepath.Clean(kernel), filepath.Clean(exe)
	boot := filepath.Join(dir, "boot")
	if err := os.Mkdir(boot, 0o700); err != nil {
		return err
	}
	cfg := &vmmconf.Config{
		Kind:       vmmconf.KindOpenVMM,
		RuntimeDir: dir,
		VM:         &vmmconf.VM{OpenVMM: exe, Kernel: kernel, CPUs: 1, MemoryMiB: probeMemoryMiB, BootDir: boot},
	}
	rt := Runtime{
		Arch:          p.arch,
		CommandLine:   probeCommandLine(),
		ConsoleSocket: filepath.Join(dir, vmmconf.ConsoleSocket),
		VsockSocket:   filepath.Join(dir, vmmconf.VsockSocket),
	}
	args, err := Args(cfg, rt)
	if err != nil {
		return err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	defer inW.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		return err
	}
	proc, err := p.starter.Start(&command{Path: exe, Args: args, Env: childEnv(os.Getenv), Dir: dir, Stdin: inR, Stdout: outW, Stderr: outW})
	inR.Close()
	outW.Close()
	if err != nil {
		outR.Close()
		return fmt.Errorf("start openvmm.exe: %w", err)
	}
	output := &tailBuffer{max: maxProbeOutput}
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		defer outR.Close()
		_, _ = output.ReadFrom(outR)
	}()
	vmDone := make(chan struct{})
	var code int
	var waitErr error
	go func() {
		code, waitErr = proc.Wait()
		close(vmDone)
	}()
	console := &headBuffer{max: maxProbeConsole}
	conDone := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		defer close(conDone)
		readConsole(ctx, rt.ConsoleSocket, console, vmDone)
	}()

	exited := true
	select {
	case <-vmDone:
	case <-time.After(probeBootTimeout):
		exited = false
		inW.Close()
		select {
		case <-vmDone:
		case <-time.After(probeStopWait):
			_ = proc.Kill()
			select {
			case <-vmDone:
			case <-time.After(probeStopWait):
			}
		}
	}
	// The console and the output end with openvmm.exe. A process that
	// does not end keeps them open, so the waits have a limit.
	cancel()
	for _, ch := range []chan struct{}{conDone, outDone} {
		select {
		case <-ch:
		case <-time.After(probeStopWait):
		}
	}
	text := console.String()
	switch {
	case strings.Contains(text, rootFailed):
		return errors.New("the guest kernel started, but it cannot mount the read-only virtio-fs boot share")
	case strings.Contains(text, kernelStarted):
		return nil
	case !exited:
		return fmt.Errorf("the guest kernel did not start in %s%s", probeBootTimeout, lastLine(output.String()))
	case waitErr != nil:
		return fmt.Errorf("the guest kernel did not start: openvmm.exe: %v%s", waitErr, lastLine(output.String()))
	default:
		return fmt.Errorf("the guest kernel did not start: openvmm.exe ended with exit code %d%s", code, lastLine(output.String()))
	}
}

// readConsole connects to the console socket p, again after a pause when
// the socket is not there yet, and copies the console output into w. It
// ends when the output ends after a connection, or when done or ctx ends.
func readConsole(ctx context.Context, p string, w *headBuffer, done <-chan struct{}) {
	pause := consoleRetryMin
	for {
		var d net.Dialer
		dctx, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := d.DialContext(dctx, "unix", p)
		cancel()
		if err == nil {
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			_, _ = w.ReadFrom(conn)
			stop()
			conn.Close()
			return
		}
		select {
		case <-time.After(pause):
		case <-done:
			return
		case <-ctx.Done():
			return
		}
		pause = min(pause*2, consoleRetryMax)
	}
}

// lastLine returns ": " and the last line of out with text, cleaned and
// cut, or "" when out has no text.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\r\n\t "), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if s := cleanText(lines[i], maxProbeText); strings.TrimSpace(s) != "" {
			return ": " + strings.TrimSpace(s)
		}
	}
	return ""
}

// openvmmVersion checks openvmm.exe at exe: the file is there, and it
// answers --version. It returns the first line of the answer, cleaned and
// cut.
func openvmmVersion(exe string) (string, error) {
	if !filepath.IsAbs(exe) {
		return "", fmt.Errorf("the path %q of openvmm.exe is not absolute", exe)
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return "", fmt.Errorf("openvmm.exe: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", exe)
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeVersionTimeout)
	defer cancel()
	out := &headBuffer{max: maxProbeOutput}
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Env = childEnv(os.Getenv)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = sysProcAttr()
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return "", errors.New("openvmm.exe did not answer --version in time")
	case err != nil:
		return "", fmt.Errorf("openvmm.exe --version failed: %v%s", err, lastLine(out.String()))
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if s := strings.TrimSpace(cleanText(line, maxProbeText)); s != "" {
			return s, nil
		}
	}
	return "", errors.New("openvmm.exe --version gave no version")
}

// headBuffer keeps the first max bytes that it gets, and drops the rest.
// It is safe for concurrent use.
type headBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *headBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// ReadFrom copies r into b until r ends.
func (b *headBuffer) ReadFrom(r io.Reader) (int64, error) {
	return copyInto(b, r)
}

func (b *headBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// tailBuffer keeps the last max bytes that it gets. It is safe for
// concurrent use.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if len(p) > b.max {
		p = p[len(p)-b.max:]
	}
	if over := len(b.buf) + len(p) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

// ReadFrom copies r into b until r ends.
func (b *tailBuffer) ReadFrom(r io.Reader) (int64, error) {
	return copyInto(b, r)
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// copyInto copies r into w until r ends. A read error ends the copy, and
// copyInto returns no error, because the end of the output of a process
// is often an error of the pipe.
func copyInto(w io.Writer, r io.Reader) (int64, error) {
	buf := make([]byte, 32<<10)
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			total += int64(n)
		}
		if err != nil {
			return total, nil
		}
	}
}
