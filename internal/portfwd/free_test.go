package portfwd

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

// listenFree opens a listener on 127.0.0.1 with a port of the system that
// is not below 1024.
func listenFree(t *testing.T) (net.Listener, uint16) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, uint16(ln.Addr().(*net.TCPAddr).Port)
}

func TestReserveFree(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry()
	a, b := Owner{ID: "a", Name: "box-a"}, Owner{ID: "b", Name: "box-b"}

	// The number of the guest port, when it is free.
	ln, port := listenFree(t)
	ln.Close()
	m, err := r.ReserveFree(ctx, a, Mapping{GuestPort: port}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.HostPort != port || m.GuestPort != port || m.HostIP != DefaultHostIP() || m.CreatedAt.IsZero() {
		t.Errorf("the mapping is %+v, want the host port %d", m, port)
	}
	if o, ok := r.LookupOwner(m.HostIP, m.HostPort); !ok || o != a {
		t.Errorf("the registry has the owner %v, %v", o, ok)
	}

	// Another sandbox, which does not run, has the port.
	m, err = r.ReserveFree(ctx, b, Mapping{GuestPort: port}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.HostPort == port || m.HostPort == 0 || m.GuestPort != port {
		t.Errorf("the mapping of the second sandbox is %+v", m)
	}

	// Another program has the port.
	_, busy := listenFree(t)
	m, err = r.ReserveFree(ctx, a, Mapping{GuestPort: busy}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.HostPort == busy || m.HostPort == 0 {
		t.Errorf("the mapping for a port in use is %+v", m)
	}
	if err := CheckFree(ctx, m, nil); err != nil {
		t.Errorf("the selected port is not free: %v", err)
	}

	// A guest port below 1024 never gives a host port below 1024.
	if m, err = r.ReserveFree(ctx, a, Mapping{GuestPort: 80}, nil); err != nil || m.HostPort < 1024 {
		t.Errorf("the mapping for guest port 80 is %+v, %v", m, err)
	}
}

// A program that listens on all addresses has the port on each address. On
// macOS and Windows, only wildcardInUse sees that.
func TestReserveFreeWildcard(t *testing.T) {
	ctx := context.Background()
	for _, network := range []string{"tcp4", "tcp"} {
		ln, err := net.Listen(network, ":0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		busy := uint16(ln.Addr().(*net.TCPAddr).Port)
		m, err := NewRegistry().ReserveFree(ctx, Owner{ID: "a", Name: "box"}, Mapping{GuestPort: busy}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if m.HostPort == busy {
			t.Errorf("%s: the sandbox gets the port %d of another program", network, busy)
		}
		if err := CheckFree(ctx, Mapping{HostPort: busy, GuestPort: 3000}, nil); !InUse(err) {
			t.Errorf("%s: CheckFree: %v", network, err)
		}
	}
	// The same with a system that permits the bind, as macOS does.
	ln, free := listenFree(t)
	ln.Close()
	probeWildcard = func(ip4 bool, port uint16) bool { return ip4 && port == free }
	defer func() { probeWildcard = wildcardInUse }()
	m, err := NewRegistry().ReserveFree(ctx, Owner{ID: "a", Name: "box"}, Mapping{GuestPort: free}, nil)
	if err != nil || m.HostPort == free {
		t.Errorf("the mapping is %+v, %v", m, err)
	}
	if err := CheckFree(ctx, Mapping{HostPort: free, GuestPort: 3000}, nil); !errors.Is(err, ErrConflict) || !InUse(err) {
		t.Errorf("CheckFree: %v", err)
	}
}

func TestReserveFreeErrors(t *testing.T) {
	ctx := context.Background()
	r := NewRegistry()
	o := Owner{ID: "a", Name: "box"}
	if _, err := r.ReserveFree(ctx, o, Mapping{HostPort: 8080, GuestPort: 3000}, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("a mapping with a host port: %v", err)
	}
	if _, err := r.ReserveFree(ctx, o, Mapping{}, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("a mapping with no guest port: %v", err)
	}
	if _, err := r.ReserveFree(ctx, Owner{}, Mapping{GuestPort: 3000}, nil); err == nil {
		t.Error("a mapping with no owner gave no error")
	}
	// TEST-NET-1 is not an address of this host.
	if _, err := r.ReserveFree(ctx, o, Mapping{HostIP: netip.MustParseAddr("192.0.2.1"), GuestPort: 3000}, nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("an address of another host: %v", err)
	}
	for i := range MaxMappings {
		if _, err := r.ReserveFree(ctx, o, Mapping{GuestPort: uint16(i + 1)}, nil); err != nil {
			t.Fatalf("port %d: %v", i, err)
		}
	}
	_, err := r.ReserveFree(ctx, o, Mapping{GuestPort: 3000}, nil)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "already has 32 published ports") {
		t.Errorf("a mapping over the limit: %v", err)
	}
}

// TestReserveFreeParallel checks that sandboxes that ask for the same
// guest port at the same time get different host ports.
func TestReserveFreeParallel(t *testing.T) {
	r := NewRegistry()
	ln, port := listenFree(t)
	ln.Close()
	const n = 16
	got := make([]uint16, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			m, err := r.ReserveFree(context.Background(), Owner{ID: string(rune('a' + i))}, Mapping{GuestPort: port}, nil)
			if err != nil {
				t.Errorf("sandbox %d: %v", i, err)
				return
			}
			got[i] = m.HostPort
		})
	}
	wg.Wait()
	seen := map[uint16]bool{}
	for i, p := range got {
		if p == 0 || seen[p] {
			t.Errorf("sandbox %d has the host port %d, which is 0 or not its own", i, p)
		}
		seen[p] = true
	}
}

func TestCheckFree(t *testing.T) {
	_, busy := listenFree(t)
	err := CheckFree(context.Background(), Mapping{HostPort: busy, GuestPort: 3000}, nil)
	if !errors.Is(err, ErrConflict) || !InUse(err) {
		t.Errorf("CheckFree of a port in use: %v", err)
	}
	if err := CheckFree(context.Background(), Mapping{GuestPort: 3000}, nil); !errors.Is(err, ErrInvalid) || InUse(err) {
		t.Errorf("CheckFree with no host port: %v", err)
	}
}
