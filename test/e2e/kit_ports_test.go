//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the port capabilities of kits: port@1 publishes a port of
// the sandbox on the host, and host-port@1 makes a service on the
// loopback address of the host available in the sandbox. The static
// client testdata/hostport runs in the sandbox.

const (
	// hostportGuest is the path of hostport in the kit image.
	hostportGuest = "/usr/local/bin/hostport"
	// The sandbox ports of the host-port@1 requests of the test kit.
	hpTCPGuest  = 15432
	hpUDPGuest  = 15353
	hpLateGuest = 15999
	hpPubGuest  = 15800
	// hpKitPort is the sandbox port of the port@1 request.
	hpKitPort = 3000
	// hpUserPort is the sandbox port that the test publishes on the host
	// port of a host-port@1 request.
	hpUserPort = 3001
	// The rule IDs of the host port records.
	ruleKitHostPort = "kit:host-port"
	rulePublished   = "builtin:published-port"
	// udpRecordTimeout is the time for the record of a UDP flow. A UDP
	// flow ends after one minute with no datagram.
	udpRecordTimeout = 3 * time.Minute
)

// tcpAnswer is the answer of a hostTCPEcho to msg.
func tcpAnswer(msg string) string { return fmt.Sprintf("host %d:%s\n", len(msg), msg) }

// udpAnswer is the answer of a hostUDPEcho to the datagram msg.
func udpAnswer(msg string) string { return fmt.Sprintf("host %d:%s", len(msg), msg) }

// udpLine is the line of "hostport udp" for the answer to msg.
func udpLine(msg string) string {
	a := udpAnswer(msg)
	return fmt.Sprintf("%d %s\n", len(a), a)
}

// hostTCPEcho is a TCP server on 127.0.0.1 of the host. It reads all data
// of a connection, then writes tcpAnswer and closes the connection.
type hostTCPEcho struct {
	ln    net.Listener
	conns atomic.Int64
}

// startHostTCPEcho starts a hostTCPEcho on addr.
func startHostTCPEcho(t *testing.T, addr string) *hostTCPEcho {
	t.Helper()
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatalf("listen on %s: %v", addr, err)
	}
	e := &hostTCPEcho{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			e.conns.Add(1)
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(time.Minute))
				data, err := io.ReadAll(io.LimitReader(c, 1<<20))
				if err != nil {
					return
				}
				_, _ = io.WriteString(c, tcpAnswer(string(data)))
			}()
		}
	}()
	return e
}

func (e *hostTCPEcho) port() int { return e.ln.Addr().(*net.TCPAddr).Port }

// hostUDPEcho is a UDP server on 127.0.0.1 of the host. It answers each
// datagram with udpAnswer, to the address that sent it.
type hostUDPEcho struct {
	pc        *net.UDPConn
	datagrams atomic.Int64
}

// startHostUDPEcho starts a hostUDPEcho on a free port.
func startHostUDPEcho(t *testing.T) *hostUDPEcho {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen on UDP: %v", err)
	}
	e := &hostUDPEcho{pc: pc}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, src, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			e.datagrams.Add(1)
			_, _ = pc.WriteToUDP([]byte(udpAnswer(string(buf[:n]))), src)
		}
	}()
	return e
}

func (e *hostUDPEcho) port() int { return e.pc.LocalAddr().(*net.UDPAddr).Port }

// hostPortCapE2E returns a host-port@1 request with the config p.
func hostPortCapE2E(t *testing.T, p spec.HostPort) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(e2eCap(t, "host-port@1", false), p)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// portCapE2E returns a port@1 request with the config p.
func portCapE2E(t *testing.T, p spec.Port) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(e2eCap(t, "port@1", false), p)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// guestAddr returns 127.0.0.1:port.
func guestAddr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// i64 returns the value of p, or 0.
func i64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// waitHostPortRecord waits until the policy log of the sandbox has a host
// port record that matches m and ok (when ok is not nil), and returns it.
func (d *Daemon) waitHostPortRecord(t *testing.T, sandbox string, m recordMatch, timeout time.Duration, ok func(api.NetworkRecord) bool) api.NetworkRecord {
	t.Helper()
	m.PathType = api.PathTypeHostPort
	var found api.NetworkRecord
	var recs []api.NetworkRecord
	err := PollErr(timeout, func() error {
		recs = d.policyLog(t, "--sandbox", sandbox)
		for _, r := range recs {
			if m.match(r) && (ok == nil || ok(r)) {
				found = r
				return nil
			}
		}
		return errors.New("no record yet")
	})
	if err != nil {
		t.Fatalf("the policy log of %s has no host port record with %s after %v; records:\n%s", sandbox, m, timeout, formatRecords(recs))
	}
	return found
}

