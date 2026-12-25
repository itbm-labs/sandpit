//go:build e2e

package e2e

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of port publishing (docs/ports.md). The static server
// testdata/portsrv runs in the sandbox, and the test connects to the
// published host ports.

const (
	// portsrvGuest is the path of portsrv in a sandbox.
	portsrvGuest = "/tmp/portsrv"
	// greetLog is the file of the greet mode of portsrv.
	greetLog = "/tmp/portsrv-greet.log"
	// The guest ports of the portsrv listeners. Nothing listens on
	// guestNone.
	guestEcho  = 3000
	guestIPv6  = 3001
	guestSink  = 3002
	guestGreet = 3003
	guestNone  = 3999
	// portTimeout is the time for a published port to change its state,
	// or for a guest server to answer through it.
	portTimeout = 60 * time.Second
	// connTimeout is the longest time of one test connection.
	connTimeout = 3 * time.Minute
	// bigData is the size of the data of the integrity checks.
	bigData = 32 << 20
)

// copyPortsrv copies portsrv (bin) into the sandbox when it is not there.
// A stop can remove it, because /tmp can be a tmpfs. It does not copy
// again over a file that a running portsrv uses.
func (d *Daemon) copyPortsrv(t testing.TB, sandbox, bin string) {
	t.Helper()
	if r := d.Exec(t, sandbox, "test", "-x", portsrvGuest); r.Code != 0 {
		d.MustRun(t, "cp", bin, sandbox+":"+portsrvGuest)
	}
}

// startPortsrv copies portsrv (bin) into the sandbox when it is not
// there, and starts it in the background with the listeners of specs
// (MODE=ADDR). It waits until all listeners are open.
func (d *Daemon) startPortsrv(t testing.TB, sandbox, bin string, specs ...string) {
	t.Helper()
	d.copyPortsrv(t, sandbox, bin)
	id := randomHex(4)
	ready, errFile := "/tmp/portsrv-ready-"+id, "/tmp/portsrv-err-"+id
	// The error output of portsrv goes to errFile, for the failure
	// message.
	script := `e=$1; shift; exec "$@" 2>"$e"`
	args := append([]string{"exec", "-d", sandbox, "--", "sh", "-c", script, "sh", errFile,
		portsrvGuest, "-ready", ready, "-log", greetLog}, specs...)
	d.MustRun(t, args...)
	wait := `for i in $(seq 1 300); do [ -e "$1" ] && exit 0; sleep 0.1; done; cat "$2" >&2; exit 1`
	if r := d.Exec(t, sandbox, "sh", "-c", wait, "sh", ready, errFile); r.Code != 0 {
		t.Fatalf("portsrv %v did not start in 30 s in sandbox %s: %s", specs, sandbox, r)
	}
}

