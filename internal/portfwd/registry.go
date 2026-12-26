package portfwd

import (
	"errors"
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
	// transient is not nil for a mapping of ReserveTransient. It is a
	// unique token, so that its release func removes only this record.
	transient *transientToken
}

// transientToken names one transient record of a Registry.
type transientToken struct{ _ byte }

// errFull is the cause of the error of Reserve for a sandbox that already
// has MaxMappings mappings.
var errFull = errors.New("the sandbox has the maximum number of ports")

// MaxTransient is the largest number of transient mappings
// (ReserveTransient) of one sandbox. They do not count in MaxMappings.
const MaxTransient = 4

// Registry records the mappings of all sandboxes of a daemon: of the
// running sandboxes and of the stopped ones. A host address and port
// belongs to one sandbox only. The daemon has one Registry.
//
// The zero value is an empty registry. A Registry is safe for concurrent
// use.
type Registry struct {
	mu     sync.Mutex
	byPort map[uint16][]record

	// reserved is the function of SetReserved, or nil.
	reserved func(ip netip.Addr, port uint16) bool

	// local reports whether an address is an address of this host. Nil
	// means isLocalAddr. Tests replace it.
	local func(netip.Addr) bool
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// SetReserved sets the function that tells if a host address belongs to a
// listener of the daemon, for example to the HTTP listener of the API.
// Reserve, ReserveFree and ReserveTransient then refuse the address, also
// while the listener does not listen. Else a program in a sandbox could take
// the address before the daemon does, and get the requests with the API
// tokens of the clients. Nil reserves no address.
func (r *Registry) SetReserved(reserved func(ip netip.Addr, port uint16) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reserved = reserved
}

// checkReservedLocked returns an error for a mapping with an address of
// SetReserved.
func (r *Registry) checkReservedLocked(m Mapping) error {
	if r.reserved == nil || !r.reserved(m.HostIP, m.HostPort) {
		return nil
	}
	return errConflict("Use another host port. The settings remote.http.listen and remote.tls.listen give the addresses of the daemon.",
		"the Sandpit daemon uses the host address %s", m.HostAddr())
}

// Reserve records m for the sandbox owner. It validates m first (see
// Mapping.Validate), and sets CreatedAt to the current time when it is
// zero. It returns the record in the registry.
//
// When the owner already has the same mapping (see Mapping.SameAs),
// Reserve changes nothing. It returns the old record and true.
//
// Reserve returns an error that wraps ErrConflict when m overlaps a
// mapping of another sandbox, when m overlaps another mapping of the same
// sandbox, when m has an address of the daemon (SetReserved), and when the
// sandbox already has MaxMappings mappings. The hint of the error gives the
// "sandpit port rm" command for the old mapping.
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
	if err := r.checkReservedLocked(m); err != nil {
		return Mapping{}, false, err
	}
	for _, rec := range r.byPort[m.HostPort] {
		if !rec.m.Overlaps(m) {
			continue
		}
		old := rec.m.HostAddr()
		if rec.transient != nil {
			return Mapping{}, false, transientConflict(rec, m)
		}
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
	if r.countLocked(owner.ID, false) >= MaxMappings {
		return Mapping{}, false, newError(ErrConflict, errFull, "Remove a port first: sandpit port rm "+owner.name()+" PORT",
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

// ReserveTransient records m for the sandbox owner as a transient
// mapping: a mapping that the daemon does not save, for example the
// redirect port of an OAuth login in the sandbox. It validates m first
// (see Mapping.Validate).
//
// A transient mapping holds its host address as a published mapping
// does: Lookup finds it, so that the gateway refuses guest connections to
// it, and Reserve of an overlapping mapping fails. A transient mapping
// never joins another mapping. So ReserveTransient returns an error that
// wraps ErrConflict when m overlaps any mapping, also the same mapping of
// the same sandbox, and when the sandbox already has MaxTransient
// transient mappings. Transient mappings do not count in MaxMappings.
//
// The caller calls release to remove the mapping. More calls of release
// do nothing. Release does not remove a transient mapping, and ReleaseAll
// removes it but does not return it.
func (r *Registry) ReserveTransient(owner Owner, m Mapping) (release func(), err error) {
	if owner.ID == "" {
		return nil, errInvalid("", "a port mapping needs a sandbox ID")
	}
	m, err = m.Validate()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReservedLocked(m); err != nil {
		return nil, err
	}
	for _, rec := range r.byPort[m.HostPort] {
		if !rec.m.Overlaps(m) {
			continue
		}
		if rec.transient != nil {
			return nil, transientConflict(rec, m)
		}
		old := rec.m.HostAddr()
		return nil, errConflict("Remove the published port first ("+
			"sandpit port rm "+rec.owner.name()+" "+hostSpec(old)+"), or give the login another port.",
			"the host address %s is in use by a published port of sandbox %s", m.HostAddr(), rec.owner.name())
	}
	if r.countLocked(owner.ID, true) >= MaxTransient {
		return nil, errConflict("Wait until a login of the sandbox ends, and try again.",
			"sandbox %s already has %d transient ports, the maximum", owner.name(), MaxTransient)
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	if r.byPort == nil {
		r.byPort = make(map[uint16][]record)
	}
	tok := &transientToken{}
	r.byPort[m.HostPort] = append(r.byPort[m.HostPort], record{owner: owner, m: m, transient: tok})
	var once sync.Once
	port := m.HostPort
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.setPort(port, slices.DeleteFunc(r.byPort[port], func(rec record) bool { return rec.transient == tok }))
		})
	}, nil
}

// transientConflict returns the error for a mapping m that overlaps the
// transient record rec.
func transientConflict(rec record, m Mapping) error {
	return errConflict("Wait until the login of sandbox "+rec.owner.name()+" ends (at most 10 minutes), and try again.",
		"the host address %s is in use by a login of sandbox %s", m.HostAddr(), rec.owner.name())
}

// countLocked returns the number of mappings of the sandbox with ID
// ownerID: of the transient mappings when transient is true, else of the
// other mappings. The caller holds r.mu.
func (r *Registry) countLocked(ownerID string, transient bool) int {
	n := 0
	for _, recs := range r.byPort {
		for _, rec := range recs {
			if rec.owner.ID == ownerID && (rec.transient != nil) == transient {
				n++
			}
		}
	}
	return n
}

// Release removes the mapping of the sandbox with ID ownerID on the host
// address hostIP and port hostPort. A zero hostIP means DefaultHostIP. It
// reports whether the registry had that mapping. A mapping of another
// sandbox and a transient mapping stay.
func (r *Registry) Release(ownerID string, hostIP netip.Addr, hostPort uint16) bool {
	addr := Mapping{HostIP: hostIP, HostPort: hostPort}.HostAddr()
	r.mu.Lock()
	defer r.mu.Unlock()
	recs := r.byPort[hostPort]
	i := slices.IndexFunc(recs, func(rec record) bool {
		return rec.owner.ID == ownerID && rec.transient == nil && rec.m.HostAddr() == addr
	})
	if i < 0 {
		return false
	}
	r.setPort(hostPort, slices.Delete(recs, i, i+1))
	return true
}

// ReleaseAll removes all mappings of the sandbox with ID ownerID, also
// the transient ones, and returns the mappings that are not transient.
func (r *Registry) ReleaseAll(ownerID string) []Mapping {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Mapping
	for port, recs := range r.byPort {
		recs = slices.DeleteFunc(recs, func(rec record) bool {
			if rec.owner.ID == ownerID {
				if rec.transient == nil {
					out = append(out, rec.m)
				}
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
// ip and port, and returns the name of its sandbox. A transient mapping
// (ReserveTransient) counts as a published listener. The gateway calls it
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