// TestKitHostPort checks host-port@1 and port@1: TCP and UDP through a
// host port, the host ports in the install hooks and the startup hooks,
// a host service that starts later, no access to other host ports, the
// published-port rule, the audit records, the permission surface, the
// published port of port@1, a restart of the sandbox and a restart of the
// daemon.
func TestKitHostPort(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	client, err := os.ReadFile(staticProgram(t, "hostport"))
	if err != nil {
		t.Fatal(err)
	}
	portsrv := staticProgram(t, "portsrv")

	// The host services. Nothing listens on latePort until the test
	// starts a service on it. pubPort becomes a published port of the
	// sandbox.
	tcpEcho := startHostTCPEcho(t, "127.0.0.1:0")
	udpEcho := startHostUDPEcho(t)
	latePort := freeHostPort(t, "127.0.0.1")
	pubPort := freeHostPort(t, "127.0.0.1")
	for pubPort == latePort {
		pubPort = freeHostPort(t, "127.0.0.1")
	}

	// The install hook uses the TCP host port, and the startup hook uses
	// the UDP host port. Each hook writes the output and the exit code of
	// hostport to a file, and does not fail.
	hook := func(out string, args ...string) spec.CommandLine {
		return append(spec.CommandLine{"/bin/sh", "-c", `out=$1; shift; "$@" > "$out" 2>&1; echo "exit $?" >> "$out"`, "sh", out, hostportGuest}, args...)
	}
	l := spec.Lifecycle{
		Install: []spec.InstallHook{{Command: hook("/var/tmp/hp-install.out", "tcp", guestAddr(hpTCPGuest), "install-hook"), Description: "use the TCP host port"}},
		Startup: []spec.StartupHook{{Command: hook("/var/tmp/hp-startup.out", "udp", guestAddr(hpUDPGuest), "startup-hook")}},
	}
	caps := []spec.Capability{
		hostPortCapE2E(t, spec.HostPort{Host: tcpEcho.port(), Container: hpTCPGuest}),
		hostPortCapE2E(t, spec.HostPort{Host: udpEcho.port(), Container: hpUDPGuest, Transport: "udp", Family: "ipv4"}),
		hostPortCapE2E(t, spec.HostPort{Host: latePort, Container: hpLateGuest}),
		hostPortCapE2E(t, spec.HostPort{Host: pubPort, Container: hpPubGuest}),
		portCapE2E(t, spec.Port{Container: hpKitPort}),
		lifecycleRequest(t, l),
	}
	files := []layerFile{
		{name: "usr/local/", mode: 0o755, dir: true},
		{name: "usr/local/bin/", mode: 0o755, dir: true},
		{name: strings.TrimPrefix(hostportGuest, "/"), mode: 0o755, content: string(client)},
	}
	ref := newRuntimeKit(t, d, e2eKit{caps: caps}, files, nil)
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	name := UniqueName("kithp")
	if err := createKitSandbox(ctx, t, d, name, "", true, refs...); err != nil {
		t.Fatalf("create a sandbox with host ports: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	run := func(args ...string) Result {
		t.Helper()
		return d.Exec(t, name, append([]string{hostportGuest}, args...)...)
	}

	t.Run("hooks", func(t *testing.T) {
		// The host ports are open before the install hooks and the
		// startup hooks run.
		pollGuestFile(t, d, name, "/var/tmp/hp-install.out", tcpAnswer("install-hook")+"exit 0\n")
		pollGuestFile(t, d, name, "/var/tmp/hp-startup.out", udpLine("startup-hook")+"exit 0\n")
	})

	tcpMsg := "tcp-" + randomHex(1500)
	t.Run("tcp", func(t *testing.T) {
		r := run("tcp", guestAddr(hpTCPGuest), tcpMsg)
		if r.Code != 0 || r.Stdout != tcpAnswer(tcpMsg) {
			t.Fatalf("TCP through the host port: %s", r)
		}
		rec := d.waitHostPortRecord(t, name, recordMatch{Decision: "allow", RuleID: ruleKitHostPort, Port: tcpEcho.port()}, recordTimeout,
			func(r api.NetworkRecord) bool { return i64(r.BytesSent) == int64(len(tcpMsg)) })
		if rec.Host != "127.0.0.1" || i64(rec.BytesReceived) != int64(len(tcpAnswer(tcpMsg))) {
			t.Errorf("the record of the TCP connection: host %q, %d bytes received", rec.Host, i64(rec.BytesReceived))
		}
	})

	udpMsgs := []string{"one", "", strings.Repeat("u", 4000), "last"}
	t.Run("udp", func(t *testing.T) {
		// Each datagram keeps its boundaries, an empty datagram too, and
		// each answer comes back to the socket that sent the datagram.
		r := run(append([]string{"udp", guestAddr(hpUDPGuest)}, udpMsgs...)...)
		var want strings.Builder
		for _, m := range udpMsgs {
			want.WriteString(udpLine(m))
		}
		if r.Code != 0 || r.Stdout != want.String() {
			t.Fatalf("UDP through the host port: %s", r)
		}
	})

	t.Run("on demand", func(t *testing.T) {
		// No service listens on the host port: the connection fails, and
		// the sandbox keeps running.
		if r := run("tcp", guestAddr(hpLateGuest), "early"); r.Code == 0 && strings.Contains(r.Stdout, "host") {
			t.Fatalf("a connection with no host service: %s", r)
		}
		d.waitHostPortRecord(t, name, recordMatch{Decision: "allow", RuleID: ruleKitHostPort, Port: latePort}, recordTimeout,
			func(r api.NetworkRecord) bool { return strings.Contains(str(r.Reason), "could not start") })
		// A service that starts later gets the next connection.
		startHostTCPEcho(t, guestAddr(latePort))
		Poll(t, portTimeout, "the late host service answers", func() error {
			if r := run("tcp", guestAddr(hpLateGuest), "late"); r.Code != 0 || r.Stdout != tcpAnswer("late") {
				return fmt.Errorf("%s", r)
			}
			return nil
		})
	})

	t.Run("no other host ports", func(t *testing.T) {
		// The sandbox reaches only the mapped ports: the host port numbers
		// themselves are not open in the sandbox.
		conns, datagrams := tcpEcho.conns.Load(), udpEcho.datagrams.Load()
		if r := run("tcp", guestAddr(tcpEcho.port()), "direct"); r.Code == 0 {
			t.Errorf("the sandbox reaches the host TCP port %d directly: %s", tcpEcho.port(), r)
		}
		if r := run("udp", guestAddr(udpEcho.port()), "direct"); r.Code == 0 {
			t.Errorf("the sandbox reaches the host UDP port %d directly: %s", udpEcho.port(), r)
		}
		if tcpEcho.conns.Load() != conns || udpEcho.datagrams.Load() != datagrams {
			t.Errorf("the host services got data that did not come through a host port")
		}
	})

	t.Run("published port", func(t *testing.T) {
		// A host port that is a published port of a sandbox does not
		// connect: no route goes from a sandbox to a sandbox.
		if _, r := d.publishPort(t, name, publishSpec("", pubPort, hpUserPort)); r.Code != 0 {
			t.Fatalf("publish the host port %d: %s", pubPort, r)
		}
		if r := run("tcp", guestAddr(hpPubGuest), "loop"); r.Code == 0 && strings.Contains(r.Stdout, "host") {
			t.Errorf("a host port that is a published port connects: %s", r)
		}
		d.waitHostPortRecord(t, name, recordMatch{Decision: "deny", RuleID: rulePublished, Port: pubPort}, recordTimeout, nil)
		d.MustRun(t, "port", "rm", name, strconv.Itoa(pubPort))
	})

	t.Run("surface", func(t *testing.T) {
		k := sandboxKit(ctx, t, d, name)
		if k.Surface == nil {
			t.Fatal("the kit state has no permission surface")
		}
		raw, _ := (*k.Surface)["hostPorts"].([]any)
		var got []string
		for _, v := range raw {
			s, _ := v.(string)
			got = append(got, s)
		}
		for _, want := range []string{
			fmt.Sprintf("%d->%d/tcp/ipv4", tcpEcho.port(), hpTCPGuest),
			fmt.Sprintf("%d->%d/udp/ipv4", udpEcho.port(), hpUDPGuest),
			fmt.Sprintf("%d->%d/tcp/ipv4", latePort, hpLateGuest),
		} {
			if !slices.Contains(got, want) {
				t.Errorf("the surface has the host ports %q, want %q", got, want)
			}
		}
	})

	var kitPort api.Port
	t.Run("port@1", func(t *testing.T) {
		// port@1 publishes the sandbox port on 127.0.0.1 with a free host
		// port.
		var found []api.Port
		for _, p := range d.portList(t, name) {
			if p.GuestPort == hpKitPort {
				found = append(found, p)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the published ports of sandbox port %d: %+v, want one", hpKitPort, found)
		}
		kitPort = found[0]
		if h := str(kitPort.HostIp); h != "" && h != "127.0.0.1" {
			t.Errorf("port@1 publishes on %s, want 127.0.0.1", h)
		}
		d.startPortsrv(t, name, portsrv, "echo="+guestAddr(hpKitPort))
		waitEcho(t, portAddr(kitPort))
	})

	t.Run("restart", func(t *testing.T) {
		// A start opens the host ports again, and keeps the port of
		// port@1.
		d.Sh(t, name, "rm /var/tmp/hp-startup.out")
		d.MustRun(t, "stop", name)
		d.MustRun(t, "start", name)
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		pollGuestFile(t, d, name, "/var/tmp/hp-startup.out", udpLine("startup-hook")+"exit 0\n")
		if r := run("tcp", guestAddr(hpTCPGuest), "again"); r.Code != 0 || r.Stdout != tcpAnswer("again") {
			t.Errorf("TCP after a restart: %s", r)
		}
		var found []api.Port
		for _, p := range d.portList(t, name) {
			if p.GuestPort == hpKitPort {
				found = append(found, p)
			}
		}
		if kitPort.HostPort != 0 && (len(found) != 1 || found[0].HostPort != kitPort.HostPort) {
			t.Errorf("the published ports of sandbox port %d after a restart: %+v, want host port %d", hpKitPort, found, kitPort.HostPort)
		}
	})

	t.Run("daemon restart", func(t *testing.T) {
		// A new daemon opens the host ports of a running sandbox again.
		d.Stop(t)
		d.Start(t)
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		Poll(t, portTimeout, "the host port works after a daemon restart", func() error {
			if r := run("tcp", guestAddr(hpTCPGuest), "recovered"); r.Code != 0 || r.Stdout != tcpAnswer("recovered") {
				return fmt.Errorf("%s", r)
			}
			return nil
		})
	})

	t.Run("udp record", func(t *testing.T) {
		// A UDP flow gives one record when it ends.
		var size int64
		for _, m := range udpMsgs {
			size += int64(len(m))
		}
		d.waitHostPortRecord(t, name, recordMatch{Decision: "allow", RuleID: ruleKitHostPort, Port: udpEcho.port()}, udpRecordTimeout,
			func(r api.NetworkRecord) bool { return i64(r.BytesSent) == size })
	})

	// No data of a connection goes into the daemon log or the records.
	if strings.Contains(d.Log(), tcpMsg) {
		t.Error("the daemon log has the data of a host port connection")
	}
	for _, r := range d.policyLog(t, "--sandbox", name) {
		if strings.Contains(str(r.Reason), tcpMsg) {
			t.Errorf("a record has the data of a host port connection: %+v", r)
		}
	}
}
