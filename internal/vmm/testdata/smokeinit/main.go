// Command smokeinit is the guest init of the KVM smoke test of the libkrun
// helper (TestKVMSmoke). It runs as PID 1 in the microVM:
//
//  1. It mounts devtmpfs on /dev and sysfs on /sys, and writes its
//     messages to /dev/kmsg, so that they show on the serial console.
//  2. It mounts the read-write share shareTag on /mnt with virtio-fs, and
//     writes the file shareFile in it. The test reads the file on the host.
//  3. It listens on the vsock port of the guest agent and answers
//     guestproto OpHello.
//  4. On OpShutdown, it powers the VM off with the reboot command of the
//     guest agent (see powerOffCmd in package guest/agent).
//
// It also writes "report" lines with facts about the VM: the number of
// CPUs, the mode of the init file and the virtio-blk disks. The Windows
// spike (scripts/windows/spike.ps1) reads these lines from the console.
// When the kernel command line has spikeParam, the init also checks the
// read-write share for the spike (see spikeShare). TestKVMSmoke ignores
// the report lines.
//
// The test builds it as a static binary.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Agent is the agent name in the hello answer.
const Agent = "sandpit-smoke-init"

// The read-write share of TestKVMSmoke, and the file that the init writes
// in it. The file holds the agent name and a newline.
const (
	shareTag  = "m0"
	shareFile = "smoke"
)

// spikeParam turns on the share checks of the Windows spike. The kernel
// gives a command line parameter "name=value" that it does not know to
// init as an environment variable. A name with a dot is a module
// parameter, so the name has no dot.
const spikeParam = "sandpit_spike"

func main() {
	_ = unix.Mount("devtmpfs", "/dev", "devtmpfs", unix.MS_NOSUID, "")
	_ = unix.Mount("sysfs", "/sys", "sysfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "")
	logf("started")
	report()
	shareErr := writeShare()
	if shareErr != nil {
		logf("share %s: %v", shareTag, shareErr)
	}
	ln, err := listen(guestproto.VsockPort)
	if err != nil {
		logf("listen: %v", err)
		powerOff()
	}
	logf("listening on vsock port %d", guestproto.VsockPort)
	if os.Getenv(spikeParam) == "1" {
		// The checks run after the listen, so that they do not change the
		// time to the first hello.
		go spikeShare(shareErr == nil)
	}
	h := handler{stop: make(chan struct{})}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				logf("accept: %v", err)
				powerOff()
			}
			go func() { _ = guestproto.Serve(c, h) }()
		}
	}()
	<-h.stop
	// The answer of OpShutdown goes out before the power off.
	time.Sleep(200 * time.Millisecond)
	powerOff()
}

type handler struct{ stop chan struct{} }

func (h handler) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case guestproto.OpHello:
		logf("hello")
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: Agent})
	case guestproto.OpShutdown:
		logf("shutdown")
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		select {
		case <-h.stop:
		default:
			close(h.stop)
		}
	default:
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation"})
	}
}

// writeShare mounts the share shareTag on /mnt and writes shareFile in it.
func writeShare() error {
	if err := unix.Mount(shareTag, "/mnt", "virtiofs", unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return err
	}
	return os.WriteFile("/mnt/"+shareFile, []byte(Agent+"\n"), 0o644)
}

// report writes the report lines that need no share: "report cpus N",
// "report init-mode MODE" and one "report disk NAME serial=S ro=0|1" line
// for each virtio-blk disk.
func report() {
	logf("report cpus %d", runtime.NumCPU())
	if fi, err := os.Stat(os.Args[0]); err != nil {
		logf("report init-mode error %v", err)
	} else {
		logf("report init-mode %04o", fi.Mode().Perm())
	}
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		logf("report disk error %v", err)
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "vd") {
			continue
		}
		logf("report disk %s serial=%s ro=%s", name, readSys("/sys/block/"+name+"/serial"), readSys("/sys/block/"+name+"/ro"))
	}
}

// readSys reads a short sysfs value. It gives "-" when the file cannot be
// read, and it replaces each space and control character with "_".
func readSys(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "-"
	}
	v := strings.TrimSpace(string(b))
	if len(v) > 64 {
		v = v[:64]
	}
	v = strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return '_'
		}
		return r
	}, v)
	if v == "" {
		return "-"
	}
	return v
}

