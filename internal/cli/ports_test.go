package cli

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestParsePortSpec(t *testing.T) {
	ok := []struct {
		in, want string
		ip       string
		host     uint16
		guest    uint16
	}{
		{"8080:3000", "8080:3000/tcp", "", 8080, 3000},
		{"8080:3000/tcp", "8080:3000/tcp", "", 8080, 3000},
		{"8080:3000/TCP", "8080:3000/tcp", "", 8080, 3000},
		{"1:65535", "1:65535/tcp", "", 1, 65535},
		{"08080:03000", "8080:3000/tcp", "", 8080, 3000},
		{"127.0.0.1:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		{"0.0.0.0:80:8080/tcp", "0.0.0.0:80:8080/tcp", "0.0.0.0", 80, 8080},
		{"192.0.2.2:8080:3000", "192.0.2.2:8080:3000/tcp", "192.0.2.2", 8080, 3000},
		{"[::1]:8080:3000", "[::1]:8080:3000/tcp", "::1", 8080, 3000},
		{"[::]:8080:3000/tcp", "[::]:8080:3000/tcp", "::", 8080, 3000},
		{"[2001:db8::1]:443:8443", "[2001:db8::1]:443:8443/tcp", "2001:db8::1", 443, 8443},
		// An IPv4-mapped IPv6 address becomes the IPv4 address, as in the
		// daemon.
		{"[::ffff:127.0.0.1]:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		{"localhost:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		{"LOCALHOST:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		// The daemon selects the host port 0.
		{"8080", "8080/tcp", "", 0, 8080},
		{"0:3000", "3000/tcp", "", 0, 3000},
	}
	for _, tt := range ok {
		list, err := parsePortSpec(tt.in)
		if err != nil || len(list) != 1 {
			t.Errorf("parsePortSpec(%q): %v, %v", tt.in, list, err)
			continue
		}
		p := list[0]
		if p.String() != tt.want || p.hostPort != tt.host || p.guestPort != tt.guest {
			t.Errorf("parsePortSpec(%q) = %s (%d, %d), want %s", tt.in, p, p.hostPort, p.guestPort, tt.want)
		}
		if tt.ip == "" && p.hostIP.IsValid() || tt.ip != "" && p.hostIP != netip.MustParseAddr(tt.ip) {
			t.Errorf("parsePortSpec(%q): host address %v, want %q", tt.in, p.hostIP, tt.ip)
		}
	}

	bad := []struct {
		in, msg, hint string
	}{
		{"", "the guest port is empty", "[[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]"},
		{"[localhost]:8080:3000", "is not an IP address", "127.0.0.1"},
		{"example.com:8080:3000", `the host address "example.com" is not an IP address`, "Another host name is not correct"},
		{":8080:3000", "the host address is empty", "Leave out HOST_IP"},
		{"::1:8080:3000", "an IPv6 address must be in brackets", "[::1]:8080:3000"},
		{"[::1:8080:3000", "no closing bracket", "brackets"},
		{"[::1]8080:3000", "no host port after the address", "[::1]:8080:3000"},
		{"[::1]:3000", "a host address and only one port", "[::1]:0:3000"},
		{"[127.0.0.1]:8080:3000", "brackets are only for an IPv6 address", "127.0.0.1:8080:3000"},
		{"[fe80::1%eth0]:8080:3000", "zone", "no zone"},
		{"[fe80::1]:8080:3000", "link-local", ""},
		{"224.0.0.1:8080:3000", "multicast", ""},
		{"8080:0", "the guest port 0 is not from 1 to 65535", ""},
		{"65536:3000", "the host port 65536 is not from 1 to 65535", ""},
		{"8080:99999", "not from 1 to 65535", ""},
		{"8080:123456", `the guest port "123456" is not a number`, ""},
		{"+80:3000", `the host port "+80" is not a number`, ""},
		{"-1:3000", "the host port is empty", ""},
		{"8080:", "the guest port is empty", ""},
		{":3000", "the host port is empty", ""},
		{"8080:3000/udp", "UDP ports are not supported", "TCP"},
		{"8080:3000/sctp", "not supported", ""},
		{"8080:3000/", "the protocol after / is empty", "/tcp"},
		{"8080:3000/tcp/tcp", "not supported", ""},
		{"127.0.0.1/8:8080:3000", "the protocol must come last", ""},
		{"1.2.3.4:5:6:7", "the spec has too many parts", ""},
		{strings.Repeat("1", portfwd.MaxSpec+1), "longer than", ""},
	}
	for _, tt := range bad {
		_, err := parsePortSpec(tt.in)
		var se *sandpitError
		if !errors.As(err, &se) {
			t.Errorf("parsePortSpec(%q): error %v, want a Sandpit error", tt.in, err)
			continue
		}
		if !strings.Contains(se.msg, tt.msg) || !strings.Contains(se.hint, tt.hint) || se.hint == "" {
			t.Errorf("parsePortSpec(%q): error %q, hint %q; want %q and %q", tt.in, se.msg, se.hint, tt.msg, tt.hint)
		}
		if len(se.msg) > 4*portfwd.MaxSpec+200 {
			t.Errorf("parsePortSpec(%q): the error has %d bytes", tt.in, len(se.msg))
		}
	}
}

func TestParseHostSpec(t *testing.T) {
	ok := []struct{ in, want string }{
		{"8080", "8080"},
		{"127.0.0.1:8080", "127.0.0.1:8080"},
		{"0.0.0.0:8080", "0.0.0.0:8080"},
		{"[::1]:8080", "[::1]:8080"},
		{"[::ffff:127.0.0.1]:8080", "127.0.0.1:8080"},
		{"localhost:8080", "127.0.0.1:8080"},
		{"8080/tcp", "8080"},
		{"8080:3000", "8080:3000/tcp"},
		{"[::1]:8080:3000/tcp", "[::1]:8080:3000/tcp"},
	}
	for _, tt := range ok {
		list, err := parseHostSpec(tt.in)
		if err != nil || len(list) != 1 {
			t.Errorf("parseHostSpec(%q): %v, %v", tt.in, list, err)
			continue
		}
		if p := list[0]; p.String() != tt.want || (p.guestPort != 0) != strings.Contains(tt.want, "/tcp") {
			t.Errorf("parseHostSpec(%q) = %s, want %s", tt.in, p, tt.want)
		}
	}
	bad := []struct{ in, msg, hint string }{
		{"", "the host port is empty", "[HOST_IP:]HOST_PORT[:GUEST_PORT], for example 8080"},
		{"::1:8080", "must be in brackets", "[::1]:8080"},
		{"1.2.3:5", `the host address "1.2.3" is not an IP address`, "Another host name is not correct"},
		{"0", "the host port 0 is not from 1 to 65535", ""},
		{"[::1]", "no host port after the address", "[::1]:8080"},
	}
	for _, tt := range bad {
		_, err := parseHostSpec(tt.in)
		var se *sandpitError
		if !errors.As(err, &se) {
			t.Errorf("parseHostSpec(%q): error %v, want a Sandpit error", tt.in, err)
			continue
		}
		if !strings.Contains(se.msg, tt.msg) || !strings.Contains(se.hint, tt.hint) {
			t.Errorf("parseHostSpec(%q): error %q, hint %q; want %q and %q", tt.in, se.msg, se.hint, tt.msg, tt.hint)
		}
	}
}

func TestPortPublish(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "port", "publish", "box", "8080:3000", "[::1]:8081:3001/tcp")
	if want := "127.0.0.1:8080 -> 3000/tcp\n[::1]:8081 -> 3001/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	if h.errs() != "" {
		t.Errorf("stderr = %q", h.errs())
	}
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes/box/ports")
	if len(reqs) != 2 {
		t.Fatalf("%d publish requests", len(reqs))
	}
	var body map[string]any
	if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"host_port": float64(8080), "guest_port": float64(3000), "protocol": "tcp"}
	if len(body) != len(want) || body["host_port"] != want["host_port"] || body["guest_port"] != want["guest_port"] || body["protocol"] != "tcp" {
		t.Errorf("body = %v, want %v (no host_ip)", body, want)
	}
	if err := json.Unmarshal(reqs[1].Body, &body); err != nil || body["host_ip"] != "::1" {
		t.Errorf("body = %v, %v", body, err)
	}

	// The same publish again is not an error.
	h.mustRun(0, "port", "publish", "box", "127.0.0.1:8080:3000")
	if h.out() != "127.0.0.1:8080 -> 3000/tcp\n" {
		t.Errorf("stdout = %q", h.out())
	}

	// A port that is not on loopback gives a warning.
	h.mustRun(0, "port", "publish", "box", "0.0.0.0:9090:3000", "192.0.2.2:9091:3000")
	if !strings.Contains(h.errs(), "Warning: 0.0.0.0:9090 listens on all addresses of this host. Other computers can connect to the port.") ||
		!strings.Contains(h.errs(), "Warning: 192.0.2.2:9091 is not a loopback address.") {
		t.Errorf("stderr = %q", h.errs())
	}

	// A bad spec stops the command before the first API call.
	n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/ports"))
	h.mustRun(125, "port", "publish", "box", "7000:7000", "example.com:7001:7001")
	if !strings.Contains(h.errs(), `Error: bad port "example.com:7001:7001": the host address "example.com" is not an IP address`) ||
		!strings.Contains(h.errs(), "Hint: Use an IP address or localhost") {
		t.Errorf("stderr = %q", h.errs())
	}
	if m := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/ports")); m != n {
		t.Errorf("a bad spec sent %d requests", m-n)
	}
	h.mustRun(125, "port", "publish", "box")

	// A conflict with another sandbox gives the hint of the daemon.
	h.srv.AddSandbox(api.Sandbox{Name: "other", Agent: "claude"})
	h.mustRun(125, "port", "publish", "other", "8080:4000")
	if !strings.Contains(h.errs(), "Error: the host address 127.0.0.1:8080 is published by sandbox box") ||
		!strings.Contains(h.errs(), "Hint: Remove it first: sandpit port rm box 8080") {
		t.Errorf("stderr = %q", h.errs())
	}
	// With more specs, publish continues after an error.
	h.mustRun(125, "port", "publish", "other", "8080:4000", "8090:4000")
	if h.out() != "127.0.0.1:8090 -> 4000/tcp\n" || !strings.Contains(h.errs(), "Error: 8080:4000: the host address") {
		t.Errorf("stdout = %q, stderr = %q", h.out(), h.errs())
	}
	h.mustRun(125, "port", "publish", "nope", "8080:3000")

	// JSON and -q.
	h.mustRun(0, "port", "publish", "box", "8082:3000", "--format", "json")
	var ports []api.Port
	if err := json.Unmarshal([]byte(h.out()), &ports); err != nil || len(ports) != 1 || ports[0].HostPort != 8082 ||
		ports[0].State == nil || *ports[0].State != api.PortStateListening || str(ports[0].Sandbox) != "box" {
		t.Fatalf("json: %v %q", err, h.out())
	}
	h.mustRun(0, "port", "publish", "box", "[::1]:8083:3000", "-q")
	if h.out() != "[::1]:8083\n" {
		t.Errorf("-q output = %q", h.out())
	}
}

