package clienttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Published ports.
//
// The fake keeps the published ports of a sandbox in Sandbox.Ports, sorted
// by host address and port. It applies the rules of the daemon (package
// portfwd): the address checks, at most 32 ports for each sandbox, and a
// conflict with a port of another sandbox or with another guest port on
// the same host address. A publish that is the same as a published port
// gives 201 and the record again. With the host port 0, the fake selects
// the number of the guest port, or the first port from 49152 that no
// sandbox has. A port has the state listening while
// its sandbox runs, else stopped. The fake opens no host port. Each change
// sends a port.state event. A test can change the ports of a sandbox under
// Lock, for example to set the state failed.
//
// No program listens in a sandbox of the fake. A test can set
// Sandbox.ListeningPorts under Lock. The fake keeps their Published field
// correct, and removes them when the sandbox stops, as the daemon does.

// portRemoved is the state in the event of a removed port.
const portRemoved = "removed"

// ListPorts implements api.ServerInterface.
func (s *Server) ListPorts(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	out := []api.Port{}
	if sb.Ports != nil {
		out = append(out, *sb.Ports...)
	}
	writeJSON(w, http.StatusOK, out)
}

// PublishPort implements api.ServerInterface.
func (s *Server) PublishPort(w http.ResponseWriter, r *http.Request, id string) {
	var p api.Port
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	if e := s.FailPublish; e != nil {
		hint := ""
		if e.Hint != nil {
			hint = *e.Hint
		}
		writeError(w, statusOf(e.Code), e.Code, e.Message, hint)
		return
	}
	out, err := s.publishLocked(sb, p)
	if err != nil {
		writePortError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// firstFreePort is the first host port that the fake selects when a
// sandbox has the number of the guest port.
const firstFreePort = 49152

// publishLocked publishes the port p of sb. The caller holds s.mu.
func (s *Server) publishLocked(sb *api.Sandbox, p api.Port) (api.Port, error) {
	free := p.HostPort == 0
	if free {
		p.HostPort = p.GuestPort
	}
	m, err := portMapping(p)
	if err != nil {
		return api.Port{}, err
	}
	ports := []api.Port{}
	if sb.Ports != nil {
		ports = slices.Clone(*sb.Ports)
	}
	if free {
		for _, old := range ports {
			if om, err := portMapping(old); err == nil && om.SameGuest(m) {
				m = om
				free = false
			}
		}
	}
	reg := s.registryLocked()
	owner := portfwd.Owner{ID: sb.Id, Name: sb.Name}
	rec, same, err := reg.Reserve(owner, m)
	for port := firstFreePort; free && errors.Is(err, portfwd.ErrConflict) && port <= 65535; port++ {
		m.HostPort = uint16(port)
		rec, same, err = reg.Reserve(owner, m)
	}
	if err != nil {
		return api.Port{}, err
	}
	if same {
		for i, old := range ports {
			if om, err := portMapping(old); err == nil && om.SameAs(rec) {
				// The daemon tries a failed port again. In the fake,
				// the new try works.
				ports[i].Auto = nil
				sb.Ports = &ports
				if deref(old.State) == api.PortStateFailed {
					ports[i].State, ports[i].Error = ptr(portState(sb)), nil
					s.portEventLocked(sb, ports[i], string(portState(sb)))
				}
				return ports[i], nil
			}
		}
	}
	out := api.Port{
		HostIp:      ptr(rec.HostAddr().Addr().String()),
		HostPort:    int(rec.HostPort),
		GuestPort:   int(rec.GuestPort),
		Protocol:    ptr(api.PortProtocolTcp),
		Sandbox:     ptr(sb.Name),
		State:       ptr(portState(sb)),
		CreatedAt:   ptr(rec.CreatedAt),
		Connections: ptr(0),
	}
	ports = append(ports, out)
	slices.SortFunc(ports, func(a, b api.Port) int { return portAddr(a).Compare(portAddr(b)) })
	sb.Ports = &ports
	setListeningPublished(sb)
	s.portEventLocked(sb, out, string(portState(sb)))
	return out, nil
}

// UnpublishPort implements api.ServerInterface. Without host_ip, it removes
// the ports on the host port on all host addresses.
func (s *Server) UnpublishPort(w http.ResponseWriter, _ *http.Request, id string, params api.UnpublishPortParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	if params.HostPort < 1 || params.HostPort > 65535 {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("host_port must be from 1 to 65535, not %d", params.HostPort), "")
		return
	}
	var want netip.Addr
	if params.HostIp != nil {
		if *params.HostIp == "" {
			writeError(w, http.StatusBadRequest, "invalid_argument", "host_ip is empty", "")
			return
		}
		ip, err := portfwd.ParseHostIP(*params.HostIp)
		if err != nil {
			writePortError(w, err)
			return
		}
		want = ip
	}
	var keep, removed []api.Port
	if sb.Ports != nil {
		for _, p := range *sb.Ports {
			a := portAddr(p)
			if p.HostPort == params.HostPort && (!want.IsValid() || a.Addr() == want) {
				removed = append(removed, p)
			} else {
				keep = append(keep, p)
			}
		}
	}
	if len(removed) == 0 {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("sandbox %s has no published port on host port %d", sb.Name, params.HostPort),
			"List the published ports with: sandpit port ls "+sb.Name)
		return
	}
	sb.Ports = nil
	if len(keep) > 0 {
		sb.Ports = &keep
	}
	setListeningPublished(sb)
	for _, p := range removed {
		s.portEventLocked(sb, p, portRemoved)
	}
	w.WriteHeader(http.StatusNoContent)
}