// spikeShare checks the read-write share for check S6 of the Windows spike.
// It writes these report lines, and "report done" at the end:
//
//   - "exec-before MODE|none": the mode of the file smoke-exec at the start.
//     The spike starts the VM two times with the same share, so the second
//     start shows if the mode of the first start stays.
//   - "exec-after MODE": the mode of smoke-exec after chmod 0755.
//   - "case sensitive|insensitive": whether "CaseTest" is also "casetest".
//   - "rename-open ok|error ...": a rename over a file that is open.
//   - "walk files=N dirs=N ms=N" or "walk none": the time of a walk with
//     lstat over the folder tree, as "git status" does. The spike script
//     makes the tree.
func spikeShare(mounted bool) {
	defer logf("report done")
	if !mounted {
		logf("report share error not mounted")
		return
	}
	exe := "/mnt/smoke-exec"
	before := "none"
	if fi, err := os.Lstat(exe); err == nil {
		before = fmt.Sprintf("%04o", fi.Mode().Perm())
	}
	logf("report exec-before %s", before)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o644); err != nil {
		logf("report exec-after error %v", err)
	} else if err := os.Chmod(exe, 0o755); err != nil {
		logf("report exec-after error %v", err)
	} else if fi, err := os.Lstat(exe); err != nil {
		logf("report exec-after error %v", err)
	} else {
		logf("report exec-after %04o", fi.Mode().Perm())
	}

	if err := os.WriteFile("/mnt/CaseTest", []byte("case\n"), 0o644); err != nil {
		logf("report case error %v", err)
	} else {
		_, err := os.Lstat("/mnt/casetest")
		switch {
		case err == nil:
			logf("report case insensitive")
		case errors.Is(err, fs.ErrNotExist):
			logf("report case sensitive")
		default:
			logf("report case error %v", err)
		}
		_ = os.Remove("/mnt/CaseTest")
	}

	a, b := "/mnt/rename-a", "/mnt/rename-b"
	err := os.WriteFile(a, []byte("a\n"), 0o644)
	if err == nil {
		err = os.WriteFile(b, []byte("b\n"), 0o644)
	}
	if err == nil {
		var f *os.File
		if f, err = os.Open(a); err == nil {
			err = os.Rename(b, a)
			f.Close()
		}
	}
	if err != nil {
		logf("report rename-open error %v", err)
	} else {
		logf("report rename-open ok")
	}
	_ = os.Remove(a)
	_ = os.Remove(b)

	start := time.Now()
	files, dirs := 0, 0
	err = filepath.WalkDir("/mnt/tree", func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if _, err := d.Info(); err != nil {
			return err
		}
		if d.IsDir() {
			dirs++
		} else {
			files++
		}
		return nil
	})
	switch {
	case errors.Is(err, fs.ErrNotExist) && files == 0 && dirs == 0:
		logf("report walk none")
	case err != nil:
		logf("report walk error %v", err)
	default:
		logf("report walk files=%d dirs=%d ms=%d", files, dirs, time.Since(start).Milliseconds())
	}
}

// logf writes a kernel log message. The level 2 (critical) puts it on the
// console also with "quiet" on the kernel command line.
func logf(format string, args ...any) {
	msg := fmt.Sprintf("<2>"+Agent+": "+format+"\n", args...)
	if f, err := os.OpenFile("/dev/kmsg", os.O_WRONLY, 0); err == nil {
		_, _ = f.WriteString(msg)
		f.Close()
	}
}

// powerOff ends the VM. PID 1 must not end, so it waits when the call
// fails.
func powerOff() {
	unix.Sync()
	_, err := os.Stat("/sys/firmware/acpi")
	cmd := unix.LINUX_REBOOT_CMD_POWER_OFF
	if runtime.GOARCH == "amd64" && err != nil {
		cmd = unix.LINUX_REBOOT_CMD_RESTART
	}
	logf("powering the VM off with reboot command %#x", cmd)
	if err := unix.Reboot(cmd); err != nil {
		logf("reboot: %v", err)
	}
	for {
		time.Sleep(time.Hour)
	}
}

// listen listens on a vsock stream port.
func listen(port uint32) (net.Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		return nil, err
	}
	if err := unix.Listen(fd, 16); err != nil {
		return nil, err
	}
	return listener(fd), nil
}

// listener is a blocking vsock listener. The net package has no vsock.
type listener int

func (l listener) Accept() (net.Conn, error) {
	nfd, _, err := unix.Accept4(int(l), unix.SOCK_CLOEXEC)
	if err != nil {
		return nil, err
	}
	return &conn{f: os.NewFile(uintptr(nfd), "vsock")}, nil
}
func (l listener) Close() error   { return unix.Close(int(l)) }
func (l listener) Addr() net.Addr { return addr{} }

type conn struct{ f *os.File }

func (c *conn) Read(b []byte) (int, error)         { return c.f.Read(b) }
func (c *conn) Write(b []byte) (int, error)        { return c.f.Write(b) }
func (c *conn) Close() error                       { return c.f.Close() }
func (c *conn) LocalAddr() net.Addr                { return addr{} }
func (c *conn) RemoteAddr() net.Addr               { return addr{} }
func (c *conn) SetDeadline(t time.Time) error      { return nil }
func (c *conn) SetReadDeadline(t time.Time) error  { return nil }
func (c *conn) SetWriteDeadline(t time.Time) error { return nil }

type addr struct{}

func (addr) Network() string { return "vsock" }
func (addr) String() string  { return "vsock" }
