//go:build unix

package openvmm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestMain runs the test binary as a fake openvmm.exe when the helper or
// the probe starts it. The fake gets the arguments of Args, and it has no
// other way to know that it is a fake: the helper gives it a fixed
// environment.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "--single-process" || os.Args[1] == "--version") {
		// syscall.Exit, because os.Exit of a test program with coverage
		// writes a warning to the standard error output of openvmm.exe.
		syscall.Exit(fakeOpenVMM(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// Files of the fake in its working folder.
const (
	// fakeModeFile selects the behaviour of the fake (see fakeOpenVMM).
	fakeModeFile = "fake-mode"
	// fakeArgsFile gets the arguments of the fake as a JSON list.
	fakeArgsFile = "fake-args.json"
)

// fakeGuestMAC is the guest MAC of the frames of the fake guest.
var fakeGuestMAC = tcpip.LinkAddress([]byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xde})

// noValueFlags are the flags of openvmm.exe that take no value.
var noValueFlags = map[string]bool{"--single-process": true, "--virtio-rng": true, "--device-tree": true}

// fakeOpenVMM is a fake openvmm.exe. It writes its environment to the
// standard error, which the helper copies into its log. It serves the
// hybrid vsock socket and the console socket of its arguments, and it ends
// with exit code 0 when its standard input ends, as OpenVMM does. The
// fake guest agent answers OpHello, and OpShutdown ends the fake (the
// guest powers off). The fake guest network bridge refuses the first
// connect, and closes the first connection after an ARP exchange with the
// network stack of the helper.
//
// The file fakeModeFile in the working folder changes the behaviour:
//
//   - "ignore-stdin": the end of the standard input does not end the fake.
//   - "fail": the fake writes an error and ends at once with exit code 1.
//   - "reset": OpShutdown ends the fake with exitReset.
//   - "probe-root", "probe-fail", "probe-hang": see the probe tests. A
//     command line with no "quiet" is the test boot of the probe.
func fakeOpenVMM(args []string) int {
	if args[0] == "--version" {
		fmt.Println("openvmm 0.5.0 (fake)")
		return 0
	}
	fmt.Fprintln(os.Stderr, "env:", strings.Join(os.Environ(), " "))
	flags := map[string][]string{}
	for i := 0; i < len(args); i++ {
		if noValueFlags[args[i]] || i+1 == len(args) {
			flags[args[i]] = append(flags[args[i]], "")
			continue
		}
		flags[args[i]] = append(flags[args[i]], args[i+1])
		i++
	}
	if data, err := json.Marshal(args); err == nil {
		_ = os.WriteFile(fakeArgsFile, data, 0o600)
	}
	modeData, _ := os.ReadFile(fakeModeFile)
	mode := strings.TrimSpace(string(modeData))
	cmdline := first(flags["--cmdline"])
	probe := !strings.Contains(cmdline, "quiet")

	exit := make(chan int, 1)
	end := func(code int) {
		select {
		case exit <- code:
		default:
		}
	}
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		fmt.Fprintln(os.Stderr, "stdin closed")
		if mode != "ignore-stdin" {
			end(0)
		}
	}()
	if !probe && mode == "fail" {
		fmt.Fprintln(os.Stderr, "fake: cannot start the VM")
		return 1
	}
	if probe && mode == "probe-fail" {
		fmt.Fprintln(os.Stderr, "fake: cannot make the WHP partition")
		return 1
	}

	consoleText := "Linux \x1b[31mboots\r\nsecond"
	switch {
	case probe && mode == "probe-root":
		consoleText = "Linux version 6.18.0 (fake)\nVFS: Unable to mount root fs on unknown-block(0,0)\n"
	case probe && mode == "probe-hang":
		consoleText = "no kernel output\n"
	case probe:
		consoleText = "Linux version 6.18.0 (fake)\nKernel panic - not syncing: no init found\n"
	}
	cl, err := net.Listen("unix", strings.TrimPrefix(first(flags["--virtio-console"]), "listen="))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return 1
	}
	go func() {
		c, err := cl.Accept()
		if err != nil {
			return
		}
		_, _ = io.WriteString(c, consoleText)
		if probe && mode != "probe-hang" {
			// The kernel panics and resets the VM.
			time.Sleep(50 * time.Millisecond)
			end(exitReset)
		}
		// The connection stays open until the end of the process.
		_, _ = io.Copy(io.Discard, c)
	}()
	vl, err := net.Listen("unix", first(flags["--virtio-vsock-path"]))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake:", err)
		return 1
	}
	var netConnects atomic.Int32
	go func() {
		for {
			c, err := vl.Accept()
			if err != nil {
				return
			}
			go fakeHybrid(c, mode, end, &netConnects)
		}
	}()
	return <-exit
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