// TestPortPublishFree checks a publish with no host port, a range and the
// alias ports.
func TestPortPublishFree(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "other", Agent: "claude"})
	h.mustRun(0, "ports", "publish", "box", "3000", "localhost:0:3001")
	if want := "127.0.0.1:3000 -> 3000/tcp\n127.0.0.1:3001 -> 3001/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	// The host port of another sandbox is not free.
	h.mustRun(0, "port", "publish", "other", "3000")
	if want := "127.0.0.1:49152 -> 3000/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	// The same publish gives the same host port.
	h.mustRun(0, "port", "publish", "other", "3000", "-q")
	if want := "127.0.0.1:49152\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	// A range. The error names the port of the range.
	h.mustRun(125, "port", "publish", "other", "4000-4001:5000-5001", "3001-3002:6001-6002")
	if want := "127.0.0.1:4000 -> 5000/tcp\n127.0.0.1:4001 -> 5001/tcp\n127.0.0.1:3002 -> 6002/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	if !strings.Contains(h.errs(), "Error: 3001:6001/tcp: the host address 127.0.0.1:3001 is published by sandbox box") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "ports", "rm", "other", "4000-4001", "-q")
	if want := "127.0.0.1:4000\n127.0.0.1:4001\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}

	// A daemon of an earlier version refuses the host port 0.
	h.srv.Lock()
	h.srv.FailPublish = &api.Error{Code: "invalid_argument", Message: "host_port must be from 1 to 65535, not 0"}
	h.srv.Unlock()
	h.mustRun(125, "port", "publish", "box", "80")
	if !strings.Contains(h.errs(), "Error: the daemon is an earlier version of Sandpit and does not select a free host port") ||
		!strings.Contains(h.errs(), "for example 1024:80") {
		t.Errorf("stderr = %q", h.errs())
	}
}