// randomHex returns n random bytes as hex digits.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// randomData returns n random bytes.
func randomData(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// requireGuestIPv6 skips the test when the guest of the sandbox has no
// IPv6 loopback address. When SANDPIT_TEST_REQUIRE_IPV6 is set, it fails
// the test instead, as requireIPv6 does for the host. The check is in the
// guest, because the guest agent connects to [::1] in the guest. runsc
// copies the loopback addresses of the network namespace of the helper,
// so on a host kernel with no IPv6 a gVisor guest has no [::1] either.
func (d *Daemon) requireGuestIPv6(t testing.TB, sandbox, bin string) {
	t.Helper()
	d.copyPortsrv(t, sandbox, bin)
	r := d.Exec(t, sandbox, portsrvGuest, "-probe-ipv6")
	switch r.Code {
	case 0:
		return
	case 3:
	default:
		t.Fatalf("portsrv -probe-ipv6: %s", r)
	}
	msg := fmt.Sprintf("the guest has no IPv6 loopback address (%s)", strings.TrimSpace(r.Stderr))
	if os.Getenv("SANDPIT_TEST_REQUIRE_IPV6") != "" {
		t.Fatalf("%s; SANDPIT_TEST_REQUIRE_IPV6 is set, so this is a failure", msg)
	}
	t.Skipf("%s; set SANDPIT_TEST_REQUIRE_IPV6=1 to make this a failure", msg)
}

// freeHostPort returns a TCP port that is free on the host address ip now.
// Another program can take it before the test uses it, so publishFree
// tries again on a conflict.
func freeHostPort(t testing.TB, ip string, alsoFree ...string) int {
	t.Helper()
	// Other programs on the host, for example other test daemons, can
	// listen on the same port number on another address. A test that
	// later expects a refused connection on such an address names it in
	// alsoFree, and the port must be free there too.
	for range 20 {
		ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
		if err != nil {
			t.Fatalf("find a free port on %s: %v", ip, err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		free := true
		for _, other := range alsoFree {
			l2, err := net.Listen("tcp", net.JoinHostPort(other, strconv.Itoa(port)))
			if err != nil {
				free = false
				break
			}
			l2.Close()
		}
		ln.Close()
		if free {
			return port
		}
	}
	t.Fatalf("find a port that is free on %s and %v", ip, alsoFree)
	return 0
}

// publishSpec returns the spec of port publish for the host address ip
// ("" for the default), the host port and the guest port.
func publishSpec(ip string, hostPort, guestPort int) string {
	if ip == "" {
		return fmt.Sprintf("%d:%d", hostPort, guestPort)
	}
	return fmt.Sprintf("%s:%d", net.JoinHostPort(ip, strconv.Itoa(hostPort)), guestPort)
}

// publishPort runs "sandpit port publish NAME SPEC" with --format json.
// It returns the published port when the exit code is 0, and the result.
func (d *Daemon) publishPort(t testing.TB, name, spec string) (api.Port, Result) {
	t.Helper()
	r := d.Run(t, "--format", "json", "port", "publish", name, spec)
	if r.Code != 0 {
		return api.Port{}, r
	}
	var ports []api.Port
	if err := json.Unmarshal([]byte(r.Stdout), &ports); err != nil || len(ports) != 1 {
		t.Fatalf("read the output of port publish: %v\n%s", err, r)
	}
	return ports[0], r
}

// publishFree publishes a free host port on the host address ip ("" for
// the default) to guestPort. It tries other host ports when another
// program takes the port first.
func (d *Daemon) publishFree(t testing.TB, name, ip string, guestPort int, alsoFree ...string) (api.Port, Result) {
	t.Helper()
	listenIP := ip
	if listenIP == "" {
		listenIP = "127.0.0.1"
	}
	var r Result
	for range 5 {
		var p api.Port
		p, r = d.publishPort(t, name, publishSpec(ip, freeHostPort(t, listenIP, alsoFree...), guestPort))
		if r.Code == 0 {
			return p, r
		}
		if !strings.Contains(r.Stderr, "in use by another program") {
			break
		}
	}
	t.Fatalf("publish a free port of %s on %q: %s", name, ip, r)
	return api.Port{}, r
}

// portAddr returns the host address of a published port, for example
// 127.0.0.1:8080.
func portAddr(p api.Port) string {
	host := str(p.HostIp)
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(p.HostPort))
}

// portLine returns a port in the form of the CLI, for example
// 127.0.0.1:8080 -> 3000/tcp.
func portLine(p api.Port) string { return fmt.Sprintf("%s -> %d/tcp", portAddr(p), p.GuestPort) }

// dialTCP connects to addr with a deadline of connTimeout.
func dialTCP(addr string) (*net.TCPConn, error) {
	c, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(connTimeout))
	return c.(*net.TCPConn), nil
}

// sendAll writes data in its own goroutine and then closes the write side
// of c. It returns the error of the writes on the channel.
func sendAll(c *net.TCPConn, data []byte) <-chan error {
	ch := make(chan error, 1)
	go func() {
		_, err := c.Write(data)
		if err == nil {
			err = c.CloseWrite()
		}
		ch <- err
	}()
	return ch
}

// digestLine returns the line of the sink and greet modes of portsrv for
// data.
func digestLine(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%d %s\n", len(data), hex.EncodeToString(sum[:]))
}

// echoOnce sends data to the echo server behind addr, closes the write
// side, and checks that the same data comes back.
func echoOnce(addr string, data []byte) error {
	c, err := dialTCP(addr)
	if err != nil {
		return err
	}
	defer c.Close()
	werr := sendAll(c, data)
	h := sha256.New()
	n, rerr := io.Copy(h, c)
	if err := <-werr; err != nil {
		return fmt.Errorf("write to %s: %w", addr, err)
	}
	if rerr != nil {
		return fmt.Errorf("read from %s after %d bytes: %w", addr, n, rerr)
	}
	want := sha256.Sum256(data)
	if n != int64(len(data)) || !bytes.Equal(h.Sum(nil), want[:]) {
		return fmt.Errorf("the echo through %s has %d bytes with another SHA-256, want the %d bytes that the test sent", addr, n, len(data))
	}
	return nil
}

// waitEcho waits until the echo server behind addr answers.
func waitEcho(t testing.TB, addr string) {
	t.Helper()
	Poll(t, portTimeout, "the echo server answers through "+addr, func() error {
		return echoOnce(addr, []byte("ping\n"))
	})
}

// openEcho connects to the echo server behind addr, and checks one round
// trip. The connection stays open.
func openEcho(t testing.TB, addr string) *net.TCPConn {
	t.Helper()
	c, err := dialTCP(addr)
	if err != nil {
		t.Fatalf("connect to %s: %v", addr, err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, "live\n"); err != nil {
		t.Fatalf("write to %s: %v", addr, err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "live\n" {
		t.Fatalf("read the echo from %s: %q, %v", addr, buf, err)
	}
	return c
}

// wantEnded checks that the open connection c ends within 30 s, with an
// error or the end of the data. When reset is true, the end must be a TCP
// reset.
func wantEnded(t testing.TB, what string, c *net.TCPConn, reset bool) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	buf := make([]byte, 64)
	n, err := c.Read(buf)
	switch {
	case err == nil:
		t.Errorf("%s: the open connection got %d bytes, want its end", what, n)
	case errors.Is(err, syscall.ECONNRESET):
	case reset:
		t.Errorf("%s: the open connection ended with %v, want a reset (ECONNRESET)", what, err)
	case errors.Is(err, io.EOF):
	default:
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Errorf("%s: the open connection still works after 30 s", what)
		}
	}
}

// wantReset connects to addr and checks that the daemon accepts the
// connection and then resets it.
func wantReset(t testing.TB, addr string) {
	t.Helper()
	c, err := dialTCP(addr)
	if err != nil {
		t.Fatalf("connect to %s: %v; want a connection and then a reset", addr, err)
	}
	defer c.Close()
	wantEnded(t, "a connection to "+addr, c, true)
}

// wantRefused waits until a connection to addr is refused.
func wantRefused(t testing.TB, addr string) {
	t.Helper()
	Poll(t, 30*time.Second, addr+" refuses connections", func() error {
		c, err := net.DialTimeout("tcp", addr, 10*time.Second)
		if err == nil {
			c.Close()
			return errors.New("the host port accepts connections")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("connect: %v, want connection refused", err)
		}
		return nil
	})
}

// portList returns the published ports of the sandbox from
// "sandpit port ls NAME --format json".
func (d *Daemon) portList(t testing.TB, name string) []api.Port {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "port", "ls", name)
	var ports []api.Port
	if err := json.Unmarshal([]byte(r.Stdout), &ports); err != nil {
		t.Fatalf("read the output of port ls: %v\n%s", err, r)
	}
	return ports
}

// findPort returns the published port on the host port, or nil.
func findPort(ports []api.Port, hostPort int) *api.Port {
	for i := range ports {
		if ports[i].HostPort == hostPort {
			return &ports[i]
		}
	}
	return nil
}

// waitPortState waits until the published port of the sandbox on hostPort
// has the state want, and returns it.
func (d *Daemon) waitPortState(t testing.TB, name string, hostPort int, want api.PortState) api.Port {
	t.Helper()
	var found api.Port
	Poll(t, portTimeout, fmt.Sprintf("port %d of %s is %s", hostPort, name, want), func() error {
		p := findPort(d.portList(t, name), hostPort)
		switch {
		case p == nil:
			return errors.New("the port is not published")
		case p.State == nil || *p.State != want:
			return fmt.Errorf("the state is %v (error %q)", p.State, str(p.Error))
		}
		found = *p
		return nil
	})
	return found
}

// portStates returns the states of the port.state events of the sandbox
// for the host port, in order.
func portStates(l *eventLog, sandbox string, hostPort int) []string {
	evs, _ := l.events()
	var out []string
	for _, ev := range evs {
		if ev.Type != "port.state" {
			continue
		}
		name, _ := ev.Data["sandbox"].(string)
		hp, _ := ev.Data["host_port"].(float64)
		if name != sandbox || int(hp) != hostPort {
			continue
		}
		st, _ := ev.Data["state"].(string)
		out = append(out, st)
	}
	return out
}

// hasSequence tells if want is a subsequence of got.
func hasSequence(got, want []string) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}

