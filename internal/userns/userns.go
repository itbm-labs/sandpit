// Package userns computes user namespace mappings for the gVisor backend
// and runs newuidmap and newgidmap.
//
// With no root, the daemon makes an outer user namespace, as rootlesskit
// does: the host user is root in it, and the subordinate IDs of the user
// (/etc/subuid, /etc/subgid) follow as IDs 1 to N. The OCI spec of the guest
// then asks runsc for a "keep-id" inner mapping: the guest UID of the host
// user is the host UID, so file ownership stays correct on the host.
//
// When the daemon runs as root, there is no outer namespace, and the guest
// uses the host IDs directly.
package userns

import "github.com/opencontainers/runtime-spec/specs-go"

// Range is one line of a subordinate ID file.
type Range struct {
	Start int `json:"start"`
	Count int `json:"count"`
}

// Plan is the mapping plan for one host user.
type Plan struct {
	// Rootless is false when the daemon runs as root.
	Rootless bool `json:"rootless"`
	HostUID  int  `json:"host_uid"`
	HostGID  int  `json:"host_gid"`
	// SubUID and SubGID are the subordinate ranges of the user.
	SubUID Range `json:"subuid"`
	SubGID Range `json:"subgid"`
}

// NewPlan reads /etc/subuid and /etc/subgid for the current user. When the
// daemon runs as root, it returns a plan with Rootless false. With no root
// and no subordinate range of at least 65536 IDs, it returns an error that
// tells the user what to add.
func NewPlan() (Plan, error) { return newPlan() }

// OuterUIDMap returns the newuidmap arguments (after the PID) for the outer
// namespace: "0 <host uid> 1 1 <subuid start> <count>".
func (p Plan) OuterUIDMap() []string { return p.outerUIDMap() }

// OuterGIDMap returns the newgidmap arguments for the outer namespace.
func (p Plan) OuterGIDMap() []string { return p.outerGIDMap() }

// InnerMappings returns the OCI uidMappings and gidMappings that give the
// guest a keep-id view: guest ID hostUID is the host user, and the other
// guest IDs 0..N use the subordinate IDs. The host IDs in the result are IDs
// of the outer namespace. For a root daemon, it returns nil, nil.
func (p Plan) InnerMappings() (uid, gid []specs.LinuxIDMapping) { return p.innerMappings() }

// GuestToHost maps a guest ID to the ID that the file must have in the outer
// namespace (rootless) or on the host (root), so that the guest sees the
// guest ID. The template unpacker uses it to set file owners. It returns
// false when the guest ID cannot be mapped.
func (p Plan) GuestToHost(uid, gid int) (int, int, bool) { return p.guestToHost(uid, gid) }

// HostToGuest is the inverse of GuestToHost. It maps the owner that a file
// has in the outer namespace (rootless) or on the host (root) to the guest
// ID that the guest sees. The exporter of a template save uses it to set
// the owners in the layer. It returns false when the ID has no guest ID.
func (p Plan) HostToGuest(uid, gid int) (int, int, bool) { return p.hostToGuest(uid, gid) }

// WriteMappings runs newuidmap and newgidmap for pid with the outer maps.
func (p Plan) WriteMappings(pid int) error { return p.writeMappings(pid) }
