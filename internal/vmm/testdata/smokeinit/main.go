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
// The test builds it as a static binary.
package main

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/guestproto"
)

// Agent is the agent name in the hello answer.
const Agent = "sandpit-smoke-init"

// The read-write share of TestKVMSmoke, and the file that the init writes
// in it. The file holds the agent name and a newline.
const (
	shareTag  = "m0"
	shareFile = "smoke"
)

func main() {
	_ = unix.Mount("devtmpfs", "/dev", "devtmpfs", unix.MS_NOSUID, "")
	_ = unix.Mount("sysfs", "/sys", "sysfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "")
	logf("started")
	if err := writeShare(); err != nil {
		logf("share %s: %v", shareTag, err)
	}
	ln, err := listen(guestproto.VsockPort)
	if err != nil {
		logf("listen: %v", err)
		powerOff()
	}
	logf("listening on vsock port %d", guestproto.VsockPort)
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
