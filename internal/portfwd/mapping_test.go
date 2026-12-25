package portfwd

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestValidate(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		in   Mapping
		want Mapping // the zero value means an error
		msg  string  // a part of the error message
	}{
		{"default address", Mapping{HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: DefaultHostIP(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"loopback", Mapping{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 1, GuestPort: 65535, Protocol: "tcp"},
			Mapping{HostIP: DefaultHostIP(), HostPort: 1, GuestPort: 65535, Protocol: "tcp"}, ""},
		{"upper-case protocol", Mapping{HostPort: 80, GuestPort: 80, Protocol: "TCP"},
			Mapping{HostIP: DefaultHostIP(), HostPort: 80, GuestPort: 80, Protocol: "tcp"}, ""},
		{"IPv4-mapped", Mapping{HostIP: netip.MustParseAddr("::ffff:127.0.0.1"), HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: DefaultHostIP(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"IPv4-mapped unspecified", Mapping{HostIP: netip.MustParseAddr("::ffff:0.0.0.0"), HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: netip.IPv4Unspecified(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"all IPv4", Mapping{HostIP: netip.IPv4Unspecified(), HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: netip.IPv4Unspecified(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"IPv6 loopback", Mapping{HostIP: netip.IPv6Loopback(), HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: netip.IPv6Loopback(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"all IPv6", Mapping{HostIP: netip.IPv6Unspecified(), HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: netip.IPv6Unspecified(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"LAN address", Mapping{HostIP: netip.MustParseAddr("192.0.2.2"), HostPort: 8080, GuestPort: 3000},
			Mapping{HostIP: netip.MustParseAddr("192.0.2.2"), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, ""},
		{"created at stays", Mapping{HostPort: 8080, GuestPort: 3000, CreatedAt: at},
			Mapping{HostIP: DefaultHostIP(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp", CreatedAt: at}, ""},

		{"zone", Mapping{HostIP: netip.MustParseAddr("fe80::1%eth0"), HostPort: 8080, GuestPort: 3000}, Mapping{}, "zone"},
		{"loopback zone", Mapping{HostIP: netip.MustParseAddr("::1%lo"), HostPort: 8080, GuestPort: 3000}, Mapping{}, "zone"},
		{"mapped zone", Mapping{HostIP: netip.MustParseAddr("::ffff:127.0.0.1%lo"), HostPort: 8080, GuestPort: 3000}, Mapping{}, "zone"},
		{"IPv6 link-local", Mapping{HostIP: netip.MustParseAddr("fe80::1"), HostPort: 8080, GuestPort: 3000}, Mapping{}, "link-local"},
		{"IPv4 multicast", Mapping{HostIP: netip.MustParseAddr("224.0.0.1"), HostPort: 8080, GuestPort: 3000}, Mapping{}, "multicast"},
		{"IPv6 multicast", Mapping{HostIP: netip.MustParseAddr("ff02::1"), HostPort: 8080, GuestPort: 3000}, Mapping{}, "multicast"},
		{"udp", Mapping{HostPort: 53, GuestPort: 53, Protocol: "udp"}, Mapping{}, "UDP ports are not supported"},
		{"UDP", Mapping{HostPort: 53, GuestPort: 53, Protocol: "UDP"}, Mapping{}, "UDP ports are not supported"},
		{"sctp", Mapping{HostPort: 53, GuestPort: 53, Protocol: "sctp"}, Mapping{}, `protocol "sctp" is not supported`},
		{"host port 0", Mapping{HostPort: 0, GuestPort: 3000}, Mapping{}, "host port 0"},
		{"guest port 0", Mapping{HostPort: 8080, GuestPort: 0}, Mapping{}, "guest port 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.Validate()
			if tt.msg != "" {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("Validate() error = %v, want ErrInvalid", err)
				}
				var e *Error
				if !errors.As(err, &e) || e.Hint == "" {
					t.Errorf("Validate() error = %#v, want an *Error with a hint", err)
				}
				if !strings.Contains(err.Error(), tt.msg) {
					t.Errorf("Validate() error = %q, want %q in it", err, tt.msg)
				}
				if got != (Mapping{}) {
					t.Errorf("Validate() = %v with the error, want the zero value", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Validate() = %#v, want %#v", got, tt.want)
			}
			again, err := got.Validate()
			if err != nil || again != got {
				t.Errorf("Validate() of the normal form = %v, %v; want the same mapping", again, err)
			}
		})
	}
}

func TestParseHostIP(t *testing.T) {
	tests := []struct {
		in   string
		want string // empty means an error
		hint string // a part of the hint of the error
	}{
		{"", "127.0.0.1", ""},
		{"127.0.0.1", "127.0.0.1", ""},
		{"0.0.0.0", "0.0.0.0", ""},
		{"::1", "::1", ""},
		{"::", "::", ""},
		{"::ffff:10.0.0.1", "10.0.0.1", ""},
		{"2001:db8::1", "2001:db8::1", ""},
		// localhost is always 127.0.0.1, with no question to a resolver.
		{"localhost", "127.0.0.1", ""},
		{"LOCALHOST", "127.0.0.1", ""},
		{"localhost.", "", "IP address"},
		{"example.com", "", "IP address or localhost"},
		{"[::1]", "", "brackets"},
		{"127.0.0.1:8080", "", "IP address"},
		{"fe80::1%eth0", "", "no zone"},
		{"ff02::1", "", "unicast"},
		{"1.2.3", "", "IP address"},
	}
	for _, tt := range tests {
		got, err := ParseHostIP(tt.in)
		if tt.want == "" {
			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrInvalid) {
				t.Errorf("ParseHostIP(%q) error = %v, want an ErrInvalid *Error", tt.in, err)
				continue
			}
			if !strings.Contains(e.Hint, tt.hint) {
				t.Errorf("ParseHostIP(%q) hint = %q, want %q in it", tt.in, e.Hint, tt.hint)
			}
			continue
		}
		if err != nil || got.String() != tt.want {
			t.Errorf("ParseHostIP(%q) = %v, %v; want %s", tt.in, got, err, tt.want)
		}
	}
}

// TestParseHostIPCleansText checks that control characters of the input
// do not go into the error message.
func TestParseHostIPCleansText(t *testing.T) {
	_, err := ParseHostIP("bad\x1b[31m\u202eaddress" + strings.Repeat("x", 500))
	if err == nil {
		t.Fatal("ParseHostIP() of a bad address gave no error")
	}
	msg := err.Error()
	for _, r := range msg {
		if r == '\x1b' || r == '\u202e' {
			t.Fatalf("error %q has a control character", msg)
		}
	}
	if len(msg) > 200 {
		t.Errorf("error has %d bytes, want a short message", len(msg))
	}
}

// TestOverlaps checks the overlap matrix of host addresses with the same
// port.
func TestOverlaps(t *testing.T) {
	addrs := []string{"127.0.0.1", "127.0.0.2", "192.0.2.1", "0.0.0.0", "::1", "2001:db8::1", "::"}
	// want[i][j] tells whether addrs[i] overlaps addrs[j].
	want := [][]bool{
		//       127.0.0.1 127.0.0.2 192.0.2.1 0.0.0.0 ::1    2001:db8::1 ::
		/* 127.0.0.1 */ {true, false, false, true, false, false, true},
		/* 127.0.0.2 */ {false, true, false, true, false, false, true},
		/* 192.0.2.1 */ {false, false, true, true, false, false, true},
		/* 0.0.0.0 */ {true, true, true, true, false, false, true},
		/* ::1 */ {false, false, false, false, true, false, true},
		/* 2001:db8::1 */ {false, false, false, false, false, true, true},
		/* :: */ {true, true, true, true, true, true, true},
	}
	for i, a := range addrs {
		for j, b := range addrs {
			ma := Mapping{HostIP: netip.MustParseAddr(a), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}
			mb := Mapping{HostIP: netip.MustParseAddr(b), HostPort: 8080, GuestPort: 4000}
			if got := ma.Overlaps(mb); got != want[i][j] {
				t.Errorf("%s overlaps %s = %v, want %v", a, b, got, want[i][j])
			}
			mb.HostPort = 8081
			if ma.Overlaps(mb) {
				t.Errorf("%s:8080 overlaps %s:8081", a, b)
			}
		}
	}
}

// TestOverlapsForms checks that Overlaps and SameAs use the normal form of
// the mappings.
func TestOverlapsForms(t *testing.T) {
	plain := Mapping{HostIP: DefaultHostIP(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}
	others := []Mapping{
		{HostPort: 8080, GuestPort: 3000},
		{HostIP: netip.MustParseAddr("::ffff:127.0.0.1"), HostPort: 8080, GuestPort: 3000, Protocol: "TCP"},
	}
	for _, o := range others {
		if !plain.Overlaps(o) || !o.Overlaps(plain) {
			t.Errorf("%#v and %#v do not overlap", plain, o)
		}
		if !plain.SameAs(o) || !o.SameAs(plain) {
			t.Errorf("%#v is not the same as %#v", plain, o)
		}
	}
	other := plain
	other.GuestPort = 3001
	if plain.SameAs(other) {
		t.Error("SameAs ignores the guest port")
	}
	other = plain
	other.CreatedAt = time.Now()
	if !plain.SameAs(other) {
		t.Error("SameAs uses CreatedAt")
	}
}

func TestMappingString(t *testing.T) {
	tests := []struct {
		m    Mapping
		want string
	}{
		{Mapping{HostIP: DefaultHostIP(), HostPort: 8080, GuestPort: 3000, Protocol: "tcp"}, "127.0.0.1:8080 -> 3000/tcp"},
		{Mapping{HostIP: netip.IPv6Loopback(), HostPort: 8080, GuestPort: 3000}, "[::1]:8080 -> 3000/tcp"},
		{Mapping{HostIP: netip.IPv4Unspecified(), HostPort: 80, GuestPort: 8000, Protocol: "tcp"}, "0.0.0.0:80 -> 8000/tcp"},
		// A record before Validate.
		{Mapping{HostPort: 8080, GuestPort: 3000}, "127.0.0.1:8080 -> 3000/tcp"},
		{Mapping{HostIP: netip.MustParseAddr("::ffff:10.0.0.1"), HostPort: 8080, GuestPort: 3000}, "10.0.0.1:8080 -> 3000/tcp"},
	}
	for _, tt := range tests {
		if got := tt.m.String(); got != tt.want {
			t.Errorf("String() = %q, want %q", got, tt.want)
		}
	}
}

func TestMappingJSON(t *testing.T) {
	m := Mapping{HostIP: netip.MustParseAddr("::1"), HostPort: 8080, GuestPort: 3000, Protocol: "tcp",
		CreatedAt: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"host_ip":"::1","host_port":8080,"guest_port":3000,"protocol":"tcp","created_at":"2026-11-28T12:00:00Z"}`
	if string(b) != want {
		t.Errorf("JSON = %s, want %s", b, want)
	}
	var got Mapping
	if err := json.Unmarshal(b, &got); err != nil || got != m {
		t.Errorf("round trip = %#v, %v; want %#v", got, err, m)
	}
	b, err = json.Marshal(Mapping{HostIP: DefaultHostIP(), HostPort: 1, GuestPort: 2, Protocol: "tcp"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "created_at") {
		t.Errorf("JSON = %s, want no created_at for the zero time", b)
	}
	// A record with no address gets the default.
	var bare Mapping
	if err := json.Unmarshal([]byte(`{"host_port":8080,"guest_port":3000}`), &bare); err != nil {
		t.Fatal(err)
	}
	if bare, err = bare.Validate(); err != nil || bare.HostIP != DefaultHostIP() {
		t.Errorf("Validate() of a record with no address = %v, %v", bare, err)
	}
}

// FuzzParseHostIP checks that ParseHostIP never panics, that an address
// that it accepts is in the normal form, and that its errors have no
// control characters.
func FuzzParseHostIP(f *testing.F) {
	for _, s := range []string{"", "127.0.0.1", "::1", "::", "0.0.0.0", "::ffff:1.2.3.4", "fe80::1%eth0", "localhost", "[::1]", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ip, err := ParseHostIP(s)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("ParseHostIP(%q) error = %v, want ErrInvalid", s, err)
			}
			for _, r := range err.Error() {
				if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
					t.Fatalf("error %q has a control character", err)
				}
			}
			return
		}
		if !ip.IsValid() || ip.Zone() != "" || ip.Is4In6() || ip.IsMulticast() {
			t.Fatalf("ParseHostIP(%q) = %v, which is not in the normal form", s, ip)
		}
	})
}

// FuzzMappingJSON reads a mapping record as from a state file. It checks
// that Validate never panics, that its normal form does not change again,
// and that the normal form survives a JSON round trip.
func FuzzMappingJSON(f *testing.F) {
	for _, s := range []string{
		`{"host_ip":"127.0.0.1","host_port":8080,"guest_port":3000,"protocol":"tcp"}`,
		`{"host_ip":"::ffff:0.0.0.0","host_port":1,"guest_port":65535,"protocol":"TCP"}`,
		`{"host_ip":"fe80::1%eth0","host_port":8080,"guest_port":3000}`,
		`{"host_port":0,"guest_port":0,"protocol":"udp"}`,
		`{"host_ip":"::","host_port":80,"guest_port":80,"created_at":"2026-11-28T12:00:00Z"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var m Mapping
		if json.Unmarshal(b, &m) != nil {
			return
		}
		v, err := m.Validate()
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() error = %v, want ErrInvalid", err)
			}
			return
		}
		if again, err := v.Validate(); err != nil || again != v {
			t.Fatalf("Validate() of %#v = %#v, %v", v, again, err)
		}
		if v.HostIP.Is4In6() || v.HostIP.Zone() != "" || v.Protocol != ProtocolTCP || v.HostPort == 0 || v.GuestPort == 0 {
			t.Fatalf("Validate() = %#v, which is not in the normal form", v)
		}
		if !v.Overlaps(v) || !v.SameAs(m) {
			t.Fatalf("%#v does not overlap itself or the input %#v", v, m)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var back Mapping
		if err := json.Unmarshal(out, &back); err != nil {
			t.Fatal(err)
		}
		if !back.CreatedAt.Equal(v.CreatedAt) {
			t.Fatalf("created_at changed in the round trip: %v, want %v", back.CreatedAt, v.CreatedAt)
		}
		back.CreatedAt = v.CreatedAt
		if back != v {
			t.Fatalf("round trip = %#v, want %#v", back, v)
		}
	})
}