// wantStates waits until the port.state events of the port have the
// states want in this order.
func wantStates(t testing.TB, l *eventLog, sandbox string, hostPort int, want ...string) {
	t.Helper()
	var got []string
	err := PollErr(portTimeout, func() error {
		if got = portStates(l, sandbox, hostPort); !hasSequence(got, want) {
			return errors.New("not yet")
		}
		return nil
	})
	if err != nil {
		t.Errorf("port.state events of port %d of %s: %v, want %v in this order", hostPort, sandbox, got, want)
	}
}

// listeningPort returns the entry of the guest port in the listening ports
// of the sandbox, or nil.
func (d *Daemon) listeningPort(t testing.TB, name string, guestPort int) *api.ListeningPort {
	t.Helper()
	var list []api.Sandbox
	r := d.MustRun(t, "--format", "json", "inspect", name)
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil || len(list) != 1 {
		t.Fatalf("read the output of inspect: %v\n%s", err, r)
	}
	if list[0].ListeningPorts == nil {
		return nil
	}
	for _, p := range *list[0].ListeningPorts {
		if p.GuestPort == guestPort {
			return &p
		}
	}
	return nil
}

// TestListeningPorts checks the ports that programs in the guest listen on:
// the program and the state of a port, port ls, the events, and the end of
// the program.
func TestListeningPorts(t *testing.T) {
	d := Shared(t)
	bin := staticProgram(t, "portsrv")
	events := collectEvents(t, d, "port.listen")
	sb := d.CreateShell(t, "")
	d.startPortsrv(t, sb.Name, bin, fmt.Sprintf("echo=127.0.0.1:%d", guestEcho))
	wait := func(what string, ok func(p *api.ListeningPort) bool) {
		t.Helper()
		Poll(t, portTimeout, what, func() error {
			if p := d.listeningPort(t, sb.Name, guestEcho); !ok(p) {
				return fmt.Errorf("the port is %+v", p)
			}
			return nil
		})
	}
	wait("the port of portsrv is in the list", func(p *api.ListeningPort) bool {
		return p != nil && !p.Published && str(p.Process) == "portsrv"
	})
	if r := d.MustRun(t, "port", "ls", sb.Name); !strings.Contains(r.Stdout, "listening, not published") || !strings.Contains(r.Stdout, "portsrv") {
		t.Errorf("port ls: %s", r)
	}
	// Nothing publishes the port with the default settings.
	if ports := d.portList(t, sb.Name); len(ports) != 0 {
		t.Errorf("the ports are %+v, want none", ports)
	}
	// A publish with no host port selects a free one.
	p, _ := d.publishPort(t, sb.Name, strconv.Itoa(guestEcho))
	waitEcho(t, portAddr(p))
	wait("the port is published", func(p *api.ListeningPort) bool { return p != nil && p.Published })

	d.MustRun(t, "exec", sb.Name, "--", "sh", "-c", `for p in /proc/[0-9]*; do [ "$(readlink $p/exe)" = "$1" ] && kill "${p#/proc/}"; done; true`, "sh", portsrvGuest)
	wait("the port is not in the list after the end of portsrv", func(p *api.ListeningPort) bool { return p == nil })
	var states []string
	err := PollErr(portTimeout, func() error {
		states = nil
		evs, _ := events.events()
		for _, ev := range evs {
			name, _ := ev.Data["sandbox"].(string)
			if port, _ := ev.Data["guest_port"].(float64); name == sb.Name && int(port) == guestEcho {
				st, _ := ev.Data["state"].(string)
				states = append(states, st)
			}
		}
		if !hasSequence(states, []string{"open", "closed"}) {
			return errors.New("not yet")
		}
		return nil
	})
	if err != nil {
		t.Errorf("port.listen events %v, want open and closed", states)
	}
}