func TestPortPublishStopped(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})
	h.mustRun(0, "port", "publish", "box", "8080:3000")
	if h.out() != "127.0.0.1:8080 -> 3000/tcp\n" {
		t.Errorf("stdout = %q", h.out())
	}
	if !strings.Contains(h.errs(), "Sandbox box does not run. The daemon opens the host ports when the sandbox starts.") {
		t.Errorf("stderr = %q", h.errs())
	}
	// The start opens the port. A port that listens gives no warning.
	h.mustRun(0, "start", "box")
	if strings.Contains(h.errs(), "Warning") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "inspect", "box")
	if !strings.Contains(h.out(), "Port:") || !strings.Contains(h.out(), "127.0.0.1:8080 -> 3000/tcp (listening)") {
		t.Errorf("inspect = %q", h.out())
	}
}

func TestPortLs(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "alpha", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "empty", Agent: "claude"})
	h.mustRun(0, "port", "publish", "box", "[::1]:8080:3000", "8080:3000", "0.0.0.0:9000:9000")
	h.mustRun(0, "port", "publish", "alpha", "7000:7000")
	// A port that failed shows the error of the daemon.
	h.srv.Lock()
	for _, sb := range h.srv.Sandboxes {
		if sb.Name == "box" {
			ports := *sb.Ports
			for i := range ports {
				if ports[i].HostPort == 9000 {
					ports[i].State = ptr(api.PortStateFailed)
					ports[i].Error = ptr("the host address 0.0.0.0:9000 is in use by another program\x1b[31m")
				}
			}
		}
	}
	h.srv.Unlock()

	h.mustRun(0, "port", "ls", "box")
	lines := strings.Split(strings.TrimSuffix(h.out(), "\n"), "\n")
	if len(lines) != 4 || strings.Join(strings.Fields(lines[0]), " ") != "HOST GUEST STATE CONNECTIONS ERROR" {
		t.Fatalf("table = %q", h.out())
	}
	want := []string{
		"0.0.0.0:9000 9000/tcp failed 0 the host address 0.0.0.0:9000 is in use by another program\\x1b[31m",
		"127.0.0.1:8080 3000/tcp listening 0 -",
		"[::1]:8080 3000/tcp listening 0 -",
	}
	for i, w := range want {
		if got := strings.Join(strings.Fields(lines[i+1]), " "); got != w {
			t.Errorf("row %d = %q, want %q", i+1, got, w)
		}
	}

	h.mustRun(0, "port", "list", "-q")
	if want := "127.0.0.1:7000\n0.0.0.0:9000\n127.0.0.1:8080\n[::1]:8080\n"; h.out() != want {
		t.Errorf("ls -q = %q, want %q", h.out(), want)
	}
	h.mustRun(0, "port", "ls")
	lines = strings.Split(strings.TrimSuffix(h.out(), "\n"), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "SANDBOX") || !strings.HasPrefix(lines[1], "alpha") ||
		!strings.Contains(lines[1], "stopped") || !strings.HasPrefix(lines[2], "box") {
		t.Errorf("table = %q", h.out())
	}
	h.mustRun(0, "port", "ls", "--format", "json")
	var ports []api.Port
	if err := json.Unmarshal([]byte(h.out()), &ports); err != nil || len(ports) != 4 || str(ports[0].Sandbox) != "alpha" {
		t.Fatalf("json: %v %q", err, h.out())
	}
	h.mustRun(0, "port", "ls", "empty", "--format", "json")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("json of no ports = %q", h.out())
	}
	h.mustRun(125, "port", "ls", "nope")
	h.mustRun(125, "port", "ls", "box", "alpha")

	// Inspect shows the ports with their state and error.
	h.mustRun(0, "inspect", "box")
	for _, w := range []string{
		"0.0.0.0:9000 -> 9000/tcp (failed: the host address 0.0.0.0:9000 is in use by another program\\x1b[31m)",
		"127.0.0.1:8080 -> 3000/tcp (listening)",
		"[::1]:8080 -> 3000/tcp (listening)",
	} {
		if !strings.Contains(h.out(), w) {
			t.Errorf("inspect has no %q:\n%s", w, h.out())
		}
	}
	if strings.Count(h.out(), "\nPort: ") != 3 {
		t.Errorf("inspect has not 3 Port rows:\n%s", h.out())
	}
	if strings.ContainsRune(h.out(), 0x1b) {
		t.Errorf("inspect has an escape character: %q", h.out())
	}
}

