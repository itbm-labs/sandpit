package portfwd

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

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
	}
	for _, tt := range ok {
		p, err := ParseSpec(tt.in)
		if err != nil {
			t.Errorf("ParseSpec(%q): %v", tt.in, err)
			continue
		}
		if p.String() != tt.want || p.HostPort != tt.host || p.GuestPort != tt.guest {
			t.Errorf("ParseSpec(%q) = %s (%d, %d), want %s", tt.in, p, p.HostPort, p.GuestPort, tt.want)
		}
		if tt.ip == "" && p.HostIP.IsValid() || tt.ip != "" && p.HostIP != netip.MustParseAddr(tt.ip) {
			t.Errorf("ParseSpec(%q): host address %v, want %q", tt.in, p.HostIP, tt.ip)
		}
		m := p.Mapping()
		if _, err := m.Validate(); err != nil || m.HostPort != tt.host || m.GuestPort != tt.guest || m.Protocol != ProtocolTCP {
			t.Errorf("ParseSpec(%q).Mapping() = %+v, %v", tt.in, m, err)
		}
		if tt.ip == "" && m.HostIP != DefaultHostIP() {
			t.Errorf("ParseSpec(%q).Mapping() has host address %v, want the default", tt.in, m.HostIP)
		}
	}

	bad := []struct {
		in, msg, hint string
	}{
		{"", "give a host port and a guest port", "[HOST_IP:]HOST_PORT:GUEST_PORT[/tcp]"},
		{"8080", "give a host port and a guest port", "for example 8080:3000"},
		{"localhost:8080:3000", "must be an IP address, not localhost", "Use 127.0.0.1 or [::1]"},
		{"example.com:8080:3000", `the host address "example.com" is not an IP address`, "A host name is not correct"},
		{":8080:3000", "the host address is empty", "Leave out HOST_IP"},
		{"::1:8080:3000", "an IPv6 address must be in brackets", "[::1]:8080:3000"},
		{"[::1:8080:3000", "no closing bracket", "brackets"},
		{"[::1]8080:3000", "no host port after the address", "[::1]:8080:3000"},
		{"[127.0.0.1]:8080:3000", "brackets are only for an IPv6 address", "127.0.0.1:8080:3000"},
		{"[fe80::1%eth0]:8080:3000", "zone", "no zone"},
		{"[fe80::1]:8080:3000", "link-local", ""},
		{"224.0.0.1:8080:3000", "multicast", ""},
		{"0:3000", "host port 0 is not correct", "does not select a free host port"},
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

func TestParseHostSpec(t *testing.T) {
	ok := []struct{ in, want string }{
		{"8080", "8080"},
		{"127.0.0.1:8080", "127.0.0.1:8080"},
		{"[::1]:8080", "[::1]:8080"},
		{"[::ffff:127.0.0.1]:8080", "127.0.0.1:8080"},
	}
	for _, tt := range ok {
		p, err := ParseHostSpec(tt.in)
		if err != nil {
			t.Errorf("ParseHostSpec(%q): %v", tt.in, err)
			continue
		}
		if p.String() != tt.want || p.Host() != tt.want || p.GuestPort != 0 {
			t.Errorf("ParseHostSpec(%q) = %s, want %s", tt.in, p, tt.want)
		}
	}
	bad := []struct{ in, msg, hint string }{
		{"", "the host port is empty", "[HOST_IP:]HOST_PORT, for example 8080"},
		{"localhost:8080", "not localhost", "127.0.0.1:8080"},
		{"8080:3000", "with no guest port", "for example 8080."},
		{"[::1]:8080:3000/tcp", "with no guest port", "for example [::1]:8080."},
		{"8080/tcp", "no protocol", ""},
		{"[::1]", "no host port after the address", "[::1]:8080"},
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
// spec that they accept has ports from 1 to 65535 and a valid mapping, and
// that the normal form of a spec gives the same spec again.
func FuzzParseSpec(f *testing.F) {
	for _, s := range []string{
		"8080:3000", "127.0.0.1:8080:3000/tcp", "[::1]:8080:3000", "[::ffff:10.0.0.1]:1:2",
		"localhost:1:2", "[fe80::1%eth0]:1:2", "8080", "[::1]:8080", "0.0.0.0:80", "::1:2:3", "1:2/udp", "[1.2.3.4]:5:6",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		check := func(name string, parse func(string) (Spec, error), hostOnly bool) {
			p, err := parse(s)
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
			if p.HostPort == 0 || hostOnly != (p.GuestPort == 0) {
				t.Fatalf("%s(%q) = %+v", name, s, p)
			}
			if p.HostIP.IsValid() && (p.HostIP.Zone() != "" || p.HostIP.Is4In6() || p.HostIP.IsMulticast()) {
				t.Fatalf("%s(%q): host address %v", name, s, p.HostIP)
			}
			if !hostOnly {
				if _, err := p.Mapping().Validate(); err != nil {
					t.Fatalf("%s(%q): the mapping is not valid: %v", name, s, err)
				}
			}
			q, err := parse(p.String())
			if err != nil || q != p {
				t.Fatalf("%s(%q) = %s, which parses to %+v, %v", name, s, p, q, err)
			}
		}
		check("ParseSpec", ParseSpec, false)
		check("ParseHostSpec", ParseHostSpec, true)
	})
}
