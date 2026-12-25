package portfwd

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// one returns the only spec of a parse result.
func one(t *testing.T, in string, list []Spec) Spec {
	t.Helper()
	if len(list) != 1 {
		t.Fatalf("%q gave %d specs, want 1: %v", in, len(list), list)
	}
	return list[0]
}

func TestParseSpec(t *testing.T) {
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
		{"[::1]:8080:3000", "[::1]:8080:3000/tcp", "::1", 8080, 3000},
		{"[2001:db8::1]:443:8443", "[2001:db8::1]:443:8443/tcp", "2001:db8::1", 443, 8443},
		// An IPv4-mapped IPv6 address becomes the IPv4 address.
		{"[::ffff:127.0.0.1]:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		// localhost is always 127.0.0.1.
		{"localhost:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		{"LocalHost:8080:3000", "127.0.0.1:8080:3000/tcp", "127.0.0.1", 8080, 3000},
		// No host port, or 0, is a free host port.
		{"3000", "3000/tcp", "", 0, 3000},
		{"3000/tcp", "3000/tcp", "", 0, 3000},
		{"0:3000", "3000/tcp", "", 0, 3000},
		{"127.0.0.1:0:3000", "127.0.0.1:0:3000/tcp", "127.0.0.1", 0, 3000},
		{"127.0.0.1::3000", "127.0.0.1:0:3000/tcp", "127.0.0.1", 0, 3000},
		{"localhost:0:3000", "127.0.0.1:0:3000/tcp", "127.0.0.1", 0, 3000},
		{"[::1]:0:3000", "[::1]:0:3000/tcp", "::1", 0, 3000},
		{"[::1]::3000/tcp", "[::1]:0:3000/tcp", "::1", 0, 3000},
	}
	for _, tt := range ok {
		list, err := ParseSpec(tt.in)
		if err != nil {
			t.Errorf("ParseSpec(%q): %v", tt.in, err)
			continue
		}
		p := one(t, tt.in, list)
		if p.String() != tt.want || p.HostPort != tt.host || p.GuestPort != tt.guest {
			t.Errorf("ParseSpec(%q) = %s (%d, %d), want %s", tt.in, p, p.HostPort, p.GuestPort, tt.want)
		}
		if tt.ip == "" && p.HostIP.IsValid() || tt.ip != "" && p.HostIP != netip.MustParseAddr(tt.ip) {
			t.Errorf("ParseSpec(%q): host address %v, want %q", tt.in, p.HostIP, tt.ip)
		}
		m := p.Mapping()
		if _, err := m.Validate(); (err != nil) != (tt.host == 0) || m.HostPort != tt.host || m.GuestPort != tt.guest || m.Protocol != ProtocolTCP {
			t.Errorf("ParseSpec(%q).Mapping() = %+v, %v", tt.in, m, err)
		}
		if tt.ip == "" && m.HostIP != DefaultHostIP() {
			t.Errorf("ParseSpec(%q).Mapping() has host address %v, want the default", tt.in, m.HostIP)
		}
	}

	bad := []struct {
		in, msg, hint string
	}{
		{"", "the guest port is empty", "[[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]"},
		{"abc", `the guest port "abc" is not a number`, "for example 8080:3000"},
		{"example.com:8080:3000", `the host address "example.com" is not an IP address`, "Another host name is not correct"},
		{"[localhost]:8080:3000", `the host address "localhost" is not an IP address`, ""},
		// A host address needs a host port, so that the guest port is
		// clear.
		{"127.0.0.1:3000", "a host address and only one port", "127.0.0.1:0:3000"},
		{"localhost:3000", "a host address and only one port", "127.0.0.1:8080:3000"},
		{"[::1]:3000", "a host address and only one port", "[::1]:0:3000"},
		{":8080:3000", "the host address is empty", "Leave out HOST_IP"},
		{"::1:8080:3000", "an IPv6 address must be in brackets", "[::1]:8080:3000"},
		{"[::1:8080:3000", "no closing bracket", "brackets"},
		{"[::1]8080:3000", "no host port after the address", "[::1]:8080:3000"},
		{"[127.0.0.1]:8080:3000", "brackets are only for an IPv6 address", "127.0.0.1:8080:3000"},
		{"[fe80::1%eth0]:8080:3000", "zone", "no zone"},
		{"[fe80::1]:8080:3000", "link-local", ""},
		{"224.0.0.1:8080:3000", "multicast", ""},
		{":3000", "the host port is empty", ""},
		{"::3000", "an IPv6 address must be in brackets", ""},
		{"1:2:3:4", "too many parts", ""},
		{"127.0.0.1:1:2:3", "too many parts", ""},
		{"[::1]:1:2:3", "too many ports", ""},
		{"0", "the guest port 0 is not from 1 to 65535", ""},
		{"8080:0", "the guest port 0 is not from 1 to 65535", ""},
		{"65536:3000", "the host port 65536 is not from 1 to 65535", ""},
		{"8080:123456", `the guest port "123456" is not a number`, ""},
		{"+80:3000", `the host port "+80" is not a number`, ""},
		{"8080:", "the guest port is empty", ""},
		{"8080:3000/udp", "UDP ports are not supported", "TCP"},
		{"8080:3000/", "the protocol after / is empty", "/tcp"},
		{"127.0.0.1/8:8080:3000", "the protocol must come last", ""},
		{strings.Repeat("1", MaxSpec+1), "longer than", ""},
	}
	for _, tt := range bad {
		_, err := ParseSpec(tt.in)
		var pe *Error
		if !errors.As(err, &pe) || !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseSpec(%q): error %v, want an *Error of the kind ErrInvalid", tt.in, err)
			continue
		}
		if !strings.HasPrefix(pe.Message, "bad port ") || !strings.Contains(pe.Message, tt.msg) ||
			!strings.Contains(pe.Hint, tt.hint) || pe.Hint == "" {
			t.Errorf("ParseSpec(%q): error %q, hint %q; want %q and %q", tt.in, pe.Message, pe.Hint, tt.msg, tt.hint)
		}
		if len(pe.Message) > 4*MaxSpec+200 {
			t.Errorf("ParseSpec(%q): the error has %d bytes", tt.in, len(pe.Message))
		}
	}
}