func TestPortRm(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "port", "publish", "box", "8080:3000", "[::1]:8080:3000", "8081:3001", "[::1]:8081:3001", "8082:3002")

	// With only the host port, rm removes the port on all host addresses.
	h.mustRun(0, "port", "rm", "box", "8080")
	if want := "127.0.0.1:8080 -> 3000/tcp\n[::1]:8080 -> 3000/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	if q := h.srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports")[0].Query; q != "host_port=8080" {
		t.Errorf("query = %q", q)
	}
	// With a host address, rm removes one port.
	h.mustRun(0, "port", "rm", "box", "[::1]:8081", "--format", "json")
	var ports []api.Port
	if err := json.Unmarshal([]byte(h.out()), &ports); err != nil || len(ports) != 1 || str(ports[0].HostIp) != "::1" {
		t.Fatalf("json: %v %q", err, h.out())
	}
	reqs := h.srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports")
	if q := reqs[len(reqs)-1].Query; !strings.Contains(q, "host_ip=%3A%3A1") || !strings.Contains(q, "host_port=8081") {
		t.Errorf("query = %q", q)
	}
	h.mustRun(0, "port", "rm", "box", "127.0.0.1:8081", "-q")
	if h.out() != "127.0.0.1:8081\n" {
		t.Errorf("-q output = %q", h.out())
	}
	h.mustRun(0, "port", "ls", "box", "-q")
	if h.out() != "127.0.0.1:8082\n" {
		t.Errorf("ports left = %q", h.out())
	}

	// A port that is not published gives the hint of the daemon.
	h.mustRun(125, "port", "rm", "box", "9999")
	if !strings.Contains(h.errs(), "Error: sandbox box has no published port on host port 9999") ||
		!strings.Contains(h.errs(), "Hint: List the published ports with: sandpit port ls box") {
		t.Errorf("stderr = %q", h.errs())
	}
	n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports"))
	h.mustRun(125, "port", "rm", "box", "8082", "example.com:8082")
	if !strings.Contains(h.errs(), "is not an IP address") {
		t.Errorf("stderr = %q", h.errs())
	}
	if m := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports")); m != n {
		t.Errorf("a bad spec sent %d requests", m-n)
	}
	h.mustRun(125, "port", "rm", "box")
	h.mustRun(125, "port", "rm", "nope", "8082")
}

