package portfwd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	ownerA = Owner{ID: "id-a", Name: "alpha"}
	ownerB = Owner{ID: "id-b", Name: "beta"}
)

// mp returns a mapping of the host address "ip:port" to guestPort.
func mp(addr string, guestPort uint16) Mapping {
	ap := netip.MustParseAddrPort(addr)
	return Mapping{HostIP: ap.Addr(), HostPort: ap.Port(), GuestPort: guestPort}
}

func TestRegistryReserve(t *testing.T) {
	r := NewRegistry()
	got, existed, err := r.Reserve(ownerA, Mapping{HostPort: 8080, GuestPort: 3000})
	if err != nil || existed {
		t.Fatalf("Reserve() = %v, %v, %v", got, existed, err)
	}
	if got.HostIP != DefaultHostIP() || got.Protocol != ProtocolTCP || got.CreatedAt.IsZero() {
		t.Errorf("Reserve() = %#v, want the normal form with a time", got)
	}

	// The same mapping again changes nothing.
	again, existed, err := r.Reserve(ownerA, mp("127.0.0.1:8080", 3000))
	if err != nil || !existed || !again.CreatedAt.Equal(got.CreatedAt) {
		t.Errorf("Reserve() of the same mapping = %v, %v, %v; want the old record", again, existed, err)
	}

	// A time that is set stays.
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m := mp("127.0.0.1:9000", 9000)
	m.CreatedAt = at
	if got, _, err := r.Reserve(ownerA, m); err != nil || !got.CreatedAt.Equal(at) {
		t.Errorf("Reserve() with a time = %v, %v", got, err)
	}

	if _, _, err := r.Reserve(Owner{Name: "no-id"}, mp("127.0.0.1:9001", 1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("Reserve() with no owner ID: error = %v, want ErrInvalid", err)
	}
	if _, _, err := r.Reserve(ownerA, mp("127.0.0.1:0", 1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("Reserve() of port 0: error = %v, want ErrInvalid", err)
	}
}

// TestRegistryConflicts checks the conflict matrix: an old mapping, a new
// mapping, and whether the new mapping comes from the same sandbox.
func TestRegistryConflicts(t *testing.T) {
	tests := []struct {
		old, new  Mapping
		same      bool
		msg, hint string // empty msg means no error
	}{
		// Other sandbox.
		{mp("127.0.0.1:8080", 3000), mp("127.0.0.1:8080", 3000), false,
			"127.0.0.1:8080 is published by sandbox alpha", "sandpit port rm alpha 8080"},
		{mp("127.0.0.1:8080", 3000), mp("0.0.0.0:8080", 3000), false,
			"0.0.0.0:8080 overlaps 127.0.0.1:8080, which sandbox alpha publishes", "sandpit port rm alpha 8080"},
		{mp("0.0.0.0:8080", 3000), mp("127.0.0.1:8080", 3000), false,
			"overlaps 0.0.0.0:8080", "sandpit port rm alpha 0.0.0.0:8080"},
		{mp("[::]:8080", 3000), mp("127.0.0.1:8080", 3000), false,
			"overlaps [::]:8080", "sandpit port rm alpha [::]:8080"},
		{mp("192.0.2.1:8080", 3000), mp("[::]:8080", 3000), false,
			"overlaps 192.0.2.1:8080", "sandpit port rm alpha 192.0.2.1:8080"},
		{mp("[::1]:8080", 3000), mp("[::1]:8080", 3000), false,
			"[::1]:8080 is published by sandbox alpha", "sandpit port rm alpha [::1]:8080"},
		{mp("[::1]:8080", 3000), mp("127.0.0.1:8080", 3000), false, "", ""},
		{mp("0.0.0.0:8080", 3000), mp("[::1]:8080", 3000), false, "", ""},
		{mp("127.0.0.1:8080", 3000), mp("127.0.0.2:8080", 3000), false, "", ""},
		{mp("127.0.0.1:8080", 3000), mp("127.0.0.1:8081", 3000), false, "", ""},
		// Same sandbox.
		{mp("127.0.0.1:8080", 3000), mp("127.0.0.1:8080", 3000), true, "", ""},
		{mp("127.0.0.1:8080", 3000), mp("127.0.0.1:8080", 4000), true,
			"already forwards to guest port 3000 of this sandbox", "sandpit port rm alpha 8080"},
		{mp("127.0.0.1:8080", 3000), mp("0.0.0.0:8080", 3000), true,
			"0.0.0.0:8080 overlaps 127.0.0.1:8080, which this sandbox already publishes", "sandpit port rm alpha 8080"},
		{mp("[::]:8080", 3000), mp("[::1]:8080", 3000), true,
			"overlaps [::]:8080", "sandpit port rm alpha [::]:8080"},
		{mp("127.0.0.1:8080", 3000), mp("127.0.0.1:8081", 3000), true, "", ""},
	}
	for _, tt := range tests {
		name := fmt.Sprintf("%s then %s same=%v", tt.old, tt.new, tt.same)
		t.Run(name, func(t *testing.T) {
			r := NewRegistry()
			if _, _, err := r.Reserve(ownerA, tt.old); err != nil {
				t.Fatal(err)
			}
			owner := ownerB
			if tt.same {
				owner = ownerA
			}
			_, _, err := r.Reserve(owner, tt.new)
			if tt.msg == "" {
				if err != nil {
					t.Fatalf("Reserve() error = %v, want none", err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrConflict) {
				t.Fatalf("Reserve() error = %v, want an ErrConflict *Error", err)
			}
			if !strings.Contains(e.Message, tt.msg) {
				t.Errorf("message = %q, want %q in it", e.Message, tt.msg)
			}
			if !strings.Contains(e.Hint, tt.hint) {
				t.Errorf("hint = %q, want %q in it", e.Hint, tt.hint)
			}
		})
	}
}

func TestRegistryLimit(t *testing.T) {
	r := NewRegistry()
	for i := range MaxMappings {
		if _, _, err := r.Reserve(ownerA, Mapping{HostPort: uint16(10000 + i), GuestPort: 3000}); err != nil {
			t.Fatalf("mapping %d: %v", i, err)
		}
	}
	_, _, err := r.Reserve(ownerA, Mapping{HostPort: 20000, GuestPort: 3000})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "32 published ports") {
		t.Fatalf("mapping %d: error = %v, want a limit conflict", MaxMappings+1, err)
	}
	// The same mapping again is not a new mapping.
	if _, existed, err := r.Reserve(ownerA, Mapping{HostPort: 10000, GuestPort: 3000}); err != nil || !existed {
		t.Errorf("the same mapping at the limit = %v, %v", existed, err)
	}
	// Another sandbox has its own limit.
	if _, _, err := r.Reserve(ownerB, Mapping{HostPort: 20000, GuestPort: 3000}); err != nil {
		t.Errorf("other sandbox: %v", err)
	}
	// After a release, the sandbox can publish one more port.
	if !r.Release(ownerA.ID, DefaultHostIP(), 10000) {
		t.Fatal("Release() = false")
	}
	if _, _, err := r.Reserve(ownerA, Mapping{HostPort: 20001, GuestPort: 3000}); err != nil {
		t.Errorf("after release: %v", err)
	}
}

func TestRegistryRelease(t *testing.T) {
	r := NewRegistry()
	for _, m := range []Mapping{mp("127.0.0.1:8080", 1), mp("0.0.0.0:9090", 2), mp("[::1]:7070", 3)} {
		if _, _, err := r.Reserve(ownerA, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.Reserve(ownerB, mp("127.0.0.1:6060", 4)); err != nil {
		t.Fatal(err)
	}
	if r.Release(ownerB.ID, DefaultHostIP(), 8080) {
		t.Error("Release() of a mapping of another sandbox = true")
	}
	if r.Release(ownerA.ID, netip.MustParseAddr("127.0.0.2"), 8080) {
		t.Error("Release() of another address = true")
	}
	if !r.Release(ownerA.ID, netip.MustParseAddr("::ffff:127.0.0.1"), 8080) {
		t.Error("Release() of an IPv4-mapped address = false")
	}
	if r.Release(ownerA.ID, DefaultHostIP(), 8080) {
		t.Error("second Release() = true")
	}
	if _, _, err := r.Reserve(ownerB, mp("127.0.0.1:8080", 5)); err != nil {
		t.Errorf("Reserve() after Release(): %v", err)
	}

	got := r.ReleaseAll(ownerA.ID)
	var names []string
	for _, m := range got {
		names = append(names, m.HostAddr().String())
	}
	if want := "0.0.0.0:9090 [::1]:7070"; strings.Join(names, " ") != want {
		t.Errorf("ReleaseAll() = %v, want %s", names, want)
	}
	if _, ok := r.Lookup(netip.IPv6Loopback(), 7070); ok {
		t.Error("Lookup() after ReleaseAll() found a mapping")
	}
	if name, ok := r.Lookup(DefaultHostIP(), 6060); !ok || name != "beta" {
		t.Errorf("Lookup() of the other sandbox = %q, %v", name, ok)
	}
	if got := r.ReleaseAll(ownerA.ID); len(got) != 0 {
		t.Errorf("second ReleaseAll() = %v", got)
	}
	// A zero host address means DefaultHostIP, as in Validate.
	if !r.Release(ownerB.ID, netip.Addr{}, 6060) {
		t.Error("Release() with the zero address = false")
	}
}

func TestRegistryLookup(t *testing.T) {
	r := &Registry{local: func(ip netip.Addr) bool {
		return ip == netip.MustParseAddr("192.0.2.10") || ip == netip.MustParseAddr("192.0.2.20") ||
			ip == netip.MustParseAddr("2001:db8::20")
	}}
	for _, x := range []struct {
		o Owner
		m Mapping
	}{
		{ownerA, mp("127.0.0.1:8080", 1)},
		{ownerB, mp("0.0.0.0:9090", 1)},
		{Owner{ID: "id-c"}, mp("[::]:7070", 1)},
		{ownerA, mp("192.0.2.10:6060", 1)},
		{ownerB, mp("[::1]:5050", 1)},
	} {
		if _, _, err := r.Reserve(x.o, x.m); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		addr string
		want string // empty means no listener
	}{
		{"127.0.0.1:8080", "alpha"},
		{"[::ffff:127.0.0.1]:8080", "alpha"},
		{"0.0.0.0:8080", "alpha"}, // a connection to 0.0.0.0 goes to 127.0.0.1
		{"127.0.0.2:8080", ""},
		{"[::1]:8080", ""},
		{"127.0.0.1:8081", ""},

		{"127.0.0.5:9090", "beta"},
		{"192.0.2.20:9090", "beta"},
		{"198.51.100.7:9090", ""}, // not a local address
		{"[::1]:9090", ""},        // 0.0.0.0 takes IPv4 only

		{"[::1]:7070", "id-c"}, // the name falls back to the ID
		{"[::]:7070", "id-c"},
		{"127.0.0.1:7070", "id-c"}, // dual stack
		{"192.0.2.10:7070", "id-c"},
		{"[2001:db8::20]:7070", "id-c"},
		{"[2001:db8::99]:7070", ""},
		{"198.51.100.7:7070", ""},

		{"192.0.2.10:6060", "alpha"},
		{"127.0.0.1:6060", ""},
		{"0.0.0.0:6060", ""},

		{"[::1]:5050", "beta"},
		{"[::]:5050", "beta"},
		{"[::1%lo]:5050", "beta"},
		{"127.0.0.1:5050", ""},
	}
	for _, tt := range tests {
		ap := netip.MustParseAddrPort(tt.addr)
		name, ok := r.Lookup(ap.Addr(), ap.Port())
		if ok != (tt.want != "") || name != tt.want {
			t.Errorf("Lookup(%s) = %q, %v; want %q", tt.addr, name, ok, tt.want)
		}
	}
	if _, ok := r.Lookup(netip.Addr{}, 8080); ok {
		t.Error("Lookup() of the zero address = true")
	}
	if o, ok := r.LookupOwner(DefaultHostIP(), 8080); !ok || o != ownerA {
		t.Errorf("LookupOwner() = %v, %v", o, ok)
	}
}

// TestRegistryLookupDefaultLocal checks the default list of local
// addresses: the loopback addresses are local, and a documentation address
// is not.
func TestRegistryLookupDefaultLocal(t *testing.T) {
	var r Registry // the zero value works
	if _, _, err := r.Reserve(ownerA, mp("0.0.0.0:9090", 1)); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Lookup(DefaultHostIP(), 9090); !ok {
		t.Error("Lookup(127.0.0.1) = false")
	}
	if _, ok := r.Lookup(netip.MustParseAddr("198.51.100.7"), 9090); ok {
		t.Error("Lookup(198.51.100.7) = true")
	}
}

// TestRegistryConcurrent reserves the same host address from many
// sandboxes at the same time. Exactly one sandbox gets it.
func TestRegistryConcurrent(t *testing.T) {
	r := NewRegistry()
	const n = 32
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins []string
	)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := Owner{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("sb-%d", i)}
			ip := "127.0.0.1:8080"
			if i%2 == 1 {
				ip = "0.0.0.0:8080"
			}
			_, _, err := r.Reserve(o, mp(ip, 3000))
			switch {
			case err == nil:
				mu.Lock()
				wins = append(wins, o.Name)
				mu.Unlock()
			case !errors.Is(err, ErrConflict):
				t.Errorf("Reserve(): %v", err)
			}
			r.Lookup(DefaultHostIP(), 8080)
		}()
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatalf("%d sandboxes got the address: %v", len(wins), wins)
	}
	if name, ok := r.Lookup(DefaultHostIP(), 8080); !ok || name != wins[0] {
		t.Errorf("Lookup() = %q, %v; want %s", name, ok, wins[0])
	}
}

// TestRegistryTransient checks ReserveTransient: a transient mapping holds
// its host address against all other mappings, Lookup finds it, and only
// its release func removes it.
func TestRegistryTransient(t *testing.T) {
	r := NewRegistry()
	rel, err := r.ReserveTransient(ownerA, mp("127.0.0.1:1455", 1455))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := r.Lookup(DefaultHostIP(), 1455); !ok || name != "alpha" {
		t.Errorf("Lookup() of a transient mapping = %q, %v", name, ok)
	}

	// No mapping joins a transient mapping: not the same mapping of the
	// same sandbox, not an overlap, not another sandbox.
	for _, tt := range []struct {
		owner Owner
		m     Mapping
	}{
		{ownerA, mp("127.0.0.1:1455", 1455)},
		{ownerA, mp("0.0.0.0:1455", 1455)},
		{ownerB, mp("127.0.0.1:1455", 1455)},
		{ownerB, mp("[::]:1455", 80)},
	} {
		_, _, err := r.Reserve(tt.owner, tt.m)
		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrConflict) || !strings.Contains(e.Message, "in use by a login of sandbox alpha") ||
			!strings.Contains(e.Hint, "10 minutes") {
			t.Errorf("Reserve(%s, %s) error = %v, want a login conflict", tt.owner.Name, tt.m, err)
		}
		if _, err := r.ReserveTransient(tt.owner, tt.m); !errors.Is(err, ErrConflict) {
			t.Errorf("ReserveTransient(%s, %s) error = %v, want a conflict", tt.owner.Name, tt.m, err)
		}
	}
	// Another address does not overlap.
	relV6, err := r.ReserveTransient(ownerA, mp("[::1]:1455", 1455))
	if err != nil {
		t.Fatalf("ReserveTransient() of [::1]: %v", err)
	}

	// Release and ReleaseAll keep a transient mapping; ReleaseAll of
	// another sandbox too.
	if r.Release(ownerA.ID, DefaultHostIP(), 1455) {
		t.Error("Release() removed a transient mapping")
	}
	if got := r.ReleaseAll(ownerB.ID); len(got) != 0 {
		t.Errorf("ReleaseAll() of another sandbox = %v", got)
	}
	if _, ok := r.Lookup(DefaultHostIP(), 1455); !ok {
		t.Fatal("the transient mapping is gone")
	}

	// The release func removes it, and a second call does nothing.
	rel()
	rel()
	if _, ok := r.Lookup(DefaultHostIP(), 1455); ok {
		t.Error("Lookup() after the release found the mapping")
	}
	if _, ok := r.Lookup(netip.IPv6Loopback(), 1455); !ok {
		t.Error("the release removed the other transient mapping")
	}
	// A published port can now take the address. The old release func
	// does not remove the new mapping.
	if _, _, err := r.Reserve(ownerB, mp("127.0.0.1:1455", 3000)); err != nil {
		t.Fatalf("Reserve() after the release: %v", err)
	}
	rel()
	if name, ok := r.Lookup(DefaultHostIP(), 1455); !ok || name != "beta" {
		t.Errorf("an old release func removed the new mapping: %q, %v", name, ok)
	}
	// A transient mapping cannot take a published address.
	_, err = r.ReserveTransient(ownerA, mp("127.0.0.1:1455", 1455))
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrConflict) || !strings.Contains(e.Message, "published port of sandbox beta") ||
		!strings.Contains(e.Hint, "sandpit port rm beta") {
		t.Errorf("ReserveTransient() of a published address: %v", err)
	}

	// ReleaseAll removes the transient mappings but does not return them.
	if got := r.ReleaseAll(ownerA.ID); len(got) != 0 {
		t.Errorf("ReleaseAll() returned transient mappings: %v", got)
	}
	if _, ok := r.Lookup(netip.IPv6Loopback(), 1455); ok {
		t.Error("ReleaseAll() kept a transient mapping")
	}
	relV6()

	// Bad input.
	if _, err := r.ReserveTransient(Owner{Name: "no-id"}, mp("127.0.0.1:2000", 2000)); !errors.Is(err, ErrInvalid) {
		t.Errorf("ReserveTransient() with no owner ID: %v", err)
	}
	if _, err := r.ReserveTransient(ownerA, mp("127.0.0.1:0", 1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("ReserveTransient() of port 0: %v", err)
	}
}

// TestRegistryTransientLimit checks MaxTransient, and that transient
// mappings do not count in MaxMappings.
func TestRegistryTransientLimit(t *testing.T) {
	r := NewRegistry()
	var rels []func()
	for i := range MaxTransient {
		rel, err := r.ReserveTransient(ownerA, Mapping{HostPort: uint16(40000 + i), GuestPort: 1})
		if err != nil {
			t.Fatalf("transient %d: %v", i, err)
		}
		rels = append(rels, rel)
	}
	if _, err := r.ReserveTransient(ownerA, Mapping{HostPort: 41000, GuestPort: 1}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "transient ports, the maximum") {
		t.Fatalf("transient over the limit: %v", err)
	}
	if _, err := r.ReserveTransient(ownerB, Mapping{HostPort: 41000, GuestPort: 1}); err != nil {
		t.Errorf("another sandbox has its own limit: %v", err)
	}
	for i := range MaxMappings {
		if _, _, err := r.Reserve(ownerA, Mapping{HostPort: uint16(10000 + i), GuestPort: 3000}); err != nil {
			t.Fatalf("published %d with transient mappings: %v", i, err)
		}
	}
	rels[0]()
	if _, err := r.ReserveTransient(ownerA, Mapping{HostPort: 41001, GuestPort: 1}); err != nil {
		t.Errorf("after a release: %v", err)
	}
}

// TestRegistryTransientConcurrent reserves and releases transient
// mappings from many goroutines; at most one holds an address at a time.
func TestRegistryTransientConcurrent(t *testing.T) {
	r := NewRegistry()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		held int
		peak int
	)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			owner := Owner{ID: fmt.Sprintf("id-%d", i), Name: fmt.Sprintf("sb-%d", i)}
			for range 50 {
				rel, err := r.ReserveTransient(owner, mp("127.0.0.1:1455", 1455))
				if err != nil {
					continue
				}
				mu.Lock()
				held++
				peak = max(peak, held)
				mu.Unlock()
				mu.Lock()
				held--
				mu.Unlock()
				rel()
			}
		}()
	}
	wg.Wait()
	if peak != 1 {
		t.Errorf("%d holders of one address at a time", peak)
	}
	if _, ok := r.Lookup(DefaultHostIP(), 1455); ok {
		t.Error("a mapping stayed after all releases")
	}
}