// TestPortPublish checks port publishing on the default address: the
// data path (echo, an IPv6-only guest server, half-close in both
// directions, 32 MiB of data, 100 connections at a time), a reset when
// nothing listens in the guest, the conflicts, port rm, stop and start,
// the port.state events, the published-port rule of the gateway, and the
// removal of the sandbox.
func TestPortPublish(t *testing.T) {
	d := Shared(t)
	bin := staticProgram(t, "portsrv")
	logFrom := d.logSize()
	events := collectEvents(t, d, "port.state")
	sb := d.CreateShell(t, "")
	other := d.CreateShell(t, "")
	d.startPortsrv(t, sb.Name, bin,
		fmt.Sprintf("echo=127.0.0.1:%d", guestEcho),
		fmt.Sprintf("sink=127.0.0.1:%d", guestSink),
		fmt.Sprintf("greet=127.0.0.1:%d", guestGreet))

	// The data of a connection must not go into a log or an event.
	marker := []byte("sandpit-e2e-port-data-" + randomHex(8) + "\n")
	echoPort, _ := d.publishFree(t, sb.Name, "", guestEcho)
	echoAddr := portAddr(echoPort)
	waitEcho(t, echoAddr)
	if err := echoOnce(echoAddr, marker); err != nil {
		t.Fatal(err)
	}

	t.Run("List", func(t *testing.T) {
		switch p := echoPort; {
		case str(p.Sandbox) != sb.Name, p.State == nil || *p.State != api.PortStateListening,
			str(p.HostIp) != "127.0.0.1", p.GuestPort != guestEcho, p.CreatedAt == nil,
			p.Protocol == nil || *p.Protocol != api.PortProtocolTcp:
			t.Errorf("port publish: %+v", p)
		}
		// The same publish again is not an error, and keeps the port.
		r := d.MustRun(t, "port", "publish", sb.Name, strconv.Itoa(echoPort.HostPort)+":"+strconv.Itoa(guestEcho))
		if r.Stdout != portLine(echoPort)+"\n" || r.Stderr != "" {
			t.Errorf("the same publish again: %s", r)
		}
		ports := d.portList(t, sb.Name)
		if p := findPort(ports, echoPort.HostPort); p == nil || p.CreatedAt == nil || !p.CreatedAt.Equal(*echoPort.CreatedAt) {
			t.Errorf("port ls after the same publish again: %+v, want created_at %v", p, echoPort.CreatedAt)
		}
		r = d.MustRun(t, "port", "ls", sb.Name)
		if !strings.Contains(r.Stdout, "HOST") || !strings.Contains(r.Stdout, "CONNECTIONS") || strings.Contains(r.Stdout, "SANDBOX") ||
			!hasRow(r.Stdout, portAddr(echoPort), "3000/tcp", "listening") {
			t.Errorf("port ls %s:\n%s", sb.Name, r.Stdout)
		}
		r = d.MustRun(t, "port", "ls")
		if !strings.Contains(r.Stdout, "SANDBOX") || !hasRow(r.Stdout, sb.Name, portAddr(echoPort), "3000/tcp", "listening") {
			t.Errorf("port ls of all sandboxes:\n%s", r.Stdout)
		}
		if r = d.MustRun(t, "-q", "port", "ls", sb.Name); !strings.Contains(r.Stdout, portAddr(echoPort)+"\n") {
			t.Errorf("port ls -q: %q", r.Stdout)
		}
		if r = d.MustRun(t, "inspect", sb.Name); !hasRow(r.Stdout, "Port:", portLine(echoPort)+" (listening)") {
			t.Errorf("inspect has no port row:\n%s", r.Stdout)
		}
		if got := d.Inspect(t, sb.Name).Ports; got == nil || findPort(*got, echoPort.HostPort) == nil {
			t.Errorf("the API sandbox has no ports: %v", got)
		}
	})

	t.Run("IPv6OnlyServer", func(t *testing.T) {
		// The guest agent connects to 127.0.0.1 first, then to [::1].
		d.requireGuestIPv6(t, sb.Name, bin)
		d.startPortsrv(t, sb.Name, bin, fmt.Sprintf("echo=[::1]:%d", guestIPv6))
		p, _ := d.publishFree(t, sb.Name, "", guestIPv6)
		waitEcho(t, portAddr(p))
	})

	var sinkPort api.Port
	t.Run("HalfClose", func(t *testing.T) {
		// The client closes its write side first. The server answers
		// after it reads the end of the data.
		sinkPort, _ = d.publishFree(t, sb.Name, "", guestSink)
		data := randomData(1 << 20)
		c, err := dialTCP(portAddr(sinkPort))
		if err != nil {
			t.Fatal(err)
		}
		werr := sendAll(c, data)
		got, err := io.ReadAll(c)
		c.Close()
		if werr := <-werr; werr != nil || err != nil || string(got) != digestLine(data) {
			t.Errorf("sink: %q (write %v, read %v), want %q", got, werr, err, digestLine(data))
		}

		// The server closes its write side first. The client then
		// sends data, and the server gets all of it.
		greet, _ := d.publishFree(t, sb.Name, "", guestGreet)
		c, err = dialTCP(portAddr(greet))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		got, err = io.ReadAll(c)
		if err != nil || string(got) != "hello\n" {
			t.Fatalf("greet: %q, %v; want hello and the end of the data", got, err)
		}
		data = randomData(1 << 20)
		if err := <-sendAll(c, data); err != nil {
			t.Fatalf("greet: write after the half-close of the server: %v", err)
		}
		if _, err := io.ReadAll(c); err != nil {
			t.Errorf("greet: the end of the connection: %v", err)
		}
		Poll(t, portTimeout, "the greet server logs the data", func() error {
			r := d.Exec(t, sb.Name, "cat", greetLog)
			if !strings.Contains(r.Stdout, digestLine(data)) {
				return fmt.Errorf("the log has %q, want %q", r.Stdout, digestLine(data))
			}
			return nil
		})
	})

	t.Run("Integrity", func(t *testing.T) {
		data := randomData(bigData)
		start := time.Now()
		if err := echoOnce(echoAddr, data); err != nil {
			t.Fatalf("32 MiB echo: %v", err)
		}
		t.Logf("32 MiB echo in %v", time.Since(start).Round(time.Millisecond))
		if sinkPort.HostPort == 0 {
			sinkPort, _ = d.publishFree(t, sb.Name, "", guestSink)
		}
		c, err := dialTCP(portAddr(sinkPort))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		werr := sendAll(c, data)
		got, err := io.ReadAll(c)
		if werr := <-werr; werr != nil || err != nil || string(got) != digestLine(data) {
			t.Errorf("32 MiB to the sink: %q (write %v, read %v), want %q", got, werr, err, digestLine(data))
		}
	})

	t.Run("Parallel", func(t *testing.T) {
		const n = 100
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				data := append([]byte(fmt.Sprintf("connection %d ", i)), randomData(32<<10)...)
				if err := echoOnce(echoAddr, data); err != nil {
					errs <- fmt.Errorf("connection %d: %w", i, err)
				}
			}()
		}
		wg.Wait()
		close(errs)
		var failed []string
		for err := range errs {
			failed = append(failed, err.Error())
		}
		if len(failed) > 0 {
			t.Errorf("%d of %d parallel connections failed:\n%s", len(failed), n, strings.Join(failed[:min(len(failed), 10)], "\n"))
		}
	})

	nonePort := api.Port{}
	t.Run("NoListener", func(t *testing.T) {
		// Nothing listens on the guest port. The daemon accepts the
		// connection and resets it, and the host port stays open.
		nonePort, _ = d.publishFree(t, sb.Name, "", guestNone)
		addr := portAddr(nonePort)
		wantReset(t, addr)
		wantReset(t, addr)
		if p := d.waitPortState(t, sb.Name, nonePort.HostPort, api.PortStateListening); str(p.Error) != "" {
			t.Errorf("the port has an error after a reset: %+v", p)
		}
		// A server that starts later gets the connections.
		d.startPortsrv(t, sb.Name, bin, fmt.Sprintf("echo=127.0.0.1:%d", guestNone))
		waitEcho(t, addr)
	})

	t.Run("Conflicts", func(t *testing.T) {
		// Another sandbox cannot publish the same host address, or an
		// address that overlaps it.
		for _, spec := range []string{
			publishSpec("", echoPort.HostPort, guestEcho),
			publishSpec("0.0.0.0", echoPort.HostPort, guestEcho),
		} {
			_, r := d.publishPort(t, other.Name, spec)
			if r.Code != 125 || !strings.Contains(r.Stderr, "sandbox "+sb.Name) || !strings.Contains(r.Stderr, "Hint: Remove it first: sandpit port rm "+sb.Name) {
				t.Errorf("publish %s on another sandbox: want exit code 125, the sandbox %s and the hint: %s", spec, sb.Name, r)
			}
		}
		// The same host address with another guest port.
		_, r := d.publishPort(t, sb.Name, publishSpec("", echoPort.HostPort, guestSink))
		if r.Code != 125 || !strings.Contains(r.Stderr, "already forwards to guest port 3000") {
			t.Errorf("publish the host address again with another guest port: %s", r)
		}
		// Another program on the host has the address.
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		busy := ln.Addr().(*net.TCPAddr).Port
		_, r = d.publishPort(t, sb.Name, publishSpec("", busy, guestEcho))
		if r.Code != 125 || !strings.Contains(r.Stderr, "is in use by another program") {
			t.Errorf("publish a host port that another program uses: %s", r)
		}
		if p := findPort(d.portList(t, sb.Name), busy); p != nil {
			t.Errorf("the daemon keeps a port that it cannot open in a running sandbox: %+v", p)
		}
		// The CLI refuses a host name before it calls the daemon.
		if _, r = d.publishPort(t, sb.Name, "example.com:8080:3000"); r.Code != 125 || !strings.Contains(r.Stderr, "Use an IP address or localhost") {
			t.Errorf("publish on a host name: %s", r)
		}
		// localhost is the exception: it is always 127.0.0.1. The guest port
		// has a host port on that address, and a publish with no host port
		// gives the same one.
		for _, hostPort := range []int{echoPort.HostPort, 0} {
			spec := publishSpec("localhost", hostPort, guestEcho)
			if p, r := d.publishPort(t, sb.Name, spec); r.Code != 0 || portAddr(p) != echoAddr {
				t.Errorf("publish %s: want the port on %s: %s", spec, echoAddr, r)
			}
		}
	})

	t.Run("Denied", func(t *testing.T) {
		// A rule for host.sandpit.internal cannot open a published port:
		// it would be a route between sandboxes.
		port := strconv.Itoa(echoPort.HostPort)
		rule := d.addRule(t, "allow", "network", "host.sandpit.internal:"+port, "--sandbox", other.Name)
		// policy check shows the decision of the rules only.
		d.wantCheck(t, "allow", rule.Id, "host.sandpit.internal:"+port, "--sandbox", other.Name)
		page := d.proxyGet(t, other.Name, "http://host.sandpit.internal:"+port+"/")
		checkBlockedPage(t, "a published port through the proxy", page, "builtin:published-port")
		if strings.Contains(page, sb.Name) {
			t.Errorf("the blocked page names the sandbox of the port:\n%s", page)
		}
		if out := d.Raw(t, other.Name, "host.sandpit.internal", port, "hello\n"); out != "" {
			t.Errorf("raw TCP to a published port from another sandbox: %q", out)
		}
		d.waitRecord(t, other.Name, recordMatch{Host: "host.sandpit.internal", Decision: "deny", RuleID: "builtin:published-port", PathType: "forward", Port: echoPort.HostPort})
		rec := d.waitRecord(t, other.Name, recordMatch{Host: "host.sandpit.internal", Decision: "deny", RuleID: "builtin:published-port", PathType: "tcp", Port: echoPort.HostPort})
		if strings.Contains(str(rec.Reason), sb.Name) {
			t.Errorf("the record names the sandbox of the port: %q", str(rec.Reason))
		}
		// A host service on a port that is not published still works.
		hostPort := startHostServer(t, "127.0.0.1:0", "hostsvc", "e2e-ports")
		d.addRule(t, "allow", "network", "host.sandpit.internal:"+hostPort, "--sandbox", other.Name)
		if g := d.wantStatus(t, other.Name, fetch{URL: "http://host.sandpit.internal:" + hostPort + "/x"}, 200); g.Body != "hostsvc e2e-ports /x\n" {
			t.Errorf("a host service next to a published port: %q", g.Body)
		}
	})

	t.Run("Remove", func(t *testing.T) {
		p, _ := d.publishFree(t, sb.Name, "", guestEcho)
		addr := portAddr(p)
		waitEcho(t, addr)
		live := openEcho(t, addr)
		Poll(t, portTimeout, "port ls counts the open connection", func() error {
			q := findPort(d.portList(t, sb.Name), p.HostPort)
			if q == nil || q.Connections == nil || *q.Connections != 1 {
				return fmt.Errorf("the port is %+v, want 1 connection", q)
			}
			return nil
		})
		r := d.MustRun(t, "port", "rm", sb.Name, strconv.Itoa(p.HostPort))
		if r.Stdout != portLine(p)+"\n" {
			t.Errorf("port rm: %s", r)
		}
		wantEnded(t, "port rm", live, true)
		wantRefused(t, addr)
		if q := findPort(d.portList(t, sb.Name), p.HostPort); q != nil {
			t.Errorf("port ls after port rm: %+v", q)
		}
		if r := d.Run(t, "port", "rm", sb.Name, strconv.Itoa(p.HostPort)); r.Code != 125 || !strings.Contains(r.Stderr, "has no published port") {
			t.Errorf("port rm of a port that is not published: %s", r)
		}
		wantStates(t, events, sb.Name, p.HostPort, "listening", "removed")
		// The other ports still work.
		waitEcho(t, echoAddr)
	})

	t.Run("StopStart", func(t *testing.T) {
		live := openEcho(t, echoAddr)
		d.MustRun(t, "stop", "-t", "1", sb.Name)
		d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout)
		wantEnded(t, "stop", live, false)
		wantRefused(t, echoAddr)
		d.waitPortState(t, sb.Name, echoPort.HostPort, api.PortStateStopped)

		// A port of a stopped sandbox opens at the next start.
		later, r := d.publishFree(t, sb.Name, "", guestEcho)
		if later.State == nil || *later.State != api.PortStateStopped || !strings.Contains(r.Stderr, "does not run") {
			t.Errorf("publish on a stopped sandbox: %+v\n%s", later, r)
		}
		// Another program takes a port of the stopped sandbox. The start
		// does not fail, and the port gets the state failed.
		taken, _ := d.publishFree(t, sb.Name, "", guestSink)
		ln, err := net.Listen("tcp4", portAddr(taken))
		if err != nil {
			t.Fatalf("take the host port of the stopped sandbox: %v", err)
		}
		// The test closes ln below. This close is for a failure before.
		defer ln.Close()
		r = d.MustRun(t, "start", sb.Name)
		if !strings.Contains(r.Stderr, "cannot open the published port "+portLine(taken)) {
			t.Errorf("start with a host port that another program uses: no warning: %s", r)
		}
		failed := d.waitPortState(t, sb.Name, taken.HostPort, api.PortStateFailed)
		if !strings.Contains(str(failed.Error), "in use by another program") {
			t.Errorf("the failed port: %+v", failed)
		}
		d.waitPortState(t, sb.Name, echoPort.HostPort, api.PortStateListening)
		d.waitPortState(t, sb.Name, later.HostPort, api.PortStateListening)
		// The listener is open before the guest server starts again.
		wantReset(t, echoAddr)
		d.startPortsrv(t, sb.Name, bin,
			fmt.Sprintf("echo=127.0.0.1:%d", guestEcho),
			fmt.Sprintf("sink=127.0.0.1:%d", guestSink))
		waitEcho(t, echoAddr)
		waitEcho(t, portAddr(later))

		// The same publish again tries the bind again.
		ln.Close()
		p, r := d.publishPort(t, sb.Name, publishSpec("", taken.HostPort, guestSink))
		if r.Code != 0 || p.State == nil || *p.State != api.PortStateListening {
			t.Errorf("publish a failed port again: %+v\n%s", p, r)
		}
		wantStates(t, events, sb.Name, echoPort.HostPort, "listening", "stopped", "listening")
		wantStates(t, events, sb.Name, later.HostPort, "stopped", "listening")
		wantStates(t, events, sb.Name, taken.HostPort, "stopped", "failed", "listening")
	})

	t.Run("Events", func(t *testing.T) {
		if nonePort.HostPort != 0 {
			if got := portStates(events, sb.Name, nonePort.HostPort); slices.Contains(got, "failed") {
				t.Errorf("a reset with no guest server gave the port the state failed: %v", got)
			}
		}
		_, raw := events.events()
		for _, line := range raw {
			if strings.Contains(line, strings.TrimSpace(string(marker))) {
				t.Errorf("a port.state event has data of a connection: %s", line)
			}
			for _, k := range []string{`"sandbox"`, `"host_ip"`, `"host_port"`, `"guest_port"`, `"protocol"`, `"state"`} {
				if !strings.Contains(line, k) {
					t.Errorf("a port.state event has no %s: %s", k, line)
				}
			}
		}
		// Read all of the log since the start of the test. logTail gives
		// only the end of a long log, and the marker went through the
		// port first.
		log := readFile(t, d.LogPath)
		if int64(len(log)) >= logFrom {
			log = log[logFrom:]
		}
		if !strings.Contains(log, `"msg":"port connection"`) {
			t.Errorf("the daemon log has no debug line for a port connection")
		}
		if strings.Contains(log, strings.TrimSpace(string(marker))) {
			t.Errorf("the daemon log has data of a connection")
		}
	})

	t.Run("RemoveSandbox", func(t *testing.T) {
		d.MustRun(t, "rm", "-f", sb.Name)
		wantRefused(t, echoAddr)
		wantStates(t, events, sb.Name, echoPort.HostPort, "removed")
		// The host address is free for another sandbox.
		p, r := d.publishPort(t, other.Name, publishSpec("", echoPort.HostPort, guestEcho))
		if r.Code != 0 || p.State == nil || *p.State != api.PortStateListening {
			t.Errorf("publish the address of a removed sandbox: %+v\n%s", p, r)
		}
	})
}