// TestPortRmGuest checks port rm with the spec of port publish.
func TestPortRmGuest(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "port", "publish", "box", "8080:3000", "[::1]:8080:3000")
	h.mustRun(125, "port", "rm", "box", "8080:4000")
	if !strings.Contains(h.errs(), "Error: the published port 127.0.0.1:8080 -> 3000/tcp of sandbox box does not forward to guest port 4000") ||
		!strings.Contains(h.errs(), "Hint: To remove the port, run: sandpit port rm box 8080") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/box/ports")); n != 0 {
		t.Errorf("%d DELETE requests for a guest port that is not correct", n)
	}
	h.mustRun(0, "port", "rm", "box", "127.0.0.1:8080:3000")
	if want := "127.0.0.1:8080 -> 3000/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	h.mustRun(0, "port", "rm", "box", "8080:3000/tcp")
	if want := "[::1]:8080 -> 3000/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	h.mustRun(0, "port", "publish", "box", "8080:3000", "[::1]:8080:4000")
	h.mustRun(0, "port", "rm", "box", "8080:4000")
	if want := "[::1]:8080 -> 4000/tcp\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	h.mustRun(0, "port", "rm", "box", "8080:3000")
	h.mustRun(125, "port", "rm", "box", "8080:3000")
	if !strings.Contains(h.errs(), "has no published port on host port 8080") {
		t.Errorf("stderr = %q", h.errs())
	}
}

