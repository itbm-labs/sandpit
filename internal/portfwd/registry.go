package portfwd

import (
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// Owner is the sandbox of a mapping in a Registry.
type Owner struct {
	// ID is the sandbox ID. It must not be empty.
	ID string
	// Name is the sandbox name. Messages and hints use it.
	Name string
}

// name returns the name of o for a message.
func (o Owner) name() string {
	if o.Name != "" {
		return o.Name
	}
	return o.ID
}

// record is one mapping in a Registry.
type record struct {
	owner Owner
	m     Mapping
}

// Registry records the mappings of all sandboxes of a daemon: of the
// running sandboxes and of the stopped ones. A host address and port
// belongs to one sandbox only. The daemon has one Registry.
//
// The zero value is an empty registry. A Registry is safe for concurrent
// use.
type Registry struct {
	mu     sync.Mutex
	byPort map[uint16][]record

	// local reports whether an address is an address of this host. Nil
	// means isLocalAddr. Tests replace it.
	local func(netip.Addr) bool
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// Reserve records m for the sandbox owner. It validates m first (see
// Mapping.Validate), and sets CreatedAt to the current time when it is
// zero. It returns the record in the registry.
//
// When the owner already has the same mapping (see Mapping.SameAs),
// Reserve changes nothing. It returns the old record and true.
//
// Reserve returns an error that wraps ErrConflict when m overlaps a
// mapping of another sandbox, when m overlaps another mapping of the same
// sandbox, and when the sandbox already has MaxMappings mappings. The hint
// of the error gives the "sandpit port rm" command for the old mapping.
func (r *Registry) Reserve(owner Owner, m Mapping) (Mapping, bool, error) {
	if owner.ID == "" {
		return Mapping{}, false, errInvalid("", "a port mapping needs a sandbox ID")
	}
	m, err := m.Validate()
	if err != nil {
		return Mapping{}, false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.byPort[m.HostPort] {
		if !rec.m.Overlaps(m) {
			continue
		}
		old := rec.m.HostAddr()
		rm := "sandpit port rm " + rec.owner.name() + " " + hostSpec(old)
		switch {
		case rec.owner.ID != owner.ID && old == m.HostAddr():
			return Mapping{}, false, errConflict("Remove it first: "+rm,
				"the host address %s is published by sandbox %s", old, rec.owner.name())
		case rec.owner.ID != owner.ID:
			return Mapping{}, false, errConflict("Remove it first: "+rm,
				"the host address %s overlaps %s, which sandbox %s publishes", m.HostAddr(), old, rec.owner.name())
		case rec.m.SameAs(m):
			return rec.m, true, nil
		case old == m.HostAddr():
			return Mapping{}, false, errConflict("Remove the old port first: "+rm,
				"the host address %s already forwards to guest port %d of this sandbox", old, rec.m.GuestPort)
		default:
			return Mapping{}, false, errConflict("Remove the old port first: "+rm,
				"the host address %s overlaps %s, which this sandbox already publishes", m.HostAddr(), old)
		}
	}
	n := 0
	for _, recs := range r.byPort {
		for _, rec := range recs {
			if rec.owner.ID == owner.ID {
				n++
			}
		}
	}
	if n >= MaxMappings {
		return Mapping{}, false, errConflict("Remove a port first: sandpit port rm "+owner.name()+" PORT",
			"sandbox %s already has %d published ports, the maximum", owner.name(), MaxMappings)
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	if r.byPort == nil {
		r.byPort = make(map[uint16][]record)
	}
	r.byPort[m.HostPort] = append(r.byPort[m.HostPort], record{owner: owner, m: m})
	return m, false, nil
}

// Release removes the mapping of the sandbox with ID ownerID on the host
// address hostIP and port hostPort. A zero hostIP means DefaultHostIP. It
// reports whether the registry had that mapping. A mapping of another
// sandbox stays.
func (r *Registry) Release(ownerID string, hostIP netip.Addr, hostPort uint16) bool {
	addr := Mapping{HostIP: hostIP, HostPort: hostPort}.HostAddr()
	r.mu.Lock()
	defer r.mu.Unlock()
	recs := r.byPort[hostPort]
	i := slices.IndexFunc(recs, func(rec record) bool {
		return rec.owner.ID == ownerID && rec.m.HostAddr() == addr
	})
	if i < 0 {
		return false
	}
	r.setPort(hostPort, slices.Delete(recs, i, i+1))
	return true
}

// ReleaseAll removes all mappings of the sandbox with ID ownerID, and
// returns them.
func (r *Registry) ReleaseAll(ownerID string) []Mapping {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Mapping
	for port, recs := range r.byPort {
		recs = slices.DeleteFunc(recs, func(rec record) bool {
			if rec.owner.ID == ownerID {
				out = append(out, rec.m)
				return true
			}
			return false
		})
		r.setPort(port, recs)
	}
	sortMappings(out)
	return out
}

// setPort stores the records of a port. It removes the port when there
// are no records. The caller holds r.mu.
func (r *Registry) setPort(port uint16, recs []record) {
	if len(recs) == 0 {
		delete(r.byPort, port)
		return
	}
	r.byPort[port] = recs
}

// Lookup reports whether a published listener accepts TCP connections to
// ip and port, and returns the name of its sandbox. The gateway calls it
// before it connects to ip and port for a guest.
//
// A listener accepts the connections to its own address. A listener on
// 0.0.0.0 or :: also accepts the connections to each local address of its
// family (:: also of IPv4). The local addresses are the loopback
// addresses and the addresses of the network interfaces of the host. A
// connection to 0.0.0.0 or :: goes to the loopback address of the family.
func (r *Registry) Lookup(ip netip.Addr, port uint16) (string, bool) {
	o, ok := r.LookupOwner(ip, port)
	return o.name(), ok
}

// LookupOwner is the same as Lookup, but it returns the Owner.
func (r *Registry) LookupOwner(ip netip.Addr, port uint16) (Owner, bool) {
	if !ip.IsValid() {
		return Owner{}, false
	}
	ip = ip.WithZone("").Unmap()
	if ip.IsUnspecified() {
		if ip.Is4() {
			ip = DefaultHostIP()
		} else {
			ip = netip.IPv6Loopback()
		}
	}
	r.mu.Lock()
	recs := slices.Clone(r.byPort[port])
	local := r.local
	r.mu.Unlock()
	if local == nil {
		local = isLocalAddr
	}
	isLocal := -1 // not known yet
	for _, rec := range recs {
		lip := rec.m.HostIP
		switch {
		case lip == ip:
			return rec.owner, true
		case !lip.IsUnspecified() || lip.Is4() && !ip.Is4():
			continue
		}
		if isLocal < 0 {
			isLocal = 0
			if ip.IsLoopback() || local(ip) {
				isLocal = 1
			}
		}
		if isLocal == 1 {
			return rec.owner, true
		}
	}
	return Owner{}, false
}

// isLocalAddr reports whether ip is an address of a network interface of
// the host. When the list of addresses is not available, it returns true,
// so that the gateway refuses the connection.
func isLocalAddr(ip netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if x, ok := netip.AddrFromSlice(n.IP); ok && x.Unmap() == ip {
			return true
		}
	}
	return false
}

// sortMappings sorts mappings by host address and port.
func sortMappings(ms []Mapping) {
	slices.SortFunc(ms, func(a, b Mapping) int { return a.HostAddr().Compare(b.HostAddr()) })
}