// hasRow tells if one line of out has the words of fields, in this
// order, with only spaces between them.
func hasRow(out string, fields ...string) bool {
	for _, line := range strings.Split(out, "\n") {
		got := strings.Fields(line)
		want := strings.Fields(strings.Join(fields, " "))
		for i := 0; i+len(want) <= len(got); i++ {
			if slices.Equal(got[i:i+len(want)], want) {
				return true
			}
		}
	}
	return false
}

// TestPortsDaemonRestart checks that a published port works again after
// the daemon stops (SIGTERM) or crashes (SIGKILL) and starts again, while
// the sandbox keeps running.
func TestPortsDaemonRestart(t *testing.T) {
	d := NewDaemon(t)
	bin := staticProgram(t, "portsrv")
	sb := d.CreateShell(t, "")
	stopped := d.CreateShell(t, "")
	d.MustRun(t, "stop", "-t", "1", stopped.Name)
	d.startPortsrv(t, sb.Name, bin, fmt.Sprintf("echo=127.0.0.1:%d", guestEcho))
	p, _ := d.publishFree(t, sb.Name, "", guestEcho)
	addr := portAddr(p)
	waitEcho(t, addr)
	sp, _ := d.publishFree(t, stopped.Name, "", guestEcho)

	for _, how := range []string{"Restart", "Kill"} {
		t.Run(how, func(t *testing.T) {
			live := openEcho(t, addr)
			if how == "Restart" {
				d.Stop(t)
			} else {
				d.Kill(t)
			}
			// With no daemon, the host port is closed, and the open
			// connection ends.
			wantRefused(t, addr)
			wantEnded(t, "the daemon stops", live, false)
			d.Start(t)

			d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
			d.waitPortState(t, sb.Name, p.HostPort, api.PortStateListening)
			// The guest server runs all the time.
			waitEcho(t, addr)
			if err := echoOnce(addr, randomData(1<<20)); err != nil {
				t.Errorf("1 MiB echo after the restart: %v", err)
			}
			// The port of the stopped sandbox keeps its host address.
			d.waitPortState(t, stopped.Name, sp.HostPort, api.PortStateStopped)
			_, r := d.publishPort(t, sb.Name, publishSpec("", sp.HostPort, guestEcho))
			if r.Code != 125 || !strings.Contains(r.Stderr, "sandbox "+stopped.Name) {
				t.Errorf("publish the host address of a stopped sandbox after the restart: %s", r)
			}
		})
		if t.Failed() {
			return
		}
	}
	// The port of the stopped sandbox opens at its start.
	d.MustRun(t, "start", stopped.Name)
	d.waitPortState(t, stopped.Name, sp.HostPort, api.PortStateListening)
}