func TestWarnFailedPorts(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	a.warnFailedPorts(nil)
	a.warnFailedPorts(&api.Sandbox{Name: "box"})
	a.warnFailedPorts(&api.Sandbox{Name: "box", Ports: &[]api.Port{
		{HostPort: 8080, GuestPort: 3000, State: ptr(api.PortStateListening)},
		{HostIp: ptr("::1"), HostPort: 8081, GuestPort: 3001, State: ptr(api.PortStateFailed), Error: ptr("in use\nby another program")},
		{HostPort: 8082, GuestPort: 3002, State: ptr(api.PortStateFailed)},
	}})
	want := "Warning: sandbox box cannot open the published port [::1]:8081 -> 3001/tcp: in use\\nby another program\n" +
		"Warning: sandbox box cannot open the published port 127.0.0.1:8082 -> 3002/tcp\n"
	if h.errs() != want {
		t.Errorf("stderr = %q, want %q", h.errs(), want)
	}
}

// TestRunWarnsFailedPorts checks that run warns about a failed port also
// when the sandbox runs already, for example when the daemon cannot open
// the port again after a restart.
func TestRunWarnsFailedPorts(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws,
		AgentSession: &api.AgentSession{ExecId: "x.agent", Running: true},
		Ports: &[]api.Port{
			{HostIp: ptr("127.0.0.1"), HostPort: 8080, GuestPort: 3000, State: ptr(api.PortStateFailed),
				Error: ptr("the host address 127.0.0.1:8080 is in use by another program")},
			{HostIp: ptr("127.0.0.1"), HostPort: 8081, GuestPort: 3001, State: ptr(api.PortStateListening)},
		}})
	h.mustRun(0, "run", "claude", ws, "-d")
	want := "Warning: sandbox claude-app cannot open the published port 127.0.0.1:8080 -> 3000/tcp: " +
		"the host address 127.0.0.1:8080 is in use by another program\n"
	if h.errs() != want {
		t.Errorf("stderr = %q, want %q", h.errs(), want)
	}
}

func TestPortCompletion(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "__complete", "port", "publish", "")
	if !strings.Contains(h.out(), "box") {
		t.Errorf("completion = %q", h.out())
	}
	h.mustRun(0, "__complete", "port", "publish", "box", "")
	if strings.Contains(h.out(), "box") {
		t.Errorf("completion of a spec = %q", h.out())
	}
}