// portMapping converts a port of the API to a mapping in the normal form
// of portfwd.Mapping.Validate.
func portMapping(p api.Port) (portfwd.Mapping, error) {
	if p.HostPort < 1 || p.HostPort > 65535 || p.GuestPort < 1 || p.GuestPort > 65535 {
		return portfwd.Mapping{}, &portfwd.Error{Kind: portfwd.ErrInvalid,
			Message: fmt.Sprintf("host_port and guest_port must be from 1 to 65535, not %d and %d", p.HostPort, p.GuestPort)}
	}
	m := portfwd.Mapping{HostPort: uint16(p.HostPort), GuestPort: uint16(p.GuestPort)}
	if p.Protocol != nil {
		m.Protocol = string(*p.Protocol)
	}
	if p.HostIp != nil {
		ip, err := portfwd.ParseHostIP(*p.HostIp)
		if err != nil {
			return portfwd.Mapping{}, err
		}
		m.HostIP = ip
	}
	if p.CreatedAt != nil {
		m.CreatedAt = *p.CreatedAt
	}
	return m.Validate()
}

// portAddr returns the host address and port of a stored port.
func portAddr(p api.Port) netip.AddrPort {
	m, err := portMapping(p)
	if err != nil {
		return netip.AddrPort{}
	}
	return m.HostAddr()
}

// registryLocked returns a registry with the ports of all sandboxes. The
// fake makes it again for each publish, so that a change of
// Sandbox.Ports by a test counts at once.
func (s *Server) registryLocked() *portfwd.Registry {
	reg := portfwd.NewRegistry()
	for _, sb := range s.Sandboxes {
		if sb.Ports == nil {
			continue
		}
		for _, p := range *sb.Ports {
			if m, err := portMapping(p); err == nil {
				_, _, _ = reg.Reserve(portfwd.Owner{ID: sb.Id, Name: sb.Name}, m)
			}
		}
	}
	return reg
}

// portState returns the state of the ports of sb.
func portState(sb *api.Sandbox) api.PortState {
	if sb.State == api.SandboxStateRunning {
		return api.PortStateListening
	}
	return api.PortStateStopped
}

// setListeningPublished sets the Published field of the listening ports of
// sb from its published ports.
func setListeningPublished(sb *api.Sandbox) {
	if sb.ListeningPorts == nil {
		return
	}
	list := slices.Clone(*sb.ListeningPorts)
	for i := range list {
		list[i].Published = slices.ContainsFunc(deref(sb.Ports), func(p api.Port) bool { return p.GuestPort == list[i].GuestPort })
	}
	sb.ListeningPorts = &list
}

// setPortStatesLocked sets the state of each port of sb from the state of
// sb, and sends an event for each port.
func (s *Server) setPortStatesLocked(sb *api.Sandbox) {
	if sb.State != api.SandboxStateRunning {
		sb.ListeningPorts = nil
	}
	if sb.Ports == nil || len(*sb.Ports) == 0 {
		return
	}
	ports := slices.Clone(*sb.Ports)
	for i := range ports {
		ports[i].State, ports[i].Error, ports[i].Connections = ptr(portState(sb)), nil, ptr(0)
	}
	sb.Ports = &ports
	s.portEventsLocked(sb, string(portState(sb)))
}

// portEventsLocked sends a port.state event with the state for each port
// of sb.
func (s *Server) portEventsLocked(sb *api.Sandbox, state string) {
	if sb.Ports == nil {
		return
	}
	for _, p := range *sb.Ports {
		s.portEventLocked(sb, p, state)
	}
}

// portEventLocked sends a port.state event, with the data of the daemon.
func (s *Server) portEventLocked(sb *api.Sandbox, p api.Port, state string) {
	s.publish("port.state", sb.Name, map[string]any{
		"sandbox":    sb.Name,
		"host_ip":    portAddr(p).Addr().String(),
		"host_port":  p.HostPort,
		"guest_port": p.GuestPort,
		"protocol":   "tcp",
		"state":      state,
		"error":      deref(p.Error),
	})
}

// writePortError writes an error of package portfwd with the status of
// the daemon: 400 for portfwd.ErrInvalid, 403 for portfwd.ErrForbidden,
// 409 for portfwd.ErrConflict, else 500.
func writePortError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "internal"
	switch {
	case errors.Is(err, portfwd.ErrInvalid):
		status, code = http.StatusBadRequest, "invalid_argument"
	case errors.Is(err, portfwd.ErrForbidden):
		status, code = http.StatusForbidden, "forbidden"
	case errors.Is(err, portfwd.ErrConflict):
		status, code = http.StatusConflict, "conflict"
	}
	hint := ""
	var pe *portfwd.Error
	if errors.As(err, &pe) {
		hint = pe.Hint
	}
	writeError(w, status, code, err.Error(), hint)
}

// statusOf returns the HTTP status of an API error code.
func statusOf(code string) int {
	switch code {
	case "invalid_argument":
		return http.StatusBadRequest
	case "forbidden":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	case "conflict":
		return http.StatusConflict
	case "not_implemented":
		return http.StatusNotImplemented
	case "too_many_requests":
		return http.StatusTooManyRequests
	case "unavailable":
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