func TestParseSpecRange(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"8000-8002:3000-3002", []string{"8000:3000/tcp", "8001:3001/tcp", "8002:3002/tcp"}},
		{"127.0.0.1:8000-8001:3000-3001/tcp", []string{"127.0.0.1:8000:3000/tcp", "127.0.0.1:8001:3001/tcp"}},
		{"[::1]:8000-8001:3000-3001", []string{"[::1]:8000:3000/tcp", "[::1]:8001:3001/tcp"}},
		{"3000-3001", []string{"3000/tcp", "3001/tcp"}},
		{"0:3000-3001", []string{"3000/tcp", "3001/tcp"}},
		{"127.0.0.1::3000-3001", []string{"127.0.0.1:0:3000/tcp", "127.0.0.1:0:3001/tcp"}},
		{"8000-8000:3000", []string{"8000:3000/tcp"}},
		{"65534-65535:1-2", []string{"65534:1/tcp", "65535:2/tcp"}},
	}
	for _, tt := range tests {
		list, err := ParseSpec(tt.in)
		if err != nil {
			t.Errorf("ParseSpec(%q): %v", tt.in, err)
			continue
		}
		var got []string
		for _, p := range list {
			got = append(got, p.String())
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("ParseSpec(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
	if list, err := ParseSpec("8000-8031:3000-3031"); err != nil || len(list) != MaxMappings {
		t.Errorf("a range of %d ports gave %d specs, %v", MaxMappings, len(list), err)
	}
	bad := []struct{ in, msg, hint string }{
		{"8000-8002:3000", "the host range 8000-8002 and the guest range 3000 do not have the same number of ports", "8000-8002:3000-3002"},
		{"8000:3000-3002", "the host range 8000 and the guest range 3000-3002 do not have the same number of ports", "8000-8002:3000-3002"},
		{"8000-8032:3000-3032", "has 33 ports, more than 32", "smaller range"},
		{"1-65535", "has 65535 ports, more than 32", "smaller range"},
		{"3002-3000", "ends before it starts", "3000-3002"},
		{"0-2:3000-3002", "the host port 0 is not from 1 to 65535", ""},
		{"3000-", "the guest port is empty", ""},
		{"-3000", "the guest port is empty", ""},
		{"1-2-3", `the guest port "2-3" is not a number`, ""},
	}
	for _, tt := range bad {
		_, err := ParseSpec(tt.in)
		var pe *Error
		if !errors.As(err, &pe) || !strings.Contains(pe.Message, tt.msg) || !strings.Contains(pe.Hint, tt.hint) {
			t.Errorf("ParseSpec(%q): error %v, want %q and the hint %q", tt.in, err, tt.msg, tt.hint)
		}
	}
}

func TestParseHostSpec(t *testing.T) {
	ok := []struct {
		in, want string
		guest    uint16
	}{
		{"8080", "8080", 0},
		{"127.0.0.1:8080", "127.0.0.1:8080", 0},
		{"localhost:8080", "127.0.0.1:8080", 0},
		{"[::1]:8080", "[::1]:8080", 0},
		{"[::ffff:127.0.0.1]:8080", "127.0.0.1:8080", 0},
		{"8080/tcp", "8080", 0},
		// The spec of the publish also removes the port.
		{"8080:3000", "8080:3000/tcp", 3000},
		{"8080:3000/tcp", "8080:3000/tcp", 3000},
		{"127.0.0.1:8080:3000", "127.0.0.1:8080:3000/tcp", 3000},
		{"[::1]:8080:3000/tcp", "[::1]:8080:3000/tcp", 3000},
	}
	for _, tt := range ok {
		list, err := ParseHostSpec(tt.in)
		if err != nil {
			t.Errorf("ParseHostSpec(%q): %v", tt.in, err)
			continue
		}
		p := one(t, tt.in, list)
		if p.String() != tt.want || !strings.HasPrefix(tt.want, p.Host()) || p.GuestPort != tt.guest {
			t.Errorf("ParseHostSpec(%q) = %s, want %s", tt.in, p, tt.want)
		}
	}
	if list, err := ParseHostSpec("8000-8001"); err != nil || len(list) != 2 || list[1].HostPort != 8001 || list[1].GuestPort != 0 {
		t.Errorf("ParseHostSpec of a range = %v, %v", list, err)
	}
	if list, err := ParseHostSpec("8000-8001:3000-3001"); err != nil || len(list) != 2 || list[1].String() != "8001:3001/tcp" {
		t.Errorf("ParseHostSpec of two ranges = %v, %v", list, err)
	}
	bad := []struct{ in, msg, hint string }{
		{"", "the host port is empty", "[HOST_IP:]HOST_PORT[:GUEST_PORT], for example 8080"},
		{"0", "the host port 0 is not from 1 to 65535", ""},
		{"0:3000", "the host port 0 is not from 1 to 65535", ""},
		{"127.0.0.1::3000", "the host port is empty", ""},
		{"8080/udp", "UDP ports are not supported", ""},
		{"[::1]", "no host port after the address", "[::1]:8080"},
		{"::1:8080", "an IPv6 address must be in brackets", "[::1]:8080"},
	}
	for _, tt := range bad {
		_, err := ParseHostSpec(tt.in)
		var pe *Error
		if !errors.As(err, &pe) {
			t.Errorf("ParseHostSpec(%q): error %v, want an *Error", tt.in, err)
			continue
		}
		if !strings.Contains(pe.Message, tt.msg) || !strings.Contains(pe.Hint, tt.hint) {
			t.Errorf("ParseHostSpec(%q): error %q, hint %q; want %q and %q", tt.in, pe.Message, pe.Hint, tt.msg, tt.hint)
		}
	}
}

// FuzzParseSpec checks that the spec parsers do not panic, that each error
// is an *Error of the kind ErrInvalid with a message and a hint, that a
// spec that they accept has correct ports and a valid mapping, and
// that the normal form of a spec gives the same spec again.
func FuzzParseSpec(f *testing.F) {
	for _, s := range []string{
		"8080:3000", "127.0.0.1:8080:3000/tcp", "[::1]:8080:3000", "[::ffff:10.0.0.1]:1:2",
		"localhost:1:2", "[fe80::1%eth0]:1:2", "8080", "[::1]:8080", "0.0.0.0:80", "::1:2:3", "1:2/udp", "[1.2.3.4]:5:6",
		"3000", "0:3000", "127.0.0.1::3000", "8000-8010:3000-3010", "3000-3010/tcp", "[::1]:1-2:3-4", "5-4", "1-65535",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		check := func(name string, parse func(string) ([]Spec, error), hostOnly bool) {
			list, err := parse(s)
			if err != nil {
				var pe *Error
				if !errors.As(err, &pe) || !errors.Is(err, ErrInvalid) || pe.Message == "" || pe.Hint == "" {
					t.Fatalf("%s(%q): error %#v", name, s, err)
				}
				if len(pe.Message) > 8*MaxSpec+400 {
					t.Fatalf("%s(%q): the error has %d bytes", name, s, len(pe.Message))
				}
				return
			}
			if len(list) == 0 || len(list) > MaxMappings {
				t.Fatalf("%s(%q) gave %d specs", name, s, len(list))
			}
			for i, p := range list {
				if hostOnly && p.HostPort == 0 || !hostOnly && p.GuestPort == 0 {
					t.Fatalf("%s(%q) = %+v", name, s, p)
				}
				if i > 0 && (p.HostPort != 0 && p.HostPort != list[i-1].HostPort+1 || p.GuestPort != 0 && p.GuestPort != list[i-1].GuestPort+1) {
					t.Fatalf("%s(%q) = %v, which is not a range", name, s, list)
				}
				if p.HostIP.IsValid() && (p.HostIP.Zone() != "" || p.HostIP.Is4In6() || p.HostIP.IsMulticast()) {
					t.Fatalf("%s(%q): host address %v", name, s, p.HostIP)
				}
				if !hostOnly && p.HostPort != 0 {
					if _, err := p.Mapping().Validate(); err != nil {
						t.Fatalf("%s(%q): the mapping is not valid: %v", name, s, err)
					}
				}
				q, err := parse(p.String())
				if err != nil || len(q) != 1 || q[0] != p {
					t.Fatalf("%s(%q) = %s, which parses to %+v, %v", name, s, p, q, err)
				}
			}
		}
		check("ParseSpec", ParseSpec, false)
		check("ParseHostSpec", ParseHostSpec, true)
	})
}