// TestRegistryReserved checks that no sandbox gets a host address of the
// daemon (SetReserved), also while the daemon does not listen there.
func TestRegistryReserved(t *testing.T) {
	// The free port is the port of the daemon in this test.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	r := NewRegistry()
	r.SetReserved(func(ip netip.Addr, p uint16) bool {
		return p == port && (ip.IsLoopback() || ip.IsUnspecified())
	})
	for _, host := range []string{"127.0.0.1", "::1", "0.0.0.0", "::"} {
		m := Mapping{HostIP: netip.MustParseAddr(host), HostPort: port, GuestPort: 80}
		_, _, err := r.Reserve(ownerA, m)
		var pe *Error
		if !errors.Is(err, ErrConflict) || !errors.As(err, &pe) || !strings.Contains(pe.Hint, "remote.http.listen") {
			t.Errorf("Reserve(%s) error = %v, want a conflict that names the setting", m, err)
		}
		if _, err := r.ReserveTransient(ownerA, m); !errors.Is(err, ErrConflict) {
			t.Errorf("ReserveTransient(%s) error = %v, want a conflict", m, err)
		}
	}
	if name, ok := r.Lookup(netip.MustParseAddr("127.0.0.1"), port); ok {
		t.Errorf("the registry has the address of the daemon for %q", name)
	}
	// ReserveFree selects another port.
	got, err := r.ReserveFree(context.Background(), ownerA, Mapping{HostIP: DefaultHostIP(), GuestPort: port}, nil)
	if err != nil || got.HostPort == port || got.HostPort == 0 {
		t.Errorf("ReserveFree() = %v, %v; want another port", got, err)
	}
	// The other ports are free.
	if _, _, err := r.Reserve(ownerA, mp("127.0.0.1:"+strconv.Itoa(int(port%60000)+1025), 80)); err != nil {
		t.Errorf("Reserve() of another port: %v", err)
	}
}