// fakeHybrid serves one connection of the hybrid vsock socket.
func fakeHybrid(c net.Conn, mode string, end func(int), netConnects *atomic.Int32) {
	defer c.Close()
	line, err := readHybridReply(c) // the CONNECT line has the same form
	if err != nil {
		return
	}
	switch string(line) {
	case fmt.Sprintf("CONNECT %d\n", guestproto.VsockPort):
		_, _ = io.WriteString(c, "OK 40000\n")
		_ = guestproto.Serve(c, fakeAgent{mode: mode, end: end})
	case fmt.Sprintf("CONNECT %d\n", guestproto.NetVsockPort):
		n := netConnects.Add(1)
		if n == 1 {
			// The bridge does not listen yet.
			return
		}
		_, _ = io.WriteString(c, "OK 40001\n")
		if err := fakeARP(c); err != nil {
			fmt.Fprintln(os.Stderr, "net:", err)
			return
		}
		fmt.Fprintf(os.Stderr, "net: the gateway answered on connection %d\n", n-1)
		if n == 2 {
			// The guest closes the first connection; the helper must
			// connect again.
			return
		}
		_, _ = io.Copy(io.Discard, c)
	}
}

// fakeAgent is the fake guest agent.
type fakeAgent struct {
	mode string
	end  func(int)
}

func (a fakeAgent) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case guestproto.OpHello:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake"})
	case guestproto.OpShutdown:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		code := exitPowerOff
		if a.mode == "reset" {
			code = exitReset
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			a.end(code)
		}()
	default:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: false, Error: "unknown operation"})
	}
}

// fakeARP sends ARP requests for the gateway on the network link c until
// the network stack of the helper answers.
func fakeARP(c net.Conn) error {
	gwMAC, _ := net.ParseMAC(netconf.GatewayMAC)
	req := make([]byte, header.EthernetMinimumSize+header.ARPSize)
	header.Ethernet(req).Encode(&header.EthernetFields{SrcAddr: fakeGuestMAC, DstAddr: header.EthernetBroadcastAddress, Type: header.ARPProtocolNumber})
	a := header.ARP(req[header.EthernetMinimumSize:])
	a.SetIPv4OverEthernet()
	a.SetOp(header.ARPRequest)
	copy(a.HardwareAddressSender(), fakeGuestMAC)
	guest, gw := netconf.GuestIP.As4(), netconf.GatewayIP.As4()
	copy(a.ProtocolAddressSender(), guest[:])
	copy(a.ProtocolAddressTarget(), gw[:])
	buf := make([]byte, guestproto.MaxNetFrame)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := guestproto.WriteNetFrame(c, req); err != nil {
			return err
		}
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		for {
			n, err := guestproto.ReadNetFrame(c, buf)
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					break
				}
				return err
			}
			eth := header.Ethernet(buf[:n])
			if eth.Type() != header.ARPProtocolNumber {
				continue
			}
			r := header.ARP(buf[header.EthernetMinimumSize:n])
			if r.IsValid() && r.Op() == header.ARPReply && bytes.Equal(r.HardwareAddressSender(), gwMAC) {
				_ = c.SetReadDeadline(time.Time{})
				return nil
			}
		}
	}
	return fmt.Errorf("no ARP reply from the gateway")
}