// TestPortPublishAddress checks published ports on other host addresses:
// all addresses (0.0.0.0), an address of a host network interface, and
// the IPv6 loopback address. It also checks the addresses that the daemon
// refuses.
func TestPortPublishAddress(t *testing.T) {
	d := Shared(t)
	bin := staticProgram(t, "portsrv")
	sb := d.CreateShell(t, "")
	other := d.CreateShell(t, "")
	d.startPortsrv(t, sb.Name, bin, fmt.Sprintf("echo=127.0.0.1:%d", guestEcho))
	hostIPs := localAddrs()

	t.Run("AllAddresses", func(t *testing.T) {
		p, r := d.publishFree(t, sb.Name, "0.0.0.0", guestEcho)
		if !strings.Contains(r.Stderr, "listens on all addresses of this host") {
			t.Errorf("publish on 0.0.0.0: no warning: %s", r)
		}
		port := strconv.Itoa(p.HostPort)
		waitEcho(t, net.JoinHostPort("127.0.0.1", port))
		for _, ip := range hostIPs {
			waitEcho(t, net.JoinHostPort(ip, port))
		}
		// 0.0.0.0 overlaps 127.0.0.1.
		if _, r := d.publishPort(t, other.Name, publishSpec("127.0.0.1", p.HostPort, guestEcho)); r.Code != 125 || !strings.Contains(r.Stderr, "overlaps") {
			t.Errorf("publish 127.0.0.1 on a port of 0.0.0.0: %s", r)
		}
		// host.sandpit.internal goes to 127.0.0.1 on the host, which the
		// listener on 0.0.0.0 has.
		d.addRule(t, "allow", "network", "host.sandpit.internal:"+port, "--sandbox", other.Name)
		if out := d.Raw(t, other.Name, "host.sandpit.internal", port, "hello\n"); out != "" {
			t.Errorf("raw TCP to a port on 0.0.0.0 from another sandbox: %q", out)
		}
		d.waitRecord(t, other.Name, recordMatch{Host: "host.sandpit.internal", Decision: "deny", RuleID: "builtin:published-port", Port: p.HostPort})
		d.MustRun(t, "port", "rm", sb.Name, port)
		wantRefused(t, net.JoinHostPort("127.0.0.1", port))
	})

	t.Run("HostAddress", func(t *testing.T) {
		if len(hostIPs) == 0 {
			t.Skip("the host has no IPv4 address other than loopback")
		}
		ip := hostIPs[0]
		p, r := d.publishFree(t, sb.Name, ip, guestEcho, "127.0.0.1")
		if str(p.HostIp) != ip || !strings.Contains(r.Stderr, "is not a loopback address") {
			t.Errorf("publish on %s: %+v\n%s", ip, p, r)
		}
		waitEcho(t, portAddr(p))
		// The port listens on that address only.
		wantRefused(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(p.HostPort)))
		// An IP rule for the address cannot open it from another
		// sandbox.
		d.addRule(t, "allow", "network", portAddr(p), "--sandbox", other.Name)
		if out := d.Raw(t, other.Name, ip, strconv.Itoa(p.HostPort), "hello\n"); out != "" {
			t.Errorf("raw TCP to %s from another sandbox: %q", portAddr(p), out)
		}
		d.waitRecord(t, other.Name, recordMatch{Host: ip, Decision: "deny", RuleID: "builtin:published-port", Port: p.HostPort})
		// port rm with the address removes that port only.
		if r := d.MustRun(t, "port", "rm", sb.Name, portAddr(p)); r.Stdout != portLine(p)+"\n" {
			t.Errorf("port rm %s: %s", portAddr(p), r)
		}
		wantRefused(t, portAddr(p))
	})

	t.Run("IPv6Loopback", func(t *testing.T) {
		requireIPv6(t)
		p, r := d.publishFree(t, sb.Name, "::1", guestEcho, "127.0.0.1")
		if str(p.HostIp) != "::1" || strings.Contains(r.Stderr, "Warning") {
			t.Errorf("publish on [::1]: %+v\n%s", p, r)
		}
		waitEcho(t, portAddr(p))
		wantRefused(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(p.HostPort)))
		d.MustRun(t, "port", "rm", sb.Name, portAddr(p))
	})

	t.Run("Refused", func(t *testing.T) {
		// 192.0.2.1 is a documentation address, not an address of the
		// host. The daemon cannot listen on it while the sandbox runs.
		_, r := d.publishPort(t, sb.Name, publishSpec("192.0.2.1", freeHostPort(t, "127.0.0.1"), guestEcho))
		if r.Code != 125 || !strings.Contains(r.Stderr, "the host has no address 192.0.2.1") {
			t.Errorf("publish on an address that the host does not have: %s", r)
		}
		// The CLI refuses these specs before it calls the daemon.
		for spec, want := range map[string]string{
			"[fe80::1]:8080:3000": "is an IPv6 link-local address",
			"224.0.0.1:8080:3000": "is a multicast address",
			"8080:0":              "the guest port 0 is not from 1 to 65535",
			"8080:3000/udp":       "UDP ports are not supported",
		} {
			if _, r := d.publishPort(t, sb.Name, spec); r.Code != 125 || !strings.Contains(r.Stderr, want) {
				t.Errorf("publish %s: want exit code 125 and %q: %s", spec, want, r)
			}
		}
		// The daemon also refuses an address that is not correct.
		_, err := d.Client().PublishPort(Context(t), sb.Name, api.Port{HostIp: ptr("224.0.0.1"), HostPort: 8080, GuestPort: guestEcho})
		var ae *client.Error
		if !errors.As(err, &ae) || ae.Status != 400 || ae.Code != client.CodeInvalid || !strings.Contains(ae.Message, "is a multicast address") {
			t.Errorf("the API publishes a multicast address: want 400 invalid_argument, got %#v", err)
		}
		if ports := d.portList(t, sb.Name); len(ports) != 0 {
			t.Errorf("the refused publishes left ports: %+v", ports)
		}
	})
}
